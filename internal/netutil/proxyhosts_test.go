// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"syscall"
	"testing"
	"time"
)

func TestProxyHosts_Match(t *testing.T) {
	hosts := NewProxyHosts([]string{
		"Registry.Corp.Example", "*.pkgs.example", ".cdn.example.", " 10.0.0.5 ", "", "[::1]",
		"2001:4860:4860::8888", "[2001:db8:0:0:0:0:0:1]", "::ffff:192.0.2.7", "bücher.example", "*.exämple.org",
		"mirror.example。", "*.wide.example。", "*.8.8.8",
	})

	for _, tc := range []struct {
		name string
		host string
		want bool
	}{
		{"exact name", "registry.corp.example", true},
		{"case and trailing dot", "REGISTRY.corp.example.", true},
		{"parent of an exact name", "corp.example", false},
		{"an exact entry is not a suffix", "other.registry.corp.example", false},
		{"subdomain", "a.pkgs.example", true},
		{"deep subdomain", "a.b.pkgs.example", true},
		{"*.domain is subdomains only", "pkgs.example", false},
		{"label boundary", "xpkgs.example", false},
		{"dot suffix with trailing dot", "x.cdn.example", true},
		{"dot suffix itself", "cdn.example", false},
		{"IPv4", "10.0.0.5", true},
		{"other IPv4", "10.0.0.6", false},
		{"IPv6 from a bracketed entry", "::1", true},
		{"IPv6 in a URL", "[::1]", true},
		{"IPv6 written out in full", "2001:4860:4860:0:0:0:0:8888", true},
		{"IPv6 bracketed and in upper case", "[2001:4860:4860::8888]", true},
		{"IPv6 zero-padded", "2001:4860:4860:0000:0000:0000:0000:8888", true},
		{"IPv6 entry written out, host compressed", "2001:db8::1", true},
		{"other IPv6", "2001:4860:4860::8844", false},
		{"IPv4-mapped IPv6 entry matches IPv4", "192.0.2.7", true},
		{"IPv4-mapped IPv6 host matches IPv4 entry", "[::ffff:10.0.0.5]", true},
		{"IDN entry by its unicode form", "bücher.example", true},
		{"IDN entry by its punycode form", "xn--bcher-kva.example", true},
		{"IDN entry in upper case", "BÜCHER.example", true},
		{"IDN suffix by punycode", "a.xn--exmple-cua.org", true},
		{"IDN suffix by unicode", "a.exämple.org", true},
		{"IDN suffix itself", "xn--exmple-cua.org", false},
		{"entry ending in an ideographic full stop", "mirror.example", true},
		{"suffix ending in an ideographic full stop", "a.wide.example", true},
		{"full-width IPv4 is an IP, not under *.8.8.8", "８.８.８.８", false},
		{"ASCII IPv4 is not under *.8.8.8", "8.8.8.8", false},
		{"unrelated", "example.org", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hosts.Match(tc.host); got != tc.want {
				t.Errorf("Match(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestProxyHosts_NilAndEmptyMatchEverything(t *testing.T) {
	var none *ProxyHosts
	if !none.Match("anything.example") {
		t.Error("a nil ProxyHosts must match every host")
	}

	if got := NewProxyHosts(nil); got != nil {
		t.Errorf("NewProxyHosts(nil) = %v, want nil", got)
	}

	if got := NewProxyHosts([]string{"", "  "}); got != nil {
		t.Errorf("NewProxyHosts(blank) = %v, want nil", got)
	}
}

func TestProxyHosts_IPLiteralIsNotMatchedBySuffix(t *testing.T) {
	if NewProxyHosts([]string{"*.0.0.1"}).Match("127.0.0.1") {
		t.Error("a suffix pattern matched an IP literal")
	}
}

func TestValidateProxyHostPattern(t *testing.T) {
	for _, ok := range []string{
		"repo.example", "*.example.com", ".example.com", "10.1.2.3", "::1", "[2001:db8::1]", "localhost", "a-b.example",
		"bücher.example", "*.bücher.example", "my_host.example",
	} {
		t.Run("accepts "+ok, func(t *testing.T) {
			if err := ValidateProxyHostPattern(ok); err != nil {
				t.Error(err)
			}
		})
	}

	for _, bad := range []string{
		"", "  ", "*", "*.", ".", "..example.com", "a..b", "https://repo.example", "repo.example/path",
		"repo.example:8443", "user@repo.example", "re*po.example", "**.example.com", "a b.example", "*.*.example",
	} {
		t.Run("rejects "+bad, func(t *testing.T) {
			if err := ValidateProxyHostPattern(bad); !errors.Is(err, ErrBadProxyHostPattern) {
				t.Errorf("err = %v, want ErrBadProxyHostPattern", err)
			}
		})
	}
}

// selectiveClient is a proxy-repository client that routes through the proxy
// only the hosts in patterns and may reach loopback directly, so the test
// servers can stand for both the proxied and the direct upstream.
func selectiveClient(t *testing.T, trusted *httptest.Server, p *connectProxy, patterns ...string) *http.Client {
	t.Helper()

	pool := x509.NewCertPool()
	pool.AddCert(trusted.Certificate())

	proxy := selectedProxy(fixedProxy(t, p), NewProxyHosts(patterns))

	return newSafeHTTPClientProxy(5*time.Second, 5*time.Second, time.Minute, ClientOptions{RootCAs: pool, AllowPrivate: true}, proxy)
}

// Only a matching host is handed to the proxy; the others are fetched
// directly.
func TestSelectedProxy_OnlyMatchingHostsGoThroughProxy(t *testing.T) {
	viaProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "via the proxy")
	}))
	defer viaProxy.Close()

	direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	proxy := newConnectProxy(t, viaProxy.Listener.Addr().String())
	c := selectiveClient(t, viaProxy, proxy, "example.com")

	if body, err := fetch(t, c, "https://example.com/x"); err != nil || body != "via the proxy" {
		t.Fatalf("matching host: body = %q, err = %v", body, err)
	}

	if body, err := fetch(t, c, "https://127.0.0.1:"+portOf(t, direct)+"/x"); err != nil || body != "direct" {
		t.Fatalf("other host: body = %q, err = %v", body, err)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want only [example.com:443]", got)
	}
}

// A redirect is routed by its own host: from a proxied host to one that does
// not match the proxy is not used for the second hop.
func TestSelectedProxy_RedirectToNonMatchingHostGoesDirect(t *testing.T) {
	direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "served directly")
	}))
	defer direct.Close()

	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, direct.URL+"/final", http.StatusFound)
	}))
	defer first.Close()

	proxy := newConnectProxy(t, first.Listener.Addr().String())
	c := selectiveClient(t, first, proxy, "example.com")

	body, err := fetch(t, c, "https://example.com/start")
	if err != nil || body != "served directly" {
		t.Fatalf("body = %q, err = %v", body, err)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want only the first hop", got)
	}
}

// And the other way round: a direct host may redirect to a matching one, which
// then goes through the proxy.
func TestSelectedProxy_RedirectToMatchingHostGoesThroughProxy(t *testing.T) {
	final := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "from the proxy")
	}))
	defer final.Close()

	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com/final", http.StatusFound)
	}))
	defer first.Close()

	proxy := newConnectProxy(t, final.Listener.Addr().String())
	c := selectiveClient(t, first, proxy, "example.com")

	body, err := fetch(t, c, "https://127.0.0.1:"+portOf(t, first)+"/start")
	if err != nil || body != "from the proxy" {
		t.Fatalf("body = %q, err = %v", body, err)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want only the second hop", got)
	}
}

// ProxyHosts changes nothing without EnvProxy, which is what makes the proxy
// function (the environment's, here a fixed one) apply at all; with it, a
// listed host goes through the proxy and another one does not.
func TestUpstreamClient_ProxyHostsNeedEnvProxy(t *testing.T) {
	viaProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "via the proxy")
	}))
	defer viaProxy.Close()

	direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	for _, tc := range []struct {
		name     string
		envProxy bool
		patterns []string
		want     string
		connects int
	}{
		{"list without EnvProxy is ignored", false, []string{"127.0.0.1"}, "direct", 0},
		{"listed host with EnvProxy uses the proxy", true, []string{"127.0.0.1"}, "via the proxy", 1},
		{"unlisted host with EnvProxy is direct", true, []string{"other.example"}, "direct", 0},
		{"empty list with EnvProxy uses the proxy", true, nil, "via the proxy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := newConnectProxy(t, viaProxy.Listener.Addr().String())

			pool := x509.NewCertPool()
			pool.AddCert(direct.Certificate())

			c := NewUpstreamClient(5*time.Second, 5*time.Second, time.Minute, ClientOptions{
				EnvProxy: tc.envProxy, ProxyHosts: NewProxyHosts(tc.patterns), ProxyFunc: fixedProxy(t, proxy),
				RootCAs: pool, AllowPrivate: true,
			})

			body, err := fetch(t, c, "https://127.0.0.1:"+portOf(t, direct)+"/x")
			if err != nil || body != tc.want {
				t.Fatalf("body = %q, err = %v, want %q", body, err, tc.want)
			}

			if got := proxy.requested(); len(got) != tc.connects {
				t.Errorf("proxy CONNECT hosts = %v, want %d", got, tc.connects)
			}
		})
	}
}

// The proxy is dialled without the address filter only for a request that was
// sent through it. A redirect from a listed host to the proxy's own address,
// by a name the list does not match, is an ordinary direct connection and is
// refused when that name is a blocked address: the proxy must not be a way
// around the filter. The proxy here is "localhost", as it would be in front of
// a name that resolves to a private address.
func TestSelectedProxy_RedirectToProxyAddressStaysFiltered(t *testing.T) {
	t.Setenv(EnvAllowPrivate, "false")

	var proxyPort string // set before the first request

	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:"+proxyPort+"/internal", http.StatusFound)
	}))
	defer first.Close()

	proxy := newConnectProxy(t, first.Listener.Addr().String())

	_, proxyPort, _ = net.SplitHostPort(proxy.Listener.Addr().String())
	proxyURL := &url.URL{Scheme: "http", Host: "localhost:" + proxyPort}

	pool := x509.NewCertPool()
	pool.AddCert(first.Certificate())

	c := NewUpstreamClient(5*time.Second, 5*time.Second, time.Minute, ClientOptions{
		EnvProxy: true, ProxyHosts: NewProxyHosts([]string{"example.com"}), RootCAs: pool,
		ProxyFunc: func(*http.Request) (*url.URL, error) { return proxyURL, nil },
	})

	body, err := fetch(t, c, "https://example.com/start")
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("err = %v (body %q), want ErrBlockedAddress", err, body)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want only the first hop", got)
	}
}

// The unfiltered dial of the proxy needs the request to have chosen that proxy:
// the same address dialled for a request that did not (a direct hop) is
// filtered like any other. This is the dial-level form of the redirect test
// above, with a literal address, so it needs no name resolution.
func TestRouteThroughProxy_UnfilteredDialNeedsTheChoice(t *testing.T) {
	t.Setenv(EnvAllowPrivate, "false")

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			_ = c.Close()
		}
	}()

	addr := l.Addr().String()
	proxyURL := &url.URL{Scheme: "http", Host: addr}
	otherURL := &url.URL{Scheme: "http", Host: "10.255.255.1:3128"}

	tr := &http.Transport{}
	filtered := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error { return dialControlWith(address, false) },
	}
	routeThroughProxy(tr, filtered, func(*http.Request) (*url.URL, error) { return proxyURL, nil })

	for _, tc := range []struct {
		name    string
		withCtx func(context.Context) context.Context
		blocked bool
	}{
		{"request chose this proxy", func(c context.Context) context.Context { return context.WithValue(c, proxyChoiceKey{}, proxyURL) }, false},
		{"request went direct", func(c context.Context) context.Context {
			return context.WithValue(c, proxyChoiceKey{}, (*url.URL)(nil))
		}, true},
		{"no choice recorded", func(c context.Context) context.Context { return c }, true},
		{"request chose another proxy", func(c context.Context) context.Context { return context.WithValue(c, proxyChoiceKey{}, otherURL) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := tr.DialContext(tc.withCtx(t.Context()), "tcp", addr)
			if conn != nil {
				_ = conn.Close()
			}

			if got := errors.Is(err, ErrBlockedAddress); got != tc.blocked || (!tc.blocked && err != nil) {
				t.Errorf("err = %v, want blocked = %v", err, tc.blocked)
			}
		})
	}
}

// The environment's proxy (stood in for by a fixed one) is used for a listed
// host only, and a nil list leaves the proxy function alone.
func TestSelectedProxy_ChoosesPerHost(t *testing.T) {
	fixed := &url.URL{Scheme: "http", Host: "proxy.invalid:3128"}
	env := func(*http.Request) (*url.URL, error) { return fixed, nil }

	for _, tc := range []struct {
		name   string
		target string
		want   *url.URL
	}{
		{"listed host", "https://example.com/a", fixed},
		{"listed host, case and port", "https://EXAMPLE.com:8443/", fixed},
		{"unlisted host", "https://repo.other.org/a", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, _ := url.Parse(tc.target)

			got, err := selectedProxy(env, NewProxyHosts([]string{"example.com"}))(&http.Request{URL: u})
			if err != nil || got != tc.want {
				t.Errorf("proxy = %v, err = %v, want %v", got, err, tc.want)
			}
		})
	}

	t.Run("nil list proxies everything", func(t *testing.T) {
		u, _ := url.Parse("https://anything.example/")
		if got, _ := selectedProxy(env, nil)(&http.Request{URL: u}); got != fixed {
			t.Errorf("a nil host list must proxy everything, got %v", got)
		}
	})
}
