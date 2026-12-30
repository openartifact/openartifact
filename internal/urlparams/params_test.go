// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package urlparams

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The escaping of the request path is undone exactly once, whichever valid way
// the client escaped it.
func TestDecoded(t *testing.T) {
	for target, want := range map[string]string{
		"/r/g++.txt":                        "g++.txt",
		"/r/g%2B%2B.txt":                    "g++.txt",
		"/r/my%20file%20(1).txt":            "my file (1).txt",
		"/r/my%20file%20%281%29.txt":        "my file (1).txt",
		"/r/100%25.txt":                     "100%.txt",
		"/r/100%252B.txt":                   "100%2B.txt",
		"/r/a%252Bb%2B.txt":                 "a%2Bb+.txt",
		"/r/%ED%95%9C%EA%B8%80%20(1).txt":   "한글 (1).txt",
		"/r/dir/sub%2Bdir/1.0%2B2/f.tar.gz": "dir/sub+dir/1.0+2/f.tar.gz",
	} {
		t.Run(target, func(t *testing.T) {
			var got string

			router := chi.NewRouter()
			router.Get("/{name}/*", func(_ http.ResponseWriter, r *http.Request) { got = Decoded(r)["*"] })
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))

			if got != want {
				t.Errorf("decoded %q, want %q", got, want)
			}
		})
	}
}
