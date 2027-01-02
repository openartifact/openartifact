// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

type nixPendingDB struct {
	CleanupStore

	batches   [][]models.NixPendingNar
	calls     int
	before    time.Time
	limit     int
	released  int64 // bytes handed back to the quota
	artifacts int   // artifact slots handed back with them
	swept     int64 // reserved bytes of the deleted rows
}

// nixSweepStore records a blob deleted while bytes of its batch are still held.
type nixSweepStore struct {
	countingStore

	db    *nixPendingDB
	early bool
}

func (s *nixSweepStore) Delete(ctx context.Context, id string) error {
	s.early = s.early || s.db.released != s.db.swept

	return s.countingStore.Delete(ctx, id)
}

func (d *nixPendingDB) DecrementStorageUsage(_ context.Context, _ string, size int64, count int) error {
	d.released += size
	d.artifacts += count

	return nil
}

func (d *nixPendingDB) DeleteStaleNixPendingNars(_ context.Context, before time.Time, limit int) ([]models.NixPendingNar, error) {
	d.calls++
	d.before = before
	d.limit = limit

	if d.calls > len(d.batches) {
		return nil, nil
	}

	batch := d.batches[d.calls-1]
	for _, nar := range batch {
		d.swept += nar.ReservedBytes
	}

	return batch, nil
}

func (d *nixPendingDB) BlobReferenceCount(context.Context, string) (int, error) { return 0, nil }

func TestSweepNixPendingNarsIfDue(t *testing.T) {
	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	full := make([]models.NixPendingNar, nixPendingBatch)
	for i := range full {
		full[i] = models.NixPendingNar{
			RepositoryID: "repo", SHA256: strings.Repeat("a", 63) + string(rune('a'+i%6)), ReservedBytes: 10,
		}
	}

	db := &nixPendingDB{
		batches: [][]models.NixPendingNar{full, {{RepositoryID: "repo", SHA256: strings.Repeat("b", 64), ReservedBytes: 10}}},
	}
	store := &nixSweepStore{db: db}
	w := NewCleanupWorker(db, store, log)
	now := time.Now()

	w.sweepNixPendingNarsIfDue(context.Background(), now)

	if db.calls != 2 || store.deletes != nixPendingBatch+1 {
		t.Fatalf("first tick: db calls=%d blob deletes=%d; want 2/%d (a full batch is followed by another)",
			db.calls, store.deletes, nixPendingBatch+1)
	}

	if want := int64(10 * (nixPendingBatch + 1)); db.released != want || db.artifacts != 0 {
		t.Errorf(
			"released %d bytes / %d artifacts, want %d / 0: swept NARs hand back their staged bytes only",
			db.released,
			db.artifacts,
			want,
		)
	}

	// A recount waits only minutes for the release, and deleting blobs can take longer.
	if store.early {
		t.Error("a blob was deleted before the quota of its batch was released")
	}

	if want := now.Add(-nixPendingMaxAge); !db.before.Equal(want) || db.limit != nixPendingBatch {
		t.Errorf("sweep asked for before=%v limit=%d; want %v/%d", db.before, db.limit, want, nixPendingBatch)
	}

	w.sweepNixPendingNarsIfDue(context.Background(), now.Add(nixPendingInterval-time.Second))

	if db.calls != 2 {
		t.Errorf("sweep ran again within %v (calls=%d)", nixPendingInterval, db.calls)
	}

	w.sweepNixPendingNarsIfDue(context.Background(), now.Add(nixPendingInterval))

	if db.calls != 3 {
		t.Errorf("sweep did not run after %v (calls=%d)", nixPendingInterval, db.calls)
	}
}
