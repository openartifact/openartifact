// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package publicurl

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
)

type dockerHostKey struct{}

// dockerHost is what DockerHostMiddleware knows about a registry request on a
// mapped host: the repository the host stands for, and the origin the client
// addressed.
type dockerHost struct {
	repo, origin string
}

// DockerHostMiddleware serves a docker repository at the root of its own host
// name (docker.hostnames: host name to repository name). A registry request on
// a mapped host, /v2/<image>/..., is rewritten to /v2/<repo>/<image>/...,
// always: a name that starts like another repository is an image of the mapped
// one. The source of a cross-repository blob mount (from=) is prefixed alike.
// /v2/, /v2/token and /v2/_catalog address no image and keep their path.
// Requests outside /v2/ are not touched.
//
// It must run before everything that reads the path (PrefixMiddleware,
// authorization, audit, dispatch). The host is Host, or X-Forwarded-Host from a
// trusted peer (see Origin), compared without port and case. explicit is
// BASE_URL, "" when unset: an https one makes the client origin https, as a
// proxy that terminates TLS for it usually does for the mapped hosts too.
//
// Handlers name things as the client did with ClientName, and Resolve returns
// the client's origin instead of BASE_URL.
func DockerHostMiddleware(
	hosts map[string]string,
	explicit string,
	trusted func(*http.Request) bool,
) func(http.Handler) http.Handler {
	forceHTTPS := strings.HasPrefix(strings.ToLower(explicit), "https://")

	return func(next http.Handler) http.Handler {
		if len(hosts) == 0 {
			return next
		}

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/v2/") {
				next.ServeHTTP(w, r)
				return
			}

			scheme, host, ok := strings.Cut(Origin(r, trusted), "://")
			if !ok {
				next.ServeHTTP(w, r)
				return
			}

			name := host
			if h, _, err := net.SplitHostPort(host); err == nil {
				name = h
			}

			repo, ok := hosts[strings.TrimSuffix(name, ".")]
			if !ok {
				next.ServeHTTP(w, r)
				return
			}

			if forceHTTPS {
				scheme = "https"
			}

			// The same URL answers differently on another host.
			w.Header().Add("Vary", varyHeaders)

			r = r.WithContext(context.WithValue(r.Context(), dockerHostKey{},
				dockerHost{repo: repo, origin: scheme + "://" + host}))

			switch r.URL.Path {
			case "/v2/", "/v2/token", "/v2/_catalog":
			default:
				r = withPath(r, "/v2/"+repo, "/v2", "/v2")
				prefixMountSource(r.URL, repo)
			}

			next.ServeHTTP(w, r)
		})
	}
}

// prefixMountSource puts the mapped repository in front of the from= of a blob
// mount, which the client gives relative to its registry. u is a private copy.
func prefixMountSource(u *url.URL, repo string) {
	q := u.Query()

	if from := q.Get("from"); from != "" {
		q.Set("from", repo+"/"+from)
		u.RawQuery = q.Encode()
	}
}

// MappedRepository returns the repository the request's host stands for, when
// DockerHostMiddleware mapped it.
func MappedRepository(ctx context.Context) (string, bool) {
	h, ok := ctx.Value(dockerHostKey{}).(dockerHost)
	return h.repo, ok
}

// ClientName is a distribution name ("repo/image") as the client
// addresses it: without the repository on a host mapped to it.
func ClientName(ctx context.Context, name string) string {
	repo, ok := MappedRepository(ctx)
	if !ok {
		return name
	}

	if image, found := strings.CutPrefix(name, repo+"/"); found {
		return image
	}

	return name
}
