// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
)

const upstreamProxyKey = "junit/junit/4.13.2/junit-4.13.2.jar"

// authProxy is a forward proxy for plain http that answers every request
// itself, counting them and keeping their Proxy-Authorization.
type authProxy struct {
	*httptest.Server

	mu   sync.Mutex
	auth []string
}

func newAuthProxy(t *testing.T) *authProxy {
	t.Helper()

	p := &authProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.auth = append(p.auth, r.Header.Get("Proxy-Authorization"))
		p.mu.Unlock()

		w.Header().Set("Content-Type", "application/java-archive")
		_, _ = w.Write([]byte("from the proxy"))
	}))
	t.Cleanup(p.Close)

	return p
}

func (p *authProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.auth...)
}

// The repository's upstream proxy mode decides how its fetches reach the
// upstream; a mode that cannot be honoured is refused, never sent directly.
func TestServe_UpstreamProxyMode(t *testing.T) {
	t.Setenv(crypto.EnvKey, "proxy-mode-test-key-0123456789abcdef0123")

	if err := crypto.InitFromEnv(); err != nil {
		t.Fatal(err)
	}

	enc, err := crypto.Encrypt("s3cret")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		envProxy   bool
		noProxy    bool // the environment exempts the upstream (NO_PROXY)
		allowlist  func(proxyURL string) []string
		repo       func(r *models.Repository, proxyURL string)
		wantStatus int
		wantProxy  int
		wantDirect int32
		wantAuth   string
	}{
		{
			name: "inherit follows the global setting off", envProxy: false,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyInherit },
			wantStatus: http.StatusOK, wantDirect: 1,
		},
		{
			name: "inherit follows the global setting on", envProxy: true,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyInherit },
			wantStatus: http.StatusOK, wantProxy: 1,
		},
		{
			name: "direct ignores the global proxy", envProxy: true,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyDirect },
			wantStatus: http.StatusOK, wantDirect: 1,
		},
		{
			name: "proxy uses the global proxy", envProxy: true,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyEnv },
			wantStatus: http.StatusOK, wantProxy: 1,
		},
		{
			name: "proxy goes direct for a NO_PROXY host", envProxy: true, noProxy: true,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyEnv },
			wantStatus: http.StatusOK, wantDirect: 1,
		},
		{
			name: "proxy is refused once the global proxy is off", envProxy: false,
			repo:       func(r *models.Repository, _ string) { r.UpstreamProxyMode = models.UpstreamProxyEnv },
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "custom uses its own proxy with credentials", envProxy: false,
			allowlist: func(p string) []string { return []string{p} },
			repo: func(r *models.Repository, p string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, p
				r.UpstreamProxyUsername, r.UpstreamProxyPasswordEnc = "svc", enc
			},
			wantStatus: http.StatusOK, wantProxy: 1, wantAuth: "Basic c3ZjOnMzY3JldA==",
		},
		{
			name: "custom ignores the global proxy setting", envProxy: true,
			allowlist: func(p string) []string { return []string{p + "/"} },
			repo: func(r *models.Repository, p string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, p
			},
			wantStatus: http.StatusOK, wantProxy: 1,
		},
		{
			name: "custom is refused when no longer allowed", envProxy: false,
			allowlist: func(string) []string { return []string{"http://other.corp:3128"} },
			repo: func(r *models.Repository, p string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, p
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "custom is refused with an empty allowlist", envProxy: false,
			repo: func(r *models.Repository, p string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, p
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "custom is refused when its password cannot be decrypted", envProxy: false,
			allowlist: func(p string) []string { return []string{p} },
			repo: func(r *models.Repository, p string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, p
				r.UpstreamProxyUsername, r.UpstreamProxyPasswordEnc = "svc", "enc:v2:not-a-ciphertext"
			},
			wantStatus: http.StatusBadGateway,
		},
		{
			// The credentials would cross the network in the clear: refused, not
			// sent, and never replaced by a direct connection.
			name: "custom refuses credentials to a plain-http proxy that is not loopback", envProxy: false,
			allowlist: func(string) []string { return []string{"http://proxy.corp.example:3128"} },
			repo: func(r *models.Repository, _ string) {
				r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, "http://proxy.corp.example:3128"
				r.UpstreamProxyUsername, r.UpstreamProxyPasswordEnc = "svc", enc
			},
			wantStatus: http.StatusBadGateway,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, okBody("jar-bytes"))
			fp := newAuthProxy(t)

			pu, err := url.Parse(fp.URL)
			if err != nil {
				t.Fatal(err)
			}

			f.svc.proxyFunc = func(*http.Request) (*url.URL, error) { return pu, nil }
			if tc.noProxy {
				f.svc.proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
			}

			f.svc.WithUpstreamEnvProxy(tc.envProxy)

			if tc.allowlist != nil {
				f.svc.WithUpstreamCustomProxies(tc.allowlist(fp.URL))
			}

			tc.repo(f.repo, fp.URL)

			if got := f.do(http.MethodGet, upstreamProxyKey); got.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", got.Code, tc.wantStatus)
			}

			auth := fp.seen()
			if len(auth) != tc.wantProxy {
				t.Fatalf("proxy requests = %d, want %d", len(auth), tc.wantProxy)
			}

			if tc.wantAuth != "" && auth[0] != tc.wantAuth {
				t.Errorf("Proxy-Authorization = %q, want %q", auth[0], tc.wantAuth)
			}

			if got := f.hits.Load(); got != tc.wantDirect {
				t.Errorf("direct upstream hits = %d, want %d", got, tc.wantDirect)
			}
		})
	}
}

// The client of a custom-proxy repository is rebuilt when the repository's
// proxy settings change, and kept while they do not.
func TestCustomClientFor_ReplacedWhenSettingsChange(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))
	f.svc.WithUpstreamCustomProxies([]string{"https://a.corp:3128", "https://b.corp:3128"})

	f.repo.UpstreamProxyMode = models.UpstreamProxyCustom
	f.repo.UpstreamProxyURL = "https://a.corp:3128"

	first, err := f.svc.customClientFor(f.repo)
	if err != nil {
		t.Fatal(err)
	}

	again, err := f.svc.customClientFor(f.repo)
	if err != nil || again != first {
		t.Fatalf("unchanged settings gave a new client (err %v)", err)
	}

	f.repo.UpstreamProxyURL = "https://b.corp:3128"

	changed, err := f.svc.customClientFor(f.repo)
	if err != nil || changed == first {
		t.Fatalf("changed URL kept the old client (err %v)", err)
	}

	f.repo.UpstreamProxyUsername = "svc"

	if withUser, err := f.svc.customClientFor(f.repo); err != nil || withUser == changed {
		t.Fatalf("changed username kept the old client (err %v)", err)
	}
}
