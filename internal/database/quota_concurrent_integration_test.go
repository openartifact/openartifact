// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Two reconciles of one repository running at once must correct its counters
// once, not once each.
func TestConcurrentReconcileCorrectsUsageOnce(t *testing.T) {
	pg := newQuotaTestDB(t, 10)
	s := newQuotaSeeder(t, pg, "reconcile-twice", "helm")

	s.helm(s.blob(10))
	mustReconcile(t, pg, s.repo)
	s.exec(`UPDATE storage_quotas SET current_size_bytes = 100, current_artifact_count = 9 WHERE repository_id = $1`, s.repo)

	ctx := context.Background()

	// Holding the quota row keeps both reconciles in flight together.
	tx, err := pg.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM storage_quotas WHERE repository_id = $1 FOR UPDATE`, s.repo); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			if _, err := pg.ReconcileStorageUsage(ctx, s.repo); err != nil {
				t.Error(err)
			}
		})
	}

	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := pg.GetDB().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}

		if waiting == 2 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("%d reconciles waiting, want 2", waiting)
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	wg.Wait()
	requireUsage(t, pg, s.repo, 10, 1)
}

// A pending release that expires while a reconcile waits for its turn no longer
// counts in it.
func TestReconcileExpiresPendingAfterItsWait(t *testing.T) {
	pg := newQuotaTestDB(t, 10)
	s := newQuotaSeeder(t, pg, "reconcile-wait", "helm")

	s.helm(s.blob(10))
	mustReconcile(t, pg, s.repo)

	ctx := context.Background()

	tx, err := pg.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(`+quotaReconcileLockKey+`)`); err != nil {
		t.Fatal(err)
	}

	// A release of 7 bytes, two seconds short of expiring.
	s.exec(`UPDATE storage_quotas SET current_size_bytes = 17, current_artifact_count = 2 WHERE repository_id = $1`, s.repo)
	s.exec(`INSERT INTO quota_pending (repository_id, kind, size_bytes, artifact_count, created_at)
		VALUES ($1, 1, 7, 1, clock_timestamp() - interval '`+quotaPendingReleaseTTL+`' + interval '2 seconds')`, s.repo)

	done := make(chan error, 1)

	go func() {
		_, err := pg.ReconcileStorageUsage(ctx, s.repo)
		done <- err
	}()

	// Held until the reconcile waits and the entry has expired.
	for waiting, expired := false, false; !waiting || !expired; time.Sleep(50 * time.Millisecond) {
		if err := pg.GetDB().QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'advisory'),
			NOT EXISTS (SELECT 1 FROM quota_pending WHERE created_at > clock_timestamp() - interval '`+
			quotaPendingReleaseTTL+`')`).Scan(&waiting, &expired); err != nil {
			t.Fatal(err)
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	requireUsage(t, pg, s.repo, 10, 1)
}
