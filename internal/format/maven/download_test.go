// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/iotest"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

const (
	downloadSum  = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	downloadPath = "/repos/myrepo/com/example/a/1.0/a-1.0.jar"
)

// failingBlobStore delivers the first ok bytes of every blob, then fails.
type failingBlobStore struct {
	mavenMockBlobStore

	ok int
}

func (s *failingBlobStore) Get(_ context.Context, id string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(
		bytes.NewReader(s.blobs[id][:s.ok]),
		iotest.ErrReader(errors.New("storage connection lost")),
	)), nil
}

func newDownloadDB(size int) *mavenQuarantineDB {
	db := &mavenQuarantineDB{art: &models.MavenArtifact{
		ID: "a1", SHA256: downloadSum, BlobSizeBytes: int64(size), RepoPath: "com/example/a/1.0/a-1.0.jar",
	}}
	db.repo = &models.Repository{ID: "repo-1", Name: "myrepo", Format: "maven"}

	return db
}

// A blob store that fails in the middle of a download must not leave the client
// with a complete-looking response.
func TestHandleGet_StorageErrorMidDownloadReachesTheClient(t *testing.T) {
	const size, delivered = 1_000_000, 300_000

	store := &failingBlobStore{ok: delivered}
	store.blobs = map[string][]byte{downloadSum: make([]byte, size)}

	router := chi.NewRouter()
	NewHTTPHandler(formattest.NewLogger(t), newDownloadDB(size), store).RegisterRoutes(router, "/repos/{name}")

	srv := httptest.NewServer(router)
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+downloadPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.ContentLength != size {
		t.Errorf("Content-Length = %d, want %d", resp.ContentLength, size)
	}

	n, err := io.Copy(io.Discard, resp.Body)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("read %d of %d bytes, error = %v; want an unexpected EOF", n, size, err)
	}
}

func TestHandleGet_Range(t *testing.T) {
	content := []byte("0123456789")

	for _, tc := range []struct {
		name   string
		header map[string]string
		status int
		body   string
	}{
		{"whole file", nil, http.StatusOK, "0123456789"},
		{"resumed", map[string]string{"Range": "bytes=4-"}, http.StatusPartialContent, "456789"},
		{
			"resumed, same file",
			map[string]string{"Range": "bytes=4-", "If-Range": `"` + downloadSum + `"`},
			http.StatusPartialContent, "456789",
		},
		{
			"resumed, file changed",
			map[string]string{"Range": "bytes=4-", "If-Range": `"other"`},
			http.StatusOK, "0123456789",
		},
		{"outside the file", map[string]string{"Range": "bytes=10-"}, http.StatusRequestedRangeNotSatisfiable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			NewHTTPHandler(
				formattest.NewLogger(t),
				newDownloadDB(len(content)),
				&mavenMockBlobStore{blobs: map[string][]byte{downloadSum: content}},
			).
				RegisterRoutes(router, "/repos/{name}")

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, downloadPath, http.NoBody)
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}

			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}

			if tc.body != "" && (w.Body.String() != tc.body || w.Header().Get("Content-Length") != strconv.Itoa(len(tc.body))) {
				t.Errorf("body %q, Content-Length %q; want %q", w.Body.String(), w.Header().Get("Content-Length"), tc.body)
			}
		})
	}
}

// A row without a recorded size must not be served as an empty file.
func TestHandleGet_UnrecordedSizeAsksTheStore(t *testing.T) {
	content := []byte("0123456789")

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		router := chi.NewRouter()
		NewHTTPHandler(formattest.NewLogger(t), newDownloadDB(0), &mavenMockBlobStore{blobs: map[string][]byte{downloadSum: content}}).
			RegisterRoutes(router, "/repos/{name}")

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, downloadPath, http.NoBody))

		if w.Code != http.StatusOK || w.Header().Get("Content-Length") != "10" {
			t.Errorf("%s = %d, Content-Length %q, want 200 with 10", method, w.Code, w.Header().Get("Content-Length"))
		}

		if method == http.MethodGet && w.Body.String() != string(content) {
			t.Errorf("body = %q, want %q", w.Body.String(), content)
		}
	}
}
