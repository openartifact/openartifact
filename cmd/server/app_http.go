// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/branding"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/publicurl"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/telemetry"
	"github.com/openartifact/openartifact/internal/trash"
	webhandler "github.com/openartifact/openartifact/web"
)

// buildHTTP creates the HTTP server with its middleware chain, the
// authorization stack, and registers every route. The server is not started.
func (a *app) buildHTTP() (*api.HTTPServer, error) {
	srv := a.newHTTPServer()

	// A worker process serves only the operational routes: no authorization
	// stack, no API, no format endpoints. It builds the services whose
	// background work it runs instead of their routes.
	if !a.cfg.Server.ServesAPI() {
		a.web.router = srv.GetRouter()
		a.registerOperationalRoutes()
		a.buildWorkerServices()

		return srv, nil
	}

	if err := a.setupAuthorization(); err != nil {
		return nil, err
	}

	a.web.router = srv.GetRouter()

	a.checkDockerHostnames(context.Background())
	a.registerOperationalRoutes()

	a.registerPublicRoutes()

	a.newAuthedRouter()
	a.registerAdminRoutes()
	if err := a.registerFormatRoutes(); err != nil {
		return nil, err
	}

	a.registerRepositoryRoutes()

	if err := a.registerQuayAPI(); err != nil {
		return nil, err
	}

	a.registerSupplyChainRoutes()
	a.registerDependencyTrack()
	a.registerWebhooksAndBackup()
	a.registerScanningRoutes()
	a.finishRoutes()

	return srv, nil
}

// newHTTPServer creates the server and installs its middleware chain.
func (a *app) newHTTPServer() *api.HTTPServer {
	cfg := a.cfg

	a.web.addr = net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port))
	srv := api.NewHTTPServer(a.web.addr, a.log)
	srv.SetTimeouts(
		time.Duration(cfg.Server.ReadTimeout)*time.Second,
		time.Duration(cfg.Server.WriteTimeout)*time.Second,
		time.Duration(cfg.Server.ReadHeaderTimeout)*time.Second,
	)

	srv.SetConnLimits(time.Duration(cfg.Server.IdleTimeout)*time.Second, cfg.Server.MaxHeaderBytes)

	if cfg.Server.TLSEnabled {
		srv.EnableTLS(cfg.Server.TLSCert, cfg.Server.TLSKey)
	}

	a.web.trustedProxies = middleware.NewTrustedProxies(cfg.Server.TrustedProxies)

	a.addBaseMiddleware(srv)
	a.addAccessMiddleware(srv)

	// Login, logout and SSO callbacks are on the bare router, outside the
	// authenticated chain's AuditMiddleware, so audit them explicitly.
	srv.AddMiddleware(middleware.AuthAuditMiddleware(a.auditLogger, a.db, a.web.trustedProxies))

	return srv
}

// checkDockerHostnames warns about a mapped host name whose repository does not
// exist or is no docker repository: requests on it answer 404 until it does.
func (a *app) checkDockerHostnames(ctx context.Context) {
	for host, name := range a.cfg.Docker.Hostnames {
		repo, err := a.db.GetRepositoryByName(ctx, name)

		switch {
		case err != nil:
			a.log.Warnw("docker.hostnames: cannot look up the repository", "host", host, "repository", name, "error", err)
		case repo == nil:
			a.log.Warnw("docker.hostnames: no such repository", "host", host, "repository", name)
		case repotype.MountOf(repo.Format) != repotype.MountOCI:
			a.log.Warnw("docker.hostnames: not a docker repository", "host", host, "repository", name, "format", repo.Format)
		}
	}
}

// addBaseMiddleware installs the middleware every request passes through:
// limits, headers, recovery, metrics, tracing, logging and CORS.
func (a *app) addBaseMiddleware(srv *api.HTTPServer) {
	cfg := a.cfg

	// Docker repositories with their own host name: before everything that
	// reads the path, so it all sees the mapped repository.
	srv.AddMiddleware(publicurl.DockerHostMiddleware(cfg.Docker.Hostnames, cfg.ClientBaseURL(), a.web.trustedProxies.TrustsPeer))

	// Published under a path prefix (BASE_URL https://host/prefix): next, so
	// every later middleware (the artifact sandbox headers, the MCP Origin
	// check, RBAC) and the router see the path without it.
	srv.AddMiddleware(publicurl.PrefixMiddleware(publicurl.PathPrefix(cfg.ClientBaseURL())))
	srv.AddMiddleware(middleware.MaxBodyMiddleware(cfg.Server.MaxBodyBytes))
	srv.AddMiddleware(
		middleware.SecurityHeadersMiddleware(cfg.Server.TLSEnabled || strings.HasPrefix(strings.ToLower(cfg.BaseURL), "https://")),
	)
	srv.AddMiddleware(middleware.RecoveryMiddleware(a.log))
	srv.AddMiddleware(middleware.RequestIDMiddleware)
	srv.AddMiddleware(middleware.MetricsMiddleware(a.reg))
	// OpenTelemetry server spans (no-op while telemetry is disabled); before
	// TracingMiddleware and LoggingMiddleware, which read the span context.
	srv.AddMiddleware(telemetry.HTTPMiddleware())
	srv.AddMiddleware(middleware.TracingMiddleware)
	srv.AddMiddleware(middleware.LoggingMiddleware(a.log))
	srv.AddMiddleware(middleware.CORSMiddleware(cfg.Server.CORSOrigins))
	srv.AddMiddleware(middleware.RejectNULBytes)

	a.addMCPMiddleware(srv)
}

// addAccessMiddleware installs the optional client-address based middleware:
// the IP allowlist and the rate limiter.
func (a *app) addAccessMiddleware(srv *api.HTTPServer) {
	cfg := a.cfg

	// Package-client URLs follow the request unless BASE_URL overrides them;
	// forwarded headers count only from a trusted proxy.
	srv.AddMiddleware(publicurl.Middleware(cfg.ClientBaseURL(), cfg.BaseURL, a.web.trustedProxies.TrustsPeer))

	if len(cfg.Server.IPAllowlist) > 0 {
		srv.AddMiddleware(middleware.IPAllowlistMiddleware(cfg.Server.IPAllowlist, a.web.trustedProxies))
		a.log.Infow("IP allowlist middleware enabled", "cidrs", cfg.Server.IPAllowlist)
	}

	if cfg.Server.RateLimitRPS > 0 {
		srv.AddMiddleware(middleware.RateLimitMiddleware(a.tasks.Context(), cfg.Server.RateLimitRPS, time.Second, a.web.trustedProxies))
		a.log.Infow("Rate limiting middleware enabled", "rps", cfg.Server.RateLimitRPS)
	}
}

// setupAuthorization builds the SPA/branding shell, the permission evaluator
// and the RBAC middleware that gates the authenticated router.
func (a *app) setupAuthorization() error {
	cfg, db, log := a.cfg, a.db, a.log

	// One SPA handler for both the RBAC page-load bypass and the router
	// fallback: building it hashes and precompresses every embedded asset.
	brandDefaults, err := cfg.Branding.Defaults()
	if err != nil {
		return a.fail("invalid branding configuration", err)
	}

	w := &a.web
	w.brandManager = branding.NewManager(db, brandDefaults, log)
	w.spaHandler = webhandler.Handler(w.brandManager)

	w.evaluator = auth.NewEvaluator(db, log, cfg.Auth.AllowAnonymousRead)
	trash.SetEvaluator(w.evaluator)
	w.projectSettings = auth.NewProjectSettings(db, cfg.Projects.SelfCreate)

	hmacKey, err := auth.ResolveHMACKey(context.Background(), db, cfg.Auth.HMACKey, log)
	if err != nil {
		return a.fail("failed to resolve the HMAC key", err)
	}

	w.hmacKey = hmacKey
	w.registryTokens = auth.NewRegistryTokens(hmacKey)

	rbacCfg := middleware.RBACConfig{
		RegistryTokens:      w.registryTokens,
		ProjectSettings:     w.projectSettings,
		LegacyAPIKey:        cfg.Server.APIKey,
		LegacyAPIKeyEnabled: cfg.Auth.LegacyAPIKeyEnabled,
		AllowAnonymousRead:  cfg.Auth.AllowAnonymousRead,
		MCPPath:             cfg.MCP.HTTPPath,
		QuayAPIPath:         a.quayAPIPath(),
		SPAHandler:          w.spaHandler,
		ClientBaseURL:       cfg.ClientBaseURL(),
	}

	a.configureMCPAuth(&rbacCfg)

	w.rbacMiddleware = middleware.RBACMiddleware(rbacCfg, db, w.evaluator, log)

	a.logAuthMode()

	return nil
}

// logAuthMode reports the RBAC setup and warns about an ignored legacy key.
func (a *app) logAuthMode() {
	cfg := a.cfg

	legacyAuthMode := "disabled"
	if cfg.Auth.LegacyAPIKeyEnabled {
		legacyAuthMode = "enabled"
	}

	if cfg.Server.APIKey != "" && !cfg.Auth.LegacyAPIKeyEnabled {
		a.log.Warnw("API_KEY is set but ignored: the legacy shared key is disabled by default; " +
			"set LEGACY_API_KEY_ENABLED=true to keep using it, or migrate to API tokens")
	}

	a.log.Infow("RBAC middleware enabled",
		"allow_anonymous_read", cfg.Auth.AllowAnonymousRead,
		"legacy_auth", legacyAuthMode,
	)
}
