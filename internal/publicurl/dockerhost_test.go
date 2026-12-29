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

func TestDockerHostMiddleware(t *testing.T) {
	const trustedPeer = "10.0.0.1:1234"

	trusted := func(r *http.Request) bool { return r.RemoteAddr == trustedPeer }
	hosts := map[string]string{"hub.example.com": "hub"}

	for _, tc := range []struct {
		name     string
		host     string
		peer     string
		xfh      string
		explicit string
		target   string
		want     string // request URI behind the middleware
		origin   string // "" when the host is not mapped
	}{
		{name: "image", host: "hub.example.com", target: "/v2/library/alpine/manifests/3?ns=docker.io",
			want: "/v2/hub/library/alpine/manifests/3?ns=docker.io", origin: "http://hub.example.com"},
		{name: "port, case and trailing dot", host: "Hub.Example.COM.:8443", target: "/v2/a/tags/list",
			want: "/v2/hub/a/tags/list", origin: "http://hub.example.com.:8443"},
		{name: "another repository's name stays below the mapped one", host: "hub.example.com",
			target: "/v2/other/img/manifests/v1", want: "/v2/hub/other/img/manifests/v1", origin: "http://hub.example.com"},
		{name: "the mapped repository's own name too", host: "hub.example.com",
			target: "/v2/hub/img/manifests/v1", want: "/v2/hub/hub/img/manifests/v1", origin: "http://hub.example.com"},
		{name: "dot segments stay behind the repository", host: "hub.example.com",
			target: "/v2/../other/manifests/v1", want: "/v2/hub/../other/manifests/v1", origin: "http://hub.example.com"},
		{name: "mount source", host: "hub.example.com", target: "/v2/a/blobs/uploads/?from=other%2Fimg&from=x&mount=d",
			want: "/v2/hub/a/blobs/uploads/?from=hub%2Fother%2Fimg&mount=d", origin: "http://hub.example.com"},
		{name: "ping", host: "hub.example.com", target: "/v2/", want: "/v2/", origin: "http://hub.example.com"},
		{name: "token service", host: "hub.example.com", target: "/v2/token?service=x",
			want: "/v2/token?service=x", origin: "http://hub.example.com"},
		{name: "catalog", host: "hub.example.com", target: "/v2/_catalog", want: "/v2/_catalog", origin: "http://hub.example.com"},
		{name: "not the registry API", host: "hub.example.com", target: "/api/v1/repository", want: "/api/v1/repository"},
		{name: "unmapped host", host: "example.com", target: "/v2/hub/a/tags/list", want: "/v2/hub/a/tags/list"},
		{name: "X-Forwarded-Host from a trusted proxy", host: "backend:8080", peer: trustedPeer, xfh: "hub.example.com",
			target: "/v2/a/tags/list", want: "/v2/hub/a/tags/list", origin: "http://hub.example.com"},
		{name: "X-Forwarded-Host from anyone else", host: "backend:8080", xfh: "hub.example.com",
			target: "/v2/a/tags/list", want: "/v2/a/tags/list"},
		{name: "a trusted proxy's host replaces Host", host: "hub.example.com", peer: trustedPeer, xfh: "example.com",
			target: "/v2/a/tags/list", want: "/v2/a/tags/list"},
		{name: "https BASE_URL", host: "hub.example.com", explicit: "https://example.com", target: "/v2/",
			want: "/v2/", origin: "https://hub.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got, origin, repo string

			h := publicurl.DockerHostMiddleware(hosts, tc.explicit, trusted)(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got = r.URL.RequestURI()

					var mapped bool
					if repo, mapped = publicurl.MappedRepository(r.Context()); mapped {
						origin = publicurl.Resolve(w, r, tc.explicit)
					}
				}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.target, http.NoBody)
			req.Host = tc.host

			if tc.peer != "" {
				req.RemoteAddr = tc.peer
			}

			if tc.xfh != "" {
				req.Header.Set("X-Forwarded-Host", tc.xfh)
			}

			h.ServeHTTP(httptest.NewRecorder(), req)

			if got != tc.want {
				t.Errorf("request URI = %q, want %q", got, tc.want)
			}

			if origin != tc.origin {
				t.Errorf("client origin = %q, want %q", origin, tc.origin)
			}

			if tc.origin != "" {
				if repo != "hub" {
					t.Errorf("mapped repository = %q, want hub", repo)
				}
			}
		})
	}
}

// A path prefix is never cut off a registry path of a mapped host, even one
// that would match it.
func TestDockerHostPathPrefix(t *testing.T) {
	for _, prefix := range []string{"/v2", "/v2/hub", "/artifacts"} {
		var got string

		h := publicurl.DockerHostMiddleware(map[string]string{"hub.example.com": "hub"}, "", nil)(
			publicurl.PrefixMiddleware(prefix)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = r.URL.Path
			})))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/v2/artifacts/manifests/1", http.NoBody)
		req.Host = "hub.example.com"
		h.ServeHTTP(httptest.NewRecorder(), req)

		if want := "/v2/hub/v2/artifacts/manifests/1"; got != want {
			t.Errorf("prefix %q: path = %q, want %q", prefix, got, want)
		}
	}
}
