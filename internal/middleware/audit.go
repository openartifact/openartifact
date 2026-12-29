// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/httpx"
)

func AuditMiddleware(auditLogger *audit.Logger, trusted ...*TrustedProxies) func(http.Handler) http.Handler {
	var proxies *TrustedProxies
	if len(trusted) > 0 {
		proxies = trusted[0]
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// RBAC ran first: the principal is known. Attach the request to the
			// context so the events handlers record carry it too.
			req := audit.Request{ID: requestIDOf(r.Header)}

			actor := "anonymous"
			if p := PrincipalFromContext(r.Context()); p != nil && !p.IsAnonymous {
				actor = p.Username
				req.Username, req.TokenID = p.Username, p.TokenID
			}

			r = r.WithContext(audit.WithRequest(r.Context(), req))
			markAudited(r.Context())

			wrapped := httpx.WrapStatus(w)
			next.ServeHTTP(wrapped, r)

			if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch && r.Method != http.MethodDelete {
				return
			}

			routeTemplate := "unknown"

			if rctx := chi.RouteContext(r.Context()); rctx != nil {
				if p := rctx.RoutePattern(); p != "" {
					routeTemplate = strings.TrimSuffix(p, "/*")
				}
			}

			// Browser telemetry exports change nothing and arrive every few
			// seconds per open UI: auditing them would bury real events.
			if routeTemplate == "/api/v1/telemetry/{signal}" {
				return
			}

			if isUnauditedRead(r, wrapped.Status()) {
				return
			}

			action := routeToAction(r.Method, routeTemplate)
			// An auth.* action asserts the thing happened (token created,
			// password changed) and so does repository.deleted (a delete
			// refused for a missing confirmation did not); a rejected request
			// did not.
			if action == "" ||
				((strings.HasPrefix(action, "auth.") || action == "repository.deleted") && wrapped.Status() >= http.StatusBadRequest) {
				action = audit.ActionHTTPRequest
			}
			clientIP := ClientIP(r, proxies)

			details := fmt.Sprintf(`{"method":"%s","path":"%s","status":%d}`, r.Method, routeTemplate, wrapped.Status())
			if wrapped.Status() >= 400 {
				details = fmt.Sprintf(`{"method":"%s","path":"%s","status":%d,"error":true}`, r.Method, routeTemplate, wrapped.Status())
			}

			ev := audit.AuditEvent{
				Action:    action,
				Actor:     actor,
				Details:   details,
				IPAddress: &clientIP,
				Status:    wrapped.Status(),
				Method:    r.Method,
			}
			if routeTemplate != "unknown" {
				ev.Route = routeTemplate
			}

			auditLogger.Log(r.Context(), ev)
		})
	}
}

// isUnauditedRead reports whether r, answered with status, is a POST that changes
// nothing and arrives so often that recording it would bury real events.
func isUnauditedRead(r *http.Request, status int) bool {
	switch {
	case IsNPMAudit(r):
		// npm sends one on every install; only a refused one is worth a record.
		return status != http.StatusUnauthorized && status != http.StatusForbidden
	case isAvailabilityBatchRequest(r):
		// CI jobs and bots ask all the time; only a failure is worth a record.
		return status < http.StatusBadRequest
	}

	return false
}

// routeToAction names the audit action of a mutating route that has no handler
// of its own to record it. Repository creation and artifact uploads are
// recorded by their handlers (they know the repository and the package, and
// only record what succeeded).
func routeToAction(method, routeTemplate string) string {
	switch {
	case method == "DELETE" && routeTemplate == "/api/v1/repository/{name}":
		return audit.ActionRepositoryDeleted
	case method == "POST" && routeTemplate == "/api/v1/auth/change-password":
		return audit.ActionAuthPasswordChanged
	case method == "POST" && (routeTemplate == "/api/v1/auth/tokens" || routeTemplate == "/api/v1/users/{id}/tokens"):
		return audit.ActionAuthTokenCreated
	case method == "DELETE" && (routeTemplate == "/api/v1/auth/tokens/{id}" || routeTemplate == "/api/v1/users/{id}/tokens/{tokenId}"):
		return audit.ActionAuthTokenRevoked
	}
	return ""
}

// Authentication endpoints live on the bare (unauthenticated) router, so the
// authedAPI AuditMiddleware never sees them. AuthAuditMiddleware wraps the
// whole server and records login, logout and SSO sign-in outcomes explicitly.
type authEndpoint int

const (
	authEndpointNone authEndpoint = iota
	authEndpointLogin
	authEndpointLogout
	authEndpointSSO
)

func classifyAuthEndpoint(method, path string) authEndpoint {
	switch {
	case method == http.MethodPost && path == "/api/v1/auth/login":
		return authEndpointLogin
	case method == http.MethodPost && path == "/api/v1/auth/logout":
		return authEndpointLogout
	case method == http.MethodGet && strings.HasPrefix(path, "/api/v1/auth/sso/oidc/") && strings.HasSuffix(path, "/callback"):
		return authEndpointSSO
	case method == http.MethodPost && strings.HasPrefix(path, "/api/v1/auth/sso/saml/") && strings.HasSuffix(path, "/acs"):
		return authEndpointSSO
	}

	return authEndpointNone
}

const (
	loginPeekLimit  = 16 << 10
	maxActorNameLen = 128
)

// AuthAuditMiddlewareStore is the part of the database AuthAuditMiddleware needs.
type AuthAuditMiddlewareStore interface {
	actorFromSessionStore
}

// AuthAuditMiddleware audits auth.login, auth.login_failed, auth.logout and
// auth.sso_login. Success is decided from what the handler did to the session
// cookie (a Set-Cookie carrying a fresh oa_session value), not from the status
// code, because the SSO callbacks redirect on both success and failure.
func AuthAuditMiddleware(
	auditLogger *audit.Logger,
	db AuthAuditMiddlewareStore,
	trusted ...*TrustedProxies,
) func(http.Handler) http.Handler {
	var proxies *TrustedProxies
	if len(trusted) > 0 {
		proxies = trusted[0]
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			kind := classifyAuthEndpoint(r.Method, r.URL.Path)
			if kind == authEndpointNone || auditLogger == nil {
				next.ServeHTTP(w, r)
				return
			}

			var (
				attempted string
				logoutBy  auditActorInfo
			)

			switch kind {
			case authEndpointLogin:
				attempted = peekLoginUsername(r)
			case authEndpointLogout:
				// Resolve the actor before the handler deletes the session.
				if c, err := r.Cookie(auth.SessionCookieName); err == nil {
					logoutBy = actorFromSession(r.Context(), db, c.Value)
				}
			case authEndpointNone, authEndpointSSO:
			}

			wrapped := httpx.WrapStatus(w)
			next.ServeHTTP(wrapped, r)

			clientIP := ClientIP(r, proxies)
			ev := audit.AuditEvent{
				IPAddress: &clientIP,
				RequestID: requestIDOf(r.Header),
				Status:    wrapped.Status(),
			}

			newSession := newSessionCookie(w.Header())

			switch kind {
			case authEndpointLogin:
				if newSession != "" {
					setActor(&ev, actorFromSession(r.Context(), db, newSession), "user")
					ev.Action = audit.ActionAuthLogin
					ev.Details = "login succeeded"
				} else {
					ev.Action = audit.ActionAuthLoginFailed
					ev.Outcome = audit.OutcomeFailure
					ev.Actor = attempted
					ev.Details = fmt.Sprintf("login failed (status %d)", wrapped.Status())
				}
			case authEndpointLogout:
				if wrapped.Status() >= http.StatusBadRequest {
					return
				}

				setActor(&ev, logoutBy, "user")
				ev.Action = audit.ActionAuthLogout
				ev.Details = "logout"
			case authEndpointSSO:
				if newSession != "" {
					setActor(&ev, actorFromSession(r.Context(), db, newSession), "sso")
					ev.Action = audit.ActionAuthSSOLogin
					ev.Details = "sso login succeeded"
				} else {
					ev.Action = audit.ActionAuthLoginFailed
					ev.Outcome = audit.OutcomeFailure
					ev.ActorType = "sso"
					ev.Details = fmt.Sprintf("sso callback failed (status %d)", wrapped.Status())
				}
			case authEndpointNone:
				return
			}

			// Rate-limited attempts are not audited: one row per rejected
			// request would let an attacker flood the audit table.
			if wrapped.Status() == http.StatusTooManyRequests {
				return
			}

			auditLogger.Log(r.Context(), ev)
		})
	}
}

type auditActorInfo struct {
	id       string
	username string
}

func setActor(ev *audit.AuditEvent, a auditActorInfo, actorType string) {
	ev.ActorType = actorType
	ev.Actor = a.username
	ev.Username = a.username

	if a.id != "" {
		id := a.id
		ev.ActorID = &id
	}
}

// actorFromSessionStore is the part of the database actorFromSession needs.
type actorFromSessionStore interface {
	GetSessionByTokenHash(ctx context.Context, hash string) (*models.Session, error)
	GetUserByID(ctx context.Context, id string) (*models.User, error)
}

// actorFromSession resolves the user behind a raw session cookie value. It
// returns the zero value when the cookie is not a valid live session.
func actorFromSession(ctx context.Context, db actorFromSessionStore, cookieValue string) auditActorInfo {
	if cookieValue == "" || db == nil {
		return auditActorInfo{}
	}

	session, err := auth.ValidateSession(ctx, db, cookieValue)
	if err != nil || session == nil {
		return auditActorInfo{}
	}

	user, err := db.GetUserByID(ctx, session.UserID)
	if err != nil || user == nil {
		return auditActorInfo{}
	}

	return auditActorInfo{id: user.ID, username: user.Username}
}

// newSessionCookie returns the value of a non-empty oa_session cookie set in the
// response headers, or "" when the response sets none (or clears it).
func newSessionCookie(h http.Header) string {
	resp := http.Response{Header: http.Header{"Set-Cookie": h.Values("Set-Cookie")}}

	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" && c.MaxAge >= 0 {
			return c.Value
		}
	}

	return ""
}

// peekLoginUsername reads the attempted username out of a login request body
// without consuming it: the body is restored for the real handler. Only the
// username is ever extracted, never the password.
func peekLoginUsername(r *http.Request) string {
	if r.Body == nil || r.Body == http.NoBody {
		return ""
	}

	buf, err := io.ReadAll(io.LimitReader(r.Body, loginPeekLimit))
	if err != nil {
		buf = nil
	}

	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), r.Body), r.Body}

	var body struct {
		Username string `json:"username"`
	}

	if json.Unmarshal(buf, &body) != nil {
		return ""
	}

	// NUL and invalid UTF-8 cannot be stored in the jsonb audit row; dropping
	// them keeps the failed-login event from being lost.
	name := strings.ReplaceAll(strings.ToValidUTF8(body.Username, ""), "\x00", "")
	if len(name) > maxActorNameLen {
		name = strings.ToValidUTF8(name[:maxActorNameLen], "")
	}

	return name
}

// denialState is shared between DenialAuditMiddleware and the layers inside
// it: RBAC records the principal it resolved and AuditMiddleware marks that it
// audited the request, so a request refused before it is still recorded once.
type denialState struct {
	mu       sync.Mutex
	username string
	tokenID  string
	audited  bool
}

type denialStateKey struct{}

// noteAuditPrincipal tells DenialAuditMiddleware who made the request. A no-op
// outside that middleware.
func noteAuditPrincipal(ctx context.Context, p *auth.Principal) {
	st, _ := ctx.Value(denialStateKey{}).(*denialState)
	if st == nil || p == nil || p.IsAnonymous {
		return
	}

	st.mu.Lock()
	st.username, st.tokenID = p.Username, p.TokenID
	st.mu.Unlock()
}

// markAudited records that AuditMiddleware wrote the request's event.
func markAudited(ctx context.Context) {
	if st, _ := ctx.Value(denialStateKey{}).(*denialState); st != nil {
		st.mu.Lock()
		st.audited = true
		st.mu.Unlock()
	}
}

// DenialAuditMiddleware records a mutating request refused with 401 or 403
// before AuditMiddleware ran (RBAC denial, CSRF failure), which that
// middleware sits too deep in the chain to see. Install it outside RBAC.
func DenialAuditMiddleware(auditLogger *audit.Logger, trusted ...*TrustedProxies) func(http.Handler) http.Handler {
	var proxies *TrustedProxies
	if len(trusted) > 0 {
		proxies = trusted[0]
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			default:
				next.ServeHTTP(w, r)
				return
			}

			st := &denialState{}
			r = r.WithContext(context.WithValue(r.Context(), denialStateKey{}, st))
			wrapped := httpx.WrapStatus(w)
			next.ServeHTTP(wrapped, r)

			status := wrapped.Status()
			if status != http.StatusUnauthorized && status != http.StatusForbidden {
				return
			}

			st.mu.Lock()
			username, audited := st.username, st.audited
			st.mu.Unlock()

			if audited {
				return
			}

			actor := "anonymous"
			if username != "" {
				actor = username
			}

			clientIP := ClientIP(r, proxies)
			path := r.URL.Path

			if rctx := chi.RouteContext(r.Context()); rctx != nil {
				if p := rctx.RoutePattern(); p != "" {
					path = strings.TrimSuffix(p, "/*")
				}
			}

			details, _ := json.Marshal(map[string]any{"method": r.Method, "path": path, "status": status, "error": true})

			auditLogger.Log(r.Context(), audit.AuditEvent{
				Action:    audit.ActionHTTPRequest,
				Actor:     actor,
				Details:   string(details),
				IPAddress: &clientIP,
				Status:    status,
				Method:    r.Method,
			})
		})
	}
}
