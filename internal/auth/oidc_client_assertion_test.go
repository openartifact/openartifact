// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	josejwt "github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
)

// tokenRequest is what the fake token endpoint received.
type tokenRequest struct {
	form url.Values
	auth string
}

// assertionIdP is a discovery document plus a token endpoint that records its
// requests. The ID token it returns is never verified (redeem only extracts it).
type assertionIdP struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []tokenRequest
}

func newAssertionIdP(t *testing.T) *assertionIdP {
	t.Helper()

	f := &assertionIdP{}
	mux := http.NewServeMux()

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                f.srv.URL,
			"authorization_endpoint":                f.srv.URL + "/auth",
			"token_endpoint":                        f.srv.URL + "/token",
			"jwks_uri":                              f.srv.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			// Discovery advertising a secret method must not make oauth2 send one.
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic"},
		})
	})

	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()

		f.mu.Lock()
		f.reqs = append(f.reqs, tokenRequest{form: r.PostForm, auth: r.Header.Get("Authorization")})
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": "a.b.c"})
	})

	t.Setenv("OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS", "true")

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)

	return f
}

func (f *assertionIdP) requests() []tokenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]tokenRequest(nil), f.reqs...)
}

// redeemWith loads a provider with cfg against idp and redeems a code.
func redeemWith(t *testing.T, idp *assertionIdP, db *oidcRowDB, slug string, cfg models.OIDCConfig) tokenRequest {
	t.Helper()

	cfg.Issuer, cfg.ClientID = idp.srv.URL, "client-1"

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	row := &models.SSOProvider{ID: "id-" + slug, Slug: slug, Kind: "oidc", Enabled: true, OIDCConfig: raw, UpdatedAt: time.Now()}

	p, err := LoadOIDCProviderRow(context.Background(), row, "http://localhost")
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	before := len(idp.requests())

	if _, err := p.redeem(context.Background(), db, "the-code", "the-verifier"); err != nil {
		t.Fatalf("redeem: %v", err)
	}

	reqs := idp.requests()
	if len(reqs) != before+1 {
		t.Fatalf("token requests = %d, want %d", len(reqs), before+1)
	}

	return reqs[before]
}

func assertNoSecretSent(t *testing.T, req tokenRequest) {
	t.Helper()

	if req.form.Has("client_secret") {
		t.Errorf("client_secret sent: %v", req.form)
	}

	if req.auth != "" {
		t.Errorf("Authorization header sent: %q", req.auth)
	}

	if req.form.Get("client_id") != "client-1" || req.form.Get("code") != "the-code" || req.form.Get("code_verifier") != "the-verifier" {
		t.Errorf("code exchange (with PKCE) incomplete: %v", req.form)
	}

	if req.form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		t.Errorf("client_assertion_type = %q", req.form.Get("client_assertion_type"))
	}
}

// verifyAssertion checks the signature against jwks and returns the claims and
// the protected header.
func verifyAssertion(t *testing.T, raw string, jwks jose.JSONWebKeySet) (josejwt.Claims, jose.Header) {
	t.Helper()

	tok, err := josejwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		t.Fatalf("parse assertion: %v", err)
	}

	hdr := tok.Headers[0]

	keys := jwks.Key(hdr.KeyID)
	if len(keys) != 1 {
		t.Fatalf("no published key for kid %q", hdr.KeyID)
	}

	var claims josejwt.Claims
	if err := tok.Claims(keys[0].Key, &claims); err != nil {
		t.Fatalf("signature does not verify with the published key: %v", err)
	}

	return claims, hdr
}

func TestClientAssertion_PrivateKeyJWT_InstanceKey(t *testing.T) {
	enableEncryption(t)

	idp := newAssertionIdP(t)
	db := &oidcRowDB{}
	cfg := models.OIDCConfig{ClientAuth: models.OIDCClientAuthPrivateKeyJWT}

	req := redeemWith(t, idp, db, "pkjwt", cfg)
	assertNoSecretSent(t, req)

	info, err := OIDCClientKeyInfo(context.Background(), db, "")
	if err != nil {
		t.Fatalf("key info: %v", err)
	}

	claims, hdr := verifyAssertion(t, req.form.Get("client_assertion"), info.JWKS)

	if claims.Issuer != "client-1" || claims.Subject != "client-1" {
		t.Errorf("iss/sub = %q/%q, want the client id", claims.Issuer, claims.Subject)
	}

	if len(claims.Audience) != 1 || claims.Audience[0] != idp.srv.URL+"/token" {
		t.Errorf("aud = %v, want the token endpoint", claims.Audience)
	}

	if claims.ID == "" || claims.Expiry == nil || !claims.Expiry.Time().After(time.Now()) ||
		claims.Expiry.Time().After(time.Now().Add(10*time.Minute)) {
		t.Errorf("jti/exp = %q/%v", claims.ID, claims.Expiry)
	}

	if hdr.KeyID != info.KeyID || hdr.ExtraHeaders["x5t"] == nil || hdr.ExtraHeaders["x5t#S256"] == nil {
		t.Errorf("header kid/x5t/x5t#S256 missing: %+v", hdr)
	}

	block, _ := pem.Decode([]byte(info.CertificatePEM))
	if block == nil {
		t.Fatal("published certificate is not PEM")
	}

	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Fatalf("published certificate: %v", err)
	}

	// A second login signs a fresh assertion with the same persisted key.
	req2 := redeemWith(t, idp, db, "pkjwt", cfg)
	claims2, hdr2 := verifyAssertion(t, req2.form.Get("client_assertion"), info.JWKS)

	if claims2.ID == claims.ID || hdr2.KeyID != hdr.KeyID {
		t.Errorf("jti must be unique and the key stable: %q vs %q, kid %q vs %q", claims.ID, claims2.ID, hdr.KeyID, hdr2.KeyID)
	}
}

func TestClientAssertion_PrivateKeyJWT_SuppliedKey(t *testing.T) {
	enableEncryption(t)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	// A bare key gets a certificate so the thumbprint is stable.
	bundle, err := PrepareClientKeyBundle(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	idp := newAssertionIdP(t)
	db := &oidcRowDB{}

	req := redeemWith(t, idp, db, "pkjwt-own", models.OIDCConfig{ClientAuth: models.OIDCClientAuthPrivateKeyJWT, ClientKey: bundle})
	assertNoSecretSent(t, req)

	info, err := OIDCClientKeyInfo(context.Background(), db, bundle)
	if err != nil {
		t.Fatalf("key info: %v", err)
	}

	verifyAssertion(t, req.form.Get("client_assertion"), info.JWKS)

	pub, ok := info.JWKS.Keys[0].Key.(*rsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		t.Error("the published key is not the supplied key")
	}

	if len(db.settings.m) != 0 {
		t.Error("a supplied key must not create the instance key")
	}

	again, err := PrepareClientKeyBundle(bundle)
	if err != nil || again != bundle {
		t.Errorf("preparing a bundle must be idempotent (err %v)", err)
	}
}

func TestClientAssertion_FederatedTokenFileIsReadFresh(t *testing.T) {
	idp := newAssertionIdP(t)
	path := filepath.Join(t.TempDir(), "token")
	cfg := models.OIDCConfig{
		ClientAuth: models.OIDCClientAuthFederated, FederatedSource: models.OIDCFederatedFile, FederatedTokenFile: path,
	}

	write := func(token string) {
		t.Helper()

		if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
			t.Fatalf("write token: %v", err)
		}
	}

	token1, token2 := fakeWorkloadJWT("1"), fakeWorkloadJWT("2")

	write(token1)

	first := redeemWith(t, idp, &oidcRowDB{}, "fed", cfg)
	assertNoSecretSent(t, first)

	if got := first.form.Get("client_assertion"); got != token1 {
		t.Errorf("client_assertion = %q, want the file content", got)
	}

	write(token2)

	second := redeemWith(t, idp, &oidcRowDB{}, "fed", cfg)
	if got := second.form.Get("client_assertion"); got != token2 {
		t.Errorf("rotated token not picked up: client_assertion = %q", got)
	}
}

func TestClientAssertion_FederatedTokenFileErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")

	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Files that are not a token must never reach the identity provider.
	files := map[string]string{"missing": filepath.Join(dir, "none"), "empty": empty}

	for name, content := range map[string]string{
		"password file":  "root:x:0:0:root:/root:/bin/bash",
		"three words":    "a.b.c",
		"unsigned token": strings.TrimSuffix(fakeWorkloadJWT("1"), "c2ln"),
		"alg none":       "eyJhbGciOiJub25lIn0.e30.AA",
	} {
		files[name] = filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(files[name], []byte(content), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	for name, path := range files {
		t.Run(name, func(t *testing.T) {
			if tok, err := federatedAssertion(context.Background(), models.OIDCConfig{
				FederatedSource: models.OIDCFederatedFile, FederatedTokenFile: path,
			}); err == nil {
				t.Fatalf("expected an error, got token %q", tok)
			}
		})
	}
}

func TestClientAssertion_FederatedAWS(t *testing.T) {
	var got url.Values

	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = r.PostForm

		w.Header().Set("Content-Type", "text/xml")
		_, _ = w.Write([]byte(`<GetWebIdentityTokenResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">` +
			`<GetWebIdentityTokenResult><WebIdentityToken>aws-issued-jwt</WebIdentityToken>` +
			`<Expiration>2099-01-01T00:00:00Z</Expiration></GetWebIdentityTokenResult>` +
			`<ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></GetWebIdentityTokenResponse>`))
	}))
	t.Cleanup(sts.Close)

	t.Setenv("AWS_ENDPOINT_URL_STS", sts.URL)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	idp := newAssertionIdP(t)

	req := redeemWith(t, idp, &oidcRowDB{}, "fed-aws", models.OIDCConfig{
		ClientAuth:        models.OIDCClientAuthFederated,
		FederatedSource:   models.OIDCFederatedAWS,
		FederatedAudience: "api://AzureADTokenExchange",
	})
	assertNoSecretSent(t, req)

	if req.form.Get("client_assertion") != "aws-issued-jwt" {
		t.Errorf("client_assertion = %q", req.form.Get("client_assertion"))
	}

	if got.Get("Action") != "GetWebIdentityToken" || got.Get("Audience.member.1") != "api://AzureADTokenExchange" ||
		got.Get("SigningAlgorithm") != "RS256" {
		t.Errorf("sts request = %v", got)
	}
}

func TestClientAssertion_ClientSecretStillSent(t *testing.T) {
	idp := newAssertionIdP(t)

	req := redeemWith(t, idp, &oidcRowDB{}, "plain", models.OIDCConfig{ClientSecret: "s3cret"})

	if req.form.Has("client_assertion") {
		t.Errorf("no assertion for client_secret auth: %v", req.form)
	}

	if req.form.Get("client_secret") == "" && req.auth == "" {
		t.Error("the client secret must still be sent")
	}
}

// The instance key is shared by every replica and persisted once.
func TestClientAssertion_InstanceKeyIsPersistedOnce(t *testing.T) {
	enableEncryption(t)

	db := &oidcRowDB{}

	a, err := OIDCClientKeyInfo(context.Background(), db, "")
	if err != nil {
		t.Fatalf("first: %v", err)
	}

	b, err := OIDCClientKeyInfo(context.Background(), db, "")
	if err != nil {
		t.Fatalf("second: %v", err)
	}

	if a.KeyID != b.KeyID || db.settings.m[SettingOIDCClientKeypair] == "" {
		t.Errorf("key not stable or not persisted: %q vs %q", a.KeyID, b.KeyID)
	}
}

func enableEncryption(t *testing.T) {
	t.Helper()

	if err := crypto.Init("0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = crypto.Init("") })
}

// Without an encryption key the private key would be stored in plaintext.
func TestClientAssertion_PrivateKeyJWTNeedsEncryption(t *testing.T) {
	db := &oidcRowDB{}

	if _, err := OIDCClientKeyInfo(context.Background(), db, ""); !errors.Is(err, ErrClientKeyNeedsSecretKey) {
		t.Fatalf("err = %v, want ErrClientKeyNeedsSecretKey", err)
	}

	if db.settings.m[SettingOIDCClientKeypair] != "" {
		t.Error("a key was stored without encryption")
	}
}

// An issuer that advertises a plain http token endpoint gets no assertion.
func TestClientAssertion_RefusesPlainHTTPTokenEndpoint(t *testing.T) {
	enableEncryption(t)

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(fakeWorkloadJWT("1")), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		httpsEndpoint = "https://idp.example/token"
		httpEndpoint  = "http://idp.example/token"
	)

	keyJWT := models.OIDCConfig{ClientAuth: models.OIDCClientAuthPrivateKeyJWT}
	federated := models.OIDCConfig{
		ClientAuth: models.OIDCClientAuthFederated, FederatedSource: models.OIDCFederatedFile, FederatedTokenFile: tokenFile,
	}

	for _, tc := range []struct {
		name     string
		cfg      models.OIDCConfig
		endpoint string
		refused  bool
	}{
		{"private_key_jwt over https", keyJWT, httpsEndpoint, false},
		{"private_key_jwt over http", keyJWT, httpEndpoint, true},
		{"federated over https", federated, httpsEndpoint, false},
		{"federated over http", federated, httpEndpoint, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &OIDCProvider{Cfg: tc.cfg, Config: oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: tc.endpoint}}}

			opts, err := p.clientAuthOptions(context.Background(), &oidcRowDB{})
			if !tc.refused && err != nil {
				t.Errorf("unexpected error: %v", err)
			}

			if tc.refused && (!errors.Is(err, ErrOIDCConfigInvalid) || opts != nil) {
				t.Errorf("got %v, %v; want a refusal", opts, err)
			}
		})
	}
}

// fakeWorkloadJWT has the shape of a workload identity token for subject sub.
func fakeWorkloadJWT(sub string) string {
	enc := base64.RawURLEncoding.EncodeToString

	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(`{"sub":"`+sub+`"}`)) + ".c2ln"
}
