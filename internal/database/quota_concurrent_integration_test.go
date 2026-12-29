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
