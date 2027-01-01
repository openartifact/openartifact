// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// Google Cloud Storage decompresses an object with Content-Encoding gzip on
// the way out and names the stored encoding in a header; its answer to a HEAD
// then has no Content-Length.
func TestS3StagingRefusesADecompressedObject(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, encoding string
		refused        bool
	}{
		{"no header", "", false},
		{"identity", "identity", false},
		{"gzip", "gzip", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.encoding != "" {
					w.Header().Set("X-Goog-Stored-Content-Encoding", tc.encoding)
				}

				w.Header().Set("ETag", `"v1"`)

				if r.Method == http.MethodHead {
					// Without a body net/http adds no Content-Length of its own.
					if !tc.refused {
						w.Header().Set("Content-Length", "7")
					}

					return
				}

				_, _ = io.WriteString(w, "content")
			}))
			t.Cleanup(srv.Close)

			s, err := NewS3BlobStore(StorageConfig{
				Endpoint: srv.URL, Bucket: "b", Region: "auto", AccessKey: "k", SecretKey: "s", ForcePathStyle: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			id := uuid.NewString()

			_, statErr := s.StatStaging(t.Context(), id)

			rc, openErr := s.OpenStaging(t.Context(), id, `"v1"`)
			if openErr == nil {
				_ = rc.Close()
			}

			for op, err := range map[string]error{"stat": statErr, "open": openErr} {
				if tc.refused != errors.Is(err, ErrStagingChanged) || (!tc.refused && err != nil) {
					t.Errorf("%s: err = %v, want refused = %v", op, err, tc.refused)
				}
			}
		})
	}
}
