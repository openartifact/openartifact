// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A CopyObject destination ETag describes the destination, not the source. S3
// makes it differ for a multipart source (the destination is single-part), so
// the promoter must verify the source instead of rejecting the copy.
func TestS3CopyStagingVerifiesSourceAfterCopy(t *testing.T) {
	const (
		sourceETag      = `"source-multipart-1"`
		destinationETag = `"destination-singlepart"`
	)

	tests := []struct {
		name        string
		destination string
		sourceNow   string
		postHead404 bool
		postHead500 bool
		wantAnyErr  bool
		wantErr     error
		wantHeads   int
		wantCopies  int
		wantDeleted bool
	}{
		{
			name:        "accepts a different destination ETag",
			destination: destinationETag,
			sourceNow:   sourceETag,
			wantHeads:   2,
			wantCopies:  1,
		},
		{
			name:        "discards the copy when the source changed",
			destination: destinationETag,
			sourceNow:   `"source-multipart-2"`,
			wantErr:     ErrStagingChanged,
			wantHeads:   2,
			wantCopies:  1,
			wantDeleted: true,
		},
		{
			name:        "accepts a matching destination ETag without re-reading",
			destination: sourceETag,
			sourceNow:   sourceETag,
			wantHeads:   1,
			wantCopies:  1,
		},
		{
			name:        "discards the copy when the source disappears",
			destination: destinationETag,
			postHead404: true,
			wantErr:     ErrStagingChanged,
			wantHeads:   2,
			wantCopies:  1,
			wantDeleted: true,
		},
		{
			name:        "removes the copy when the source cannot be re-read",
			destination: destinationETag,
			postHead500: true,
			wantAnyErr:  true,
			wantHeads:   4, // the SDK retries a 5xx twice
			wantCopies:  1,
			wantDeleted: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			heads := 0
			copies := 0
			deleted := false
			copySourceIfMatch := ""
			headIfMatch := ""

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodHead:
					heads++
					headIfMatch = r.Header.Get("If-Match")

					if tc.postHead500 && heads > 1 {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}

					if tc.postHead404 && heads > 1 {
						w.WriteHeader(http.StatusNotFound)
						return
					}

					etag := sourceETag
					if heads > 1 {
						etag = tc.sourceNow
					}

					w.Header().Set("ETag", etag)
					w.Header().Set("Content-Length", "16")
					w.WriteHeader(http.StatusOK)
				case http.MethodPut:
					copies++
					copySourceIfMatch = r.Header.Get("X-Amz-Copy-Source-If-Match")
					w.Header().Set("Content-Type", "application/xml")
					_, _ = fmt.Fprintf(
						w,
						`<?xml version="1.0"?><CopyObjectResult><ETag>%s</ETag><LastModified>2020-01-01T00:00:00.000Z</LastModified></CopyObjectResult>`,
						tc.destination,
					)
				case http.MethodDelete:
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
				}
			}))
			defer srv.Close()

			s, err := NewS3BlobStore(StorageConfig{
				Type: "s3", Endpoint: srv.URL, ForcePathStyle: true,
				Bucket: "test-bucket", Region: "us-east-1",
				AccessKey: "test", SecretKey: "test", SpoolPath: t.TempDir(),
			})
			if err != nil {
				t.Fatal(err)
			}

			err = s.copyStaging(context.Background(), "staging/upload", "blobs/destination", sourceETag, nil)
			checkCopyStagingErr(t, err, tc.wantErr, tc.wantAnyErr)

			if heads != tc.wantHeads || copies != tc.wantCopies {
				t.Errorf("requests: HEAD=%d CopyObject=%d, want HEAD=%d CopyObject=%d",
					heads, copies, tc.wantHeads, tc.wantCopies)
			}

			if copySourceIfMatch != sourceETag {
				t.Errorf("CopySourceIfMatch = %q, want %q", copySourceIfMatch, sourceETag)
			}

			if headIfMatch != sourceETag {
				t.Errorf("If-Match = %q, want %q", headIfMatch, sourceETag)
			}

			if deleted != tc.wantDeleted {
				t.Errorf("destination deleted = %v, want %v", deleted, tc.wantDeleted)
			}
		})
	}
}

func checkCopyStagingErr(t *testing.T, err, want error, wantAny bool) {
	t.Helper()

	if wantAny {
		if err == nil || errors.Is(err, ErrStagingChanged) {
			t.Fatalf("copyStaging error = %v, want a verification error", err)
		}

		return
	}

	if !errors.Is(err, want) {
		t.Fatalf("copyStaging error = %v, want %v", err, want)
	}
}

// PromoteUpload is the Docker path: it upgrades a completed upload whose
// multipart source ETag differs from the single-part destination ETag.
func TestS3PromoteUploadAcceptsMultipartSourceETag(t *testing.T) {
	const (
		sourceETag      = `"source-multipart-1"`
		destinationETag = `"destination-singlepart"`
	)

	sha := strings.Repeat("a", 64)
	id := uuid.NewString()
	copies := 0
	deleted := false
	copySourceIfMatch := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			if strings.Contains(r.URL.Path, "/blobs/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}

			w.Header().Set("ETag", sourceETag)
			w.Header().Set("Content-Length", "16")
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			copies++
			copySourceIfMatch = r.Header.Get("X-Amz-Copy-Source-If-Match")
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(
				w,
				`<?xml version="1.0"?><CopyObjectResult><ETag>%s</ETag><LastModified>2020-01-01T00:00:00.000Z</LastModified></CopyObjectResult>`,
				destinationETag,
			)
		case http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	s, err := NewS3BlobStore(StorageConfig{
		Type: "s3", Endpoint: srv.URL, ForcePathStyle: true,
		Bucket: "test-bucket", Region: "us-east-1",
		AccessKey: "test", SecretKey: "test", SpoolPath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.PromoteUpload(context.Background(), id, sha, sourceETag, map[string]string{"sha256": sha}); err != nil {
		t.Fatalf("PromoteUpload: %v", err)
	}

	if copies != 1 || deleted {
		t.Errorf("requests: CopyObject=%d deleted=%v, want CopyObject=1 deleted=false", copies, deleted)
	}

	if copySourceIfMatch != sourceETag {
		t.Errorf("CopySourceIfMatch = %q, want %q", copySourceIfMatch, sourceETag)
	}
}
