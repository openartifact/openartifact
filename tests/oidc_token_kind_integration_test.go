// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	josejwt "github.com/go-jose/go-jose/v4/jwt"
)

// ciIssuer is an OIDC issuer on loopback that signs ID tokens for the audience
// of the policy under test.
type ciIssuer struct {
	srv *httptest.Server
	key *rsa.PrivateKey
}

func newCIIssuer(t *testing.T) *ciIssuer {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	iss := &ciIssuer{key: key}
	mux := http.NewServeMux()

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss.srv.URL, "jwks_uri": iss.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "k1", Algorithm: string(jose.RS256), Use: "sig"},
		}})
	})

	iss.srv = httptest.NewServer(mux)
	t.Cleanup(iss.srv.Close)

	return iss
}

func (i *ciIssuer) token(t *testing.T, audience string) string {
	t.Helper()

	now := time.Now()
	claims := map[string]any{
		"iss": i.srv.URL, "sub": "system:serviceaccount:crossplane-system:provider", "aud": audience,
		"iat": now.Add(-time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(10 * time.Minute).Unix(),
	}

	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}

	raw, err := josejwt.Signed(sig).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// exchange trades the ID token at the policy named policy and returns the answer.
func (s *declServer) exchange(t *testing.T, idToken, policy string) (string, string) {
	t.Helper()

	raw, _ := json.Marshal(map[string]string{"token": idToken, "policy": policy})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, s.url+"/api/v1/auth/oidc/exchange", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exchange at %s: HTTP %d: %s", policy, resp.StatusCode, data)
	}

	var out struct {
		AccessToken string `json:"access_token"`
		TokenKind   string `json:"token_kind"`
	}

	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("exchange answer %s: %v", data, err)
	}

	return out.AccessToken, out.TokenKind
}

// status is the HTTP status of GET path with the bearer token.
func (s *declServer) status(t *testing.T, bearer, path string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+bearer)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return resp.StatusCode
}

// A trust policy issues deploy tokens by default, which never reach the
// management API; one set to access issues tokens that carry the rights of the
// service account, and changing the policy changes the next exchange.
func TestOIDCPolicyTokenKindEndToEnd(t *testing.T) {
	s := startDeclServer(t)
	iss := newCIIssuer(t)

	manifests := filepath.Join(t.TempDir(), "kinds.yaml")
	policy := func(name, audience, extra string) string {
		return `---
apiVersion: openartifact.io/v1
kind: OIDCTrustPolicy
metadata:
  name: ` + name + `
spec:
  issuer: ` + iss.srv.URL + `
  audience: ` + audience + `
  service_account: provider
  allow_private_issuer: true
  conditions:
    - claim: sub
      patterns: ["system:serviceaccount:crossplane-system:provider"]
` + extra
	}

	doc := `apiVersion: openartifact.io/v1
kind: ServiceAccount
metadata:
  name: provider
spec:
  description: manages OpenArtifact
---
apiVersion: openartifact.io/v1
kind: PermissionTarget
metadata:
  name: provider-manage
spec:
  repository_filter: ".*"
  path_pattern: ".*"
  actions: [read, write, manage]
  assignments:
    users: [provider]
` + policy("default-kind", "aud-default", "") + policy("access-kind", "aud-access", "  token_kind: access\n")

	if err := os.WriteFile(manifests, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	s.expect(t, 0, "ok", "apply", "-f", manifests)
	s.expect(t, 0, "No changes", "diff", "-f", manifests)

	const management = "/api/v1/service-accounts"

	deployToken, kind := s.exchange(t, iss.token(t, "aud-default"), "default-kind")
	if kind != "deploy" || !strings.HasPrefix(deployToken, "oa_dep_") {
		t.Fatalf("default policy issued a %s token %.8s..., want a deploy token", kind, deployToken)
	}

	if got := s.status(t, deployToken, management); got != http.StatusForbidden {
		t.Fatalf("deploy token on the management API = %d, want 403", got)
	}

	accessToken, kind := s.exchange(t, iss.token(t, "aud-access"), "access-kind")
	if kind != "access" || !strings.HasPrefix(accessToken, "oa_pat_") {
		t.Fatalf("access policy issued a %s token %.8s..., want an access token", kind, accessToken)
	}

	if got := s.status(t, accessToken, management); got != http.StatusOK {
		t.Fatalf("access token on the management API = %d, want 200", got)
	}

	// Demoting the policy takes the management API away from the next exchange.
	replaceInFile(t, manifests, "token_kind: access", "token_kind: deploy")
	s.expect(t, 0, "1 to update", "apply", "-f", manifests)

	demoted, kind := s.exchange(t, iss.token(t, "aud-access"), "access-kind")
	if kind != "deploy" || s.status(t, demoted, management) != http.StatusForbidden {
		t.Fatalf("demoted policy issued a %s token that reaches the management API", kind)
	}
}
