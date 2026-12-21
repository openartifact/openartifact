// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

const nixTestNarinfo = nixTestHash + ".narinfo"

var errNixSidecarWrite = errors.New("sidecar write failed")

// nixWritesDB calls onWrite in place of the next cache writes of a Nix fetch
// (a narinfo and the expectation of its NAR), until done; n counts them from 1
// and write lets the write through.
type nixWritesDB struct {
	*memDB

	n       int
	done    bool
	onWrite func(n int, e *models.ProxyCacheEntry, write func() error) error
}

func (d *nixWritesDB) UpsertProxyCacheEntry(ctx context.Context, e *models.ProxyCacheEntry) error {
	write := func() error { return d.memDB.UpsertProxyCacheEntry(ctx, e) }

	if d.done {
		return write()
	}

	d.n++

	return d.onWrite(d.n, e, write)
}

// A client that gets a narinfo asks for its NAR next, which the proxy refuses
// without the recorded expectation. Whenever the upstream changes during the
// narinfo fetch, the request fails or the NAR can be had, and a narinfo that
// stays cached has its expectation.
func TestNix_UpstreamChangeDuringANarinfoFetch(t *testing.T) {
	former := func(f *fixture) *models.Repository { r := *f.repo; return &r }
	other := func(f *fixture) *models.Repository { r := *f.repo; r.UpstreamUsername = "svc"; return &r }

	type change func(*fixture) *models.Repository

	for name, tc := range map[string]struct {
		before map[int][]change // upstream changes made before the nth write
		want   int
		now    change // the upstream in the end
	}{
		"changed before both writes":           {map[int][]change{1: {other}}, http.StatusBadGateway, other},
		"changed between the writes":           {map[int][]change{2: {other}}, http.StatusBadGateway, other},
		"changed and back between the writes":  {map[int][]change{2: {other, former}}, http.StatusOK, former},
		"changed, and back between the writes": {map[int][]change{1: {other}, 2: {former}}, http.StatusOK, former},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, nar, narPath := nixZstdFixture(t)

			db := &nixWritesDB{memDB: f.db}
			db.onWrite = func(n int, _ *models.ProxyCacheEntry, write func() error) error {
				for _, c := range tc.before[n] {
					f.db.changeUpstream(c(f))
				}

				return write()
			}
			f.svc.db = db

			if w := f.doRepo(former(f), nixTestNarinfo); w.Code != tc.want {
				t.Errorf("narinfo during the change: status %d, want %d", w.Code, tc.want)
			}

			db.done = true

			if tc.want != http.StatusOK {
				if w := f.doRepo(tc.now(f), nixTestNarinfo); w.Code != http.StatusOK {
					t.Fatalf("narinfo after the change: status %d, want 200", w.Code)
				}
			}

			if w := f.doRepo(tc.now(f), narPath); w.Code != http.StatusOK || w.Body.String() != string(nar) {
				t.Errorf("NAR of a served narinfo: status %d body %q", w.Code, w.Body)
			}

			if f.db.entry(f.repo.ID, nixTestNarinfo) != nil && f.db.entry(f.repo.ID, nixSidecarKey(narPath)) == nil {
				t.Error("the narinfo is cached without its expectation")
			}
		})
	}
}

// A fetch that cannot record the expectation caches no narinfo, and leaves one
// alone that a request to the new upstream cached meanwhile.
func TestNix_FailedExpectationWrite(t *testing.T) {
	t.Run("caches no narinfo", func(t *testing.T) {
		f := nixZstdProxy(t)
		f.svc.db = failNixSidecar(f, func() {})

		if w := f.do(http.MethodGet, nixTestNarinfo); w.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", w.Code)
		}

		if e := f.db.entry(f.repo.ID, nixTestNarinfo); e != nil {
			t.Errorf("narinfo was cached without its expectation: %+v", e)
		}
	})

	// The time limit of the fetch can be what fails the write.
	t.Run("caches no narinfo when the fetch ran out of time", func(t *testing.T) {
		f := nixZstdProxy(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.svc.db = failNixSidecar(f, cancel)

		if _, err := f.svc.fetchNarinfo(ctx, f.repo, nixTestNarinfo, f.upstream.URL+"/"+nixTestNarinfo); !errors.Is(err, errInternal) {
			t.Errorf("error %v, want errInternal", err)
		}

		if e := f.db.entry(f.repo.ID, nixTestNarinfo); e != nil {
			t.Errorf("narinfo was cached without its expectation: %+v", e)
		}
	})

	t.Run("keeps the narinfo of the new upstream", func(t *testing.T) {
		f := nixZstdProxy(t)
		before, after := *f.repo, *f.repo
		after.UpstreamUsername = "svc"

		f.svc.db = failNixSidecar(f, func() {
			f.db.changeUpstream(&after)

			if w := f.doRepo(&after, nixTestNarinfo); w.Code != http.StatusOK {
				t.Errorf("narinfo from the new upstream: status %d, want 200", w.Code)
			}
		})

		if w := f.doRepo(&before, nixTestNarinfo); w.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", w.Code)
		}

		if f.db.entry(f.repo.ID, nixTestNarinfo) == nil {
			t.Error("the failed fetch from the former upstream removed the new upstream's narinfo")
		}
	})
}

// failNixSidecar is the database of f failing the next write of an expectation,
// after it ran meanwhile.
func failNixSidecar(f *fixture, meanwhile func()) *nixWritesDB {
	db := &nixWritesDB{memDB: f.db}
	db.onWrite = func(_ int, e *models.ProxyCacheEntry, write func() error) error {
		if !strings.HasPrefix(e.CacheKey, nixSidecarPrefix) {
			return write()
		}

		db.done = true

		meanwhile()

		return errNixSidecarWrite
	}

	return db
}
