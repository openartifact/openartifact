// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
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

// With a host list, an upstream the proxy is not used for is fetched directly,
// so its name is resolved and checked here as without a proxy; a listed host
// is left to the proxy.
func TestServe_ProxyHostsLeaveOtherUpstreamsToTheLocalCheck(t *testing.T) {
	const key = "junit/junit/4.13.2/junit-4.13.2.jar"

	for _, tc := range []struct {
		name  string
		hosts []string
		want  int
		hits  int32
	}{
		{"listed host goes to the proxy", []string{"*.upstream.invalid"}, http.StatusOK, 1},
		{"unlisted host is checked locally", []string{"*.corp.invalid"}, http.StatusBadGateway, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, okBody("jar-bytes"))
			f.repo.UpstreamURL = "https://repo.upstream.invalid/maven2/"
			f.svc.WithUpstreamEnvProxy(true).WithUpstreamProxyHosts(tc.hosts)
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

// forwardProxy stands in for the forward proxy of plain http upstreams: it
// answers every request itself and counts them, so a request is known to have
// gone through it.
type forwardProxy struct {
	*httptest.Server

	hits atomic.Int32
}

func newForwardProxy(t *testing.T) *forwardProxy {
	t.Helper()

	p := &forwardProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p.hits.Add(1)
		_, _ = io.WriteString(w, "from the proxy")
	}))
	t.Cleanup(p.Close)

	return p
}

// useProxy makes the service's client pick p for every request that
// env-proxy mode sends through a proxy, as the environment's HTTP_PROXY would
// (which is read once per process, so a test cannot set it). Call it before
// the With* setters that rebuild the client.
func (f *fixture) useProxy(t *testing.T, p *forwardProxy) {
	t.Helper()

	u, err := url.Parse(p.URL)
	if err != nil {
		t.Fatal(err)
	}

	f.svc.proxyFunc = func(*http.Request) (*url.URL, error) { return u, nil }
}

// reaches fetches the upstream's URL with client and reports whether the
// forward proxy (true) or the upstream itself (false) received the request.
func (f *fixture) reaches(t *testing.T, client *http.Client, p *forwardProxy) bool {
	t.Helper()

	proxied, direct := p.hits.Load(), f.hits.Load()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.upstream.URL+"/x", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	viaProxy, viaUpstream := p.hits.Load()-proxied, f.hits.Load()-direct
	if viaProxy+viaUpstream != 1 {
		t.Fatalf("proxy got %d requests, upstream %d, want exactly one in total", viaProxy, viaUpstream)
	}

	return viaProxy == 1
}

// The stall timeout, the proxy setting and the host list are independent:
// rebuilding the client for one keeps the others, and the checksum database
// client routes like the service's.
func TestService_ProxySettingsSurviveClientRebuilds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configure  func(*Service) *Service
		wantProxy  bool
		wantReason string
	}{
		{
			"env proxy then stall timeout",
			func(s *Service) *Service { return s.WithUpstreamEnvProxy(true).WithUpstreamStallTimeout(time.Second) },
			true, "every host goes through the proxy",
		},
		{
			"stall timeout disabled afterwards",
			func(s *Service) *Service {
				return s.WithUpstreamEnvProxy(true).WithUpstreamStallTimeout(time.Second).WithUpstreamStallTimeout(0)
			},
			true, "every host goes through the proxy",
		},
		{
			"list then stall timeout, host listed",
			func(s *Service) *Service {
				return s.WithUpstreamEnvProxy(true).WithUpstreamProxyHosts([]string{"127.0.0.1"}).WithUpstreamStallTimeout(time.Second)
			},
			true, "the upstream is listed",
		},
		{
			"stall timeout then list, host unlisted",
			func(s *Service) *Service {
				return s.WithUpstreamEnvProxy(true).WithUpstreamStallTimeout(time.Second).WithUpstreamProxyHosts([]string{"repo.corp.example"})
			},
			false, "the upstream is not listed",
		},
		{
			"list without env proxy",
			func(s *Service) *Service {
				return s.WithUpstreamProxyHosts([]string{"127.0.0.1"}).WithUpstreamStallTimeout(time.Second)
			},
			false, "the list does nothing without env proxy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, okBody("jar-bytes"))
			fp := newForwardProxy(t)

			f.useProxy(t, fp)
			tc.configure(f.svc)

			if got := f.reaches(t, f.svc.client, fp); got != tc.wantProxy {
				t.Errorf("service client through the proxy = %v, want %v (%s)", got, tc.wantProxy, tc.wantReason)
			}

			if got := f.reaches(t, f.svc.sumdb.client, fp); got != tc.wantProxy {
				t.Errorf("checksum database client through the proxy = %v, want %v (%s)", got, tc.wantProxy, tc.wantReason)
			}
		})
	}
}
