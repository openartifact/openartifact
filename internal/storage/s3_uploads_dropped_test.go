// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

// A backend may reject a part of a finished multipart upload without reading
// it and close the connection (Garage does), so that the client sees a broken
// pipe instead of NoSuchUpload. Completing an upload again has to give the
// finished object all the same.
func TestS3CompleteUploadWhenThePartConnectionDrops(t *testing.T) {
	const (
		partBytes = 16 << 20
		tailBytes = 4 << 20
		etag      = `"finished-2"`
	)

	for _, tc := range []struct {
		name                   string
		uploadExists, finished bool
		want                   StagedObject
		dataLost, sendError    bool
	}{
		{name: "finished", finished: true, want: StagedObject{Size: partBytes + tailBytes, Version: etag}},
		{name: "aborted", dataLost: true},
		{name: "still open", uploadExists: true, sendError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPut && r.URL.Query().Has("partNumber"):
					dropConnection(t, w)
				case r.Method == http.MethodGet && r.URL.Query().Has("uploadId"):
					w.Header().Set("Content-Type", "application/xml")

					if tc.uploadExists {
						_, _ = io.WriteString(w, `<ListPartsResult><IsTruncated>false</IsTruncated></ListPartsResult>`)
						return
					}

					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `<Error><Code>NoSuchUpload</Code><Message>gone</Message></Error>`)
				case r.Method == http.MethodGet:
					w.Header().Set("Content-Length", strconv.Itoa(tailBytes))

					_, _ = w.Write(make([]byte, tailBytes))
				case r.Method == http.MethodHead && tc.finished:
					w.Header().Set("ETag", etag)
					w.Header().Set("Content-Length", strconv.Itoa(partBytes+tailBytes))
				default:
					w.WriteHeader(http.StatusNotFound)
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

			opts := s.client.Options()
			opts.Retryer = aws.NopRetryer{}
			s.client = s3.New(opts)

			at := UploadPosition{
				Offset: partBytes + tailBytes,
				State:  s3UploadState{U: "upload", P: 1, B: partBytes}.String(),
			}

			obj, err := s.CompleteUpload(t.Context(), uuid.NewString(), at)
			if obj != tc.want {
				t.Errorf("CompleteUpload = %+v, want %+v", obj, tc.want)
			}

			if (err != nil) != (tc.dataLost || tc.sendError) || errors.Is(err, ErrUploadDataLost) != tc.dataLost {
				t.Errorf("CompleteUpload error = %v, want data lost %v, send error %v", err, tc.dataLost, tc.sendError)
			}

			if tc.sendError && !strings.Contains(err.Error(), "upload part 2") {
				t.Errorf("CompleteUpload error = %v, want the failure of the part", err)
			}
		})
	}
}

// dropConnection resets the connection of a request whose body was not read.
func dropConnection(t *testing.T, w http.ResponseWriter) {
	t.Helper()

	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}

	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}

	_ = conn.Close()
}
