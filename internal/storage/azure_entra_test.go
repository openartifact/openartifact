// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func entraBaseConfig() StorageConfig {
	return StorageConfig{AzureAccountName: "acct", AzureContainerName: "cont"}
}

func TestAzureEntraConfigValidation(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "")
	t.Setenv("AZURE_CLIENT_ID", "")
	t.Setenv("AZURE_CLIENT_SECRET", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	t.Setenv("AZURE_AUTHORITY_HOST", "")

	tests := []struct {
		name string
		mod  func(*StorageConfig)
		want error
	}{
		{"unknown mode", func(c *StorageConfig) { c.AzureAuth = "kerberos" }, ErrAzureAuthInvalid},
		{
			"key with entra",
			func(c *StorageConfig) { c.AzureAuth = AzureAuthEntra; c.AzureAccountKey = fakeAzureKey },
			ErrAzureAccountKeyForbidden,
		},
		{"shared key without key", func(c *StorageConfig) { c.AzureAuth = AzureAuthSharedKey }, ErrAzureAccountKeyRequired},
		{"default without key", func(*StorageConfig) {}, ErrAzureAccountKeyRequired},
		{
			"client secret incomplete",
			func(c *StorageConfig) { c.AzureAuth = AzureAuthClientSecret; c.AzureTenantID = "t" },
			ErrAzureEntraIncomplete,
		},
		{
			"workload incomplete",
			func(c *StorageConfig) { c.AzureAuth = AzureAuthWorkloadIdentity; c.AzureClientID = "c" },
			ErrAzureEntraIncomplete,
		},
		{
			"bad authority",
			func(c *StorageConfig) { c.AzureAuth = AzureAuthEntra; c.AzureAuthorityHost = "ftp://x" },
			ErrAzureAuthorityInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := entraBaseConfig()
			tc.mod(&cfg)

			if _, err := NewAzureBlobStore(cfg); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}

	cfg := entraBaseConfig()
	cfg.AzureAuth = AzureAuthEntra

	if _, err := NewAzureBlobStore(cfg); err != nil {
		t.Fatalf("entra with managed identity fallback: %v", err)
	}
}

// fakeEntraTokenServer answers the v2 token endpoint of a tenant.
func fakeEntraTokenServer(t *testing.T, check func(form url.Values) bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		if r.Method != http.MethodPost || r.URL.Path != "/tenant-1/oauth2/v2.0/token" {
			http.Error(w, "bad request "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}

		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		f := r.PostForm
		if f.Get("grant_type") != "client_credentials" || f.Get("client_id") != "client-1" ||
			f.Get("scope") != "https://storage.azure.com/.default" || !check(f) {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}

		_, _ = w.Write([]byte(`{"token_type":"Bearer","expires_in":3600,"access_token":"tok-` + strconv.Itoa(int(calls.Load())) + `"}`))
	}))
	t.Cleanup(srv.Close)

	return srv, &calls
}

func TestAzureEntraClientSecret(t *testing.T) {
	srv, calls := fakeEntraTokenServer(t, func(f url.Values) bool { return f.Get("client_secret") == "s3cret" })

	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	c := azureEntraConfig{
		mode: AzureAuthEntra, tenantID: "tenant-1", clientID: "client-1", clientSecret: "s3cret", authorityHost: srv.URL,
	}

	src, err := newAzureTokenSource(c, clock)
	if err != nil {
		t.Fatal(err)
	}

	got, err := src.token(t.Context())
	if err != nil || got != "tok-1" {
		t.Fatalf("token = %q, %v", got, err)
	}

	// Cached while valid, refreshed inside the skew window before expiry.
	now = now.Add(30 * time.Minute)

	if got, _ = src.token(t.Context()); got != "tok-1" || calls.Load() != 1 {
		t.Fatalf("token = %q after %d calls, want the cached tok-1", got, calls.Load())
	}

	now = now.Add(26 * time.Minute)

	if got, _ = src.token(t.Context()); got != "tok-2" {
		t.Fatalf("token = %q, want a refreshed tok-2", got)
	}

	c.clientSecret = "wrong"

	bad, err := newAzureTokenSource(c, clock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := bad.token(t.Context()); !errors.Is(err, ErrAzureTokenRequest) {
		t.Fatalf("wrong secret: err = %v", err)
	}
}

func TestAzureEntraWorkloadIdentityFromEnvironment(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("projected-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, _ := fakeEntraTokenServer(t, func(f url.Values) bool {
		return f.Get("client_assertion") == "projected-jwt" &&
			f.Get("client_assertion_type") == "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" &&
			f.Get("client_secret") == ""
	})

	// What the AKS workload identity webhook injects.
	t.Setenv("AZURE_TENANT_ID", "tenant-1")
	t.Setenv("AZURE_CLIENT_ID", "client-1")
	t.Setenv("AZURE_CLIENT_SECRET", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", file)
	t.Setenv("AZURE_AUTHORITY_HOST", srv.URL)

	cfg := entraBaseConfig()
	cfg.AzureAuth = AzureAuthEntra

	s, err := NewAzureBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := s.tokens.token(t.Context()); err != nil || got != "tok-1" {
		t.Fatalf("token = %q, %v", got, err)
	}

	// The kubelet rotates the file; a missing file is an error, not a stale token.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	cfg.AzureAuth = AzureAuthWorkloadIdentity

	s2, err := NewAzureBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s2.tokens.token(t.Context()); !errors.Is(err, ErrAzureTokenRequest) {
		t.Fatalf("missing token file: err = %v", err)
	}
}

func TestAzureEntraManagedIdentity(t *testing.T) {
	var query url.Values

	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata") != "true" {
			http.Error(w, "missing Metadata header", http.StatusBadRequest)
			return
		}

		query = r.URL.Query()

		exp := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
		_, _ = w.Write(
			[]byte(`{"access_token":"imds-tok","expires_on":"` + exp + `","expires_in":"3599","resource":"https://storage.azure.com/"}`),
		)
	}))
	defer imds.Close()

	c := azureEntraConfig{mode: AzureAuthManagedIdentity, clientID: "user-assigned", imdsEndpoint: imds.URL}

	src, err := newAzureTokenSource(c, time.Now)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := src.token(t.Context()); err != nil || got != "imds-tok" {
		t.Fatalf("token = %q, %v", got, err)
	}

	if query.Get("resource") != "https://storage.azure.com/" || query.Get("client_id") != "user-assigned" ||
		query.Get("api-version") == "" {
		t.Errorf("IMDS query = %v", query)
	}
}

func TestAzureEntraAppServiceIdentity(t *testing.T) {
	var header string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get("X-Identity-Header")
		_, _ = w.Write(
			[]byte(`{"access_token":"app-service-tok","expires_on":"` + strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10) + `"}`),
		)
	}))
	defer srv.Close()

	t.Setenv("IDENTITY_ENDPOINT", srv.URL)
	t.Setenv("IDENTITY_HEADER", "hdr-secret")

	src, err := newAzureTokenSource(azureEntraConfig{mode: AzureAuthManagedIdentity}, time.Now)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := src.token(t.Context()); err != nil || got != "app-service-tok" || header != "hdr-secret" {
		t.Fatalf("token = %q (header %q), %v", got, header, err)
	}
}

func TestAzureEntraRequestsCarryBearer(t *testing.T) {
	t.Parallel()

	f, s := newAzureFixture(t, fakeAzureOptions{entra: true})
	ctx := t.Context()

	content := []byte("entra authorised blob")
	sha := sha256Hex(content)

	if _, err := s.Put(ctx, bytes.NewReader(content), map[string]string{"sha256": sha}); err != nil {
		t.Fatal(err)
	}

	rc, err := s.Get(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}

	_ = rc.Close()

	if err := s.HealthCheck(ctx); err != nil {
		t.Fatal(err)
	}

	if f.blob(azureBlobKey(sha)) == nil {
		t.Fatal("blob not stored")
	}

	// A rejected token surfaces as an error, not a silent success.
	s.tokens = staticAzureToken("someone-elses-token")
	if _, err := s.Get(ctx, sha); err == nil {
		t.Fatal("Get succeeded with a token the service rejects")
	}
}

func TestAzureEntraPresignUsesUserDelegationKey(t *testing.T) {
	t.Parallel()

	f, s := newAzureFixture(t, fakeAzureOptions{entra: true})
	ctx := t.Context()

	f.freeze(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))

	content := []byte("download me")
	sha := sha256Hex(content)

	if _, err := s.Put(ctx, bytes.NewReader(content), map[string]string{"sha256": sha}); err != nil {
		t.Fatal(err)
	}

	raw, err := s.PresignGet(
		ctx,
		sha,
		0,
		PresignGetOptions{ContentDisposition: `attachment; filename="a b.txt"`, ContentType: "text/plain"},
	)
	if err != nil {
		t.Fatal(err)
	}

	q := parseURL(t, raw).Query()
	if q.Get("skoid") != fakeAzureDelegationOID || q.Get("sktid") != fakeAzureDelegationTID || q.Get("sig") == "" {
		t.Fatalf("query = %v", q)
	}

	r := f.send(t, http.MethodGet, raw, nil, nil)
	if r.status != http.StatusOK || !bytes.Equal(r.body, content) {
		t.Fatalf("GET = %d %q", r.status, r.body)
	}

	if got := r.header.Get("Content-Disposition"); got != `attachment; filename="a b.txt"` {
		t.Errorf("Content-Disposition = %q", got)
	}

	// A second URL reuses the key; the response overrides are signed.
	if _, err := s.PresignGet(ctx, sha, 0, PresignGetOptions{}); err != nil {
		t.Fatal(err)
	}

	if n := f.opCount("delegation-key"); n != 1 {
		t.Errorf("delegation key fetched %d times, want 1", n)
	}

	tampered := parseURL(t, raw)
	tq := tampered.Query()
	tq.Set("sp", "rwd")
	tampered.RawQuery = tq.Encode()

	if r := f.send(t, http.MethodGet, tampered.String(), nil, nil); r.status != http.StatusForbidden {
		t.Errorf("tampered SAS status = %d, want 403", r.status)
	}
}

func TestAzureEntraDelegationKeyRenewal(t *testing.T) {
	t.Parallel()

	f, s := newAzureFixture(t, fakeAzureOptions{entra: true})
	ctx := t.Context()

	t0 := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	f.freeze(t0)

	sha := sha256Hex([]byte("x"))

	if _, err := s.PresignGet(ctx, sha, time.Minute, PresignGetOptions{}); err != nil {
		t.Fatal(err)
	}

	// Past the key's lifetime a new one is requested and the URL still verifies.
	f.advance(3 * time.Hour)

	raw, err := s.PresignGet(ctx, sha, time.Minute, PresignGetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if n := f.opCount("delegation-key"); n != 2 {
		t.Errorf("delegation key fetched %d times, want 2", n)
	}

	f.seed(azureBlobKey(sha), []byte("x"), nil)

	if r := f.send(t, http.MethodGet, raw, nil, nil); r.status != http.StatusOK {
		t.Fatalf("GET with the renewed key = %d %s", r.status, r.body)
	}

	// A 12 hour staging URL outlives the default key lifetime; the key is sized to cover it.
	put, err := s.PresignStagingPut(ctx, "01234567-89ab-cdef-0123-456789abcdef", 3, 12*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if !put.Expires.Before(f.delegationExpiry) {
		t.Errorf("SAS expires %s, after its key %s", put.Expires, f.delegationExpiry)
	}

	if r := f.send(t, http.MethodPut, put.URL, put.Headers, []byte("abc")); r.status != http.StatusCreated {
		t.Fatalf("staging PUT = %d %s", r.status, r.body)
	}
}
