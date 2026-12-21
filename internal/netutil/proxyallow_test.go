// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

func TestProxyAllowlist(t *testing.T) {
	a := NewProxyAllowlist([]string{"http://Proxy.Corp:3128/", "https://secure.corp", "http://plain.corp", "http://[2001:db8::1]:8080"})

	for _, tt := range []struct {
		raw  string
		want bool
	}{
		{"http://proxy.corp:3128", true},
		{"HTTP://PROXY.CORP:3128/", true},
		{"http://proxy.corp:3129", false},
		{"https://proxy.corp:3128", false},
		{"https://secure.corp", true},
		{"https://secure.corp:443", true},
		{"https://secure.corp:8443", false},
		{"http://secure.corp:443", false},
		{"http://plain.corp:80", true},
		{"http://plain.corp", true},
		{"https://plain.corp", false},
		{"http://[2001:db8::1]:8080", true},
		{"http://other.corp:3128", false},
		{"http://user:pw@proxy.corp:3128", false},
		{"http://proxy.corp:3128/path", false},
		{"http://proxy.corp:3128/?q=1", false},
		{"http://proxy.corp:3128#frag", false},
		{"socks5://proxy.corp:3128", false},
		{"proxy.corp:3128", false},
		{"", false},
	} {
		u, err := url.Parse(tt.raw)
		if err != nil {
			t.Fatal(err)
		}

		if got := a.Allows(u); got != tt.want {
			t.Errorf("Allows(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}

	var none *ProxyAllowlist

	if none.Allows(&url.URL{Scheme: "http", Host: "proxy.corp:3128"}) || !none.Empty() || !NewProxyAllowlist(nil).Empty() {
		t.Error("a nil or empty allowlist must allow nothing")
	}
}

func TestNormalizeProxyURL(t *testing.T) {
	for raw, want := range map[string]string{
		"http://Proxy.Corp:3128/": "http://proxy.corp:3128",
		"\thttp://p:81\n":         "http://p:81",
		"https://p":               "https://p:443",
		"http://p":                "http://p:80",
	} {
		if got, err := NormalizeProxyURL(raw); err != nil || got != want {
			t.Errorf("NormalizeProxyURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}

	for _, raw := range []string{"", "p:3128", "ftp://p", "http://u@p", "http://p/x", "http://p?x", "http://p#x", "http://"} {
		if _, err := NormalizeProxyURL(raw); err == nil {
			t.Errorf("NormalizeProxyURL(%q) accepted", raw)
		}
	}
}

// httpForwardProxy is a plain forward proxy that answers every request itself
// and records who asked for what.
type httpForwardProxy struct {
	*httptest.Server

	mu   sync.Mutex
	urls []string
	auth []string
}

func newHTTPForwardProxy(t *testing.T) *httpForwardProxy {
	t.Helper()

	p := &httpForwardProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.urls = append(p.urls, r.URL.String())
		p.auth = append(p.auth, r.Header.Get("Proxy-Authorization"))
		p.mu.Unlock()

		_, _ = io.WriteString(w, "via proxy")
	}))
	t.Cleanup(p.Close)

	return p
}

func (p *httpForwardProxy) seen() ([]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.urls...), append([]string(nil), p.auth...)
}

// A client with a fixed forward proxy sends every request through it, with the
// proxy's user info as Proxy-Authorization, although the proxy is on loopback
// (an address the filtering dialer refuses).
func TestUpstreamClient_ForwardProxy(t *testing.T) {
	for _, tt := range []struct {
		name     string
		userinfo *url.Userinfo
		wantAuth string
	}{
		{"anonymous", nil, ""},
		{"basic", url.UserPassword("svc", "s3cret"), "Basic c3ZjOnMzY3JldA=="},
	} {
		t.Run(tt.name, func(t *testing.T) {
			proxy := newHTTPForwardProxy(t)

			pu, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}

			pu.User = tt.userinfo

			c := NewUpstreamClient(5*time.Second, 5*time.Second, time.Minute, ClientOptions{ForwardProxy: pu})

			body, err := fetch(t, c, "http://registry.example.com/a/b")
			if err != nil || body != "via proxy" {
				t.Fatalf("body = %q, err = %v", body, err)
			}

			urls, auth := proxy.seen()
			if len(urls) != 1 || urls[0] != "http://registry.example.com/a/b" || auth[0] != tt.wantAuth {
				t.Errorf("proxy saw urls %v, Proxy-Authorization %q; want the absolute URL and %q", urls, auth, tt.wantAuth)
			}

			// A literal blocked address is refused before the proxy is asked.
			if _, err := fetch(t, c, "http://169.254.169.254/latest"); err == nil {
				t.Error("a blocked literal address was handed to the proxy")
			}

			if urls, _ := proxy.seen(); len(urls) != 1 {
				t.Errorf("proxy saw %v", urls)
			}
		})
	}
}

// Without ForwardProxy and EnvProxy a ProxyFunc is ignored: the client connects
// to the target itself.
func TestUpstreamClient_DirectIgnoresProxyFunc(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer target.Close()

	proxy := newHTTPForwardProxy(t)

	pu, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}

	c := NewUpstreamClient(5*time.Second, 5*time.Second, time.Minute, ClientOptions{
		ProxyFunc: func(*http.Request) (*url.URL, error) { return pu, nil }, AllowPrivate: true,
	})

	if body, err := fetch(t, c, target.URL+"/x"); err != nil || body != "direct" {
		t.Fatalf("body = %q, err = %v", body, err)
	}

	if urls, _ := proxy.seen(); len(urls) != 0 {
		t.Errorf("the proxy was asked for %v", urls)
	}
}
