// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

// registryClient drives the registry the way docker and podman do: ping, read
// the Bearer challenge, fetch a token from its realm (with Basic credentials
// when it has any), then retry with the token.
type registryClient struct {
	t       *testing.T
	handler http.Handler
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// newRegistryClient serves the RBAC middleware, the token service and a /v2/
// that answers 200 to whoever RBAC lets through, over a database with a public
// repository "pub", a private one "priv" and a user "jane" who can write both.
func newRegistryClient(t *testing.T, cfg middleware.RBACConfig) (*registryClient, string, *models.User) {
	t.Helper()

	db := newMockDatabase()

	for _, repo := range []*models.Repository{
		{Name: "pub", Format: "docker", Public: true},
		{Name: "priv", Format: "docker"},
	} {
		if err := db.CreateRepository(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
	}

	user := newBareUser(t, db, "jane")
	grantTarget(t, db, user.ID, "jane-all", ".*", ".*", "read", "write")

	secret, _, err := auth.CreateToken(t.Context(), db, auth.TokenKindAccess, "docker", user.ID, []string{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	cfg.RegistryTokens = auth.NewRegistryTokens([]byte("test-hmac-key"))

	router := chi.NewRouter()
	router.Use(newRBACMiddleware(db, cfg, newMWLogger(t)))
	api.NewRegistryTokenHandler(cfg.RegistryTokens).Register(router)
	router.HandleFunc("/v2/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	return &registryClient{t: t, handler: router}, secret, user
}

func (c *registryClient) do(method, target string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	c.t.Helper()

	req := httptest.NewRequestWithContext(c.t.Context(), method, target, http.NoBody)
	req.Host = "registry.example.com"

	if mutate != nil {
		mutate(req)
	}

	rw := httptest.NewRecorder()
	c.handler.ServeHTTP(rw, req)

	return rw
}

// challenge returns the realm path and the parameters of the Bearer challenge
// of a 401.
func (c *registryClient) challenge(rw *httptest.ResponseRecorder) (string, map[string]string) {
	c.t.Helper()

	if rw.Code != http.StatusUnauthorized {
		c.t.Fatalf("status = %d, want 401", rw.Code)
	}

	headers := rw.Header().Values("WWW-Authenticate")
	if len(headers) != 1 || !strings.HasPrefix(headers[0], "Bearer ") {
		c.t.Fatalf("WWW-Authenticate = %q, want one Bearer challenge", headers)
	}

	params := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(headers[0], -1) {
		params[m[1]] = m[2]
	}

	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host != "registry.example.com" {
		c.t.Fatalf("realm = %q, want an absolute URL on the registry's host", params["realm"])
	}

	return realm.RequestURI(), params
}

// token follows the challenge of an unauthenticated request for scope to the
// token service; basic is "" for an anonymous token, else user:password.
func (c *registryClient) token(realm string, params map[string]string, scope, basic string) *httptest.ResponseRecorder {
	c.t.Helper()

	query := url.Values{"service": {params["service"]}}
	if scope != "" {
		query.Set("scope", scope)
	}

	return c.do(http.MethodGet, realm+"?"+query.Encode(), func(r *http.Request) {
		if user, pass, ok := strings.Cut(basic, ":"); ok {
			r.SetBasicAuth(user, pass)
		}
	})
}

func tokenOf(t *testing.T, rw *httptest.ResponseRecorder) string {
	t.Helper()

	if rw.Code != http.StatusOK {
		t.Fatalf("token service = %d %s, want 200", rw.Code, rw.Body)
	}

	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		IssuedAt    string `json:"issued_at"`
	}

	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatalf("token response: %v", err)
	}

	issued, err := time.Parse(time.RFC3339, body.IssuedAt)
	if err != nil || time.Since(issued) > time.Minute {
		t.Fatalf("issued_at = %q", body.IssuedAt)
	}

	if body.Token == "" || body.Token != body.AccessToken || body.ExpiresIn != int(auth.RegistryTokenTTL.Seconds()) {
		t.Fatalf("token response = %+v", body)
	}

	if rw.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rw.Header().Get("Cache-Control"))
	}

	return body.Token
}

func withBearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

// `docker pull` of a public repository without logging in: the ping is
// challenged, the token service gives an anonymous token, and with it the public
// repository reads while the private one asks for credentials.
func TestRegistryAnonymousPullOfPublicRepository(t *testing.T) {
	c, _, _ := newRegistryClient(t, middleware.RBACConfig{})

	realm, params := c.challenge(c.do(http.MethodGet, "/v2/", nil))
	if realm != "/v2/token" || params["service"] != auth.RegistryService {
		t.Fatalf("challenge = %q %v", realm, params)
	}

	token := tokenOf(t, c.token(realm, params, "repository:pub/app:pull", ""))

	for _, path := range []string{"/v2/pub/app/manifests/1", "/v2/pub/blobs/sha256:abc"} {
		if rw := c.do(http.MethodGet, path, withBearer(token)); rw.Code != http.StatusOK {
			t.Errorf("anonymous GET %s = %d, want 200", path, rw.Code)
		}
	}

	_, params = c.challenge(c.do(http.MethodGet, "/v2/priv/app/manifests/1", withBearer(token)))
	if params["scope"] != "repository:priv/app:pull" {
		t.Errorf("private repository challenge scope = %q", params["scope"])
	}

	if rw := c.do(http.MethodPut, "/v2/pub/app/manifests/1", withBearer(token)); rw.Code != http.StatusUnauthorized {
		t.Errorf("anonymous push = %d, want 401", rw.Code)
	}
}

// `docker login`, then push and pull of a private repository: the credentials go
// to the token service, which checks them.
func TestRegistryLoginAndPrivateAccess(t *testing.T) {
	c, secret, _ := newRegistryClient(t, middleware.RBACConfig{})

	realm, params := c.challenge(c.do(http.MethodGet, "/v2/", nil))

	if rw := c.token(realm, params, "", "jane:not-the-token"); rw.Code != http.StatusUnauthorized ||
		!strings.Contains(rw.Body.String(), "UNAUTHORIZED") {
		t.Fatalf("login with a wrong secret = %d %s, want 401", rw.Code, rw.Body)
	}

	// A well-formed token that is unknown is as wrong as any other secret.
	if rw := c.token(realm, params, "", "jane:oa_pat_"+strings.Repeat("0", 64)); rw.Code != http.StatusUnauthorized {
		t.Fatalf("login with an unknown token = %d, want 401", rw.Code)
	}

	token := tokenOf(t, c.token(realm, params, "repository:priv/app:pull,push", "jane:"+secret))

	if rw := c.do(http.MethodGet, "/v2/", withBearer(token)); rw.Code != http.StatusOK {
		t.Errorf("ping with the token = %d, want 200", rw.Code)
	}

	for _, req := range [][2]string{
		{http.MethodGet, "/v2/priv/app/manifests/1"},
		{http.MethodPut, "/v2/priv/app/manifests/1"},
		{http.MethodPost, "/v2/priv/app/blobs/uploads/"},
	} {
		if rw := c.do(req[0], req[1], withBearer(token)); rw.Code != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", req[0], req[1], rw.Code)
		}
	}
}

// What the token may do is decided per request from the identity, so ending the
// identity ends the access without waiting for the token to expire, and a token
// cannot be used to get a longer-lived one.
func TestRegistryTokenDoesNotOutliveItsIdentity(t *testing.T) {
	c, secret, user := newRegistryClient(t, middleware.RBACConfig{})
	realm := "/v2/token"
	params := map[string]string{"service": auth.RegistryService}

	token := tokenOf(t, c.token(realm, params, "", "jane:"+secret))

	if rw := c.do(http.MethodGet, "/v2/priv/app/manifests/1", withBearer(token)); rw.Code != http.StatusOK {
		t.Fatalf("before the user is disabled = %d, want 200", rw.Code)
	}

	// Renewal: the registry token is no credential for the token service.
	renewed := c.do(http.MethodGet, realm, withBearer(token))
	if renewed.Code != http.StatusUnauthorized {
		t.Fatalf("renewing with a registry token = %d, want 401", renewed.Code)
	}

	user.Disabled = true

	if rw := c.do(http.MethodGet, "/v2/priv/app/manifests/1", withBearer(token)); rw.Code != http.StatusUnauthorized {
		t.Errorf("after the user is disabled = %d, want 401", rw.Code)
	}

	if rw := c.token(realm, params, "", "jane:"+secret); rw.Code != http.StatusUnauthorized {
		t.Errorf("login of a disabled user = %d, want 401", rw.Code)
	}
}

func TestRegistryTokenServiceRejectsOtherServices(t *testing.T) {
	c, _, _ := newRegistryClient(t, middleware.RBACConfig{})

	if rw := c.do(http.MethodGet, "/v2/token?service=registry.docker.io", nil); rw.Code != http.StatusBadRequest {
		t.Fatalf("foreign service = %d, want 400", rw.Code)
	}

	// The scope is not evaluated, the service is optional.
	if rw := c.do(http.MethodGet, "/v2/token?scope=repository:priv/app:pull", nil); rw.Code != http.StatusOK {
		t.Fatalf("no service = %d, want 200", rw.Code)
	}
}

// Only GET is the token service. containerd and BuildKit ask with an OAuth2 POST
// first and use GET after a 404; the POST is no write to a repository "token".
func TestRegistryTokenServiceIsGetOnly(t *testing.T) {
	c, _, _ := newRegistryClient(t, middleware.RBACConfig{})

	rw := c.do(http.MethodPost, "/v2/token", nil)
	if rw.Code != http.StatusNotFound {
		t.Fatalf("POST /v2/token = %d, want 404", rw.Code)
	}

	if challenge := rw.Header().Get("WWW-Authenticate"); challenge != "" {
		t.Errorf("POST /v2/token asks for credentials: %q", challenge)
	}
}

// Clients that send Basic credentials with the deprecated API key keep working
// through the token service while the key is enabled.
func TestRegistryTokenForLegacyKey(t *testing.T) {
	c, _, _ := newRegistryClient(t, middleware.RBACConfig{LegacyAPIKey: "legacy-key", LegacyAPIKeyEnabled: true})

	token := tokenOf(t, c.do(http.MethodGet, "/v2/token", func(r *http.Request) { r.SetBasicAuth("ci", "legacy-key") }))

	if rw := c.do(http.MethodGet, "/v2/priv/app/manifests/1", withBearer(token)); rw.Code != http.StatusOK {
		t.Fatalf("legacy key through the token service = %d, want 200", rw.Code)
	}
}
