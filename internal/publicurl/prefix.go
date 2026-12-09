// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package publicurl

import (
	"context"
	"io"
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
//     (host/artifacts/repo/image).
//   - Cookies the server sets for "/" are scoped to the prefix, so the browser
//     never sends the session to other applications on the same host.
//   - The prefix is stored on the context for UIPrefix.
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

			switch p := r.URL.Path; {
			case strings.HasPrefix(p, "/v2"+decoded+"/"):
				r = withPath(r, "/v2", "/v2"+decoded, "/v2"+prefix)
			case p == decoded:
				r = withPath(r, "/", decoded, prefix)
			case strings.HasPrefix(p, decoded+"/"):
				r = withPath(r, "", decoded, prefix)
			}

			cw := &cookieScope{ResponseWriter: w, path: prefix}
			next.ServeHTTP(cw, r)
			// A handler that wrote nothing leaves the header to the server.
			cw.scope()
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

// cookieScope rewrites "Path=/" of the cookies a handler sets to the prefix
// before the header is written.
type cookieScope struct {
	http.ResponseWriter

	path    string
	written bool
}

func (c *cookieScope) scope() {
	if c.written {
		return
	}

	c.written = true

	h := c.Header()
	for i, v := range h["Set-Cookie"] {
		h["Set-Cookie"][i] = scopeCookie(v, c.path)
	}
}

func (c *cookieScope) WriteHeader(code int) {
	c.scope()
	c.ResponseWriter.WriteHeader(code)
}

func (c *cookieScope) Write(b []byte) (int, error) {
	c.scope()

	return c.ResponseWriter.Write(b)
}

func (c *cookieScope) Flush() {
	c.scope()

	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ReadFrom keeps the underlying writer's sendfile path for large downloads.
func (c *cookieScope) ReadFrom(src io.Reader) (int64, error) {
	c.scope()

	if rf, ok := c.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}

	return io.Copy(c.ResponseWriter, src)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (c *cookieScope) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// scopeCookie replaces a "Path=/" attribute of a Set-Cookie value with path.
// Any other path (the SAML library scopes its cookie to the ACS URL, which
// already carries the prefix) is left alone.
func scopeCookie(v, path string) string {
	parts := strings.Split(v, ";")
	for i, p := range parts {
		name, val, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.EqualFold(name, "Path") && val == "/" {
			parts[i] = " Path=" + path
		}
	}

	return strings.Join(parts, ";")
}
