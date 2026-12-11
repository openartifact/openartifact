// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

const originJar = "junit/junit/4.13.2/junit-4.13.2.jar"

// client is one caller of the proxy: its principal and where it connects from.
type client struct {
	principal *auth.Principal
	addr      string
	userAgent string
}

// user returns a session client named name connecting from 198.51.100.<n>.
func user(name string, n int) client {
	return client{
		principal: &auth.Principal{Username: name, Credential: auth.CredentialSession},
		addr:      fmt.Sprintf("198.51.100.%d:4000", n),
	}
}

func alice() client { return user("alice", 1) }
func bob() client   { return user("bob", 2) }
func carol() client { return user("carol", 3) }

// doAs serves path as a request from c.
func (f *fixture) doAs(c client, path string) *httptest.ResponseRecorder {
	f.t.Helper()

	ctx := middleware.WithPrincipal(context.Background(), c.principal)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req.RemoteAddr = c.addr
	req.Header.Set("User-Agent", c.userAgent)

	w := httptest.NewRecorder()
	f.svc.Serve(w, req, f.repo, path)

	return w
}

func TestOrigin_FirstFillRecordsTheRequest(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.doAs(client{
		principal: &auth.Principal{
			Username: "ci-bot", Credential: auth.CredentialBearerToken, TokenKind: "personal", TokenID: "tok-1",
		},
		addr:      "203.0.113.9:5555",
		userAgent: "Gradle/8.5",
	}, originJar)

	o := f.db.entry("repo-1", originJar).Origin
	if o == nil {
		t.Fatal("first fill recorded no origin")
	}

	want := models.ProxyCacheOrigin{
		ActorType: models.ProxyActorToken, Username: "ci-bot", TokenID: "tok-1", IP: "203.0.113.9", UserAgent: "Gradle/8.5",
	}

	got := *o
	if got.FilledAt.IsZero() {
		t.Error("origin has no fill time")
	}

	got.FilledAt = want.FilledAt

	if got != want {
		t.Errorf("origin = %+v, want %+v", got, want)
	}
}

func TestOrigin_LaterHitsAndRefetchesKeepTheFirstFill(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.doAs(alice(), originJar)
	first := *f.db.entry("repo-1", originJar).Origin

	// A hit served from the cache by someone else changes nothing.
	f.doAs(bob(), originJar)

	if got := f.db.entry("repo-1", originJar).Origin; *got != first {
		t.Errorf("a cache hit changed the origin: %+v, want %+v", *got, first)
	}

	// So does a refetch of the expired entry.
	f.db.expire("repo-1", originJar)
	f.doAs(carol(), originJar)

	if got := f.hits.Load(); got != 2 {
		t.Fatalf("upstream requests = %d, want 2 (the expired entry is refetched)", got)
	}

	if got := f.db.entry("repo-1", originJar).Origin; *got != first {
		t.Errorf("a refetch changed the origin: %+v, want %+v", *got, first)
	}
}

func TestOrigin_AnonymousFill(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.doAs(client{principal: &auth.Principal{IsAnonymous: true}, addr: "192.0.2.7:1234", userAgent: "curl/8"}, originJar)

	o := f.db.entry("repo-1", originJar).Origin
	if o == nil || o.ActorType != models.ProxyActorAnonymous || o.Username != "" || o.TokenID != "" {
		t.Fatalf("origin = %+v, want an anonymous fill without user or token", o)
	}

	if o.IP != "192.0.2.7" || o.UserAgent != "curl/8" {
		t.Errorf("origin = %+v, want the client address and agent", o)
	}
}

func TestOrigin_FillWithoutRequestIsSystem(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.do(http.MethodGet, originJar)

	o := f.db.entry("repo-1", originJar).Origin
	if o == nil || o.ActorType != models.ProxyActorSystem || o.FilledAt.IsZero() {
		t.Fatalf("origin = %+v, want a system fill with a time", o)
	}
}

func TestOrigin_DownloadTimeIsRefreshedAtMostOncePerInterval(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.do(http.MethodGet, originJar) // the fill
	if n := f.db.touchCount(); n != 0 {
		t.Fatalf("the fill itself recorded %d downloads, the cache entry insert covers it", n)
	}

	f.do(http.MethodGet, originJar)
	f.do(http.MethodGet, originJar)
	f.do(http.MethodGet, originJar)

	if n := f.db.touchCount(); n != 1 {
		t.Errorf("3 cache hits recorded %d downloads, want 1 (the later ones are within the interval)", n)
	}

	if e := f.db.entry("repo-1", originJar); e.LastDownloadedAt == nil {
		t.Error("last_downloaded_at not recorded")
	}
}

func TestOrigin_FillRecordsTheUserOfASession(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.doAs(alice(), originJar)

	o := f.db.entry("repo-1", originJar).Origin
	if o == nil || o.ActorType != models.ProxyActorUser || o.Username != "alice" || o.TokenID != "" || o.IP != "198.51.100.1" {
		t.Fatalf("origin = %+v, want user alice from 198.51.100.1 (no port)", o)
	}
}

func TestOrigin_ForwardedForCountsOnlyFromATrustedProxy(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))
	f.svc.WithTrustedProxies(middleware.NewTrustedProxies([]string{"10.0.0.0/8"}))

	fill := func(path, peer string) *models.ProxyCacheOrigin {
		ctx := middleware.WithPrincipal(context.Background(), alice().principal)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-For", "203.0.113.50")
		f.svc.Serve(httptest.NewRecorder(), req, f.repo, path)

		return f.db.entry("repo-1", path).Origin
	}

	if got := fill(originJar, "10.1.2.3:80").IP; got != "203.0.113.50" {
		t.Errorf("behind a trusted proxy the client is %q, want 203.0.113.50", got)
	}

	if got := fill("junit/junit/4.13.1/junit-4.13.1.jar", "192.0.2.99:80").IP; got != "192.0.2.99" {
		t.Errorf("from an untrusted peer the client is %q, want the peer 192.0.2.99", got)
	}
}

func TestOrigin_ClientStringsAreBounded(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	c := alice()
	c.userAgent = strings.Repeat("é", maxOriginUserAgentLen) // 2 bytes each

	f.doAs(c, originJar)

	ua := f.db.entry("repo-1", originJar).Origin.UserAgent
	if len(ua) > maxOriginUserAgentLen || !strings.HasPrefix(strings.Repeat("é", maxOriginUserAgentLen), ua) {
		t.Errorf("user agent is %d bytes (limit %d) or was cut inside a character", len(ua), maxOriginUserAgentLen)
	}
}
