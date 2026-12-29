// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

// registryRig is RBACMiddleware over an in-memory database for the registry
// token tests: a user "jane" who may do everything, a token of hers, a public
// repository "pub" and a private one "priv". next records the principal it
// served.
type registryRig struct {
	t       *testing.T
	handler http.Handler
	db      *benchRBACDB
	tokens  *auth.RegistryTokens
	secret  string
	digest  string
	served  *auth.Principal
}

func newRegistryRig(t *testing.T, cfg RBACConfig) *registryRig {
	t.Helper()

	log, err := logger.New("error", "json", "/dev/null")
	if err != nil {
		t.Fatal(err)
	}

	rig := &registryRig{t: t, tokens: auth.NewRegistryTokens([]byte("server-secret"))}
	rig.db = &benchRBACDB{
		targets: []*models.PermissionTarget{
			{ID: "all", RepositoryFilter: ".*", PathPattern: ".*", Actions: []string{"read", "write", "delete"}},
		},
		repos: map[string]*models.Repository{
			"pub":  {Name: "pub", Public: true},
			"priv": {Name: "priv"},
		},
		tokens:   map[string]*models.Token{},
		users:    map[string]*models.User{"user-1": {ID: "user-1", Username: "jane"}},
		sessions: map[string]*models.Session{},
	}

	secret, tok, err := auth.CreateToken(t.Context(), rig.db, auth.TokenKindAccess, "ci", "user-1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	tok.LastUsedAt = &now
	rig.db.tokens[tok.TokenHash] = tok
	rig.secret, rig.digest = secret, tok.TokenHash

	if cfg.RegistryTokens == nil {
		cfg.RegistryTokens = rig.tokens
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.served = PrincipalFromContext(r.Context())

		w.WriteHeader(http.StatusOK)
	})

	rig.handler = RBACMiddleware(cfg, rig.db, auth.NewEvaluator(rig.db, log, false), log)(next)

	return rig
}

func (rig *registryRig) do(method, target string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	rig.served = nil

	req := httptest.NewRequestWithContext(rig.t.Context(), method, target, http.NoBody)
	if mutate != nil {
		mutate(req)
	}

	rw := httptest.NewRecorder()
	rig.handler.ServeHTTP(rw, req)

	return rw
}

func bearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

// An anonymous client is answered with a Bearer challenge on /v2/: the one
// docker and podman can follow without credentials. Basic is not offered next to
// it, which would make some clients stop at it with "no basic auth credentials".
func TestRegistryChallenge(t *testing.T) {
	const realm = `Bearer realm="https://reg.example.com/artifacts/v2/token",service="openartifact"`

	rig := newRegistryRig(t, RBACConfig{ClientBaseURL: "https://reg.example.com/artifacts"})

	for _, tc := range []struct {
		method, path, want string
	}{
		{http.MethodGet, "/v2/", realm},
		{http.MethodGet, "/v2/_catalog", realm + `,scope="registry:catalog:*"`},
		{http.MethodGet, "/v2/priv/org/app/manifests/1", realm + `,scope="repository:priv/org/app:pull"`},
		{http.MethodHead, "/v2/priv/blobs/sha256:abc", realm + `,scope="repository:priv:pull"`},
		{http.MethodPost, "/v2/priv/app/blobs/uploads/", realm + `,scope="repository:priv/app:pull,push"`},
		{http.MethodPut, "/v2/priv/app/manifests/1", realm + `,scope="repository:priv/app:pull,push"`},
		{http.MethodDelete, "/v2/priv/app/manifests/1", realm + `,scope="repository:priv/app:delete"`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rw := rig.do(tc.method, tc.path, nil)

			if rw.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rw.Code)
			}

			if got := rw.Header().Values("WWW-Authenticate"); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("WWW-Authenticate = %q, want [%q]", got, tc.want)
			}
		})
	}
}

// The realm follows the origin the client reached unless BASE_URL overrides it,
// and a name that tries to break out of the quoted scope cannot.
func TestRegistryChallengeRealmAndScopeAreQuoted(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})

	rw := rig.do(http.MethodGet, "/v2/priv/a%22b/manifests/1", func(r *http.Request) { r.Host = "oa.internal:8443" })
	got := rw.Header().Get("WWW-Authenticate")

	if !strings.HasPrefix(got, `Bearer realm="http://oa.internal:8443/v2/token",service="openartifact"`) {
		t.Fatalf("WWW-Authenticate = %q", got)
	}

	if !strings.Contains(got, `scope="repository:priv/a\"b:pull"`) {
		t.Fatalf("scope not escaped in %q", got)
	}
}

// Outside /v2/ the challenges are unchanged: Basic for package managers (never
// on /api/), the realm-only Bearer for everything.
func TestChallengesOutsideRegistryAreUnchanged(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})

	rw := rig.do(http.MethodGet, "/repos/priv/file", nil)
	if got := rw.Header().
		Values("WWW-Authenticate"); len(got) != 2 || got[0] != `Bearer realm="openartifact"` ||
		got[1] != `Basic realm="openartifact"` {
		t.Fatalf("/repos challenges = %q", got)
	}

	rw = rig.do(http.MethodGet, "/api/v1/auth/tokens/x", nil)
	if got := rw.Header().Values("WWW-Authenticate"); len(got) != 1 || got[0] != `Bearer realm="openartifact"` {
		t.Fatalf("/api challenges = %q", got)
	}
}

// Basic credentials sent unprompted (curl, kaniko) still authenticate on /v2/.
func TestRegistryPreemptiveBasicStillWorks(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})

	rw := rig.do(http.MethodGet, "/v2/priv/app/manifests/1", func(r *http.Request) { r.SetBasicAuth("ci", rig.secret) })
	if rw.Code != http.StatusOK {
		t.Fatalf("Basic token on /v2/ = %d, want 200", rw.Code)
	}

	rw = rig.do(http.MethodGet, "/v2/", bearer(rig.secret))
	if rw.Code != http.StatusOK {
		t.Fatalf("Bearer token on /v2/ = %d, want 200", rw.Code)
	}
}

func TestRegistryTokenAuthenticatesUnderV2(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	token, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, time.Now())

	for _, path := range []string{"/v2/", "/v2/_catalog", "/v2/priv/app/manifests/1"} {
		if rw := rig.do(http.MethodGet, path, bearer(token)); rw.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, rw.Code)
		}
	}

	if rig.served == nil || rig.served.Username != "jane" || rig.served.Credential != auth.CredentialRegistryToken ||
		rig.served.TokenID == "" {
		t.Fatalf("principal = %+v", rig.served)
	}
}

// A registry token proves an identity on /v2/ only: the same value is no
// credential for the API, the format routes or the token service itself.
func TestRegistryTokenIsRefusedOutsideRegistry(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	token, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, time.Now())

	// The same requests succeed with the access token itself.
	for _, path := range []string{"/repos/priv/file", "/api/v1/repositories"} {
		if rw := rig.do(http.MethodGet, path, bearer(rig.secret)); rw.Code != http.StatusOK {
			t.Fatalf("access token on %s = %d, want 200", path, rw.Code)
		}

		if rw := rig.do(http.MethodGet, path, bearer(token)); rw.Code != http.StatusUnauthorized {
			t.Errorf("registry token on %s = %d, want 401", path, rw.Code)
		}
	}

	// Sent as the Basic password it is no credential either.
	rw := rig.do(http.MethodGet, "/v2/priv/app/manifests/1", func(r *http.Request) { r.SetBasicAuth("jane", token) })
	if rw.Code != http.StatusUnauthorized {
		t.Errorf("registry token as Basic password = %d, want 401", rw.Code)
	}

	// The token service sees it as no credential, so it cannot renew itself.
	if rw := rig.do(http.MethodGet, RegistryTokenPath, bearer(token)); rw.Code != http.StatusOK || !rig.served.IsAnonymous {
		t.Errorf("token service principal = %+v (status %d), want anonymous", rig.served, rw.Code)
	}
}

func TestRegistryTokenForgeriesAreRefused(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	now := time.Now()
	good, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, now)
	expired, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, now.Add(-auth.RegistryTokenTTL-time.Minute))
	foreign, _ := auth.NewRegistryTokens([]byte("another-secret")).Issue(auth.RegistryKindToken, rig.digest, now)

	// Flip one character of the payload and of the signature.
	payloadAt := len(auth.TokenPrefixRegistry) + 3
	tamperedPayload := good[:payloadAt] + flip(good[payloadAt]) + good[payloadAt+1:]
	tamperedSig := good[:len(good)-1] + flip(good[len(good)-1])

	for name, token := range map[string]string{
		"expired":          expired,
		"other secret":     foreign,
		"tampered payload": tamperedPayload,
		"tampered sig":     tamperedSig,
		"no signature":     strings.Split(good, ".")[0],
		"garbage":          auth.TokenPrefixRegistry + "x.y",
	} {
		t.Run(name, func(t *testing.T) {
			if rw := rig.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusUnauthorized {
				t.Fatalf("GET /v2/ = %d, want 401", rw.Code)
			}

			if rw := rig.do(http.MethodGet, "/v2/priv/app/manifests/1", bearer(token)); rw.Code != http.StatusUnauthorized {
				t.Fatalf("GET private manifest = %d, want 401", rw.Code)
			}
		})
	}

	if rw := rig.do(http.MethodGet, "/v2/", bearer(good)); rw.Code != http.StatusOK {
		t.Fatalf("the untouched token = %d, want 200", rw.Code)
	}
}

func flip(c byte) string {
	if c == 'A' {
		return "B"
	}

	return "A"
}

// The identity is looked up again on every request: a revoked or expired access
// token, a disabled user and a missing RBAC grant take effect before the registry
// token expires.
func TestRegistryTokenFollowsTheIdentity(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	token, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, time.Now())

	if rw := rig.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusOK {
		t.Fatalf("before = %d, want 200", rw.Code)
	}

	for name, change := range map[string]func(){
		"revoked": func() {
			now := time.Now()
			rig.db.tokens[rig.digest].RevokedAt = &now
		},
		"expired": func() {
			past := time.Now().Add(-time.Hour)
			rig.db.tokens[rig.digest].RevokedAt = nil
			rig.db.tokens[rig.digest].ExpiresAt = &past
		},
		"disabled user": func() {
			rig.db.tokens[rig.digest].ExpiresAt = nil
			rig.db.users["user-1"].Disabled = true
		},
	} {
		change()

		if rw := rig.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusUnauthorized {
			t.Errorf("%s: GET /v2/ = %d, want 401", name, rw.Code)
		}
	}
}

// The token's own restrictions survive the exchange: a scoped access token does
// not become the full user by way of a registry token.
func TestRegistryTokenKeepsTheTokenScopes(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	rig.db.tokens[rig.digest].Scopes = []string{"only-this-target"}

	token, _ := rig.tokens.Issue(auth.RegistryKindToken, rig.digest, time.Now())

	if rw := rig.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusOK {
		t.Fatalf("GET /v2/ = %d, want 200", rw.Code)
	}

	if len(rig.served.TokenScopes) != 1 || rig.served.TokenScopes[0] != "only-this-target" || rig.served.TokenKind != auth.TokenKindAccess {
		t.Fatalf("principal = %+v", rig.served)
	}

	// The scope names no permission target the user holds, so nothing is allowed.
	if rw := rig.do(http.MethodGet, "/v2/priv/app/manifests/1", bearer(token)); rw.Code == http.StatusOK {
		t.Fatalf("scoped token read a private manifest")
	}
}

// An anonymous token is no identity: public repositories read, private ones
// refuse with the challenge that makes a client log in.
func TestRegistryAnonymousToken(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	token, _ := rig.tokens.Issue(auth.RegistryKindAnonymous, "", time.Now())

	if rw := rig.do(http.MethodGet, "/v2/pub/app/manifests/1", bearer(token)); rw.Code != http.StatusOK {
		t.Errorf("public manifest = %d, want 200", rw.Code)
	}

	rw := rig.do(http.MethodGet, "/v2/priv/app/manifests/1", bearer(token))
	if rw.Code != http.StatusUnauthorized || !strings.HasPrefix(rw.Header().Get("WWW-Authenticate"), "Bearer realm=") {
		t.Errorf("private manifest = %d %q, want 401 with a Bearer challenge", rw.Code, rw.Header().Get("WWW-Authenticate"))
	}

	if rw := rig.do(http.MethodPut, "/v2/pub/app/manifests/1", bearer(token)); rw.Code != http.StatusUnauthorized {
		t.Errorf("anonymous push to a public repository = %d, want 401", rw.Code)
	}

	if rw := rig.do(http.MethodGet, "/v2/_catalog", bearer(token)); rw.Code != http.StatusUnauthorized {
		t.Errorf("anonymous catalog = %d, want 401", rw.Code)
	}
}

func TestRegistryLegacyKeyToken(t *testing.T) {
	cfg := RBACConfig{LegacyAPIKey: "legacy-key", LegacyAPIKeyEnabled: true}
	rig := newRegistryRig(t, cfg)
	token, _ := rig.tokens.Issue(auth.RegistryKindLegacy, "", time.Now())

	if rw := rig.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusOK || !rig.served.IsLegacy {
		t.Fatalf("legacy registry token = %d, principal %+v", rw.Code, rig.served)
	}

	// Once the key is switched off the token goes with it.
	off := newRegistryRig(t, RBACConfig{LegacyAPIKey: "legacy-key", RegistryTokens: rig.tokens})
	if rw := off.do(http.MethodGet, "/v2/", bearer(token)); rw.Code != http.StatusUnauthorized {
		t.Fatalf("legacy registry token with the key disabled = %d, want 401", rw.Code)
	}
}

// containerd and BuildKit ask the token service with POST first. The answer has
// to be 404, and must not look like a failed login in the audit log.
func TestRegistryTokenPostIsNotAudited(t *testing.T) {
	rig := newRegistryRig(t, RBACConfig{})
	db := &auditCaptureDB{events: make(chan *models.AuditLog, 1)}
	auditLogger := audit.NewLogger(db, nil, nil, 1)
	handler := DenialAuditMiddleware(auditLogger)(rig.handler)

	form := strings.NewReader("grant_type=password&service=openartifact&username=jane&password=" + rig.secret)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/token", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rw := httptest.NewRecorder()
	handler.ServeHTTP(rw, req)

	if err := auditLogger.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	if rw.Code != http.StatusNotFound {
		t.Errorf("POST /v2/token = %d, want 404", rw.Code)
	}

	if len(db.events) != 0 {
		t.Errorf("POST /v2/token was audited: %s", (<-db.events).DetailsJSON)
	}
}
