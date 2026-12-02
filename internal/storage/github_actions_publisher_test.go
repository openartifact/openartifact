// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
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
