// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func lookupCount(store *GitHubActionsBlobStore, result string) float64 {
	return testutil.ToFloat64(store.metrics.Lookups.WithLabelValues(result))
}

func publicationCount(store *GitHubActionsBlobStore, result string) float64 {
	return testutil.ToFloat64(store.metrics.Publications.WithLabelValues(result))
}

func TestGitHubOverlayBurstOfLookupsRunsConcurrently(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	// The production budget of a single job: 1200 lookups a minute, spendable at once.
	remote, _ := store.remote.(*githubCacheRemote)
	remote.api.readPace = newGitHubCachePace(githubReadBudgetPerMinute, time.Minute)
	const lookups = 400
	ids := make([]string, lookups)
	for i := range ids {
		data := []byte(fmt.Sprintf("package %d", i))
		ids[i] = githubTestDigest(data)
		fake.objects["openartifact-blob-v1-"+ids[i]] = data
	}
	start := time.Now()
	errs := make(chan error, lookups)
	var group sync.WaitGroup
	for _, id := range ids {
		group.Go(func() {
			rc, err := store.Get(t.Context(), id)
			if err == nil {
				err = rc.Close()
			}
			errs <- err
		})
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d lookups and downloads in %v (strict 50 ms spacing needs %v)", lookups, time.Since(start), lookups*50*time.Millisecond)
	if got := lookupCount(store, "hit"); got != lookups {
		t.Fatalf("hits = %v, want %d", got, lookups)
	}
}

func TestGitHubOverlayExhaustedBudgetIsAFastThrottledMiss(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	remote, _ := store.remote.(*githubCacheRemote)
	remote.api.readPace = newGitHubCachePace(2, time.Minute)
	ids := make([]string, 3)
	for i := range ids {
		data := []byte(fmt.Sprintf("budgeted %d", i))
		ids[i] = githubTestDigest(data)
		fake.objects["openartifact-blob-v1-"+ids[i]] = data
	}
	for _, id := range ids[:2] {
		if _, err := store.Get(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	_, err := store.Get(t.Context(), ids[2])
	if !errors.Is(err, ErrBlobNotFound) || !errors.Is(err, ErrGitHubCacheUnavailable) {
		t.Fatalf("over-budget read: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("an exhausted budget made the read wait %v", time.Since(start))
	}
	if got := lookupCount(store, "throttled"); got != 1 {
		t.Fatalf("throttled = %v, want 1", got)
	}
}

func TestGitHubOverlayRetriesTransientFailuresBeforeReportingAMiss(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*githubCacheFake)
		calls int
		// retries are the requests the API client retried; a body cut off
		// mid-stream is restarted by the overlay instead.
		retries float64
	}{
		{"lookup 503", func(f *githubCacheFake) {
			f.failMethod, f.failStatus, f.failCount = "GetCacheEntryDownloadURL", http.StatusServiceUnavailable, 1
		}, 2, 1},
		{"lookup connection reset", func(f *githubCacheFake) { f.resetLookups = 1 }, 2, 1},
		{"download 503", func(f *githubCacheFake) { f.downloadFailures = 1 }, 1, 1},
		{"download connection reset", func(f *githubCacheFake) { f.resetDownloads = 1 }, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake, store := newGitHubOverlay(t)
			data := []byte("served after a hiccup")
			id := githubTestDigest(data)
			fake.objects["openartifact-blob-v1-"+id] = data
			store.SetMetrics(store.metrics)
			tt.setup(fake)
			assertOverlayBytes(t, store, id, data)
			if got := testutil.ToFloat64(store.metrics.Retries); got != tt.retries {
				t.Fatalf("retries counted = %v, want %v", got, tt.retries)
			}
			if len(fake.calls) != tt.calls {
				t.Fatalf("lookup calls = %v, want %d", fake.calls, tt.calls)
			}
			if lookupCount(store, "hit") != 1 || lookupCount(store, "unavailable") != 0 {
				t.Fatal("a transient failure that a retry cured was counted against the cache")
			}
		})
	}
}

func TestGitHubOverlayGivesUpOnPersistentFailure(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	fake.failMethod, fake.failStatus, fake.failCount = "GetCacheEntryDownloadURL", http.StatusServiceUnavailable, -1
	_, err := store.Get(t.Context(), githubTestDigest([]byte("never served")))
	if !errors.Is(err, ErrBlobNotFound) || !errors.Is(err, ErrGitHubCacheUnavailable) {
		t.Fatalf("persistent outage: %v", err)
	}
	if len(fake.calls) != githubRetryAttempts {
		t.Fatalf("attempts = %d, want %d", len(fake.calls), githubRetryAttempts)
	}
	if lookupCount(store, "unavailable") != 1 {
		t.Fatal("outage was not counted as unavailable")
	}
}

func TestGitHubOverlayDistinguishesMissFromUnavailable(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	_, err := store.Get(t.Context(), githubTestDigest([]byte("absent")))
	if !errors.Is(err, ErrBlobNotFound) || errors.Is(err, ErrGitHubCacheUnavailable) {
		t.Fatalf("a missing entry must be a plain miss: %v", err)
	}
	if lookupCount(store, "miss") != 1 || lookupCount(store, "unavailable") != 0 {
		t.Fatal("miss was not counted as a miss")
	}
	fake.failMethod = "GetCacheEntryDownloadURL" // 403: not retried
	_, err = store.Get(t.Context(), githubTestDigest([]byte("denied")))
	if !errors.Is(err, ErrBlobNotFound) || !errors.Is(err, ErrGitHubCacheUnavailable) {
		t.Fatalf("a refusal must be a miss that is marked unavailable: %v", err)
	}
	if lookupCount(store, "miss") != 1 || lookupCount(store, "unavailable") != 1 {
		t.Fatal("refusal was not counted as unavailable")
	}
}

func TestGitHubOverlayRestartsADroppedDownload(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := bytes.Repeat([]byte("large layer"), 10000)
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	fake.truncateReads = 1 // the first read delivers half of the object
	assertOverlayBytes(t, store, id, data)
	if fake.downloadGets != 2 {
		t.Fatalf("downloads = %d, want the dropped one and its restart", fake.downloadGets)
	}
}

func TestGitHubStorageFlushTimeoutOption(t *testing.T) {
	newGitHubCacheFake(t)
	for _, tt := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", githubDefaultFlushTimeout, true},
		{"10m", 10 * time.Minute, true},
		{"90s", 90 * time.Second, true},
		{"0s", 0, false},
		{"2h", 0, false},
		{"soon", 0, false},
	} {
		t.Run(tt.value, func(t *testing.T) {
			cfg := StorageConfig{Path: t.TempDir(), Options: map[string]string{"publish": "true", "flushTimeout": tt.value}}
			store, err := NewGitHubActionsBlobStore(cfg)
			if !tt.ok {
				if !errors.Is(err, ErrGitHubCacheConfig) {
					t.Fatalf("invalid flushTimeout accepted: %v", err)
				}
				return
			}
			if err != nil || store.flushTimeout != tt.want {
				t.Fatalf("flushTimeout = %v (%v), want %v", store.flushTimeout, err, tt.want)
			}
		})
	}
}

func TestGitHubCloseReportsUnpublishedBlobsOnDeadline(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	store.flushTimeout = 150 * time.Millisecond
	fake.uploadDelay = 300 * time.Millisecond
	const blobs = 2*githubPublishConcurrency + 1
	for i := range blobs {
		putGitHubTestBlob(t, store, fmt.Sprintf("pending at shutdown %d", i))
	}
	// A caller without a deadline of its own still gets the configured window.
	err := store.ClosePublisher(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline not reported: %v", err)
	}
	if want := fmt.Sprintf(
		"%d local blobs remain unpublished (%[1]d not attempted, 0 failed, 0 reserved by another upload)",
		blobs-githubPublishConcurrency,
	); !strings.Contains(
		err.Error(),
		want,
	) {
		t.Fatalf("error %q does not say %q", err, want)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	// The uploads under way when the window closed were finished, not abandoned
	// half-way with their reservations held.
	if len(fake.objects) != githubPublishConcurrency || len(fake.pending) != 0 {
		t.Fatalf(
			"published %d, dangling %d; want %d finished uploads and no dangling reservation",
			len(fake.objects),
			len(fake.pending),
			githubPublishConcurrency,
		)
	}
	if got := testutil.ToFloat64(store.metrics.PublicationsPending); got != blobs-githubPublishConcurrency {
		t.Fatalf("pending gauge = %v, want %d", got, blobs-githubPublishConcurrency)
	}
	if publicationCount(store, "success") != githubPublishConcurrency {
		t.Fatal("finished uploads were not counted")
	}
}

func TestGitHubPublisherDefersReservedEntriesWithoutBurningAttempts(t *testing.T) {
	for _, tt := range []struct {
		name  string
		hold  func(*githubCacheFake)
		clear func(*githubCacheFake)
	}{
		{
			"HTTP 409",
			func(f *githubCacheFake) {
				f.failMethod, f.failStatus, f.failCount = "CreateCacheEntry", http.StatusConflict, -1
			},
			func(f *githubCacheFake) { f.failMethod = "" },
		},
		{
			"refused reservation",
			func(f *githubCacheFake) { f.unreserved = true },
			func(f *githubCacheFake) { f.unreserved = false },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake, store := newGitHubOverlay(t)
			store.publish = true
			store.publisher = newGitHubCachePublisher(store)
			store.publisher.flushPause = time.Millisecond
			tt.hold(fake)
			id := putGitHubTestBlob(t, store, "reserved by an interrupted job")
			// A flush keeps trying while the entry is held, up to the deferral
			// limit, and uses up none of the entry's attempts doing so.
			err := store.Flush(t.Context())
			if !errors.Is(err, ErrGitHubCacheReserved) || !strings.Contains(err.Error(), "1 reserved by another upload") {
				t.Fatalf("flush: %v", err)
			}
			state := githubPublicationState(store.publisher, id)
			if state.attempts != 0 || state.deferrals != githubPublicationDeferrals {
				t.Fatalf("a held reservation cost attempts: %+v", state)
			}
			if publicationCount(store, "failure") != 0 || publicationCount(store, "deferred") != githubPublicationDeferrals {
				t.Fatal("a held reservation must count as deferred, not as a failed publication")
			}
			if ids := store.publisher.snapshot(); len(ids) != 0 {
				t.Fatalf("entry still eligible after %d deferrals: %v", githubPublicationDeferrals, ids)
			}
			// Written meanwhile, a new blob is not held up behind it.
			if ids := store.publisher.fresh(); len(ids) != 0 {
				t.Fatalf("a deferred entry was retried on a write: %v", ids)
			}
		})
		t.Run(tt.name+" lapses during the flush", func(t *testing.T) {
			fake, store := newGitHubOverlay(t)
			store.publish = true
			store.publisher = newGitHubCachePublisher(store)
			store.publisher.flushPause = time.Millisecond
			tt.hold(fake)
			id := putGitHubTestBlob(t, store, "reserved by a running job")
			flushed := make(chan error, 1)
			go func() { flushed <- store.Flush(t.Context()) }()
			waitGitHubPublication(
				t,
				store.publisher,
				id,
				"entry was not deferred",
				func(s githubPublication) bool { return s.deferrals >= 3 },
			)
			fake.mu.Lock()
			tt.clear(fake)
			fake.mu.Unlock()
			if err := <-flushed; err != nil {
				t.Fatal(err)
			}
			if !githubPublicationState(store.publisher, id).done || publicationCount(store, "success") != 1 {
				t.Fatal("entry was not published once the reservation was gone")
			}
			if got := testutil.ToFloat64(store.metrics.PublicationsPending); got != 0 {
				t.Fatalf("pending gauge = %v after publication", got)
			}
		})
	}
}

func TestGitHubFlushCancellationStartsNoUpload(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	putGitHubTestBlob(t, store, "first")
	putGitHubTestBlob(t, store, "second")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := store.Flush(ctx)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "2 local blobs remain unpublished (2 not attempted") {
		t.Fatalf("canceled flush: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("a canceled flush reached the service: %v", fake.calls)
	}
}

// A burst within the budget is granted at once, and the request past it is
// not. Checked with a zero wait budget instead of the wall clock: reserve
// refuses any slot in the future, so a paced grant fails deterministically.
func TestGitHubCachePaceGrantsABurstAtOnce(t *testing.T) {
	pace := newGitHubCachePace(githubReadBudgetPerMinute, time.Minute)
	for i := range githubReadBudgetPerMinute {
		if _, err := pace.reserve(0); err != nil {
			t.Fatalf("lookup %d of a burst within the budget was paced: %v", i, err)
		}
	}
	if _, err := pace.reserve(0); !errors.Is(err, errGitHubCacheThrottled) {
		t.Fatalf("lookup past the budget: %v, want throttled", err)
	}

	strict := newGitHubCachePace(1, time.Minute)
	if _, err := strict.reserve(0); err != nil {
		t.Fatal(err)
	}
	if _, err := strict.reserve(0); !errors.Is(err, errGitHubCacheThrottled) {
		t.Fatalf("second strictly spaced lookup: %v, want throttled", err)
	}
}
