// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/openartifact/openartifact/internal/storage"
)

// downStore cannot answer a Get while down, as an object store that times out:
// the blobs are fine.
type downStore struct {
	storage.BlobStore

	down atomic.Bool
}

func (s *downStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	if s.down.Load() {
		return nil, fmt.Errorf("get %s: %w", id, context.DeadlineExceeded)
	}

	return s.BlobStore.Get(ctx, id)
}

// takeDown wraps the blob store of svc and takes it down.
func takeDown(svc *Service) *downStore {
	store := &downStore{BlobStore: svc.blobStore}
	store.down.Store(true)
	svc.blobStore = store

	return store
}

// A blob store that is down for a moment costs no cached file: the request
// fails with 503 without contacting the upstream, and the next one is served
// from the cache although the upstream lost the file.
func TestServe_StorageErrorKeepsTheCachedFile(t *testing.T) {
	type tcase struct {
		name string
		get  string // the request
		key  string // the cache entry it reads
		new  func(t *testing.T) (*fixture, func())
	}

	var cases []tcase

	for _, retain := range []bool{false, true} {
		cases = append(cases, tcase{fmt.Sprintf("raw, retained %v", retain), "a.bin", "a.bin", func(t *testing.T) (*fixture, func()) {
			t.Helper()

			up := &modalUpstream{}
			up.set(okBody("bytes"))

			f := newFixture(t, up.ServeHTTP)
			f.repo.Format, f.repo.RetainCachedFiles = "raw", retain

			return f, func() { up.set(http.NotFound) }
		}})
	}

	for _, mc := range metadataCases() {
		if mc.format == "nuget" {
			continue // the parsed service index is held in memory
		}

		cases = append(cases, tcase{mc.name, mc.get, mc.key, func(t *testing.T) (*fixture, func()) {
			t.Helper()

			f, up := newModalFixture(t, mc)

			return f, func() { up.set(http.NotFound) }
		}})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, lose := tc.new(t)

			if w := f.do(http.MethodGet, tc.get); w.Code != http.StatusOK {
				t.Fatalf("priming = %d", w.Code)
			}

			f.svc.forgetRenderings()
			lose()

			hits, store := f.hits.Load(), takeDown(f.svc)

			w := f.do(http.MethodGet, tc.get)
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || w.Header().Get("ETag") != "" {
				t.Errorf("storage down = %d %v, want 503 with Retry-After and no validator", w.Code, w.Header())
			}

			if e := f.db.entry(f.repo.ID, tc.key); e == nil || e.StatusCode != http.StatusOK || e.BlobKey == "" {
				t.Errorf("cache entry = %+v, want it kept", e)
			}

			store.down.Store(false)

			if w := f.do(http.MethodGet, tc.get); w.Code != http.StatusOK {
				t.Errorf("storage back = %d, want the cached file", w.Code)
			}

			if got := f.hits.Load(); got != hits {
				t.Errorf("%d upstream requests for a cached file", got-hits)
			}
		})
	}
}

// The repodata of a conda channel is read to verify a package.
func TestConda_StorageErrorKeepsTheRepodata(t *testing.T) {
	const key = "linux-64/repodata.json.zst"

	for name, minAge := range map[string]int{"package lookup": 0, "filtered repodata": 24} {
		t.Run(name, func(t *testing.T) {
			f, up := condaFixture(t)
			f.repo.MinAgeHours = minAge

			get := key
			if minAge == 0 {
				get = "linux-64/" + condaPkg
			}

			if w := f.do(http.MethodGet, key); w.Code != http.StatusOK {
				t.Fatalf("priming = %d", w.Code)
			}

			f.svc.forgetRenderings()

			store := takeDown(f.svc)

			if w := f.do(http.MethodGet, get); w.Code != http.StatusServiceUnavailable {
				t.Errorf("storage down = %d, want 503", w.Code)
			}

			if f.db.entry(f.repo.ID, key) == nil {
				t.Error("the repodata was dropped from the cache")
			}

			store.down.Store(false)

			if w := f.do(http.MethodGet, get); w.Code != http.StatusOK || up.hitsOf(key) != 1 {
				t.Errorf("storage back = %d with %d repodata fetches, want 200 with 1", w.Code, up.hitsOf(key))
			}
		})
	}
}

func TestOCI_StorageErrorKeepsTheCachedBlob(t *testing.T) {
	f := newOCIFixture(t)
	f.reg.addManifest("library/alpine", "3.20", alpineManifest)
	layer := f.reg.addBlob("library/alpine", "layer-bytes")

	paths := []string{"hub/library/alpine/manifests/3.20", "hub/library/alpine/blobs/" + layer}
	for _, p := range paths {
		if w := f.do(http.MethodGet, p); w.Code != http.StatusOK {
			t.Fatalf("priming %s = %d", p, w.Code)
		}
	}

	store, entries := takeDown(f.svc), len(f.db.entries)

	for _, p := range paths {
		w := f.do(http.MethodGet, p)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || ociErrorCode(t, w) != "UNAVAILABLE" {
			t.Errorf("storage down: %s = %d %q, want 503", p, w.Code, w.Body.String())
		}
	}

	if len(f.db.entries) != entries {
		t.Errorf("%d cache entries left of %d", len(f.db.entries), entries)
	}

	store.down.Store(false)
	f.reg.set(func() { f.reg.status = http.StatusNotFound })

	for _, p := range paths {
		if w := f.do(http.MethodGet, p); w.Code != http.StatusOK {
			t.Errorf("storage back: %s = %d, want the cached copy", p, w.Code)
		}
	}
}

func TestOpen_StorageErrorKeepsTheCachedFile(t *testing.T) {
	f := newFixture(t, okBody("body"))
	f.do(http.MethodGet, "a/b.xml")
	takeDown(f.svc)

	if _, err := f.svc.Open(t.Context(), f.repo, "a/b.xml"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want a storage failure", err)
	}

	if f.db.entry(f.repo.ID, "a/b.xml") == nil || f.hits.Load() != 1 {
		t.Errorf("cached file dropped or fetched again (%d upstream requests)", f.hits.Load())
	}
}

// goneStore fails like a store whose request was cancelled by the client.
type goneStore struct {
	storage.BlobStore

	cancel context.CancelFunc
}

func (s *goneStore) Get(ctx context.Context, _ string) (io.ReadCloser, error) {
	s.cancel()

	return nil, ctx.Err()
}

func TestServe_ClientGoneDuringTheStorageReadKeepsTheCachedFile(t *testing.T) {
	f := newFixture(t, okBody("jar"))
	f.do(http.MethodGet, "a.jar")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	f.svc.blobStore = &goneStore{BlobStore: f.svc.blobStore, cancel: cancel}

	w := httptest.NewRecorder()
	f.svc.Serve(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody), f.repo, "a.jar")

	if w.Code >= http.StatusInternalServerError {
		t.Errorf("status = %d for a client that went away", w.Code)
	}

	if f.db.entry(f.repo.ID, "a.jar") == nil || f.hits.Load() != 1 {
		t.Errorf("cached file dropped or fetched again (%d upstream requests)", f.hits.Load())
	}
}
