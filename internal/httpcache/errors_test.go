// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package httpcache

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNoStoreReadErrors(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		for _, status := range []int{
			http.StatusOK, http.StatusPartialContent, http.StatusNotModified,
			http.StatusTemporaryRedirect, http.StatusNotFound, http.StatusInternalServerError,
		} {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), method, "/repo", nil)
			h := NoStoreReadErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, ok := w.(http.Flusher); !ok {
					t.Error("response writer lost Flusher")
				}

				w.Header().Set("ETag", `"document"`)
				w.Header().Set("Last-Modified", "Thu, 01 Jan 2026 00:00:00 GMT")
				w.Header().Set("Cache-Control", "public, max-age=86400")
				w.Header().Set("Vary", "Authorization")
				w.WriteHeader(status)
			}))
			h.ServeHTTP(w, r)

			res := w.Result()
			if res.StatusCode != status || res.Header.Get("Vary") != "Authorization" {
				t.Errorf("%s %d: response = %+v", method, status, res)
			}

			if method != http.MethodPost && status >= http.StatusBadRequest {
				if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("ETag") != "" ||
					res.Header.Get("Last-Modified") != "" {
					t.Errorf("%s %d: retained error validators: %v", method, status, res.Header)
				}
			} else if res.Header.Get("Cache-Control") != "public, max-age=86400" || res.Header.Get("ETag") != `"document"` ||
				res.Header.Get("Last-Modified") == "" {
				t.Errorf("%s %d: changed successful response headers: %v", method, status, res.Header)
			}

			_ = res.Body.Close()
		}
	}
}
