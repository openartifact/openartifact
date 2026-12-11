// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package publicurl_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openartifact/openartifact/internal/publicurl"
)

// seen records what the handler behind PrefixMiddleware was given.
type seen struct {
	path, rawPath, prefix string
}

func serveThrough(t *testing.T, prefix, target string, handler http.HandlerFunc) (*httptest.ResponseRecorder, seen) {
	t.Helper()

	var got seen

	h := publicurl.PrefixMiddleware(prefix)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = seen{path: r.URL.Path, rawPath: r.URL.RawPath, prefix: publicurl.UIPrefix(r.Context())}

		if handler != nil {
			handler(w, r)
		}
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))

	return rec, got
}

func TestPrefixMiddlewarePaths(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, target, wantPath, wantPrefix string
	}{
		{"no prefix leaves everything", "", "/v2/artifacts/repo/app/manifests/1", "/v2/artifacts/repo/app/manifests/1", ""},
		{"stripped by the proxy", "/artifacts", "/api/v1/repositories", "/api/v1/repositories", "/artifacts"},
		{"forwarded with the prefix", "/artifacts", "/artifacts/api/v1/repositories", "/api/v1/repositories", "/artifacts"},
		{"the prefix itself is the root", "/artifacts", "/artifacts", "/", "/artifacts"},
		{"a longer first segment is not the prefix", "/artifacts", "/artifactsx/y", "/artifactsx/y", "/artifacts"},
		{"registry image name carries the prefix", "/artifacts", "/v2/artifacts/repo/app/manifests/1", "/v2/repo/app/manifests/1", "/artifacts"},
		{"registry name without the prefix", "/artifacts", "/v2/repo/app/manifests/1", "/v2/repo/app/manifests/1", "/artifacts"},
		{"registry ping", "/artifacts", "/v2/", "/v2/", "/artifacts"},
		{"multi-segment prefix", "/a/b", "/v2/a/b/repo/app/tags/list", "/v2/repo/app/tags/list", "/a/b"},
		{"trailing slash of the prefix is ignored", "/artifacts/", "/artifacts/repos/npm/x", "/repos/npm/x", "/artifacts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := serveThrough(t, tc.prefix, tc.target, nil)

			if got.path != tc.wantPath || got.prefix != tc.wantPrefix {
				t.Errorf("path %q, prefix %q; want %q, %q", got.path, got.prefix, tc.wantPath, tc.wantPrefix)
			}
		})
	}
}

func TestPrefixMiddlewareEscapedPaths(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, target, wantPath, wantRaw string
	}{
		{"escaped image path is kept", "/artifacts", "/v2/artifacts/repo/a%2Fb/manifests/1", "/v2/repo/a/b/manifests/1", "/v2/repo/a%2Fb/manifests/1"},
		// The router and RBAC must read the same path: the raw form is dropped.
		{"escaped slash after the prefix", "/artifacts", "/artifacts%2Frepos/x", "/repos/x", ""},
		{"escaped prefix", "/my%20app", "/my%20app/api/v1/x", "/api/v1/x", ""},
		{"escaped prefix of a registry name", "/my%20app", "/v2/my%20app/repo/app/tags/list", "/v2/repo/app/tags/list", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := serveThrough(t, tc.prefix, tc.target, nil)

			if got.path != tc.wantPath || got.rawPath != tc.wantRaw {
				t.Errorf("path %q, raw path %q; want %q, %q", got.path, got.rawPath, tc.wantPath, tc.wantRaw)
			}
		})
	}
}

type countingHandler struct{ calls int }

func (h *countingHandler) ServeHTTP(http.ResponseWriter, *http.Request) { h.calls++ }

// Without a prefix the middleware is not in the request path at all.
func TestPrefixMiddlewareWithoutPrefixReturnsNext(t *testing.T) {
	next := &countingHandler{}

	for _, prefix := range []string{"", "/"} {
		if got := publicurl.PrefixMiddleware(prefix)(next); got != next {
			t.Errorf("PrefixMiddleware(%q) wrapped next", prefix)
		}
	}
}

func TestUIPrefixWithoutMiddleware(t *testing.T) {
	if p := publicurl.UIPrefix(t.Context()); p != "" {
		t.Errorf("UIPrefix = %q", p)
	}
}
