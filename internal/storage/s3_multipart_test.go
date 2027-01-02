// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// fakeS3Copy answers the requests of one promotion and records them. Nothing but
// a completed upload or a PUT makes an object visible at the blob key.
type fakeS3Copy struct {
	size   int64
	before string // ETag of the source when the copy starts
	after  string // ETag of the source afterwards, whatever the condition asks for
	part   string // ETag of every copied part
	reread int    // status of every read of the source after the first HEAD; 0 = 200

	heads, gets, parts, completed, aborted, deleted int
	stored                                          [][]byte // bodies put at the blob key
	conditions                                      []string // of every read of the source
}

func (f *fakeS3Copy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	w.Header().Set("Content-Type", "application/xml")

	switch {
	case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/blobs/"):
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodHead:
		f.heads++
		f.read(w, r, f.heads == 1)
	case r.Method == http.MethodGet:
		f.gets++
		f.read(w, r, false)
	case r.Method == http.MethodPost && q.Has("uploads"):
		_, _ = fmt.Fprint(w, `<InitiateMultipartUploadResult><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPut && q.Has("partNumber"):
		f.parts++
		f.conditions = append(f.conditions, r.Header.Get("X-Amz-Copy-Source-If-Match"))
		_, _ = fmt.Fprintf(w, `<CopyPartResult><ETag>%s</ETag></CopyPartResult>`, f.part)
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.stored = append(f.stored, body)
	case r.Method == http.MethodPost && q.Has("uploadId"):
		f.completed++
		_, _ = fmt.Fprint(w, `<CompleteMultipartUploadResult><ETag>"done-1"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		f.aborted++

		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		f.deleted++

		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected request", http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3Copy) content() []byte { return bytes.Repeat([]byte("x"), int(f.size)) }

// read answers a HEAD or GET of the source.
func (f *fakeS3Copy) read(w http.ResponseWriter, r *http.Request, first bool) {
	f.conditions = append(f.conditions, r.Header.Get("If-Match"))

	etag := f.before
	if !first {
		etag = f.after

		if f.reread != 0 {
			w.WriteHeader(f.reread)
			return
		}
	}

	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Length", strconv.FormatInt(f.size, 10))

	if r.Method == http.MethodGet {
		_, _ = w.Write(f.content())
	}
}

// checkPublished checks what became of the blob key after a promotion: one object
// when it succeeded, nothing when it failed, and never a delete.
func (f *fakeS3Copy) checkPublished(t *testing.T, promoted, inParts bool) {
	t.Helper()

	var wantStored [][]byte

	wantCompleted, wantAborted := 0, 0

	switch {
	case !inParts && promoted:
		wantStored = [][]byte{f.content()}
	case inParts && promoted:
		wantCompleted = 1
	case inParts:
		wantAborted = 1
	}

	if f.completed != wantCompleted || f.aborted != wantAborted || f.deleted != 0 {
		t.Errorf("completed %d, aborted %d, deleted %d; want %d, %d, 0", f.completed, f.aborted, f.deleted, wantCompleted, wantAborted)
	}

	if !slices.EqualFunc(f.stored, wantStored, bytes.Equal) {
		t.Errorf("%d objects stored, want %d with the content of the source", len(f.stored), len(wantStored))
	}
}

// The blob a promotion writes may already be recorded by another upload of the
// same content. Nothing may become visible there unless it is known to be a copy
// of the verified object, and nothing may be deleted there.
func TestS3PromotePublishesOnlyTheVerifiedObject(t *testing.T) {
	const (
		version = `"verified-2"`
		large   = MinPartSize + 1
	)

	for _, tc := range []struct {
		name      string
		srv       fakeS3Copy
		partSize  int64
		wantErr   error
		wantAny   bool // some other error
		wantHeads int
		wantGets  int
		wantParts int
	}{
		{
			name: "uploaded in parts", srv: fakeS3Copy{size: large, after: version, part: `"md5"`},
			wantHeads: 2, wantParts: 1,
		},
		{
			name: "the part is the verified object", srv: fakeS3Copy{size: large, after: `"not asked"`, part: version},
			wantHeads: 1, wantParts: 1,
		},
		{
			name: "copied in parts", srv: fakeS3Copy{size: large, after: version, part: version}, partSize: MinPartSize,
			wantHeads: 2, wantParts: 2,
		},
		{
			name: "changed while it was copied", srv: fakeS3Copy{size: large, after: `"other"`, part: `"md5"`},
			wantErr: ErrStagingChanged, wantHeads: 2, wantParts: 1,
		},
		{
			name: "gone while it was copied", srv: fakeS3Copy{size: large, reread: http.StatusNotFound, part: `"md5"`},
			wantErr: ErrStagingChanged, wantHeads: 2, wantParts: 1,
		},
		{
			name: "cannot be read again", srv: fakeS3Copy{size: large, reread: http.StatusForbidden, part: `"md5"`},
			wantAny: true, wantHeads: 2, wantParts: 1,
		},
		{name: "small", srv: fakeS3Copy{size: MinPartSize, after: version}, wantHeads: 1, wantGets: 1},
		{name: "empty", srv: fakeS3Copy{size: 0, after: version}, wantHeads: 1, wantGets: 1},
		{
			name: "small, changed meanwhile", srv: fakeS3Copy{size: 16, after: `"other"`},
			wantErr: ErrStagingChanged, wantHeads: 1, wantGets: 1,
		},
		{
			name: "small, gone meanwhile", srv: fakeS3Copy{size: 16, reread: http.StatusNotFound},
			wantErr: ErrStagingNotFound, wantHeads: 1, wantGets: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &tc.srv
			f.before = version

			var mu sync.Mutex // parts are copied concurrently

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()

				f.ServeHTTP(w, r)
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

			s.copyPartSize = tc.partSize
			sha := strings.Repeat("a", 64)

			err = s.PromoteUpload(t.Context(), uuid.NewString(), sha, version, map[string]string{"sha256": sha})

			switch {
			case tc.wantAny:
				if err == nil || errors.Is(err, ErrStagingChanged) {
					t.Errorf("err = %v, want another error than ErrStagingChanged", err)
				}
			case !errors.Is(err, tc.wantErr):
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}

			mu.Lock()
			defer mu.Unlock()

			f.checkPublished(t, err == nil, tc.wantParts > 0)

			if f.heads != tc.wantHeads || f.gets != tc.wantGets || f.parts != tc.wantParts {
				t.Errorf("HEAD %d, GET %d, parts %d; want %d, %d, %d",
					f.heads, f.gets, f.parts, tc.wantHeads, tc.wantGets, tc.wantParts)
			}

			for _, c := range f.conditions {
				if c != version {
					t.Errorf("the source was read on the condition %q, want %q", c, version)
				}
			}
		})
	}
}
