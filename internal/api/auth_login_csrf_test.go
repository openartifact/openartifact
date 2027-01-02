// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/middleware"
)

func loginRequest(t *testing.T, contentType string, hdr map[string]string) *http.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://oa.example.com/api/v1/auth/login",
		strings.NewReader(`{"username":"a","password":"b"}`))
	r.Host = "oa.example.com"

	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}

	for k, v := range hdr {
		r.Header.Set(k, v)
	}

	return r
}

// handleLogin must reject these before touching the database (nil here).
func TestLoginRejectsCSRFVectors(t *testing.T) {
	h := NewAuthHandler(nil, nil, nil, nil)

	for name, r := range map[string]*http.Request{
		"form body":         loginRequest(t, "application/x-www-form-urlencoded", nil),
		"text/plain body":   loginRequest(t, "text/plain", nil),
		"no content type":   loginRequest(t, "", nil),
		"cross-site origin": loginRequest(t, "application/json", map[string]string{"Origin": "https://evil.example"}),
		"sec-fetch-site":    loginRequest(t, "application/json", map[string]string{"Sec-Fetch-Site": "cross-site"}),
		"null origin":       loginRequest(t, "application/json", map[string]string{"Origin": "null"}),
	} {
		w := httptest.NewRecorder()
		h.handleLogin(w, r)

		if w.Code != http.StatusForbidden && w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: status %d, want 403/415", name, w.Code)
		}
	}
}

func TestLogoutRejectsCrossSite(t *testing.T) {
	h := NewAuthHandler(nil, nil, nil, nil)

	r := loginRequest(t, "", map[string]string{"Origin": "https://evil.example"})
	w := httptest.NewRecorder()
	h.handleLogout(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site logout status %d, want 403", w.Code)
	}

	// Same-origin logout without a session cookie needs no database.
	r = loginRequest(t, "", map[string]string{"Origin": "http://oa.example.com"})
	w = httptest.NewRecorder()
	h.handleLogout(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("same-origin logout status %d, want 204", w.Code)
	}
}

func TestSessionEndpointsUseTrustedPublicOrigin(t *testing.T) {
	trusted := middleware.NewTrustedProxies([]string{"10.0.0.0/8"})

	for _, tc := range []struct {
		name, baseURL, peer, host, origin, forwardedHost, forwardedProto, fetchSite string
		tls, want                                                                   bool
	}{
		{name: "trusted proxy",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "https://oa.example.com",
			forwardedHost: "oa.example.com", forwardedProto: "https", want: true,
		},
		{name: "foreign origin",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "https://evil.example", forwardedHost: "oa.example.com",
			forwardedProto: "https",
		},
		{name: "wrong scheme",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "http://oa.example.com",
			forwardedHost: "oa.example.com", forwardedProto: "https",
		},
		{name: "wrong port",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "https://oa.example.com:8443",
			forwardedHost: "oa.example.com", forwardedProto: "https",
		},
		{name: "cross-site signal",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "https://oa.example.com",
			forwardedHost: "oa.example.com", forwardedProto: "https", fetchSite: "cross-site",
		},
		{name: "untrusted forwarding",
			peer: "203.0.113.9:4000", host: "backend:8080", origin: "https://oa.example.com",
			forwardedHost: "oa.example.com", forwardedProto: "https",
		},
		{name: "malformed forwarded host",
			peer: "10.1.2.3:4000", host: "backend:8080", origin: "https://oa.example.com",
			forwardedHost: "oa.example.com/path", forwardedProto: "https",
		},
		{name: "configured public origin",
			baseURL: "https://oa.example.com/prefix", host: "backend:8080", origin: "https://oa.example.com", want: true,
		},
		{name: "configured wrong port", baseURL: "https://oa.example.com/prefix", host: "backend:8080", origin: "https://oa.example.com:8443"},
		{name: "null origin", host: "oa.example.com", origin: "null"},
		{name: "origin with path", host: "oa.example.com", origin: "https://oa.example.com/path", tls: true},
		{name: "origin userinfo", host: "oa.example.com", origin: "https://oa.example.com@other.test", tls: true},
		{name: "direct TLS", host: "oa.example.com", origin: "https://oa.example.com", tls: true, want: true},
		{name: "direct HTTP", host: "oa.example.com", origin: "http://oa.example.com", want: true},
		{name: "non-browser", host: "oa.example.com", want: true},
		{name: "whitespace origin", host: "oa.example.com", origin: "  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewAuthHandler(nil, nil, nil, trusted).WithBaseURL(tc.baseURL)
			oidc := NewOIDCHandler(nil, nil, nil, nil, tc.baseURL).WithTrustedProxies(trusted)

			for _, endpoint := range []struct {
				name    string
				handle  http.HandlerFunc
				success int
			}{
				{"login", h.handleLogin, http.StatusUnsupportedMediaType},
				{"logout", h.handleLogout, http.StatusNoContent},
				{"oidc logout", oidc.handleLogout, http.StatusNoContent},
			} {
				r := loginRequest(t, "text/plain", nil)
				r.Host = tc.host
				r.RemoteAddr = tc.peer
				if tc.tls {
					r.TLS = &tls.ConnectionState{}
				}
				for key, value := range map[string]string{
					"Origin": tc.origin, "X-Forwarded-Host": tc.forwardedHost,
					"X-Forwarded-Proto": tc.forwardedProto, "Sec-Fetch-Site": tc.fetchSite,
					"X-Forwarded-For": "10.1.2.3",
				} {
					if value != "" {
						r.Header.Set(key, value)
					}
				}

				w := httptest.NewRecorder()
				endpoint.handle(w, r)

				want := http.StatusForbidden
				if tc.want {
					want = endpoint.success
				}

				if w.Code != want {
					t.Errorf("%s: status %d, want %d: %s", endpoint.name, w.Code, want, w.Body.String())
				}
			}
		})
	}
}

func TestSessionCookiesSecureFromHTTPSBaseURL(t *testing.T) {
	h := NewAuthHandler(nil, nil, nil, nil).WithBaseURL("https://oa.example.com")

	// Plain-HTTP request (TLS terminated upstream, no X-Forwarded-Proto).
	r := loginRequest(t, "", nil)
	w := httptest.NewRecorder()
	h.handleLogout(w, r)

	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("logout set no cookies")
	}

	for _, c := range cookies {
		if !c.Secure {
			t.Errorf("cookie %s lacks Secure although BASE_URL is https", c.Name)
		}
	}
}

func TestLimiterEvictionNeverDropsLockedKeys(t *testing.T) {
	l := newSlidingWindowLimiter(2, time.Hour)
	l.maxKeys = 3

	now := time.Now()
	l.now = func() time.Time { return now }

	// victim is locked out (at its limit).
	l.record("victim")
	l.record("victim")

	// Attacker floods fresh keys well past the cap.
	for i := range 50 {
		now = now.Add(time.Second)
		l.record("junk-" + strings.Repeat("x", i%7) + string(rune('a'+i%26)))
	}

	if _, blocked := l.retryAfter("victim"); !blocked {
		t.Fatal("the victim's lockout was evicted by key flooding")
	}

	if len(l.events) > l.maxKeys {
		t.Fatalf("limiter grew to %d keys, cap %d", len(l.events), l.maxKeys)
	}
}

func TestRequireHTTPSIdentityURL(t *testing.T) {
	for _, ok := range []string{"https://idp.example.com/realms/x", "http://localhost:8081/realms/x", "http://127.0.0.1/x", "http://[::1]/x"} {
		if err := requireHTTPSIdentityURL(ok); err != nil {
			t.Errorf("%s rejected: %v", ok, err)
		}
	}

	for _, bad := range []string{"http://idp.example.com/x", "ftp://idp.example.com", "idp.example.com", "http://10.0.0.5/x"} {
		if err := requireHTTPSIdentityURL(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestSAMLEmailVerifiedRequiresExplicitTrue(t *testing.T) {
	for attr, want := range map[string]bool{"": false, "false": false, "yes": false, "true": true, "TRUE": true} {
		if got := samlEmailVerified(attr); got != want {
			t.Errorf("samlEmailVerified(%q) = %v, want %v", attr, got, want)
		}
	}
}
