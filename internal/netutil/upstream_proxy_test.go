// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// upstreamProxyClient is a client with the proxy repositories' settings that
// trusts the test servers' certificate and picks its forward proxy with
// proxy (nil: none).
func upstreamProxyClient(t *testing.T, trusted *httptest.Server, proxy func(*http.Request) (*url.URL, error)) *http.Client {
	t.Helper()

	pool := x509.NewCertPool()
	pool.AddCert(trusted.Certificate())

	return newSafeHTTPClientProxy(5*time.Second, 5*time.Second, time.Minute, ClientOptions{RootCAs: pool}, proxy)
}

func fixedProxy(t *testing.T, p *connectProxy) func(*http.Request) (*url.URL, error) {
	t.Helper()

	u, err := url.Parse(p.URL)
	if err != nil {
		t.Fatal(err)
	}

	return func(*http.Request) (*url.URL, error) { return u, nil }
}

// A name-based upstream goes through the forward proxy, which here is on
// loopback (an address the filtering dialer refuses) and resolves the name.
func TestUpstreamClient_NameBasedTargetGoesThroughProxy(t *testing.T) {
	final := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "from the proxy")
	}))
	defer final.Close()

	proxy := newConnectProxy(t, final.Listener.Addr().String())

	body, err := fetch(t, upstreamProxyClient(t, final, fixedProxy(t, proxy)), "https://example.com/index.json")
	if err != nil {
		t.Fatalf("fetch through the proxy: %v", err)
	}

	if body != "from the proxy" {
		t.Errorf("body = %q", body)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want [example.com:443]", got)
	}
}

// A literal blocked address never reaches the proxy, which could otherwise be
// asked to connect to the metadata service or an internal host.
func TestUpstreamClient_LiteralBlockedTargetIsNotHandedToProxy(t *testing.T) {
	final := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer final.Close()

	proxy := newConnectProxy(t, final.Listener.Addr().String())
	c := upstreamProxyClient(t, final, fixedProxy(t, proxy))

	for _, target := range []string{
		"https://169.254.169.254/latest/meta-data",
		"https://10.1.2.3/",
		"https://127.0.0.1:" + portOf(t, final) + "/",
		"http://[::1]/",
	} {
		if _, err := fetch(t, c, target); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s: err = %v, want ErrBlockedAddress", target, err)
		}
	}

	if got := proxy.requested(); len(got) != 0 {
		t.Errorf("the proxy was asked for %v", got)
	}
}

// The same holds for a redirect: the upstream picks its target, not the
// operator.
func TestUpstreamClient_RedirectToLiteralBlockedTargetIsNotHandedToProxy(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://169.254.169.254/latest", http.StatusFound)
	}))
	defer srv.Close()

	proxy := newConnectProxy(t, srv.Listener.Addr().String())

	_, err := fetch(t, upstreamProxyClient(t, srv, fixedProxy(t, proxy)), "https://example.com/start")
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("err = %v, want ErrBlockedAddress", err)
	}

	if got := proxy.requested(); len(got) != 1 || got[0] != "example.com:443" {
		t.Errorf("proxy CONNECT hosts = %v, want only the first request", got)
	}
}

// A host the proxy function sends direct (NO_PROXY) is checked where the
// connection is made, whatever address its name resolves to.
func TestUpstreamClient_DirectHostIsStillFilteredAtDial(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a host sent direct must not reach a loopback address")
		_, _ = io.WriteString(w, "secret")
	}))
	defer target.Close()

	proxy := newConnectProxy(t, target.Listener.Addr().String())
	proxyURL := fixedProxy(t, proxy)

	c := upstreamProxyClient(t, target, func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "localhost" {
			return nil, nil // NO_PROXY
		}

		return proxyURL(req)
	})

	if _, err := fetch(t, c, "https://localhost:"+portOf(t, target)+"/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("err = %v, want ErrBlockedAddress", err)
	}

	if got := proxy.requested(); len(got) != 0 {
		t.Errorf("the proxy was asked for %v", got)
	}
}

// Without EnvProxy nothing in the environment changes how upstreams are
// reached; with it, the proxy function decides, per request.
func TestUpstreamClient_ProxyOnlyWhenRequested(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "served")
	}))
	defer srv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())

	for _, tc := range []struct {
		name     string
		envProxy bool
		connects int
	}{
		{"off", false, 0},
		{"on", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := newConnectProxy(t, srv.Listener.Addr().String())

			c := NewUpstreamClient(5*time.Second, 5*time.Second, time.Minute, ClientOptions{
				EnvProxy: tc.envProxy, ProxyFunc: fixedProxy(t, proxy), RootCAs: pool, AllowPrivate: true,
			})

			if body, err := fetch(t, c, "https://127.0.0.1:"+portOf(t, srv)+"/"); err != nil || body != "served" {
				t.Fatalf("body = %q, err = %v", body, err)
			}

			if got := proxy.requested(); len(got) != tc.connects {
				t.Errorf("proxy CONNECT hosts = %v, want %d", got, tc.connects)
			}
		})
	}
}

func TestValidateOutboundURLLiteral(t *testing.T) {
	for raw, want := range map[string]error{
		"https://registry.invalid/v2/":      nil, // names are left to the proxy
		"http://registry.corp.example:8080": nil,
		"https://8.8.8.8/":                  nil,
		"https://169.254.169.254/":          ErrBlockedAddress,
		"https://10.0.0.1/":                 ErrBlockedAddress,
		"http://[::1]:8080/":                ErrBlockedAddress,
		"ftp://example.com/":                errSchemeNotAllowed,
		"https:///path":                     errHostRequired,
	} {
		if err := ValidateOutboundURLLiteral(raw); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", raw, err, want)
		}
	}
}

func portOf(t *testing.T, srv *httptest.Server) string {
	t.Helper()

	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}

	return port
}
