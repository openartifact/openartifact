// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// forwardingClient stands in for the forward proxy: it sends every request to
// upstream, whatever host the URL names, like a proxy that resolves the name.
func forwardingClient(t *testing.T, upstream string) *http.Client {
	t.Helper()

	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}

	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host = target.Scheme, target.Host

			return http.DefaultTransport.RoundTrip(r)
		}),
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Behind a forward proxy the local resolver may not know the upstream's name,
// so the outbound check before a fetch must not need it; without the setting
// an unresolvable name is an unreachable upstream, as before.
func TestServe_EnvProxyDoesNotResolveUpstreamNameLocally(t *testing.T) {
	const key = "junit/junit/4.13.2/junit-4.13.2.jar"

	for _, tc := range []struct {
		name     string
		envProxy bool
		want     int
		hits     int32
	}{
		{"off", false, http.StatusBadGateway, 0},
		{"on", true, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, okBody("jar-bytes"))
			f.repo.UpstreamURL = "https://repo.upstream.invalid/maven2/"
			f.svc.WithUpstreamEnvProxy(tc.envProxy)
			f.svc.client = forwardingClient(t, f.upstream.URL)

			if got := f.do(http.MethodGet, key); got.Code != tc.want {
				t.Fatalf("status = %d, want %d", got.Code, tc.want)
			}

			if got := f.hits.Load(); got != tc.hits {
				t.Errorf("upstream hits = %d, want %d", got, tc.hits)
			}
		})
	}
}

// A literal blocked address is refused before any fetch, with the proxy too.
func TestServe_EnvProxyStillRefusesLiteralBlockedUpstream(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))
	t.Setenv(allowPrivateEnv, "false")

	f.repo.UpstreamURL = "http://169.254.169.254/maven2/"
	f.svc.WithUpstreamEnvProxy(true)
	f.svc.client = forwardingClient(t, f.upstream.URL)

	if got := f.do(http.MethodGet, "a/b/1.0/b-1.0.jar"); got.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", got.Code)
	}

	if got := f.hits.Load(); got != 0 {
		t.Errorf("upstream hits = %d, want 0", got)
	}
}

// The stall timeout and the proxy setting are independent: setting one keeps
// the other, for the checksum database client too.
func TestService_StallTimeoutKeepsEnvProxy(t *testing.T) {
	f := startFixture(t, func(http.ResponseWriter, *http.Request) {})
	defer f.upstream.Close()

	f.svc.WithUpstreamEnvProxy(true).WithUpstreamStallTimeout(time.Second)

	if !f.svc.envProxy || !f.svc.sumdb.envProxy {
		t.Errorf("envProxy = %v, sumdb = %v, want both true", f.svc.envProxy, f.svc.sumdb.envProxy)
	}

	f.svc.WithUpstreamStallTimeout(0)

	if !f.svc.envProxy || f.svc.stall != 0 {
		t.Errorf("envProxy = %v, stall = %v", f.svc.envProxy, f.svc.stall)
	}
}
