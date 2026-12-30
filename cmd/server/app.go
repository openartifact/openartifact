// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/bgtask"
	"github.com/openartifact/openartifact/internal/branding"
	"github.com/openartifact/openartifact/internal/config"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/format/plugin"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/vexsync"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// backgroundDrainTimeout bounds how long shutdown waits for the cancelled
	// background tasks (async backups and scans, startup repairs).
	backgroundDrainTimeout = 15 * time.Second

	// auditFlushTimeout bounds the final audit flush at shutdown.
	auditFlushTimeout = 5 * time.Second
)

// options are the server flags that select what the process does besides
// serving.
type options struct {
	migrate     bool
	repairGomod bool
	configFile  string
}

// app is one server process: the configuration, the long-lived services built
// at startup and the router they are mounted on. Its methods are the startup
// steps, called in order by serve, and the ordered shutdown.
type app struct {
	opts options
	cfg  *config.Config
	log  *logger.Logger

	// tasks runs the fire-and-forget goroutines (async backups and scans,
	// startup repairs); shutdown cancels them and waits, bounded.
	tasks *bgtask.Runner

	// closers run in reverse registration order when serve returns, like the
	// defers they replace.
	closers []func()

	db          *database.PostgresDB
	reg         *metrics.Registry
	auditLogger *audit.Logger
	// logDropped is created with the OTLP log provider, before reg, and
	// registered with it.
	logDropped *prometheus.CounterVec

	store   storageStack
	workers workerSet
	feat    features
	web     webStack

	// stopOnce makes stopWorkers idempotent; extraStops are the stops of the
	// services that start after the workers (federation, AI, Dependency-Track,
	// scanner registry) and run after them.
	stopOnce   sync.Once
	drainOnce  sync.Once
	extraStops []func()
	// feederStops stop what stores packages in the background, before the
	// metadata workers: a package stored after those has no index.
	feederStops []func()

	// draining is set when the shutdown delay starts; /ready then answers 503
	// while /health keeps answering normally.
	draining atomic.Bool
}

// onClose registers fn to run when serve returns, after every function
// registered later.
func (a *app) onClose(fn func()) { a.closers = append(a.closers, fn) }

// close runs the registered closers, last registered first.
func (a *app) close() {
	for _, fn := range slices.Backward(a.closers) {
		fn()
	}
}

// fail logs a fatal startup/runtime error through the structured logger and
// returns it for main to turn into a non-zero exit status.
func (a *app) fail(msg string, err error) error {
	a.log.Errorw(msg, "error", err)

	return reportedError{fmt.Errorf("%s: %w", msg, err)}
}

// serve is the server lifetime after the flags were handled: startup in
// dependency order, the HTTP server, then the ordered shutdown.
func serve(opts options) error {
	a, err := newApp(opts)
	if err != nil {
		return err
	}

	defer a.close()

	a.logStartup()

	if err := a.setupTelemetry(); err != nil {
		return err
	}

	if err := a.openDatabase(); err != nil {
		return err
	}

	if done, err := a.migrate(); done || err != nil {
		return err
	}

	if err := a.initCore(); err != nil {
		return err
	}

	if err := a.setupStorage(); err != nil {
		return err
	}

	if opts.repairGomod {
		return runGomodRepair(context.Background(), a.db, a.store.blobs, a.log)
	}

	a.startGomodRepair()
	a.setupServedStore()
	a.setupWorkers()

	if err := a.setupFeatures(); err != nil {
		return err
	}

	srv, err := a.buildHTTP()
	if err != nil {
		return err
	}

	a.startWorkRequests()

	if err := srv.Start(context.Background()); err != nil {
		return a.fail("failed to start server", err)
	}

	a.log.Infow("Server started", "address", a.web.addr)

	serveErr := a.awaitShutdownSignal(srv)

	return a.shutdown(srv, serveErr)
}

// awaitShutdownSignal waits for an interrupt, or for the accept loop to die
// underneath us. The latter still runs the ordered shutdown, then exits
// non-zero: it returns that error.
func (a *app) awaitShutdownSignal(srv *api.HTTPServer) error {
	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	defer signal.Stop(sigChan)

	return a.awaitShutdown(srv, sigChan)
}

// awaitShutdown is awaitShutdownSignal's body over an explicit signal channel.
// On the first signal it starts the shutdown delay; see shutdownDelay.
func (a *app) awaitShutdown(srv *api.HTTPServer, sigChan <-chan os.Signal) error {
	select {
	case <-sigChan:
		a.log.Infow("Shutdown signal received, gracefully stopping")

		a.shutdownDelay(srv, sigChan)

		return nil
	case serveErr := <-srv.ServeErrors():
		a.log.Errorw("HTTP server stopped unexpectedly, shutting down", "error", serveErr)

		return serveErr
	}
}

// shutdownDelay reports not ready on /ready and keeps serving for
// server.shutdownDelay seconds, so the endpoint is removed from the Service
// before the listener closes. Keep-alives go off at once so clients reconnect
// elsewhere. A second signal, or the accept loop dying, ends the delay early.
func (a *app) shutdownDelay(srv *api.HTTPServer, sigChan <-chan os.Signal) {
	delay := time.Duration(a.cfg.Server.ShutdownDelay) * time.Second
	if delay <= 0 {
		return
	}

	a.draining.Store(true)
	srv.DisableKeepAlives()
	a.log.Infow("Not ready, serving until the shutdown delay ends", "delay", delay.String())

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-sigChan:
		a.log.Infow("Second shutdown signal, skipping the shutdown delay")
	case err := <-srv.ServeErrors():
		a.log.Errorw("HTTP server stopped during the shutdown delay", "error", err)
	}
}

// shutdown is the ordered shutdown: stop accepting HTTP, cancel and drain the
// background tasks, stop the workers (they may still emit audit events), then
// flush audit; the DB closes last via the registered closers. Audit is flushed
// even if a prior step failed.
func (a *app) shutdown(srv *api.HTTPServer, serveErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(a.cfg.Server.ShutdownTimeout)*time.Second)
	defer cancel()

	if err := srv.Stop(ctx); err != nil {
		a.log.Errorw("Server shutdown error", "error", err)
	}

	a.drainTasks()
	a.stopWorkers()

	auditCtx, auditCancel := context.WithTimeout(context.Background(), auditFlushTimeout)
	defer auditCancel()

	if err := a.auditLogger.Shutdown(auditCtx); err != nil {
		a.log.Warnw("Audit logger shutdown incomplete", "error", err)
	}

	if serveErr != nil {
		return reportedError{serveErr}
	}

	a.log.Infow("Server stopped successfully")

	return nil
}

// drainTasks cancels the background tasks and waits for them, bounded by
// backgroundDrainTimeout. It is safe to call more than once.
func (a *app) drainTasks() {
	a.drainOnce.Do(func() {
		if a.tasks.Shutdown(backgroundDrainTimeout) {
			a.log.Infow("Background tasks stopped")
			return
		}

		a.log.Warnw(
			"Background tasks still running after the drain timeout, continuing shutdown",
			"timeout",
			backgroundDrainTimeout.String(),
		)
	})
}

// stopWorkers stops every background worker exactly once. It runs in the
// shutdown sequence (after HTTP and the background tasks stop, before the
// audit logger flushes) and also via the closers so early-return paths never
// leak goroutines.
func (a *app) stopWorkers() {
	a.stopOnce.Do(func() {
		w := &a.workers

		// No new request is taken once the workers are stopping.
		a.stopWorkRequests()

		for _, stop := range a.feederStops {
			stop()
		}

		for _, stop := range []func(){
			w.webhook.Stop, w.cleanup.Stop, w.presignedUpload.Stop, w.dockerGC.Stop, w.dockerUploadSweeper.Stop,
			w.trashPurge.Stop, w.osvMirror.Stop, w.auditRetention.Stop, w.repoStats.Stop, w.exploitFeeds.Stop, w.authPurge.Stop, w.proxyCache.Stop,
			w.pomDependencies.Stop, w.vexFeeds.Stop, a.feat.vexSync.Stop,
			w.tierWorker.Stop, w.blobSweeper.Stop, a.store.replStop, a.store.tiers.Stop, a.store.tierAccess.Stop, w.journalWorker.Stop,
		} {
			stop()
		}

		// The metadata workers drain pending regenerations (bounded wait each),
		// so stop them in parallel to keep shutdown within one drain window.
		var drain sync.WaitGroup

		for _, stop := range []func(){
			w.npm.Stop, w.maven.Stop, w.deb.Stop, w.pacman.Stop, w.rpm.Stop, w.apk.Stop, w.xbps.Stop, w.groupMeta.Stop,
		} {
			drain.Go(stop)
		}

		drain.Wait()

		for _, stop := range a.extraStops {
			stop()
		}

		a.flushWorkRequests()
	})
}

// features are the optional services built after the workers: federation, AI
// analysis, MCP, Dependency-Track and the attestation attacher.
type features struct {
	// aiFeature and mcpFeature hold what -tags noai / nomcp leave out
	// (feature_ai*.go, feature_mcp*.go).
	aiFeature
	mcpFeature

	fed *federationRuntime

	// uploadPublisher announces every upload: the webhook dispatcher, wrapped
	// to feed the AI worker when AI analysis is built in.
	uploadPublisher webhook.Publisher

	dtPusher    *dtrack.Pusher
	dtPublisher *dtrack.UploadPublisher
	attacher    *api.AttestationAttacher
	sbomGen     *sbom.Generator
	imageSBOM   *imagesbom.Ingestor
	// vexSync imports the vendor CSAF VEX feeds and exchanges VEX decisions
	// with the federated peers.
	vexSync *vexsync.Service
}

// webStack is the HTTP side: the router, the authenticated sub-router every
// API and repository route is registered on, and what authentication shares.
type webStack struct {
	addr string

	router chi.Router
	authed chi.Router

	trustedProxies  *middleware.TrustedProxies
	brandManager    *branding.Manager
	spaHandler      http.Handler
	evaluator       *auth.Evaluator
	projectSettings *auth.ProjectSettings
	rbacMiddleware  func(http.Handler) http.Handler
	// hmacKey is the server secret SSO state and the Terraform download
	// tickets are signed with.
	hmacKey []byte
	// registryTokens signs and verifies the tokens of the registry token
	// service; its key derives from hmacKey.
	registryTokens *auth.RegistryTokens

	public publicHandlers
	// hosted is the hosted handler of every format, by format name.
	hosted map[string]plugin.Hosted
	// referrers is the docker registry as the attestation attacher uses it.
	referrers api.ReferrerRegistry
}
