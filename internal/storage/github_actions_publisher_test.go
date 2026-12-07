// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestGitHubPublicationModes(t *testing.T) {
	for _, mode := range []string{"", "on-close", "immediate"} {
		t.Run(mode, func(t *testing.T) {
			fake, remote := newGitHubCacheFake(t)
			fake.published = make(chan string, 1)
			store, err := NewGitHubActionsBlobStore(StorageConfig{
				Path: t.TempDir(), Options: map[string]string{"publish": "true", "publishMode": mode},
			})
			if err != nil {
				t.Fatal(err)
			}
			store.remote = remote
			store.StartPublisher()
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := store.ClosePublisher(ctx); err != nil {
					t.Error(err)
				}
			})
			data := []byte("available locally before optional publication")
			id := githubTestDigest(data)
			if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
				t.Fatal(err)
			}
			assertOverlayBytes(t, store, id, data)
			if mode == "immediate" {
				select {
				case <-fake.published:
				case <-time.After(5 * time.Second):
					t.Fatal("immediate mode waited for shutdown")
				}
			} else {
				select {
				case <-fake.published:
					t.Fatal("on-close mode published before shutdown")
				case <-time.After(100 * time.Millisecond):
				}
				if err := store.ClosePublisher(t.Context()); err != nil {
					t.Fatal(err)
				}
				select {
				case <-fake.published:
				default:
					t.Fatal("shutdown did not publish the queued blob")
				}
			}
		})
	}
}

func TestGitHubPublicationModeConfiguration(t *testing.T) {
	newGitHubCacheFake(t)
	if _, err := NewGitHubActionsBlobStore(StorageConfig{
		Path: t.TempDir(), Options: map[string]string{"publishMode": "sometimes"},
	}); !errors.Is(err, ErrGitHubCacheConfig) {
		t.Fatalf("invalid mode accepted: %v", err)
	}
	store, err := NewGitHubActionsBlobStore(StorageConfig{
		Path: t.TempDir(), Options: map[string]string{"publishMode": "immediate"},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.StartPublisher()
	data := []byte("publication mode does not grant permission to publish")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	if err := store.Publish(t.Context(), id); !errors.Is(err, ErrGitHubCacheReadOnly) {
		t.Fatalf("immediate mode enabled remote writes: %v", err)
	}
}

func TestGitHubBackgroundPublicationOutlivesRequest(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.immediate = true
	store.publisher = newGitHubCachePublisher(store)
	fake.published = make(chan string, 1)
	store.StartPublisher()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.ClosePublisher(ctx); err != nil {
			t.Error(err)
		}
	})
	data := []byte("publish after request completes")
	id := githubTestDigest(data)
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := store.Put(ctx, bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	cancel()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-fake.published:
	case <-timer.C:
		t.Fatal("background publication did not finish after request cancellation")
	}
}

func TestGitHubFlushRetriesFailedPublication(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	data := []byte("retained pending bytes")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	fake.failMethod = "CreateCacheEntry"
	if err := store.Flush(t.Context()); err == nil {
		t.Fatal("flush hid incomplete publication")
	}
	fake.mu.Lock()
	fake.failMethod = ""
	fake.mu.Unlock()
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := store.publisher.snapshot(); len(got) != 0 {
		t.Fatalf("successful retry left pending entries: %v", got)
	}
}

func TestGitHubFlushSkipsKnownAndPrioritizesPending(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	first := []byte("already published")
	firstID := githubTestDigest(first)
	if _, err := store.Put(t.Context(), bytes.NewReader(first), map[string]string{"sha256": firstID}); err != nil {
		t.Fatal(err)
	}
	if err := store.Publish(t.Context(), firstID); err != nil {
		t.Fatal(err)
	}
	second := []byte("pending publication")
	secondID := githubTestDigest(second)
	if _, err := store.Put(t.Context(), bytes.NewReader(second), map[string]string{"sha256": secondID}); err != nil {
		t.Fatal(err)
	}
	before := len(fake.lookupKeys)
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, key := range fake.lookupKeys[before:] {
		if key == "openartifact-blob-v1-"+firstID {
			t.Fatal("flush re-downloaded an already verified entry")
		}
	}
	if len(fake.lookupKeys[before:]) == 0 || fake.lookupKeys[before] != "openartifact-blob-v1-"+secondID {
		t.Fatal("flush did not prioritize pending publication")
	}
}

func TestGitHubFlushRejectsSameSizedCorruptEntry(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	data := []byte("good")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	fake.objects["openartifact-blob-v1-"+id] = []byte("evil")
	if err := store.Flush(t.Context()); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("same-sized corruption accepted: %v", err)
	}
	before := len(fake.calls)
	if err := store.Flush(t.Context()); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("permanent failure lost: %v", err)
	}
	if len(fake.calls) != before {
		t.Fatal("permanent corruption retried")
	}
}

func TestGitHubFullLocalBudgetStillPublishes(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	data := []byte("fills the entire local budget")
	id := githubTestDigest(data)
	store.budget.limit = int64(len(data))
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(t.Context()); err != nil {
		t.Fatalf("publication required a second disk copy: %v", err)
	}
	if !bytes.Equal(fake.objects["openartifact-blob-v1-"+id], data) || store.budget.used != int64(len(data)) {
		t.Fatal("publication lost bytes or changed the local payload reservation")
	}
}

func TestGitHubPublisherBoundsRefusedReservations(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	data := []byte("will not be accepted")
	id := githubTestDigest(data)
	fake.failMethod = "CreateCacheEntry"
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	for range githubPublicationAttempts {
		if err := store.Flush(t.Context()); err == nil {
			t.Fatal("refused publication was reported as successful")
		}
	}
	before := len(fake.calls)
	if err := store.ClosePublisher(t.Context()); err == nil {
		t.Fatal("close hid exhausted publication retries")
	}
	if len(fake.calls) != before {
		t.Fatal("exhausted entry retried at close")
	}
}

func TestGitHubPublisherSeedsExistingLocalBlobs(t *testing.T) {
	newGitHubCacheFake(t)
	cfg := StorageConfig{Type: "github-actions", Path: t.TempDir(), Options: map[string]string{"publish": "true"}}
	local, err := NewFilesystemStore(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := local.Put(t.Context(), bytes.NewReader([]byte("retained from previous process")), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewGitHubActionsBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ids := store.publisher.snapshot(); len(ids) != 1 || ids[0] != id {
		t.Fatalf("existing file was not queued at startup: %v", ids)
	}
}

// newGitHubRetryPublisher starts an immediate-mode worker whose retry ticks the
// test sends itself, with every reservation refused until the test clears it.
func newGitHubRetryPublisher(t *testing.T) (*githubCacheFake, *GitHubActionsBlobStore, chan time.Time) {
	t.Helper()
	fake, store := newGitHubOverlay(t)
	store.publish = true
	store.immediate = true
	store.publisher = newGitHubCachePublisher(store)
	ticks := make(chan time.Time)
	store.publisher.tick = ticks
	fake.mu.Lock()
	fake.failMethod = "CreateCacheEntry"
	fake.mu.Unlock()
	store.StartPublisher()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = store.ClosePublisher(ctx)
	})
	return fake, store, ticks
}

func putGitHubTestBlob(t *testing.T, store *GitHubActionsBlobStore, content string) string {
	t.Helper()
	id := githubTestDigest([]byte(content))
	if _, err := store.Put(t.Context(), bytes.NewReader([]byte(content)), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	return id
}

func githubPublicationState(p *githubCachePublisher, id string) githubPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entries[id]
}

func waitGitHubPublication(t *testing.T, p *githubCachePublisher, id, what string, ok func(githubPublication) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok(githubPublicationState(p, id)) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %+v", what, githubPublicationState(p, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGitHubPublisherWriteBurstKeepsFailedAttempts(t *testing.T) {
	_, store, _ := newGitHubRetryPublisher(t)
	p := store.publisher
	failed := putGitHubTestBlob(t, store, "fails during the outage")
	waitGitHubPublication(t, p, failed, "first attempt not made", func(s githubPublication) bool { return s.attempts == 1 })
	// Each write wakes the worker. The worker finishes a pass over the new entry
	// before it can look at the failed one again.
	for i := range 2 * githubPublicationAttempts {
		id := putGitHubTestBlob(t, store, "written during the outage "+string(rune('a'+i)))
		waitGitHubPublication(t, p, id, "new entry not attempted", func(s githubPublication) bool { return s.attempts == 1 })
	}
	if got := githubPublicationState(p, failed).attempts; got != 1 {
		t.Fatalf("writes retried a failed entry: %d attempts, want 1", got)
	}
	if ids := p.snapshot(); !slices.Contains(ids, failed) {
		t.Fatalf("failed entry left the retry set: %v", ids)
	}
}

func TestGitHubPublisherRetriesFailedEntryOnTick(t *testing.T) {
	fake, store, ticks := newGitHubRetryPublisher(t)
	p := store.publisher
	failed := putGitHubTestBlob(t, store, "published by a later tick")
	waitGitHubPublication(t, p, failed, "first attempt not made", func(s githubPublication) bool { return s.attempts == 1 })
	fake.mu.Lock()
	fake.failMethod = ""
	fake.mu.Unlock()
	// The outage is over, but only a tick retries the failed entry; a write
	// publishes itself and leaves the failed one waiting.
	fresh := putGitHubTestBlob(t, store, "published at once")
	waitGitHubPublication(t, p, fresh, "new entry not published", func(s githubPublication) bool { return s.done })
	if state := githubPublicationState(p, failed); state.done || state.attempts != 1 {
		t.Fatalf("failed entry retried before the tick: %+v", state)
	}
	ticks <- time.Time{}
	waitGitHubPublication(t, p, failed, "tick did not retry the failed entry", func(s githubPublication) bool { return s.done })
	fake.mu.Lock()
	_, published := fake.objects["openartifact-blob-v1-"+failed]
	fake.mu.Unlock()
	if !published {
		t.Fatal("retried entry is not in the remote cache")
	}
}

func TestGitHubPublisherStopsAfterBoundedFailedAttempts(t *testing.T) {
	_, store, ticks := newGitHubRetryPublisher(t)
	p := store.publisher
	id := putGitHubTestBlob(t, store, "never accepted")
	for want := 1; want <= githubPublicationAttempts; want++ {
		if want > 1 {
			ticks <- time.Time{}
		}
		waitGitHubPublication(t, p, id, "attempt not made", func(s githubPublication) bool { return s.attempts == want })
	}
	if ids := p.snapshot(); len(ids) != 0 {
		t.Fatalf("exhausted entry is still eligible: %v", ids)
	}
}

func TestGitHubPublicationCancellationIsNotAnAttempt(t *testing.T) {
	_, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	expired, expire := context.WithTimeoutCause(t.Context(), time.Nanosecond, errGitHubPublicationTimeout)
	defer expire()
	<-expired.Done()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	callerDeadline, release := context.WithTimeout(t.Context(), time.Nanosecond)
	defer release()
	<-callerDeadline.Done()
	for _, tt := range []struct {
		name     string
		ctx      func() context.Context
		err      error
		attempts int
	}{
		{"shutdown", func() context.Context { return canceled }, context.Canceled, 0},
		{"caller deadline", func() context.Context { return callerDeadline }, context.DeadlineExceeded, 0},
		{"attempt timeout", func() context.Context { return expired }, context.DeadlineExceeded, 1},
		{"service failure", t.Context, ErrGitHubCacheTransfer, 1},
		{"service failure after cancellation", func() context.Context { return canceled }, ErrGitHubCacheTransfer, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := githubTestDigest([]byte(tt.name))
			store.publisher.enqueue(id)
			store.recordPublication(tt.ctx(), id, tt.err)
			if got := githubPublicationState(store.publisher, id).attempts; got != tt.attempts {
				t.Fatalf("attempts = %d, want %d", got, tt.attempts)
			}
			if tt.attempts == 0 && !slices.Contains(store.publisher.fresh(), id) {
				t.Fatal("an abandoned attempt left the entry out of the fresh set")
			}
		})
	}
}
