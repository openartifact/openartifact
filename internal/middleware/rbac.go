// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"time"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/httpx"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/publicurl"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/pkg/logger"
	pkgpub "github.com/openartifact/openartifact/pkg/pub"
)

// AuthRealm is the realm of the Basic and Bearer challenges. It is a protocol
// identifier: clients that select credentials by realm (sbt's Credentials, for
// one) must be given exactly this value, so client snippets quote it.
const AuthRealm = "openartifact"

type principalCtxKey struct{}

func WithPrincipal(ctx context.Context, p *auth.Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

func PrincipalFromContext(ctx context.Context) *auth.Principal {
	p, _ := ctx.Value(principalCtxKey{}).(*auth.Principal)
	return p
}

type RBACConfig struct {
	LegacyAPIKey        string
	LegacyAPIKeyEnabled bool
	AllowAnonymousRead  bool
	// MCPPath is the mount path for the MCP HTTP endpoint (e.g. "/mcp").
	// It lives outside /api/, /v2/, and /repos/ but must never fall through
	// the SPA/static bypass below — MCP tools require auth like the REST API.
	MCPPath string
	// QuayAPIPath is the mount path of the Quay-compatible API facade
	// (internal/quayapi), "" while it is disabled. Like the MCP path it is
	// outside /api/, /v2/ and /repos/ yet must never fall through the static
	// bypass; every request to it needs the global manage permission.
	QuayAPIPath string
	// SPAHandler serves the web UI. Browser navigations to Vue-router page
	// shapes under /repos/ (which collide with format-handler routes such as
	// the npm packument GET /repos/{name}/{pkg}) are answered by it directly,
	// never by the format handler and never without going through RBAC for
	// any non-navigation request. When nil, those paths get full RBAC
	// evaluation like every other /repos/ path.
	SPAHandler http.Handler
	// ClientBaseURL is BASE_URL as an explicit override of the origin handed to
	// package clients, "" when it was not set. Cargo's WWW-Authenticate login_url
	// is built on it, else on the request's origin (see internal/publicurl); the
	// MCP challenge's resource_metadata points at it and is omitted when empty.
	ClientBaseURL string
	// MCPBearerVerifier accepts OIDC access tokens on the MCP endpoint in
	// addition to API tokens; nil accepts API tokens only.
	MCPBearerVerifier MCPBearerVerifier
	// ProjectSettings decides whether non-admin users may create projects
	// (POST /api/v1/projects); nil means only global admins may.
	ProjectSettings *auth.ProjectSettings
	// RegistryTokens verifies the tokens of the registry token service on
	// /v2/; nil accepts none.
	RegistryTokens *auth.RegistryTokens
}

// routeScope is what the permission evaluator is asked about for a request.
type routeScope struct {
	action       string
	repoName     string
	artifactPath string
	// alsoAction is a second action on the same repository and path that
	// authorizes the route in place of action (either one suffices). Empty for
	// every route but the property writes, which `annotate` also permits.
	alsoAction string
	// securityResults names the repository whose security results the route
	// reads: security_read on it authorizes the route in place of the scope
	// above.
	securityResults string
	// anyAuthenticated marks list-style endpoints whose handler filters the
	// result per repository itself; RBAC only requires a real (non-anonymous)
	// principal for them.
	anyAuthenticated bool
	// project and projectAction mark a control-plane route of one project
	// (/api/v1/projects/{project}/...): the caller needs a project role that
	// allows the action (a global admin always does). projectsRoot marks
	// GET/POST /api/v1/projects, whose handlers filter or check per caller.
	project       string
	projectAction auth.ProjectAction
	projectsRoot  bool
	// delegateRepo names a repository whose administration is delegated to the
	// maintainers and owners of its project (auth.EvaluateRepoAdmin): the route
	// passes for a caller who satisfies the scope above (global manage, or the
	// repo-scoped one when repoName is set) or administers that repository.
	delegateRepo string
	// bundles marks a release-bundle route (/api/v1/bundles/{name}/{version}...).
	// The repositories involved live in the request body or the stored items,
	// so RBAC only requires a real principal; the handler authorizes against
	// each repository (read on the sources, write on the target) and the
	// bundle's owner.
	bundles bool
	// transfer marks POST /api/v1/repositories/{source}/copy and .../move. The
	// target repository and the artifacts live in the body, so RBAC only requires
	// a real principal; the handler checks `read` on the source at each artifact's
	// path, `write` on the target and, for a move, `delete` on the source.
	transfer bool
}

// RBACMiddlewareStore is the part of the database RBACMiddleware needs.
type RBACMiddlewareStore interface {
	authorizeProjectRouteStore
	resolvePrincipalStore
	serveMCPStore
	writeAccessDeniedStore
}

func RBACMiddleware(cfg RBACConfig, db RBACMiddlewareStore, evaluator *auth.Evaluator, log *logger.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()

			// The repository RBAC authorizes must be the repository the router
			// and handler will serve: refuse dot-dot segments and encoded
			// separators in the segments that select it.
			if hasAmbiguousPath(r.URL) {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_path"})

				return
			}

			if isMCPPath(r.URL.Path, cfg) {
				serveMCP(w, r, next, cfg, db, log)

				return
			}

			if isRegistryTokenPost(r) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "the token service takes GET only")

				return
			}

			principal, credential, err := resolvePrincipal(ctx, r, cfg, db, log)
			if err != nil {
				serveUndecided(w, r, next, cfg, log, credential, err)

				return
			}

			r = r.WithContext(WithPrincipal(ctx, principal))
			noteAuditPrincipal(ctx, principal)

			if serveStaticOrSPA(w, r, next, cfg) {
				return
			}

			if passwordChangeBlocked(r, principal) {
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{
					"error":      "password_change_required",
					"change_url": "/api/v1/auth/change-password",
				})

				return
			}

			// Self-service endpoints operate solely on the caller's own account
			// and don't require any permission target.
			if isSelfServiceRequest(r, principal) {
				next.ServeHTTP(w, r)
				return
			}

			// The registry token service answers every caller itself: it
			// authenticates the Basic credentials it is given, or issues an
			// anonymous token to none.
			if isRegistryTokenRequest(r) {
				next.ServeHTTP(w, r)

				return
			}

			scope := classifyRouteFor(r, cfg)

			if scope.isProjectRoute() {
				if authorizeProjectRoute(w, r, cfg, evaluator, log, principal, credential, scope, db) {
					next.ServeHTTP(w, r)
				}

				return
			}

			// A request under /repos/ or /v2/ that names no repository
			// (/repos//x) would be evaluated against the empty repository
			// name, which every catch-all filter (".*") matches, and then be
			// routed to a handler with an empty {name}. No repository can
			// have that name, so there is nothing to authorize.
			if namesNoRepository(r, scope) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "code": "not_found"})

				return
			}

			// A project token's service account is a repository credential
			// only: it gets no /api/v1 list endpoint, not even a filtered one.
			if (((scope.anyAuthenticated || scope.bundles || scope.transfer) && principal.ServiceProjectID == "") || isDockerRootless(r)) &&
				!principal.IsAnonymous {
				next.ServeHTTP(w, r)
				return
			}

			// A write to a group with a deploy target is authorized as a write
			// to that target.
			var deployCtx context.Context

			scope, deployCtx, err = groupDeployScope(r.Context(), db, r, scope)
			if err != nil {
				writeAuthUnavailable(w, r, log, "group deploy target lookup error", err)

				return
			}

			r = r.WithContext(deployCtx)

			if authorizeRepoScope(w, r, cfg, db, evaluator, log, principal, credential, scope) {
				serveUnlessBlocked(next, w, r, db, log, scope.repoName)
			}
		})
	}
}

// authorizeRepoScope runs the permission check of a repository or API route and
// answers a refusal (401/403/404) or an evaluation failure (503) itself. It
// reports whether the request may proceed.
func authorizeRepoScope(
	w http.ResponseWriter,
	r *http.Request,
	cfg RBACConfig,
	db writeAccessDeniedStore,
	evaluator *auth.Evaluator,
	log *logger.Logger,
	principal *auth.Principal,
	credential string,
	scope routeScope,
) bool {
	allowed, err := evaluateRepoScope(r.Context(), evaluator, principal, scope)
	if err == nil && !allowed && scope.delegateRepo != "" && writeDelegatedHidden(w, r, evaluator, principal, scope.delegateRepo) {
		return false
	}

	if err != nil {
		writeAuthUnavailable(w, r, log, "auth evaluation error", err)

		return false
	}

	if !allowed {
		writeAccessDenied(w, r, cfg, db, log, principal, credential, scope)

		return false
	}

	return true
}

// authRetryAfter is the Retry-After (seconds) of a request refused because the
// database could not answer an authentication or authorization lookup.
const authRetryAfter = "5"

// statusClientClosedRequest is the nginx convention for a request the client
// abandoned before the server answered.
const statusClientClosedRequest = 499

// writeAuthUnavailable answers a request whose authentication or authorization
// lookup failed for a reason other than "no such credential" (the database is
// unreachable, the lookup timed out): 503 with Retry-After, never 401 (the
// credential may be fine) or 500 (the server is not broken). err is only
// logged. A client that hung up gets 499 and a debug line instead.
func writeAuthUnavailable(w http.ResponseWriter, r *http.Request, log *logger.Logger, msg string, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		log.Debugw(msg, "error", err, "path", r.URL.Path, "method", r.Method)
		httpx.WriteError(w, statusClientClosedRequest, "client_closed_request", "request canceled")

		return
	}

	log.Errorw(msg, "error", err, "path", r.URL.Path, "method", r.Method)
	w.Header().Set("Retry-After", authRetryAfter)
	httpx.WriteError(w, http.StatusServiceUnavailable, "service_unavailable", "authentication is temporarily unavailable")
}

// namesNoRepository reports a /repos/ or /v2/ request whose scope has an empty
// repository: the registry ping and catalog name none by design and are
// excluded.
func namesNoRepository(r *http.Request, scope routeScope) bool {
	return scope.repoName == "" && !isDockerRootless(r) &&
		(strings.HasPrefix(r.URL.Path, "/repos/") || strings.HasPrefix(r.URL.Path, "/v2/"))
}

// serveUndecided answers a request whose credential could not be looked up (err):
// 503, except for the assets and page loads of the UI. They need no principal,
// and refusing them to a browser with a session would take the UI away.
func serveUndecided(
	w http.ResponseWriter,
	r *http.Request,
	next http.Handler,
	cfg RBACConfig,
	log *logger.Logger,
	credential string,
	err error,
) {
	if credential == auth.CredentialSession {
		anonymous := r.WithContext(WithPrincipal(r.Context(), anonymousPrincipal()))
		if serveStaticOrSPA(w, anonymous, next, cfg) {
			return
		}
	}

	writeAuthUnavailable(w, r, log, "credential validation error", err)
}

// serveStaticOrSPA serves static assets and SPA page loads without
// authorization. Only GET/HEAD can be an SPA page load: every other method on
// any path gets the full evaluation, so an SPA-shaped URL can never be used to
// reach a mutating format handler unauthenticated. It reports whether it served.
func serveStaticOrSPA(w http.ResponseWriter, r *http.Request, next http.Handler, cfg RBACConfig) bool {
	if !isSafeMethod(r.Method) {
		return false
	}

	if isStaticPath(r.URL.Path, cfg) {
		next.ServeHTTP(w, r)
		return true
	}

	if cfg.SPAHandler != nil && isSPANavigation(r) {
		cfg.SPAHandler.ServeHTTP(w, r)
		return true
	}

	return false
}

// evaluateRepoScope runs the regular check of scope, then, for a delegated
// repository route, the project-delegated repo.admin check.
func evaluateRepoScope(ctx context.Context, evaluator *auth.Evaluator, principal *auth.Principal, scope routeScope) (bool, error) {
	allowed, err := evaluator.Evaluate(ctx, *principal, scope.repoName, scope.artifactPath, scope.action)
	if err == nil && !allowed && scope.alsoAction != "" {
		allowed, err = evaluator.Evaluate(ctx, *principal, scope.repoName, scope.artifactPath, scope.alsoAction)
	}

	if err == nil && !allowed && scope.securityResults != "" {
		allowed, err = evaluator.Evaluate(ctx, *principal, scope.securityResults, "", auth.ActionSecurityRead)
	}

	if err != nil || allowed || scope.delegateRepo == "" {
		return allowed, err
	}

	return evaluator.EvaluateRepoAdmin(ctx, *principal, scope.delegateRepo)
}

// writeDelegatedHidden answers a denied delegated repository route with 404 when
// the caller cannot even read the repository (it looks like an unknown one, so
// a maintainer of another project learns nothing); a caller who can read it, or
// its security results, gets the regular 403 from the caller. It reports
// whether it wrote.
func writeDelegatedHidden(
	w http.ResponseWriter,
	r *http.Request,
	evaluator *auth.Evaluator,
	principal *auth.Principal,
	repoName string,
) bool {
	if principal.IsAnonymous {
		return false
	}

	canSee, err := evaluator.Evaluate(r.Context(), *principal, repoName, "", "read")
	if err == nil && !canSee {
		// A security reader already learns the repository from its findings.
		canSee, err = evaluator.EvaluateSecurityRead(r.Context(), *principal, repoName)
	}

	if err != nil || canSee {
		return false
	}

	httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "code": "not_found"})

	return true
}

// RegistryTokenPath is the realm of the registry's Bearer challenge: the token
// service of the Docker Registry v2 token authentication flow.
const RegistryTokenPath = "/v2/token"

// isRegistryTokenRequest reports whether r is a request to the token service.
func isRegistryTokenRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == RegistryTokenPath
}

// isRegistryTokenPost reports whether r is the OAuth2 form of the token request,
// which the token service does not offer. containerd and BuildKit send it first
// when they have credentials and use GET after a 404, the status the
// distribution specification names for this. It is answered before the
// repository rules, which would read it as a write to a repository "token".
func isRegistryTokenPost(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == RegistryTokenPath
}

// isDockerPing reports whether r is the distribution API version check
// (GET|HEAD /v2/). It names no repository, so it authorizes as "any
// authenticated principal"; the handler answers a static 200. An anonymous
// client gets the Bearer challenge, which is how docker and podman learn where
// to fetch a token.
func isDockerPing(r *http.Request) bool {
	return isSafeMethod(r.Method) && r.URL.Path == "/v2/"
}

// isDockerRootless reports whether r is a registry request that names no
// repository: the ping or the catalog (GET|HEAD /v2/_catalog). Any
// authenticated principal passes; the catalog handler lists only the images the
// principal may read.
func isDockerRootless(r *http.Request) bool {
	return isDockerPing(r) || (isSafeMethod(r.Method) && r.URL.Path == "/v2/_catalog")
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// isStaticPath reports whether urlPath is plain SPA/static content that needs
// no RBAC: neither API, OCI, MCP, nor anything under /repos/. Callers must
// additionally restrict this to GET/HEAD.
func isStaticPath(urlPath string, cfg RBACConfig) bool {
	return !strings.HasPrefix(urlPath, "/api/") && !strings.HasPrefix(urlPath, "/v2/") && !isMCPPath(urlPath, cfg) &&
		!isQuayAPIPath(urlPath, cfg) && !strings.HasPrefix(urlPath, "/repos/")
}

// isSPANavigation reports whether r is a browser page navigation to one of the
// exact Vue-router page shapes under /repos/. It requires the browser's own
// navigation signals so a package-manager request for a package that happens
// to be called "edit"/"browse"/"graph" is never treated as a page load.
func isSPANavigation(r *http.Request) bool {
	// Segment on the escaped path: package names containing "/" (scoped npm,
	// docker, go modules) arrive as %2F and must stay one segment.
	escaped := r.URL.EscapedPath()
	if !strings.HasPrefix(escaped, "/repos/") ||
		!isSPARepoPath(strings.Split(strings.Trim(escaped, "/"), "/")) {
		return false
	}

	if r.Header.Get("Authorization") != "" || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}

	mode := r.Header.Get("Sec-Fetch-Mode")

	return mode == "" || mode == "navigate"
}

// hasAmbiguousPath reports whether the URL could make the RBAC decision and the
// router/handler disagree about which repository is addressed: any ".." path
// segment (decoded or not), an encoded "/" or "\" inside the segments that
// name the repository of a /repos/ or /v2/ request, and any percent-escape in
// the segment that names it (repository names have none).
func hasAmbiguousPath(u *url.URL) bool {
	escaped := u.EscapedPath()

	if pathseg.HasParentRaw(escaped) {
		return true
	}

	if strings.HasPrefix(u.Path, "/v2/") {
		after, _ := strings.CutPrefix(escaped, "/v2/")

		return hasEncodedSeparator(escaped) || strings.Contains(firstSegment(after), "%")
	}

	if after, ok := strings.CutPrefix(escaped, "/repos/"); ok {
		segs := strings.SplitN(after, "/", 3)

		// A repository name is plain ([A-Za-z0-9_-]), so a percent-escape in
		// the segment that selects it can only make RBAC (which reads the
		// decoded path) and chi (which routes on the escaped one, so the
		// handler reads "a%62c") name different repositories.
		if strings.Contains(segs[0], "%") {
			return true
		}

		if len(segs) > 1 && repotype.Isolated(segs[0]) && (hasEncodedSeparator(segs[1]) || strings.Contains(segs[1], "%")) {
			return true
		}
	}

	return false
}

func firstSegment(s string) string {
	seg, _, _ := strings.Cut(s, "/")

	return seg
}

func hasEncodedSeparator(s string) bool {
	s = strings.ToLower(s)

	return strings.Contains(s, "%2f") || strings.Contains(s, "%5c")
}

// passwordChangeBlocked reports whether the principal must change its password
// first and the request is not one of the two endpoints allowed in that state.
func passwordChangeBlocked(r *http.Request, principal *auth.Principal) bool {
	if !principal.MustChangePassword || principal.IsAnonymous || principal.IsLegacy {
		return false
	}

	return r.Method != http.MethodPost ||
		(r.URL.Path != "/api/v1/auth/change-password" && r.URL.Path != "/api/v1/auth/logout")
}

// writeAccessDeniedStore is the part of the database writeAccessDenied needs.
type writeAccessDeniedStore interface {
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
}

func writeAccessDenied(
	w http.ResponseWriter,
	r *http.Request,
	cfg RBACConfig,
	db writeAccessDeniedStore,
	log *logger.Logger,
	principal *auth.Principal,
	credential string,
	scope routeScope,
) {
	principalName := "anonymous"
	if principal.Username != "" {
		principalName = principal.Username
	}

	log.Warnw("access denied",
		"event", "auth_deny",
		"principal", principalName,
		"credential", credential,
		"repo", scope.repoName,
		"path", scope.artifactPath,
		"action", scope.action,
	)

	if principal.IsAnonymous {
		var format string

		if scope.repoName != "" {
			if repo, err := db.GetRepositoryByName(r.Context(), scope.repoName); err == nil && repo != nil {
				format = repo.Format
			}
		}

		WriteUnauthorized(w, r, cfg.ClientBaseURL, scope.action, format)

		return
	}

	httpx.WriteJSON(w, http.StatusForbidden, map[string]any{
		"error":  "forbidden",
		"action": scope.action,
		"path":   scope.artifactPath,
	})
}

// WriteUnauthorized answers an anonymous request with the 401 and the login
// challenge of its route. action is what the request needs ("read", "write" or
// "delete"), format the format of the repository it names ("" for none), and
// clientBaseURL the explicit BASE_URL override.
func WriteUnauthorized(w http.ResponseWriter, r *http.Request, clientBaseURL, action, format string) {
	if isRegistryPath(r.URL.Path) {
		// The registry authenticates through its token service: docker and
		// podman send credentials only for the schemes the ping announces,
		// so a Basic challenge here stops an anonymous pull of a public
		// repository with "no basic auth credentials". A Bearer challenge
		// is one every client can answer, with credentials for the token
		// endpoint or without. Basic credentials sent unprompted
		// (curl, kaniko) are still honored; they are never offered.
		w.Header().Add("WWW-Authenticate", registryChallenge(w, r, clientBaseURL, action))
	} else {
		w.Header().Add("WWW-Authenticate", `Bearer realm="`+AuthRealm+`"`)

		// Package managers (helm, maven, pip) only send credentials after a
		// Basic challenge. Never challenge /api/ with Basic: browsers would
		// pop a native login dialog over the SPA on every expired session.
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Add("WWW-Authenticate", `Basic realm="`+AuthRealm+`"`)
		}
	}

	// git-lfs reads the credential challenge of its own header first.
	if strings.HasPrefix(r.URL.Path, "/repos/gitlfs/") {
		w.Header().Add("Lfs-Authenticate", `Basic realm="`+AuthRealm+`"`)
	}

	// Cargo only sends its token after a challenge naming its login page
	// (RFC 3139 auth-required flow).
	if format == "cargo" {
		w.Header().Add("WWW-Authenticate", `Cargo login_url="`+publicurl.Resolve(w, r, clientBaseURL)+`/login"`)
	}

	if isRegistryPath(r.URL.Path) {
		ocipath.WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")

		return
	}

	httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
}

// isRegistryPath reports whether urlPath is under the registry API.
func isRegistryPath(urlPath string) bool {
	return urlPath == "/v2" || strings.HasPrefix(urlPath, "/v2/")
}

// registryChallenge is the Bearer challenge of the registry: the absolute URL of
// the token service (the realm must be reachable by the client, so it follows
// the request's origin unless BASE_URL overrides it), the service, and for a
// request that names a repository or the catalog the scope the client must ask
// the token service for.
func registryChallenge(w http.ResponseWriter, r *http.Request, clientBaseURL, action string) string {
	var b strings.Builder

	b.WriteString(`Bearer realm="`)
	b.WriteString(challengeParam(publicurl.Resolve(w, r, clientBaseURL) + RegistryTokenPath))
	b.WriteString(`",service="`)
	b.WriteString(auth.RegistryService)
	b.WriteByte('"')

	if need := registryScope(r.Context(), r.URL.Path, action); need != "" {
		b.WriteString(`,scope="`)
		b.WriteString(challengeParam(need))
		b.WriteByte('"')
	}

	return b.String()
}

// registryScope is the token scope (repository:<name>:<actions>) a request to
// urlPath needs, "" for the ping, naming the repository as the client did
// (publicurl.ClientName).
func registryScope(ctx context.Context, urlPath, action string) string {
	rest := strings.TrimPrefix(urlPath, "/v2/")

	if rest == "_catalog" {
		return "registry:catalog:*"
	}

	name := ocipath.Parse(rest).Name
	if name == "" {
		return ""
	}

	actions := "pull"

	switch action {
	case "write":
		actions = "pull,push"
	case "delete":
		actions = "delete"
	}

	return "repository:" + publicurl.ClientName(ctx, name) + ":" + actions
}

// challengeParam escapes s for a quoted-string of a WWW-Authenticate challenge.
func challengeParam(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "").Replace(s)
}

// principalForUserStore is the part of the database principalForUser needs.
type principalForUserStore interface {
	ListGroupsByUser(ctx context.Context, userID string) ([]*models.Group, error)
}

// principalForUser builds the request principal of an authenticated user.
func principalForUser(ctx context.Context, db principalForUserStore, log *logger.Logger, user principalUser) *auth.Principal {
	groups, err := db.ListGroupsByUser(ctx, user.id)
	if err != nil {
		// Fewer groups can only mean fewer rights: fail closed.
		log.Warnw("list groups for principal failed", "error", err, "user_id", user.id)
	}

	groupIDs := make([]string, 0, len(groups))
	for _, g := range groups {
		groupIDs = append(groupIDs, g.ID)
	}

	userID := user.id

	return &auth.Principal{
		UserID:             &userID,
		Username:           user.username,
		GroupIDs:           groupIDs,
		MustChangePassword: user.mustChangePassword,
		ServiceProjectID:   user.serviceProject,
	}
}

type principalUser struct {
	id                 string
	username           string
	mustChangePassword bool
	// serviceProject is the project of a service account ("" for humans).
	serviceProject string
}

// resolvePrincipalStore is the part of the database resolvePrincipal needs.
type resolvePrincipalStore interface {
	sessionPrincipalStore
	tokenPrincipalStore
}

// resolvePrincipal authenticates the request. Credential precedence: session
// cookie, then token (Authorization: Bearer or Basic password), then the
// deprecated legacy API key. It returns the principal and the credential kind
// (also stored in principal.Credential so CSRF can tell ambient cookie auth
// from explicit header auth). The error is an infrastructure failure of the
// session or token lookup (never "not found", which falls through to the next
// credential and finally to anonymous); the caller answers it with 503. It
// comes with the credential kind when that credential was the session.
func resolvePrincipal(
	ctx context.Context,
	r *http.Request,
	cfg RBACConfig,
	db resolvePrincipalStore,
	log *logger.Logger,
) (*auth.Principal, string, error) {
	// The token service takes only the credentials a client sends to it; the
	// ambient session cookie is none of them.
	if r.URL.Path != RegistryTokenPath {
		if p, err := sessionPrincipal(ctx, r, db, log); err != nil || p != nil {
			return p, auth.CredentialSession, err
		}
	}

	bearer, basicSecret := authorizationSecrets(r)

	if p, err := registryTokenPrincipal(ctx, r, bearer, cfg, db, log); err != nil || p != nil {
		return p, auth.CredentialRegistryToken, err
	}

	for _, c := range []struct {
		value string
		kind  string
	}{
		{bearer, auth.CredentialBearerToken},
		{basicSecret, auth.CredentialBasicToken},
	} {
		p, err := tokenPrincipal(ctx, c.value, c.kind, db, log)
		if err != nil {
			return nil, "", err
		}

		if p != nil {
			return p, c.kind, nil
		}
	}

	if cfg.LegacyAPIKeyEnabled && cfg.LegacyAPIKey != "" {
		candidate := extractLegacyKey(r, bearer, basicSecret)
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(cfg.LegacyAPIKey)) == 1 {
			logLegacyKeyUse(log, r)

			return legacyPrincipal(auth.CredentialLegacy), auth.CredentialLegacy, nil
		}
	}

	return anonymousPrincipal(), auth.CredentialNone, nil
}

func anonymousPrincipal() *auth.Principal {
	return &auth.Principal{IsAnonymous: true, Credential: auth.CredentialNone}
}

func logLegacyKeyUse(log *logger.Logger, r *http.Request) {
	log.Warnw("request authenticated via deprecated API_KEY; migrate to user tokens",
		"event", "legacy_api_key_used",
		"path", r.URL.Path,
		"method", r.Method,
		"remote_addr", r.RemoteAddr,
	)
}

func legacyPrincipal(credential string) *auth.Principal {
	return &auth.Principal{Username: "system/legacy-api-key", IsLegacy: true, Credential: credential}
}

// registryTokenPrincipal resolves a registry token (auth.RegistryTokens) sent as
// the Bearer credential of a /v2/ request. The token only names an identity, so
// the principal is rebuilt as if that identity had authenticated itself: a
// revoked or expired access token or a disabled user no longer resolves, and a
// token's kind and scopes still apply. Registry tokens are no credential
// anywhere else, nor at the token service itself (a token must not be able to
// renew itself), and a bad one is none: the request stays anonymous. It returns
// (nil, nil) for any request that carries no valid registry token, and a
// non-nil error only when a lookup failed.
func registryTokenPrincipal(
	ctx context.Context,
	r *http.Request,
	bearer string,
	cfg RBACConfig,
	db tokenPrincipalStore,
	log *logger.Logger,
) (*auth.Principal, error) {
	if cfg.RegistryTokens == nil || !strings.HasPrefix(bearer, auth.TokenPrefixRegistry) ||
		!strings.HasPrefix(r.URL.Path, "/v2/") || r.URL.Path == RegistryTokenPath {
		return nil, nil //nolint:nilnil // not a registry token request
	}

	claims, err := cfg.RegistryTokens.Verify(bearer, time.Now())
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // forged, expired or foreign: anonymous
	}

	switch claims.Kind {
	case auth.RegistryKindToken:
		return digestPrincipal(ctx, claims.TokenDigest, auth.CredentialRegistryToken, db, log)
	case auth.RegistryKindLegacy:
		if cfg.LegacyAPIKeyEnabled && cfg.LegacyAPIKey != "" {
			logLegacyKeyUse(log, r)

			return legacyPrincipal(auth.CredentialRegistryToken), nil
		}
	}

	return nil, nil //nolint:nilnil // anonymous token, or the identity it names is gone
}

// sessionPrincipalStore is the part of the database sessionPrincipal needs.
type sessionPrincipalStore interface {
	principalForUserStore
	GetSessionByTokenHash(ctx context.Context, hash string) (*models.Session, error)
	GetUserByID(ctx context.Context, id string) (*models.User, error)
	UpdateSessionLastSeen(ctx context.Context, sessionID string, expiresAt time.Time) error
}

// sessionPrincipal resolves the session cookie. It returns (nil, nil) without a
// valid session, and a non-nil error only when a lookup failed: the session may
// be fine, so the caller must not treat the request as anonymous.
func sessionPrincipal(ctx context.Context, r *http.Request, db sessionPrincipalStore, log *logger.Logger) (*auth.Principal, error) {
	cookie, err := r.Cookie(auth.SessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil //nolint:nilnil,nilerr // no session cookie
	}

	session, err := auth.ValidateSession(ctx, db, cookie.Value)
	if err != nil {
		return nil, fmt.Errorf("validate session: %w", err)
	}

	if session == nil {
		return nil, nil //nolint:nilnil // unknown or expired session
	}

	user, err := db.GetUserByID(ctx, session.UserID)
	if err != nil {
		return nil, fmt.Errorf("get session user: %w", err)
	}

	// Service accounts (project-token users and administrator-managed ones)
	// have no session; never accept one.
	if user == nil || user.Disabled || !user.IsHuman() {
		return nil, nil //nolint:nilnil // no longer a user who can sign in
	}

	p := principalForUser(ctx, db, log, principalUser{id: user.ID, username: user.Username, mustChangePassword: user.MustChangePassword})
	p.Credential = auth.CredentialSession

	// Sliding expiry: one bounded write per session per minute, never beyond
	// the absolute session lifetime. No per-request goroutine.
	if extErr := auth.TouchSession(ctx, db, session); extErr != nil {
		log.Debugw("touch session error", "error", extErr, "session_id", session.ID)
	}

	return p, nil
}

// tokenPrincipalStore is the part of the database tokenPrincipal needs.
type tokenPrincipalStore interface {
	principalForUserStore
	GetTokenByHash(ctx context.Context, hash string) (*models.Token, error)
	GetUserByID(ctx context.Context, id string) (*models.User, error)
	UpdateTokenLastUsed(ctx context.Context, tokenID string) error
}

// tokenPrincipal resolves a token credential. It returns (nil, nil) for a value
// that is no token, an unknown, revoked or expired one, and a non-nil error only
// when the lookup itself failed (see auth.ValidateToken: not found is nil, nil).
func tokenPrincipal(ctx context.Context, tokenValue, kind string, db tokenPrincipalStore, log *logger.Logger) (*auth.Principal, error) {
	token, user, err := auth.ValidateToken(ctx, db, tokenValue)

	return validatedPrincipal(ctx, token, user, err, kind, db, log)
}

// digestPrincipal is tokenPrincipal for a token known by its lookup digest.
func digestPrincipal(ctx context.Context, digest, kind string, db tokenPrincipalStore, log *logger.Logger) (*auth.Principal, error) {
	token, user, err := auth.ValidateTokenDigest(ctx, db, digest)

	return validatedPrincipal(ctx, token, user, err, kind, db, log)
}

// validatedPrincipal turns the result of a token validation into a principal.
func validatedPrincipal(
	ctx context.Context,
	token *models.Token,
	user *models.User,
	err error,
	kind string,
	db tokenPrincipalStore,
	log *logger.Logger,
) (*auth.Principal, error) {
	if err != nil {
		return nil, fmt.Errorf("validate token: %w", err)
	}

	// Failed validations are intentionally not audited: an unauthenticated
	// caller must not be able to write one audit row per request.
	if token == nil || user == nil {
		return nil, nil //nolint:nilnil // unknown, revoked or expired token
	}

	// The password-change gate applies to session logins only; a token never
	// carries the user's password, so it must not be blocked by it.
	pu := principalUser{id: user.ID, username: user.Username}

	if user.IsService() {
		// A project token carries its project; anything else is inconsistent
		// and gets no access.
		if user.ProjectID == nil || token.ProjectID == nil || *user.ProjectID != *token.ProjectID || token.Kind != auth.TokenKindDeploy {
			return nil, nil //nolint:nilnil // inconsistent service token
		}

		pu.serviceProject = *user.ProjectID
	}

	p := principalForUser(ctx, db, log, pu)
	p.Credential = kind
	p.TokenKind = token.Kind
	p.TokenScopes = token.Scopes
	p.TokenID = token.ID
	p.TokenDigest = token.TokenHash

	auth.TouchToken(ctx, db, token)

	return p, nil
}

// authorizationSecrets extracts the credential strings carried by the
// Authorization header: the Bearer value (ansible-galaxy sends its token as
// `Token <token>`, which counts the same), and the password part of Basic
// credentials (package managers send tokens as `user:<token>`).
func authorizationSecrets(r *http.Request) (string, string) {
	header := r.Header.Get("Authorization")

	for _, scheme := range []string{"Bearer ", "Token "} {
		if after, ok := strings.CutPrefix(header, scheme); ok {
			return strings.TrimSpace(after), ""
		}
	}

	if strings.HasPrefix(header, "Basic ") {
		if _, password, ok := r.BasicAuth(); ok {
			return "", password
		}
	}

	return "", ""
}

func extractLegacyKey(r *http.Request, bearer, basicSecret string) string {
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return v
	}

	if bearer != "" {
		return bearer
	}

	return basicSecret
}

// isSelfServiceRequest reports whether the request targets one of the endpoints
// that operate solely on the caller's own account and therefore bypass the
// permission evaluator. Everything except reading one's own identity and
// revoking the calling token itself requires an interactive session: API tokens
// must not be able to mint further tokens, revoke other ones or change
// passwords, and the legacy key has no account at all.
func isSelfServiceRequest(r *http.Request, principal *auth.Principal) bool {
	// A service account has no profile; it falls through to the evaluator and
	// is refused on every /api/v1 route.
	if principal.IsAnonymous || principal.ServiceProjectID != "" {
		return false
	}

	method, path := r.Method, r.URL.Path

	if path == "/api/v1/auth/me" {
		return method == http.MethodGet
	}

	if rest, ok := strings.CutPrefix(path, "/api/v1/telemetry/"); ok {
		return isFrontendTelemetryRequest(method, rest, principal)
	}

	// An API token may revoke itself. The route names no token, so it cannot
	// reach another one; the handler refuses a session, which has no token.
	if path == "/api/v1/auth/tokens/self" {
		return method == http.MethodDelete && principal.UserID != nil
	}

	if principal.Credential != auth.CredentialSession || principal.UserID == nil {
		return false
	}

	switch path {
	case "/api/v1/auth/change-password", "/api/v1/auth/logout":
		return method == http.MethodPost
	case "/api/v1/auth/tokens":
		return method == http.MethodGet || method == http.MethodPost
	}

	if id, ok := strings.CutPrefix(path, "/api/v1/auth/tokens/"); ok {
		return method == http.MethodDelete && isSingleSegment(id)
	}

	rest, ok := strings.CutPrefix(path, "/api/v1/users/")

	return ok && isOwnUserRequest(method, strings.Split(rest, "/"), *principal.UserID)
}

// isOwnUserRequest reports whether segs (of /api/v1/users/<segs>) address the
// caller's own user (userID): updating it and managing its tokens.
func isOwnUserRequest(method string, segs []string, userID string) bool {
	if segs[0] != userID {
		return false
	}

	switch len(segs) {
	case 1:
		return method == http.MethodPatch
	case 2:
		return segs[1] == "tokens" && (method == http.MethodGet || method == http.MethodPost)
	case 3:
		return segs[1] == "tokens" && segs[2] != "" && method == http.MethodDelete
	}

	return false
}

// isFrontendTelemetryRequest reports whether a request to
// /api/v1/telemetry/<rest> reaches the browser telemetry handler: reading its
// settings needs any account (like /auth/me), the relay a browser session.
// The handler answers 404 while the feature is off.
func isFrontendTelemetryRequest(method, rest string, principal *auth.Principal) bool {
	if rest == "frontend" && method == http.MethodGet {
		return true
	}

	return method == http.MethodPost && isSingleSegment(rest) &&
		principal.Credential == auth.CredentialSession && principal.UserID != nil
}

func isSingleSegment(s string) bool {
	return s != "" && !strings.Contains(s, "/")
}

// methodToAction maps an HTTP method to a permission action. Every /api/v1/
// path is a management endpoint ("manage"); classifyRoute narrows the few
// repository-scoped API routes.
func methodToAction(method, path string) string {
	if strings.HasPrefix(path, "/api/v1/") {
		return "manage"
	}

	return actionForMethod(method)
}

func actionForMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return "read"
	case http.MethodDelete:
		return "delete"
	default:
		return "write"
	}
}

// classifyRoute decides which (action, repository, path) the evaluator checks.
func classifyRoute(r *http.Request) routeScope {
	if strings.HasPrefix(r.URL.Path, "/api/v1/") {
		return classifyAPIRoute(r.Method, r.URL.EscapedPath())
	}

	repoName, artifactPath := extractRepoAndPath(r.URL.Path)

	action := methodToAction(r.Method, r.URL.Path)
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/-rev/") {
		// `npm unpublish pkg@ver` PUTs the reduced packument to /pkg/-rev/<rev>;
		// versions missing from the body are removed, so it needs "delete".
		action = "delete"
	}

	if isConanV1Delete(r.Method, artifactPath) {
		action = "delete"
	}

	if isGitLFSBatch(r, artifactPath) {
		action = gitLFSBatchAction(r)
	}

	if isPubPublishStep(r.Method, r.URL.Path, artifactPath) {
		action = "write"
	}

	if isSwiftLogin(r.Method, r.URL.Path, artifactPath) {
		action = "read"
	}

	if IsNPMAudit(r) {
		// The whole repository is read, not a path in it.
		return routeScope{action: "read", repoName: repoName}
	}

	return routeScope{action: action, repoName: repoName, artifactPath: artifactPath}
}

// isConanV1Delete reports whether the request is one of the Conan 1 POSTs that
// delete (`packages/delete`, `remove_files`): a POST would otherwise need only
// "write".
func isConanV1Delete(method, artifactPath string) bool {
	if method != http.MethodPost || !strings.HasPrefix(artifactPath, "v1/conans/") {
		return false
	}

	return strings.HasSuffix(artifactPath, "/packages/delete") || strings.HasSuffix(artifactPath, "/remove_files")
}

// isPubPublishStep reports whether the request is one of the GETs of `dart pub
// publish` (the upload URL and the finishing request): they belong to the
// publish, so they need "write" like the upload POST between them. A caller that
// may only read a repository learns that before the client sends the archive.
func isPubPublishStep(method, urlPath, artifactPath string) bool {
	if method != http.MethodGet || !strings.HasPrefix(urlPath, "/repos/pub/") {
		return false
	}

	return artifactPath == pkgpub.NewPath || artifactPath == pkgpub.FinishPath
}

// NPMAuditPath is the repository-relative path of npm's bulk advisory request.
const NPMAuditPath = "-/npm/v1/security/advisories/bulk"

// IsNPMAudit reports whether the request is npm's bulk advisory request,
// "npm audit": a POST that only reads. It is matched on the whole path of a
// shared mount, so no other format's POST is authorized as a read by it; the
// repository dispatcher serves or refuses every request this reports.
func IsNPMAudit(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}

	repoName, _ := extractRepoAndPath(r.URL.Path)

	return repoName != "" && r.URL.Path == "/repos/"+repoName+"/"+NPMAuditPath
}

// isSwiftLogin reports whether the request is "swift package-registry login":
// a POST to /repos/swift/{name}/login that only checks the credential, so it
// needs "read" like the downloads the credential is for, not the "write" every
// POST maps to.
func isSwiftLogin(method, urlPath, artifactPath string) bool {
	return method == http.MethodPost && artifactPath == "login" && strings.HasPrefix(urlPath, "/repos/swift/")
}

// repoDataSegments are the sub-resources of /api/v1/repositories/{name}/ that
// carry package data (upload/list/download/delete). Their handlers verify the
// package belongs to {name}, so they are authorized against that repository
// with a data action instead of the global "manage" permission.
func repoDataSegments() []string {
	return []string{"debs", "apks", "packages", "comps", "uploads"}
}

// apiSegments splits the part of escapedPath below /api/v1/.
func apiSegments(escapedPath string) []string {
	return strings.Split(strings.Trim(strings.TrimPrefix(escapedPath, "/api/v1/"), "/"), "/")
}

func classifyAPIRoute(method, escapedPath string) routeScope {
	manage := routeScope{action: "manage"}

	segs := apiSegments(escapedPath)

	switch {
	case isFilteredListRoute(method, segs):
		// Handlers filter per repository (RepoReadFilter / per-hit Evaluate) or
		// per caller (the unified token list).
		// The action stays "manage" so that an anonymous principal, which the
		// pass-through does not cover, can never satisfy it (the handlers'
		// anonymous branch is unfiltered).
		return routeScope{action: "manage", anyAuthenticated: true}
	case isReadOnlyRoute(method, segs):
		return classifyReadOnlyRoute(segs)
	case isSecurityResultRoute(method, segs):
		return routeScope{action: "manage", securityResults: segs[1]}
	case isRepoScanImportRoute(method, segs):
		// A CI job reports the result of a scan it ran: write access.
		return routeScope{action: "write", repoName: segs[1]}
	case len(segs) >= 3 && segs[0] == "repositories" && isPlainName(segs[1]) && slices.Contains(repoDataSegments(), segs[2]):
		switch method {
		case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete:
			return routeScope{action: actionForMethod(method), repoName: segs[1]}
		}
	case isCIRoute(method, segs):
		return classifyCIRoute(method, segs)
	case isRepoTransferRoute(method, segs):
		return routeScope{action: "manage", transfer: true}
	case isRepoTrashEmptyRoute(method, segs):
		// Emptying a repository's trash destroys data for good: repo `manage`,
		// or the repository's project maintainers and owners.
		return routeScope{action: "manage", repoName: segs[1], delegateRepo: segs[1]}
	case delegatedRepoName(method, segs) != "":
		return routeScope{action: "manage", delegateRepo: delegatedRepoName(method, segs)}
	case isRepoTrashRoute(method, segs):
		// Viewing and restoring a repository's trash is part of managing its
		// deletions: the repo-scoped `delete` permission, whatever the method.
		// (Purging one item and the global /api/v1/trash routes stay administrative;
		// emptying the whole trash is the separate manage route above.)
		return routeScope{action: "delete", repoName: segs[1]}
	case segs[0] == "projects":
		if scope, ok := classifyProjectRoute(method, segs); ok {
			return scope
		}
	}

	return manage
}

// isFilteredListRoute reports whether segs (of an /api/v1/ path) is a list the
// handler filters for the caller: the repositories, the search and the recent
// packages (per repository), and the unified token list (own personal tokens,
// the tokens of the caller's projects, everything for an admin).
func isFilteredListRoute(method string, segs []string) bool {
	if !isSafeMethod(method) {
		return false
	}

	switch len(segs) {
	case 1:
		return segs[0] == "repositories" || segs[0] == "search" || (method == http.MethodGet && segs[0] == "tokens")
	case 2:
		return segs[0] == "packages" && segs[1] == "recent"
	}

	return false
}

// isReadOnlyRoute reports whether (method, segs) is a read-only route with its
// own scope: GET repository/{name}, the security findings routes, the
// counts-only repository security summary, the availability explanation, the
// client setup or the repository's activity.
func isReadOnlyRoute(method string, segs []string) bool {
	return isSafeMethod(method) && (len(segs) == 2 && segs[0] == "repository" && isPlainName(segs[1]) ||
		isSecurityFindingsRoute(method, segs) || isRepoSecuritySummaryRoute(method, segs) ||
		isRepoAvailabilityRoute(segs) || isRepoActivityRoute(method, segs) || isRepoAttestationsReadRoute(segs) || isRepoImageRoute(segs) ||
		isRepoGateRoute(segs) || isRepoClientSetupRoute(segs)) || isRepoAvailabilityBatchRoute(method, segs)
}

// isRepoClientSetupRoute reports whether segs (of an /api/v1/ path) is
// repositories/{name}/client-setup, how to point package clients at the
// repository (the caller's method is already known to be safe): readable by
// anyone who can read the repository, like the URL it explains.
func isRepoClientSetupRoute(segs []string) bool {
	return len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) && segs[2] == "client-setup"
}

// isRepoAvailabilityBatchRoute reports whether method and segs (of an /api/v1/
// path) are POST repositories/{name}/availability, the batch form of the
// availability explanation. It is a POST only because the package versions are
// a body; it changes nothing, so it needs read like the GET.
func isRepoAvailabilityBatchRoute(method string, segs []string) bool {
	return method == http.MethodPost && len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) &&
		segs[2] == "availability"
}

// isAvailabilityBatchRequest reports whether r is the batch availability
// request, by the rule that authorizes it as a read.
func isAvailabilityBatchRequest(r *http.Request) bool {
	escapedPath := r.URL.EscapedPath()

	return strings.HasPrefix(escapedPath, "/api/v1/") && isRepoAvailabilityBatchRoute(r.Method, apiSegments(escapedPath))
}

// isRepoAttestationsReadRoute reports whether segs (of an /api/v1/ path) is
// repositories/{name}/attestations or repositories/{name}/attestations/{digest}
// (the caller's method is already known to be safe): the attestations attached
// to the repository's images, readable by anyone who can read the repository.
func isRepoAttestationsReadRoute(segs []string) bool {
	return (len(segs) == 3 || len(segs) == 4) && segs[0] == "repositories" && isPlainName(segs[1]) && segs[2] == "attestations" &&
		!slices.Contains(segs, "")
}

// isRepoImageRoute reports whether segs (of an /api/v1/ path) is
// repositories/{name}/images/{digest} (the caller's method is already known to be
// safe): the layers of an image, readable by anyone who can pull it. The packages
// below it are a security result (isSecurityResultRoute).
func isRepoImageRoute(segs []string) bool {
	return len(segs) == 4 && segs[0] == "repositories" && isPlainName(segs[1]) && segs[2] == "images" && segs[3] != ""
}

// isRepoGateRoute reports whether segs (of an /api/v1/ path) is
// repositories/{name}/gate or repositories/{name}/vuln/scans/{id}/gate (the
// caller's method is already known to be safe): the pass/fail verdicts a CI
// pipeline asks for, readable by anyone who can read the repository.
func isRepoGateRoute(segs []string) bool {
	if len(segs) < 3 || segs[0] != "repositories" || !isPlainName(segs[1]) || slices.Contains(segs, "") {
		return false
	}

	return len(segs) == 3 && segs[2] == "gate" ||
		len(segs) == 6 && segs[2] == "vuln" && segs[3] == "scans" && segs[5] == "gate"
}

// isSecurityResultRoute reports whether (method, segs) reads the stored
// security results of one repository: vulnerability, license and secret scans
// with their exports, SBOMs and VEX documents and statements. Global admins and
// holders of security_read on the repository may; starting, deleting and
// quarantining are other methods or paths.
func isSecurityResultRoute(method string, segs []string) bool {
	if !isSafeMethod(method) || len(segs) < 3 || segs[0] != "repositories" || !isPlainName(segs[1]) ||
		slices.Contains(segs, "") {
		return false
	}

	rest := strings.Join(segs[2:], "/")

	if rest == "vuln/scans/import" {
		return false // a write route
	}

	// The read routes below repositories/{name}; "*" matches one segment.
	for _, pattern := range [...]string{
		"vuln/scans", "vuln/scans/*", "vuln/scans/*/export",
		"license/scans", "license/scans/*",
		"secrets/scans", "secrets/scans/*", "secrets/scans/*/export",
		"sbom", "sbom/*", "sbom/*/download", "images/*/packages",
		"vex", "vex/statements",
	} {
		if ok, err := path.Match(pattern, rest); ok && err == nil {
			return true
		}
	}

	return false
}

// isRepoScanImportRoute reports whether (method, segs) is
// POST repositories/{name}/vuln/scans/import.
func isRepoScanImportRoute(method string, segs []string) bool {
	return method == http.MethodPost && len(segs) == 5 && segs[0] == "repositories" && isPlainName(segs[1]) &&
		segs[2] == "vuln" && segs[3] == "scans" && segs[4] == "import"
}

// classifyReadOnlyRoute is the scope of a route isReadOnlyRoute accepted.
func classifyReadOnlyRoute(segs []string) routeScope {
	if segs[0] == "security" {
		// The findings handlers scope the result to the repositories of the
		// projects the caller maintains or owns (all of them for a global
		// admin) and answer 403 to everyone else; "manage" keeps anonymous
		// callers out, as for the repository lists.
		return routeScope{action: "manage", anyAuthenticated: true}
	}

	// A repository, its counts-only security summary, its availability
	// explanation, its client setup or its activity: anyone who can read it (the activity handler
	// narrows what each caller sees).
	return routeScope{action: "read", repoName: segs[1]}
}

// isSecurityFindingsRoute reports whether segs (of an /api/v1/ path) is the
// cross-type findings list, its summary or its export (read-only).
func isSecurityFindingsRoute(method string, segs []string) bool {
	if !isSafeMethod(method) || len(segs) < 2 || len(segs) > 3 || segs[0] != "security" || segs[1] != "findings" {
		return false
	}

	return len(segs) == 2 || segs[2] == "summary" || segs[2] == "export"
}

// isRepoSecuritySummaryRoute reports whether segs (of an /api/v1/ path) is
// GET repositories/{name}/security/summary, the counts-only security summary.
func isRepoSecuritySummaryRoute(method string, segs []string) bool {
	return isSafeMethod(method) && len(segs) == 4 && segs[0] == "repositories" && isPlainName(segs[1]) &&
		segs[2] == "security" && segs[3] == "summary"
}

// isRepoAvailabilityRoute reports whether segs (of an /api/v1/ path) is
// repositories/{name}/availability, the explanation of why a package version is
// or is not available, or repositories/{name}/held-back-versions and
// repositories/{name}/proxy-versions, the lists of the versions of a proxy
// package that are held back, or all known (the caller's method is already
// known to be safe).
func isRepoAvailabilityRoute(segs []string) bool {
	return len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) &&
		(segs[2] == "availability" || segs[2] == "held-back-versions" || segs[2] == "proxy-versions")
}

// isRepoActivityRoute reports whether segs (of an /api/v1/ path) is
// GET repositories/{name}/activity. Anyone who can read the repository passes
// the route scope; the handler returns the artifact events to them and the
// settings, cleanup and federation events only to the repository's admins.
func isRepoActivityRoute(method string, segs []string) bool {
	return isSafeMethod(method) && len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) && segs[2] == "activity"
}

// isDelegatedRepoReadOrQuota reports whether {name}/{leaf} is a delegated
// route of a repository: any quota route but the reconcile POST (a different
// path depth), and the GET usage and members reads.
func isDelegatedRepoReadOrQuota(method, leaf string) bool {
	switch leaf {
	case "quota":
		return method != http.MethodPost
	case "usage", "members":
		return method == http.MethodGet
	default:
		return false
	}
}

// isDelegatedRepoSubroute reports whether repositories/{name}/... (segs has at
// least three elements) is one of the delegated routes below a repository.
func isDelegatedRepoSubroute(method string, segs []string) bool {
	switch segs[2] {
	case "cleanup-policies":
		return len(segs) <= 5
	case "curation-rules":
		return len(segs) <= 4
	case "proxy-cache":
		return len(segs) <= 5
	case "attestation-trust":
		return len(segs) == 3
	case "attestations":
		return len(segs) == 4 && segs[3] == "reverify" && method == http.MethodPost
	default:
		return len(segs) == 3 && isDelegatedRepoReadOrQuota(method, segs[2])
	}
}

// delegatedRepoName returns the repository of a route whose administration is
// delegated to project maintainers and owners (global manage still passes):
// PATCH/DELETE repository/{name}, the cleanup-policy and curation-rule routes,
// the quota routes, the proxy-cache
// routes, the GET usage and members routes, the attestation trust
// routes and POST attestations/reverify of the repository, or
// "" for any other route. The one exception in the
// quota family, POST .../quota/reconcile, stays administrative.
func delegatedRepoName(method string, segs []string) string {
	switch {
	case len(segs) == 2 && segs[0] == "repository" && (method == http.MethodPatch || method == http.MethodDelete):
	case len(segs) >= 3 && segs[0] == "repositories" && isDelegatedRepoSubroute(method, segs):
	default:
		return ""
	}

	if !isPlainName(segs[1]) {
		return ""
	}

	if slices.Contains(segs[2:], "") {
		return ""
	}

	return segs[1]
}

// isCIRoute reports whether segs (of an /api/v1/ path) is one of the routes
// the CI commands of oa use with a repository-scoped token: artifact
// properties and the per-bundle routes.
func isCIRoute(method string, segs []string) bool {
	return isRepoPropertiesRoute(method, segs) || isBundleRoute(method, segs)
}

// classifyCIRoute scopes an isCIRoute route. Artifact properties are metadata of
// the repository's own artifacts: reading needs `read` on the repository,
// changing them `write` or `annotate` (either one; `annotate` grants nothing
// else, it never lets a caller upload or change package data). A bundle route is decided by its handler, because the
// repositories involved are in the request body or the stored items; the
// middleware only lets an authenticated principal through.
func classifyCIRoute(method string, segs []string) routeScope {
	if isBundleRoute(method, segs) {
		return routeScope{action: "manage", bundles: true}
	}

	scope := routeScope{action: actionForMethod(propertiesMethod(method)), repoName: segs[1]}
	if scope.action == "write" {
		scope.alsoAction = "annotate"
	}

	return scope
}

// isRepoPropertiesRoute reports whether segs (of an /api/v1/ path) is one of the
// artifact-property routes of a repository: GET/PUT/PATCH
// repositories/{name}/artifacts/{id}/properties, DELETE
// repositories/{name}/artifacts/{id}/properties/{key} and GET
// repositories/{name}/artifacts/search.
func isRepoPropertiesRoute(method string, segs []string) bool {
	if len(segs) < 4 || segs[0] != "repositories" || !isPlainName(segs[1]) || segs[2] != "artifacts" {
		return false
	}

	switch {
	case len(segs) == 4 && segs[3] == "search":
		return isSafeMethod(method)
	case len(segs) == 5 && isSingleSegment(segs[3]) && segs[4] == "properties":
		return isSafeMethod(method) || method == http.MethodPut || method == http.MethodPatch
	case len(segs) == 6 && isSingleSegment(segs[3]) && segs[4] == "properties" && isSingleSegment(segs[5]):
		return method == http.MethodDelete
	}

	return false
}

// propertiesMethod maps a property route's method to the one that decides its
// action: removing a property edits metadata (`write` or `annotate`), it is not
// a package delete.
func propertiesMethod(method string) string {
	if method == http.MethodDelete {
		return http.MethodPut
	}

	return method
}

// isBundleRoute reports whether segs (of an /api/v1/ path) is a per-bundle
// route: everything under bundles/{name}/{version}, plus GET
// bundles/signing-keys (the seal dialog's key list). POST .../checks reports a
// required check: the handler lets a principal with `write` on the source
// repositories do it, so a CI token needs no `manage`. The bundle list
// (GET bundles), pipelines and any other shape stay administrative; POST
// bundles (create) is part of the delegated set.
func isBundleRoute(method string, segs []string) bool {
	if len(segs) < 1 || segs[0] != "bundles" || slices.Contains(segs, "") {
		return false
	}

	switch len(segs) {
	case 1:
		return method == http.MethodPost
	case 2:
		// The keys the caller may seal with: the handler filters them.
		return segs[1] == "signing-keys" && method == http.MethodGet
	case 3:
		return method == http.MethodGet || method == http.MethodDelete
	case 4:
		return isBundleSubroute(method, segs[3])
	case 5:
		if segs[3] == "dependency-track" {
			return segs[4] == "push" && method == http.MethodPost
		}

		return segs[3] == "items" && method == http.MethodDelete
	}

	return false
}

// isBundleSubroute is isBundleRoute for bundles/{name}/{version}/{sub}.
func isBundleSubroute(method, sub string) bool {
	switch sub {
	case "items", "checks":
		return isSafeMethod(method) || method == http.MethodPost
	case "promotions", "manifest", "manifest.asc", "dependency-track":
		return isSafeMethod(method)
	case "seal", "promote", "archive":
		return method == http.MethodPost
	case "bom":
		return isSafeMethod(method) || method == http.MethodPut || method == http.MethodDelete
	}

	return false
}

// isRepoTransferRoute reports whether segs (of an /api/v1/ path) is POST
// repositories/{name}/copy or POST repositories/{name}/move.
func isRepoTransferRoute(method string, segs []string) bool {
	return method == http.MethodPost && len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) &&
		(segs[2] == "copy" || segs[2] == "move")
}

// isRepoTrashEmptyRoute reports whether segs is DELETE repositories/{name}/trash
// (empty a repository's trash).
func isRepoTrashEmptyRoute(method string, segs []string) bool {
	return method == http.MethodDelete && len(segs) == 3 && segs[0] == "repositories" && isPlainName(segs[1]) && segs[2] == "trash"
}

// isRepoTrashRoute reports whether segs (of an /api/v1/ path) is one of the
// repository-scoped trash routes: GET repositories/{name}/trash and POST
// repositories/{name}/trash/{kind}/{id}/restore. Anything else under
// .../trash (a purge, odd shapes) falls back to the administrative default.
func isRepoTrashRoute(method string, segs []string) bool {
	if len(segs) < 3 || segs[0] != "repositories" || !isPlainName(segs[1]) || segs[2] != "trash" {
		return false
	}

	switch len(segs) {
	case 3:
		return isSafeMethod(method)
	case 6:
		return method == http.MethodPost && isSingleSegment(segs[3]) && isSingleSegment(segs[4]) && segs[5] == "restore"
	}

	return false
}

// isPlainName reports whether an escaped path segment is a repository name
// that decodes to itself (no percent-escapes), so the name RBAC authorizes is
// the name the handler reads.
func isPlainName(seg string) bool {
	return seg != "" && !strings.Contains(seg, "%")
}

// isSPARepoPath reports whether segments (from a "/repos/…" path, split on
// "/") is one of the exact Vue-router page shapes rather than a
// format-handler API call. Everything not explicitly listed here requires
// full RBAC evaluation — deny-by-default, no length-based guessing.
func isSPARepoPath(segments []string) bool {
	if len(segments) < 2 || repotype.Isolated(segments[1]) {
		return false
	}

	switch {
	case len(segments) == 2: // /repos/{name}
		return true
	case len(segments) == 3: // legacy /repos/{name}/edit|settings|browse|graph|trash, redirected client-side
		switch segments[2] {
		case "edit", "settings", "browse", "graph", "trash":
			return true
		}

		return false
	default:
		// /repos/{name}/packages/{package...}[/versions/{version...}] and the
		// legacy /repos/{name}/packages/{format}/{package}: package names may
		// hold "/" (docker image path, go module, npm scope), so any depth
		// under the literal "packages" segment is the artifact page. No format
		// handler registers a route under that literal.
		return segments[2] == "packages"
	}
}

// splitDockerPath maps the portion of a /v2/… URL after the "/v2/" prefix to
// the (repository, artifact path) pair RBAC scopes against. The distribution
// name's first segment is the OpenArtifact repository; the remaining segments
// are the image inside it and lead the artifact path
// ("org/team/app/manifests/1"). The parse is shared with the registry handler
// (ocipath), so RBAC authorizes the repository the handler serves.
func splitDockerPath(rest string) (string, string) {
	// "" is the version check and "_catalog" the catalog: neither names a
	// repository (a bare repository name is never a registry endpoint).
	if rest == "" || rest == "_catalog" {
		return "", ""
	}

	req := ocipath.Parse(rest)
	repo, _ := ocipath.SplitName(req.Name)

	return repo, ocipath.Resource(rest, req.Name)
}

// RepoAndPath maps a request path to the (repository, artifact path) pair the
// permission evaluator scopes against, so code serving a repository on behalf
// of the router sees exactly what RBAC authorized.
func RepoAndPath(urlPath string) (string, string) {
	return extractRepoAndPath(urlPath)
}

// extractRepoAndPath maps a request path to the (repository, artifact path)
// pair the permission evaluator scopes against. It understands the three
// URL shapes the server actually registers: OCI /v2/… routes, the isolated
// /repos/<marker>/{name}/… namespaces, and the generic /repos/{name}/….
func extractRepoAndPath(urlPath string) (string, string) {
	if rest, ok := strings.CutPrefix(urlPath, "/v2/"); ok {
		return splitDockerPath(rest)
	}

	const repoPrefix = "/repos/"

	after, ok := strings.CutPrefix(urlPath, repoPrefix)
	if !ok {
		return "", urlPath
	}

	before, sub, ok := strings.Cut(after, "/")
	if !ok {
		return after, ""
	}

	// The isolated format namespaces (repotype.Isolated) are literal markers
	// registered as their own /repos/<marker>/{name}/… subtree: the repository
	// is the next segment.
	if repotype.Isolated(before) {
		before, sub, ok = strings.Cut(sub, "/")
		if !ok {
			return before, ""
		}
	}

	return before, sub
}
