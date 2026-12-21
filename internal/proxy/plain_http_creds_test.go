// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/openartifact/openartifact/internal/netutil"
)

type recordingTransport struct{ called bool }

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.called = true
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestCredentialsAreNeverSentOverPlainHTTP(t *testing.T) {
	for _, c := range []struct {
		name, url, header, value string
		refused                  bool
	}{
		{"basic auth over http", "http://mirror.example/pkg", "Authorization", "Basic dTpw", true},
		{"bearer token over http", "http://mirror.example/pkg", "Authorization", "Bearer tok", true},
		{"cookie over http", "http://mirror.example/pkg", "Cookie", "s=1", true},
		{"user info over http", "http://u:p@mirror.example/pkg", "", "", true},
		{"credentials over https", "https://mirror.example/pkg", "Authorization", "Basic dTpw", false},
		{"no credentials over http", "http://mirror.example/pkg", "Accept", "*/*", false},
		{"credentials to loopback http", "http://127.0.0.1:8080/pkg", "Authorization", "Basic dTpw", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := &recordingTransport{}

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.url, nil)
			if err != nil {
				t.Fatal(err)
			}

			if c.header != "" {
				req.Header.Set(c.header, c.value)
			}

			resp, err := credentialsNeedTLS{base: base}.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}

			if c.refused != errors.Is(err, errCredentialsOverPlainHTTP) || c.refused == base.called {
				t.Errorf("error %v, sent %v; want refused %v", err, base.called, c.refused)
			}
		})
	}
}

func TestTheUpstreamClientRefusesCredentialsOverPlainHTTP(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://mirror.example/pkg", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.SetBasicAuth("u", "p")

	resp, err := upstreamClient(0, false, nil, nil, nil).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}

	if !errors.Is(err, errCredentialsOverPlainHTTP) {
		t.Fatalf("error %v, want the plain-http refusal before any connection", err)
	}
}

// A proxy saved with credentials and a plain-http upstream (before the rule,
// or by a backup restore) cannot revalidate: the refusal counts as an outage,
// so an expired entry is served stale within max_stale_seconds and answers 502
// past it. The transport under the guard records every request that gets past
// it, so a request to the replaced upstream would show too, and none can reach
// the network.
func TestAProxyWithCredentialsOverPlainHTTPServesOnlyWhatServeStaleAllows(t *testing.T) {
	for _, c := range []struct {
		name     string
		maxStale int
		want     int
	}{
		{"within max_stale_seconds", 3600, http.StatusOK},
		{"serve-stale off", 0, http.StatusBadGateway},
	} {
		t.Run(c.name, func(t *testing.T) {
			sf := newStaleFixture(t)
			sf.db.expire("repo-1", metaKey)

			var passed atomic.Int32
			sf.svc.client.Transport = credentialsNeedTLS{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				passed.Add(1)
				return nil, errors.New("test: request got past the credential guard")
			})}
			sf.repo.UpstreamURL = "http://93.184.216.34/maven2/"
			sf.repo.UpstreamUsername = "svc"
			sf.repo.MaxStaleSeconds = c.maxStale

			w := sf.do(http.MethodGet, metaKey)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d; body %q", w.Code, c.want, w.Body.String())
			}

			if c.want == http.StatusOK && (w.Body.String() != staleBody || w.Header().Get("Warning") != staleValue) {
				t.Errorf("body %q warning %q, want the stale copy", w.Body.String(), w.Header().Get("Warning"))
			}

			if n := passed.Load(); n != 0 {
				t.Errorf("%d requests got past the credential guard, want none", n)
			}
		})
	}
}

// A host routed through the forward proxy is still an upstream: credentials
// for a plain-http one must be refused before they reach the proxy.
func TestCredentialsNotSentOverPlainHTTPViaForwardProxy(t *testing.T) {
	var proxied atomic.Int32

	fwd := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Add(1) }))
	t.Cleanup(fwd.Close)

	pu, err := url.Parse(fwd.URL)
	if err != nil {
		t.Fatal(err)
	}

	hosts := netutil.NewProxyHosts([]string{"mirror.example"})
	client := upstreamClient(0, true, hosts, func(*http.Request) (*url.URL, error) { return pu, nil }, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://mirror.example/pkg", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Basic dTpw")

	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}

	if !errors.Is(err, errCredentialsOverPlainHTTP) || proxied.Load() != 0 {
		t.Fatalf("err = %v, forward proxy hits = %d; want refusal before the proxy", err, proxied.Load())
	}
}
