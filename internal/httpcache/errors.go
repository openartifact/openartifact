// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package httpcache

import (
	"net/http"

	"github.com/felixge/httpsnoop"
)

// NoStoreReadErrors prevents metadata validators, prepared before reading or
// rendering a document, from describing an error response. Apply it on hosted
// repository routes after dispatch. Successful, partial and conditional
// responses keep their cache policy and the underlying writer's interfaces.
func NoStoreReadErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)

			return
		}

		wrapped := httpsnoop.Wrap(w, httpsnoop.Hooks{
			WriteHeader: func(write httpsnoop.WriteHeaderFunc) httpsnoop.WriteHeaderFunc {
				return func(status int) {
					if status >= http.StatusBadRequest {
						h := w.Header()
						h.Del("ETag")
						h.Del("Last-Modified")
						h.Set("Cache-Control", "no-store")
					}

					write(status)
				}
			},
		})

		next.ServeHTTP(wrapped, r)
	})
}
