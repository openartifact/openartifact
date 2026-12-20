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

// nixSidecarDB runs around (once) in place of the first write of a NAR
// expectation; around calls write to let the write through.
type nixSidecarDB struct {
	*memDB

	around func(write func() error) error
}

func (d *nixSidecarDB) UpsertProxyCacheEntry(ctx context.Context, e *models.ProxyCacheEntry) error {
	write := func() error { return d.memDB.UpsertProxyCacheEntry(ctx, e) }

	if around := d.around; around != nil && strings.HasPrefix(e.CacheKey, nixSidecarKey("")) {
		d.around = nil
		return around(write)
	}

	return write()
}

// A client that gets a narinfo asks for its NAR next, which the proxy refuses
// without the recorded expectation. An upstream change that drops either write
// must therefore fail the narinfo request.
func TestNix_UpstreamChangeDuringANarinfoFetchFailsTheRequest(t *testing.T) {
	for name, changeFirst := range map[string]bool{
		"before the expectation is written": true,
		"after the expectation is written":  false,
	} {
		t.Run(name, func(t *testing.T) {
			f, _, nar, narPath := nixZstdFixture(t)
			before, after := *f.repo, *f.repo
			after.UpstreamUsername = "svc"

			f.svc.db = &nixSidecarDB{memDB: f.db, around: func(write func() error) error {
				if changeFirst {
					f.db.changeUpstream(&after)
					return write()
				}

				err := write()
				f.db.changeUpstream(&after)

				return err
			}}

			if w := f.doRepo(&before, nixTestNarinfo); w.Code != http.StatusBadGateway {
				t.Errorf("narinfo whose NAR would be refused: status %d, want 502", w.Code)
			}

			if w := f.doRepo(&after, nixTestNarinfo); w.Code != http.StatusOK {
				t.Fatalf("narinfo after the change: status %d, want 200", w.Code)
			}

			if w := f.doRepo(&after, narPath); w.Code != http.StatusOK || w.Body.String() != string(nar) {
				t.Errorf("NAR after the change: status %d body %q", w.Code, w.Body)
			}
		})
	}
}

// A fetch that cannot record the expectation caches no narinfo, and leaves one
// alone that a request to the new upstream cached meanwhile.
func TestNix_FailedExpectationWrite(t *testing.T) {
	t.Run("caches no narinfo", func(t *testing.T) {
		f := nixZstdProxy(t)
		f.svc.db = &nixSidecarDB{memDB: f.db, around: func(func() error) error { return errNixSidecarWrite }}

		if w := f.do(http.MethodGet, nixTestNarinfo); w.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", w.Code)
		}

		if e := f.db.entry(f.repo.ID, nixTestNarinfo); e != nil {
			t.Errorf("narinfo was cached without its expectation: %+v", e)
		}
	})

	t.Run("keeps the narinfo of the new upstream", func(t *testing.T) {
		f := nixZstdProxy(t)
		before, after := *f.repo, *f.repo
		after.UpstreamUsername = "svc"

		f.svc.db = &nixSidecarDB{memDB: f.db, around: func(func() error) error {
			f.db.changeUpstream(&after)

			if w := f.doRepo(&after, nixTestNarinfo); w.Code != http.StatusOK {
				t.Errorf("narinfo from the new upstream: status %d, want 200", w.Code)
			}

			return errNixSidecarWrite
		}}

		if w := f.doRepo(&before, nixTestNarinfo); w.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", w.Code)
		}

		if f.db.entry(f.repo.ID, nixTestNarinfo) == nil {
			t.Error("the failed fetch from the former upstream removed the new upstream's narinfo")
		}
	})
}
