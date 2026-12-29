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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// inUse is the number of slots held.
func (f *fetchSlots) inUse() int { return len(f.total) }

// busyFixture is a maven proxy whose upstream has as many downloads in flight
// as one repository may run, none of which finishes before the test ends. Every
// path without "slow" is answered at once. seed is requested before they start.
func busyFixture(t *testing.T, seed string) *fixture {
	t.Helper()

	arrived, done := make(chan struct{}, DefaultMaxConcurrentFetches), make(chan struct{})

	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "slow") {
			arrived <- struct{}{}

			<-done
		}

		_, _ = io.WriteString(w, "body")
	})

	var wg sync.WaitGroup

	t.Cleanup(func() {
		close(done)
		wg.Wait()
	})

	if w := f.do(http.MethodGet, seed); w.Code != http.StatusOK {
		t.Fatalf("seed: status %d", w.Code)
	}

	for i := range DefaultMaxConcurrentFetches {
		wg.Go(func() { f.do(http.MethodGet, fmt.Sprintf("g/slow/%d/slow-%d.jar", i, i)) })
	}

	for range DefaultMaxConcurrentFetches / 2 {
		<-arrived
	}

	return f
}

// answer serves path of repo and fails the test when that takes too long.
func answer(t *testing.T, f *fixture, repo *models.Repository, path string) *httptest.ResponseRecorder {
	t.Helper()

	got := make(chan *httptest.ResponseRecorder, 1)

	go func() {
		w := httptest.NewRecorder()
		f.svc.Serve(w, httptest.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, "/"+path, nil), repo, path)
		got <- w
	}()

	select {
	case w := <-got:
		return w
	case <-time.After(5 * time.Second):
		t.Fatalf("no answer for %s of %s while the downloads run", path, repo.Name)
		return nil
	}
}

func TestSlowDownloadsLeaveSlotsToOthers(t *testing.T) {
	f := busyFixture(t, "g/a/0.9/a-0.9.jar")

	other := *f.repo
	other.ID, other.Name = "repo-2", "other"

	for name, tc := range map[string]struct {
		repo *models.Repository
		path string
	}{
		"file of another repository":     {&other, "g/a/1.0/a-1.0.jar"},
		"metadata of another repository": {&other, "g/a/maven-metadata.xml"},
		"metadata of the same one":       {f.repo, "g/b/maven-metadata.xml"},
	} {
		t.Run(name, func(t *testing.T) {
			if w := answer(t, f, tc.repo, tc.path); w.Code != http.StatusOK || w.Body.String() != "body" {
				t.Errorf("status %d body %q", w.Code, w.Body.String())
			}
		})
	}
}

// With no slot free, an expired copy within max_stale_seconds is served after a
// short wait instead of after the downloads.
func TestStaleCopyIsServedWhenNoSlotIsFree(t *testing.T) {
	const path = "g/a/1.0-SNAPSHOT/a-1.0-SNAPSHOT.jar"

	f := busyFixture(t, path)

	repo := *f.repo
	repo.MaxStaleSeconds = 3600

	f.db.mu.Lock()
	for _, e := range f.db.entries {
		if e.CacheKey == path {
			e.ExpiresAt = time.Now().Add(-time.Minute)
		}
	}
	f.db.mu.Unlock()

	w := answer(t, f, &repo, path)
	if w.Code != http.StatusOK || w.Header().Get("Warning") != staleWarning {
		t.Errorf("status %d Warning %q, want the stale copy", w.Code, w.Header().Get("Warning"))
	}
}

func TestFetchSlots(t *testing.T) {
	s := newFetchSlots(3, 2)
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		t.Cleanup(cancel)

		return ctx
	}

	take := func(repo string) func() {
		t.Helper()

		release, err := s.acquire(short(), repo)
		if err != nil {
			t.Fatalf("no slot for %s: %v", repo, err)
		}

		return release
	}

	a1, a2 := take("a"), take("a")

	if _, err := s.acquire(short(), "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a third slot for a = %v, want the share to be used up", err)
	}

	b1 := take("b")

	if _, err := s.acquire(short(), "c"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a fourth slot = %v, want the total to be used up", err)
	}

	a1()

	c1 := take("c")

	a2()
	b1()
	c1()

	if s.inUse() != 0 || len(s.repos) != 0 {
		t.Errorf("left behind: %d slots, %d repositories", s.inUse(), len(s.repos))
	}
}
