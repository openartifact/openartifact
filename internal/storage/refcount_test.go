// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
)

// orphanDB lists a fixed set of unreferenced blobs; BlobReferenceCount reports
// zero, so SafeDeleteBlob takes its blobStore.Delete path.
type orphanDB struct {
	CollectOrphanBlobsStore

	shas       []string
	next       string   // the cursor the listing reports back
	gotAfter   []string // the cursor of every listing call
	gotMinAge  time.Duration
	gotLimit   int
	refCountOf map[string]int
}

func (d *orphanDB) ListUnreferencedBlobs(_ context.Context, minAge time.Duration, after string, _, limit int) ([]string, string, error) {
	d.gotMinAge, d.gotLimit = minAge, limit
	d.gotAfter = append(d.gotAfter, after)

	return d.shas, d.next, nil
}

func (d *orphanDB) BlobReferenceCount(_ context.Context, sha string) (int, error) {
	return d.refCountOf[sha], nil
}

// deleteRecorder is a BlobStore that only records (and can fail) deletes.
type deleteRecorder struct {
	BlobStore

	deleted []string
	failOn  string
}

func (s *deleteRecorder) Delete(_ context.Context, id string) error {
	if id == s.failOn {
		return errors.New("storage unavailable")
	}

	s.deleted = append(s.deleted, id)

	return nil
}

func TestCollectOrphanBlobsSurvivesPoisonedBlob(t *testing.T) {
	good1 := strings.Repeat("a", 64)
	bad := strings.Repeat("b", 64)
	good2 := strings.Repeat("c", 64)
	live := strings.Repeat("d", 64)

	db := &orphanDB{shas: []string{good1, bad, live, good2}, refCountOf: map[string]int{live: 1}}
	store := &deleteRecorder{failOn: bad}

	removed, err := CollectOrphanBlobs(context.Background(), db, store, &OrphanCursor{}, OrphanMinAge, OrphanBatch)
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err = %v, want the failure for %s", err, bad)
	}

	if removed != 2 { // good1 and good2: live is kept (referenced again) and bad failed
		t.Errorf("removed = %d, want 2", removed)
	}

	if got := strings.Join(store.deleted, ","); got != good1+","+good2 {
		t.Errorf("deleted = %s; want only the unreferenced, healthy blobs (%s,%s)", got, good1, good2)
	}

	if db.gotMinAge != time.Hour || db.gotLimit != OrphanBatch {
		t.Errorf("listed with minAge=%v limit=%d; want 1h/%d", db.gotMinAge, db.gotLimit, OrphanBatch)
	}
}

func TestCollectOrphanBlobsNoopWithoutLister(t *testing.T) {
	removed, err := CollectOrphanBlobs(context.Background(), nil, &deleteRecorder{}, &OrphanCursor{}, time.Hour, 10)
	if removed != 0 || err != nil {
		t.Errorf("removed=%d err=%v; want a no-op", removed, err)
	}
}

// queueingDB has the deferred-deletion path: SafeDeleteBlob must hand the blob
// to it and leave the bytes alone.
type queueingDB struct {
	SafeDeleteBlobStore

	queued []string
}

func (d *queueingDB) DeleteBlobIfUnreferenced(_ context.Context, sha string) (bool, error) {
	d.queued = append(d.queued, sha)

	return true, nil
}

func TestSafeDeleteBlobDefersByteRemovalToTheQueue(t *testing.T) {
	sha := strings.Repeat("a", 64)
	db := &queueingDB{}
	store := &deleteRecorder{}

	if err := SafeDeleteBlob(context.Background(), db, store, sha); err != nil {
		t.Fatalf("SafeDeleteBlob: %v", err)
	}

	if len(db.queued) != 1 || db.queued[0] != sha {
		t.Errorf("queued = %v, want [%s]", db.queued, sha)
	}

	if len(store.deleted) != 0 {
		t.Errorf("SafeDeleteBlob deleted bytes immediately: %v", store.deleted)
	}
}

// enqueueDB records deletion requests like the real queue.
type enqueueDB struct {
	queued []string
	scopes []string
	sizes  []int64
	err    error
}

func (d *enqueueDB) EnqueueBlobDeletionSized(_ context.Context, sha, scope string, size int64) error {
	if d.err != nil {
		return d.err
	}

	d.queued = append(d.queued, sha)
	d.scopes = append(d.scopes, scope)
	d.sizes = append(d.sizes, size)

	return nil
}

func TestDiscardUnreferencedBytes(t *testing.T) {
	sha := strings.Repeat("b", 64)

	t.Run("queue present: bytes are queued, never removed at once", func(t *testing.T) {
		db, store := &enqueueDB{}, &deleteRecorder{}

		if err := DiscardUnreferencedBytes(context.Background(), db, store, sha, 42); err != nil {
			t.Fatal(err)
		}

		if len(db.queued) != 1 || db.queued[0] != sha || db.scopes[0] != database.BlobDeletionScopeAll || db.sizes[0] != 42 {
			t.Errorf("queued = %v scopes = %v", db.queued, db.scopes)
		}

		if len(store.deleted) != 0 {
			t.Errorf("bytes removed before the sweeper re-checked references: %v", store.deleted)
		}
	})

	t.Run("queue failure is reported and bytes survive", func(t *testing.T) {
		db, store := &enqueueDB{err: errors.New("db down")}, &deleteRecorder{}

		if err := DiscardUnreferencedBytes(context.Background(), db, store, sha, 42); err == nil {
			t.Fatal("expected an error")
		}

		if len(store.deleted) != 0 {
			t.Errorf("bytes removed despite queue failure: %v", store.deleted)
		}
	})

	t.Run("no queue: bytes deleted directly", func(t *testing.T) {
		store := &deleteRecorder{}

		if err := DiscardUnreferencedBytes(context.Background(), &orphanDB{}, store, sha, 0); err != nil {
			t.Fatal(err)
		}

		if len(store.deleted) != 1 || store.deleted[0] != sha {
			t.Errorf("deleted = %v", store.deleted)
		}
	})

	t.Run("no queue: store failure is reported", func(t *testing.T) {
		store := &deleteRecorder{failOn: sha}

		if err := DiscardUnreferencedBytes(context.Background(), &orphanDB{}, store, sha, 0); err == nil {
			t.Fatal("expected an error")
		}
	})
}

// batchOrphanDB is an orphanDB that also deletes in batches.
type batchOrphanDB struct {
	orphanDB

	batches [][]string
	failAll bool
}

func (d *batchOrphanDB) DeleteBlobsIfUnreferenced(_ context.Context, shas []string) (int, error) {
	d.batches = append(d.batches, shas)

	if d.failAll {
		return 0, errors.New("batch failed")
	}

	return len(shas), nil
}

// A database with the batched delete removes the orphans in chunks, not one
// statement per blob; invalid ids never reach the batch.
func TestCollectOrphanBlobsDeletesInBatches(t *testing.T) {
	shas := make([]string, 0, orphanDeleteChunk+3)
	for i := range orphanDeleteChunk + 2 {
		shas = append(shas, fmt.Sprintf("%064x", i+1))
	}

	shas = append(shas, "not-a-sha")

	db := &batchOrphanDB{shas: shas}
	blobs := &deleteRecorder{}

	removed, err := CollectOrphanBlobs(context.Background(), db, blobs, &OrphanCursor{}, time.Hour, 500)
	if err == nil || !errors.Is(err, ErrInvalidBlobID) {
		t.Fatalf("err = %v, want the invalid id reported", err)
	}

	if removed != orphanDeleteChunk+2 {
		t.Errorf("removed = %d, want %d", removed, orphanDeleteChunk+2)
	}

	if len(db.batches) != 2 || len(db.batches[0]) != orphanDeleteChunk || len(db.batches[1]) != 2 {
		t.Errorf("batches = %d chunks, want %d + 2", len(db.batches), orphanDeleteChunk)
	}
}

// A failing batch falls back to the per-blob path, which keeps the checks
// (reference count, poisoned blob isolation) of the single delete.
func TestCollectOrphanBlobsBatchFailureFallsBackPerBlob(t *testing.T) {
	good := strings.Repeat("a", 64)
	live := strings.Repeat("b", 64)

	db := &batchOrphanDB{shas: []string{good, live}, refCountOf: map[string]int{live: 1}, failAll: true}
	blobs := &deleteRecorder{}

	removed, err := CollectOrphanBlobs(context.Background(), db, blobs, &OrphanCursor{}, time.Hour, 500)
	if err != nil {
		t.Fatal(err)
	}

	if len(blobs.deleted) != 1 || blobs.deleted[0] != good {
		t.Errorf("deleted = %v, want only the unreferenced blob", blobs.deleted)
	}

	if removed != 1 {
		t.Errorf("removed = %d, want 1: the referenced blob was kept, not removed", removed)
	}
}

// queueOrphanDB is an orphanDB with the deferred-deletion path: a blob a row
// references again by the time it is processed is kept, which the database
// reports as false.
type queueOrphanDB struct {
	orphanDB

	kept map[string]bool
}

func (d *queueOrphanDB) DeleteBlobIfUnreferenced(_ context.Context, sha string) (bool, error) {
	return !d.kept[sha], nil
}

// The count of a pass is the blobs the database really removed: one that got
// referenced between the listing and the delete is kept and not counted.
func TestCollectOrphanBlobsCountsOnlyRealRemovals(t *testing.T) {
	gone1 := strings.Repeat("a", 64)
	again := strings.Repeat("b", 64)
	gone2 := strings.Repeat("c", 64)

	db := &queueOrphanDB{shas: []string{gone1, again, gone2}, kept: map[string]bool{again: true}}

	removed, err := CollectOrphanBlobs(context.Background(), db, &deleteRecorder{}, &OrphanCursor{}, time.Hour, 500)
	if err != nil {
		t.Fatal(err)
	}

	if removed != 2 {
		t.Errorf("removed = %d, want 2 (the re-referenced blob is kept)", removed)
	}
}

// Every owner sweeps from its own position: a pass of one cursor does not move
// another's, and a cursor continues exactly where its own last pass stopped.
func TestOrphanCursorsAreIndependent(t *testing.T) {
	db := &orphanDB{next: "m"}

	var scheduled, afterDelete OrphanCursor

	if _, err := CollectOrphanBlobsSweep(context.Background(), db, &deleteRecorder{}, &scheduled, time.Hour, 10, 3); err != nil {
		t.Fatal(err)
	}

	if _, err := CollectOrphanBlobs(context.Background(), db, &deleteRecorder{}, &afterDelete, time.Hour, 10); err != nil {
		t.Fatal(err)
	}

	if _, err := CollectOrphanBlobs(context.Background(), db, &deleteRecorder{}, &scheduled, time.Hour, 10); err != nil {
		t.Fatal(err)
	}

	// scheduled: "", m, m (three windows), then m again; afterDelete: its own first window.
	if got, want := strings.Join(db.gotAfter, ","), ",m,m,,m"; got != want {
		t.Errorf("listing cursors = %q, want %q", got, want)
	}
}

// A pass cut short by shutdown has not worked through its window; the cursor
// stays put so the window is redone, not skipped until the next wrap.
func TestOrphanCursorStaysWhenThePassIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	db := &cancelOrphanDB{shas: []string{strings.Repeat("a", 64)}, next: "m", cancel: cancel}

	var cur OrphanCursor

	if _, err := CollectOrphanBlobs(ctx, db, &deleteRecorder{}, &cur, time.Hour, 10); err == nil {
		t.Fatal("expected the cancelled pass to report an error")
	}

	if _, err := CollectOrphanBlobs(context.Background(), db, &deleteRecorder{}, &cur, time.Hour, 10); err != nil {
		t.Fatal(err)
	}

	if got, want := strings.Join(db.gotAfter, ","), ","; got != want {
		t.Errorf("listing cursors = %q, want the interrupted window listed again (%q)", got, want)
	}

	if _, err := CollectOrphanBlobs(context.Background(), db, &deleteRecorder{}, &cur, time.Hour, 10); err != nil {
		t.Fatal(err)
	}

	if got, want := strings.Join(db.gotAfter, ","), ",,m"; got != want {
		t.Errorf("listing cursors = %q, want %q: a finished window advances the cursor", got, want)
	}
}

// cancelOrphanDB cancels its context the first time it lists, like a shutdown
// arriving during a pass.
type cancelOrphanDB struct {
	orphanDB

	cancel context.CancelFunc
}

func (d *cancelOrphanDB) ListUnreferencedBlobs(
	ctx context.Context, minAge time.Duration, after string, scan, limit int,
) ([]string, string, error) {
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}

	return d.orphanDB.ListUnreferencedBlobs(ctx, minAge, after, scan, limit)
}
