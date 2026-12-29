// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	pkgnpm "github.com/openartifact/openartifact/pkg/npm"
)

// releasingRegistry is an upstream whose package "lib" gets new releases.
type releasingRegistry struct {
	latest     atomic.Value // version of the only release the packument lists
	down       atomic.Bool
	removed    atomic.Bool  // the packument answers 404
	onRequest  atomic.Value // func() run before a packument request is answered
	packuments atomic.Int32 // packument requests answered or refused
}

func releasingFixture(t *testing.T) (*fixture, *releasingRegistry) {
	t.Helper()

	up := &releasingRegistry{}
	up.latest.Store("1.0.0")

	reg := newFakeRegistry()
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lib" {
			up.packuments.Add(1)

			if hook, ok := up.onRequest.Load().(func()); ok {
				hook()
			}
		}

		version, _ := up.latest.Load().(string)
		file := "lib-" + version + ".tgz"

		switch {
		case up.down.Load():
			http.Error(w, "down", http.StatusServiceUnavailable)
		case r.URL.Path == "/lib" && up.removed.Load():
			http.NotFound(w, r)
		case r.URL.Path == "/lib":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, reg.packument("lib", version, file))
		case r.URL.Path == "/lib/-/"+file:
			_, _ = io.WriteString(w, "bytes of "+file)
		default:
			http.NotFound(w, r)
		}
	})

	for _, version := range []string{"1.0.0", "1.0.1", "1.0.2"} {
		reg.tarballs["lib-"+version+".tgz"] = []byte("bytes of lib-" + version + ".tgz")
	}

	reg.tarballHost = strings.TrimSuffix(f.repo.UpstreamURL, "/maven2/")
	f.repo.Format = "npm"
	f.repo.UpstreamURL = reg.tarballHost
	f.svc.SetBaseURL(oaBase)

	return f, up
}

// age makes the cached document key look as if it had been fetched by ago.
func (f *fixture) age(key string, by time.Duration) {
	f.t.Helper()

	f.db.mu.Lock()
	defer f.db.mu.Unlock()

	e := f.db.entries[f.repo.ID+"|"+key]
	if e == nil {
		f.t.Fatalf("%s is not cached", key)
	}

	// Like the database, where any write to the row moves it (a recorded download).
	e.UpdatedAt = time.Now()
	e.ExpiresAt = e.ExpiresAt.Add(-by)
}

func (f *fixture) abbreviated() *httptest.ResponseRecorder {
	return f.doWith("lib", map[string]string{"Accept": pkgnpm.AbbreviatedContentType})
}

// A client installs the version the abbreviated packument names although the
// full packument, cached later, still has time to live and does not list it.
func TestNPMProxy_AdvertisedTarballIsServed(t *testing.T) {
	for name, fullAge := range map[string]time.Duration{
		"full packument cached a while ago": 5 * time.Minute,
		"full packument cached just now":    time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			f, up := releasingFixture(t)

			decodeDoc(t, f.abbreviated())

			if w := f.do(http.MethodGet, "lib/-/lib-1.0.0.tgz"); w.Code != http.StatusOK {
				t.Fatalf("tarball of 1.0.0 = %d", w.Code)
			}

			f.age(npmPackumentKey("lib", true), 11*time.Minute) // past cache_ttl_seconds
			f.age(npmPackumentKey("lib", false), fullAge)
			up.latest.Store("1.0.1")

			if latest := decodeDoc(t, f.abbreviated()).DistTags["latest"]; latest != "1.0.1" {
				t.Fatalf("latest = %q, want 1.0.1", latest)
			}

			w := f.do(http.MethodGet, "lib/-/lib-1.0.1.tgz")
			if w.Code != http.StatusOK || w.Body.String() != "bytes of lib-1.0.1.tgz" {
				t.Fatalf("tarball of the advertised version = %d %q, want its bytes", w.Code, w.Body.String())
			}
		})
	}
}

// A lockfile can name a version that no document the proxy served lists.
func TestNPMProxy_TarballNewerThanTheCachedPackumentIsServed(t *testing.T) {
	f, up := releasingFixture(t)

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)
	up.latest.Store("1.0.1")

	if w := f.do(http.MethodGet, "lib/-/lib-1.0.1.tgz"); w.Code != http.StatusOK {
		t.Fatalf("tarball = %d, want 200", w.Code)
	}
}

func TestNPMProxy_UnknownTarballsDoNotReachTheUpstreamEachTime(t *testing.T) {
	for name, down := range map[string]bool{"upstream up": false, "upstream down": true} {
		t.Run(name, func(t *testing.T) {
			f, up := releasingFixture(t)

			decodeDoc(t, f.abbreviated())
			decodeDoc(t, f.do(http.MethodGet, "lib"))
			f.age(npmPackumentKey("lib", true), 3*refreshInterval)
			f.age("lib", 2*refreshInterval)
			up.down.Store(down)
			up.packuments.Store(0)

			var wg sync.WaitGroup

			for i := range 20 {
				wg.Go(func() {
					if w := f.do(http.MethodGet, fmt.Sprintf("lib/-/lib-9.9.%d.tgz", i)); w.Code != http.StatusNotFound {
						t.Errorf("unknown tarball = %d, want 404", w.Code)
					}
				})
			}

			wg.Wait()

			if w := f.do(http.MethodGet, "lib/-/lib-9.9.9.tgz"); w.Code != http.StatusNotFound {
				t.Errorf("unknown tarball = %d, want 404", w.Code)
			}

			if n := up.packuments.Load(); n != 1 {
				t.Errorf("the packument was requested %d times, want once", n)
			}

			// The copy that could not be refreshed is still served.
			decodeDoc(t, f.do(http.MethodGet, "lib"))
		})
	}
}

// A packument that still has time to live survives a 404 for its refresh:
// without it every later request would reach the upstream.
func TestNPMProxy_RefreshAnsweredNotFoundKeepsThePackument(t *testing.T) {
	f, up := releasingFixture(t)
	f.repo.NegativeCacheTTLSeconds = 0

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)
	up.removed.Store(true)
	up.packuments.Store(0)

	for range 3 {
		if w := f.do(http.MethodGet, "lib/-/lib-9.9.9.tgz"); w.Code != http.StatusNotFound {
			t.Fatalf("unknown tarball = %d, want 404", w.Code)
		}
	}

	if n := up.packuments.Load(); n != 1 {
		t.Errorf("the packument was requested %d times, want once", n)
	}

	decodeDoc(t, f.do(http.MethodGet, "lib"))
}

// The cached packument expires while it is refreshed, and a client that asks
// for it then waits for the same fetch. The stale copy answers it when the
// fetch fails, as it would without the refresh.
func TestNPMProxy_StalePackumentAnswersAClientThatJoinsAFailingRefresh(t *testing.T) {
	f, up := releasingFixture(t)

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)
	up.down.Store(true)
	up.packuments.Store(0)

	joined := make(chan *httptest.ResponseRecorder, 1)

	up.onRequest.Store(func() {
		f.age("lib", 10*time.Minute) // past cache_ttl_seconds, within max_stale_seconds

		go func() { joined <- f.do(http.MethodGet, "lib") }()

		for deadline := time.Now().Add(5 * time.Second); f.svc.flights.waiting(flightKey(f.repo, "lib")) == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("no client joined the refresh")
				return
			}
		}
	})

	if w := f.do(http.MethodGet, "lib/-/lib-9.9.9.tgz"); w.Code != http.StatusNotFound {
		t.Errorf("unknown tarball = %d, want 404", w.Code)
	}

	w := <-joined
	if w.Code != http.StatusOK || w.Header().Get("Warning") == "" {
		t.Errorf("packument = %d with Warning %q, want the stale copy", w.Code, w.Header().Get("Warning"))
	}

	if n := up.packuments.Load(); n != 1 {
		t.Errorf("the packument was requested %d times, want once", n)
	}
}

// The refreshed copy of a repository whose TTL was shortened expires before the
// copy it replaces.
func TestNPMProxy_TarballIsServedAfterTheTTLWasShortened(t *testing.T) {
	f, up := releasingFixture(t)

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)
	f.repo.CacheTTLSeconds = 120
	up.latest.Store("1.0.1")

	if w := f.do(http.MethodGet, "lib/-/lib-1.0.1.tgz"); w.Code != http.StatusOK {
		t.Fatalf("tarball = %d, want 200", w.Code)
	}
}

func TestRefreshMemoDropsWhatNoLongerMatters(t *testing.T) {
	m := &refreshMemo{failed: map[string]time.Time{}}
	for i := range maxRefreshMemo {
		m.failed[strconv.Itoa(i)] = time.Now().Add(-2 * refreshInterval)
	}

	m.fail("new")

	if len(m.failed) != 1 || m.failedAt("new").IsZero() {
		t.Fatalf("memo holds %d entries, want the new one only", len(m.failed))
	}
}

// The minute is counted from the fetch also after the repository's TTL changed.
func TestFetchedAt(t *testing.T) {
	now := time.Now()
	entry := &models.ProxyCacheEntry{ExpiresAt: now.Add(50 * time.Minute)} // fetched 10 minutes ago for an hour

	if at := fetchedAt(&models.Repository{CacheTTLSeconds: 3600}, entry); !at.Equal(now.Add(-10 * time.Minute)) {
		t.Errorf("fetched at %v, want 10 minutes ago", at)
	}

	if at := fetchedAt(&models.Repository{CacheTTLSeconds: 60}, entry); !at.IsZero() {
		t.Errorf("fetched at %v with a shorter TTL, want the zero time", at)
	}
}

// The packument the upstream removed lives out its TTL and is no fallback for a
// later outage.
func TestNPMProxy_RemovedPackumentIsNotServedStale(t *testing.T) {
	f, up := releasingFixture(t)

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)
	up.removed.Store(true)

	if w := f.do(http.MethodGet, "lib/-/lib-9.9.9.tgz"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown tarball = %d, want 404", w.Code)
	}

	decodeDoc(t, f.do(http.MethodGet, "lib")) // still fresh

	f.age("lib", 10*time.Minute) // past cache_ttl_seconds, within max_stale_seconds
	up.down.Store(true)

	if w := f.do(http.MethodGet, "lib"); w.Code == http.StatusOK {
		t.Fatalf("packument removed upstream = %d, want an error", w.Code)
	}
}

// deadlineStore counts the cache reads made without a deadline once armed.
type deadlineStore struct {
	ServiceStore

	armed     atomic.Bool
	unbounded atomic.Int32
}

func (d *deadlineStore) GetProxyCacheEntry(ctx context.Context, repoID, key string) (*models.ProxyCacheEntry, error) {
	if _, ok := ctx.Deadline(); d.armed.Load() && !ok {
		d.unbounded.Add(1)
	}

	return d.ServiceStore.GetProxyCacheEntry(ctx, repoID, key)
}

func TestNPMProxy_FailedRefreshReadsTheCacheWithADeadline(t *testing.T) {
	f, up := releasingFixture(t)

	decodeDoc(t, f.do(http.MethodGet, "lib"))
	f.age("lib", 2*refreshInterval)

	store := &deadlineStore{ServiceStore: f.svc.db}
	f.svc.db = store
	// Armed by the upstream request: the reads before it are the request's own.
	up.onRequest.Store(func() { store.armed.Store(true) })
	up.down.Store(true)

	f.do(http.MethodGet, "lib/-/lib-9.9.9.tgz")

	if !store.armed.Load() || store.unbounded.Load() != 0 {
		t.Errorf("refreshed %t, cache reads without a deadline = %d, want 0", store.armed.Load(), store.unbounded.Load())
	}
}

// A sweep reads the whole memo, so failures that keep it full do not each sweep.
func TestRefreshMemoSweepsOncePerInterval(t *testing.T) {
	m := &refreshMemo{failed: map[string]time.Time{}}
	for i := range maxRefreshMemo {
		m.failed[strconv.Itoa(i)] = time.Now()
	}

	m.fail("first")                                      // sweeps, nothing is old
	m.failed["0"] = time.Now().Add(-2 * refreshInterval) // turns old just after
	m.fail("second")

	if m.failedAt("0").IsZero() {
		t.Error("the memo was swept again within the interval")
	}
}
