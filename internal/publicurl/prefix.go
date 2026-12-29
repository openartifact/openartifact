// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package publicurl

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

type prefixKey struct{}

// PrefixMiddleware serves a server published under a path prefix (BASE_URL
// https://host/artifacts, prefix "/artifacts" as PathPrefix returns it). With
// an empty prefix it returns next unchanged.
//
//   - A request whose path still carries the prefix (a proxy that forwards it
//     instead of stripping it) has it removed, so both proxy setups route alike.
//   - A registry request /v2/<prefix>/<repo>/... has the prefix segments
//     removed: a docker client always talks to /v2/ at the host root and keeps
//     the prefix as the leading part of the image name
//     (host/artifacts/repo/image). Not on a host DockerHostMiddleware mapped,
//     whose image names start at the root.
//   - The prefix is stored on the context for UIPrefix and CookiePath, so the
//     cookies the server sets are scoped to it and the browser never sends the
//     session to other applications on the same host.
//
// It does not wrap the ResponseWriter: handlers write to the server's writer
// directly, so optional interfaces (http.Flusher, http.Hijacker, io.ReaderFrom)
// behave as they do without a prefix.
func PrefixMiddleware(prefix string) func(http.Handler) http.Handler {
	prefix = strings.TrimRight(prefix, "/")

	return func(next http.Handler) http.Handler {
		if prefix == "" {
			return next
		}

		// The path is matched decoded; prefix is the escaped form BASE_URL holds.
		decoded, err := url.PathUnescape(prefix)
		if err != nil {
			decoded = prefix
		}

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(context.WithValue(r.Context(), prefixKey{}, prefix))

			_, mapped := MappedRepository(r.Context())

			switch p := r.URL.Path; {
			case mapped && strings.HasPrefix(p, "/v2/"):
				// Its image names start at the root, whatever the prefix.
			case strings.HasPrefix(p, "/v2"+decoded+"/"):
				r = withPath(r, "/v2", "/v2"+decoded, "/v2"+prefix)
			case p == decoded:
				r = withPath(r, "/", decoded, prefix)
			case strings.HasPrefix(p, decoded+"/"):
				r = withPath(r, "", decoded, prefix)
			}

			next.ServeHTTP(w, r)
		})
	}
}

// withPath returns a copy of r whose path is head followed by what follows
// match. RawPath is cut alike when it starts with rawMatch at a segment
// boundary; otherwise (an escaped slash or an escaped prefix) it is dropped,
// so the router and RBAC both read the decoded path.
func withPath(r *http.Request, head, match, rawMatch string) *http.Request {
	u := *r.URL
	u.Path = head + u.Path[len(match):]

	if raw := u.RawPath; raw != "" {
		if strings.HasPrefix(raw, rawMatch) && (len(raw) == len(rawMatch) || raw[len(rawMatch)] == '/') {
			u.RawPath = head + raw[len(rawMatch):]
		} else {
			u.RawPath = ""
		}
	}

	r2 := *r
	r2.URL = &u

	return &r2
}

// UIPrefix returns the path prefix PrefixMiddleware stored ("" when the
// server is published at the host root). Paths the server hands the browser
// (redirects into the web UI) start with it.
func UIPrefix(ctx context.Context) string {
	p, _ := ctx.Value(prefixKey{}).(string)

	return p
}

// CookiePath returns the Path attribute for the cookies the server sets for
// the whole site: the prefix PrefixMiddleware stored, "/" without one.
// Cookies scoped to a narrower path (the SAML request tracker, scoped to the
// ACS URL that already carries the prefix) do not use it.
func CookiePath(ctx context.Context) string {
	if p := UIPrefix(ctx); p != "" {
		return p
	}

	return "/"
}
