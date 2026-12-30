// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package urlparams

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

// Vars returns all URL path parameters from a chi request context as a map.
// This is a drop-in replacement for mux.Vars(r). A value may still be
// percent-encoded; a handler that looks a file or version up uses Decoded.
func Vars(r *http.Request) map[string]string {
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return map[string]string{}
	}

	m := make(map[string]string, len(rctx.URLParams.Keys))

	for i, k := range rctx.URLParams.Keys {
		m[k] = rctx.URLParams.Values[i]
	}

	return m
}

// Decoded returns the path parameters of r with the escaping of the request
// path undone exactly once. chi matches on URL.RawPath when the request has one
// (its escaping differs from the canonical form of the decoded path, as the
// %2B many clients write for a '+' does), so the parameters are then still
// escaped; without it they come from the decoded URL.Path and are final, and
// decoding them again would turn an escaped "%" into an escape of its own.
// The repository name is left as routed.
//
// A decoded value can hold a "/" or "..": a caller that stores under it checks
// it with package pathseg. A malformed escape, which net/http refuses before
// any handler runs, is left as it is.
func Decoded(r *http.Request) map[string]string {
	vars := Vars(r)
	if r.URL.RawPath == "" {
		return vars
	}

	for key, val := range vars {
		if key == "name" {
			continue
		}

		if dec, err := url.PathUnescape(val); err == nil {
			vars[key] = dec
		}
	}

	return vars
}
