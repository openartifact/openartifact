// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"
	"time"
)

// Removing many scan jobs in one statement takes no entry of the server's shared
// lock table per job, so the size of a repository does not bound its removal.
func TestBulkScanJobRemovalTakesNoLockPerArtifact(t *testing.T) {
	for name, statement := range map[string]string{
		"repository": `DELETE FROM repositories WHERE id = $1`,
		"jobs only": `DELETE FROM scan_jobs WHERE artifact_ref_id IN
			(SELECT id FROM artifact_refs WHERE repository_id = $1)`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCatalogFixture(t)
			ctx := context.Background()

			mustExec(t, f.db, `WITH refs AS (
					INSERT INTO artifact_refs (repository_id, artifact_path, format)
					SELECT $1, 'a' || n, 'raw' FROM generate_series(1, 100) n RETURNING id)
				INSERT INTO scan_jobs (artifact_ref_id, scan_type, status)
				SELECT refs.id, t, 'completed' FROM refs, unnest(ARRAY['vuln', 'license', 'secret']) t`, f.repo)

			tx, err := f.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = tx.Rollback() }()

			if _, err := tx.ExecContext(ctx, statement, f.repo); err != nil {
				t.Fatal(err)
			}

			var locks int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
					WHERE pid = pg_backend_pid() AND locktype = 'advisory'`).Scan(&locks); err != nil {
				t.Fatal(err)
			}

			if locks != 0 {
				t.Fatalf("%d advisory locks held after removing the jobs of 100 artifacts", locks)
			}
		})
	}
}

// Two uncommitted jobs of one artifact and type: the second writer waits for
// the first and then elects over both.
func TestScanJobElectionSerialisesConcurrentWriters(t *testing.T) {
	const insert = `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, created_at)
		VALUES ($1, 'vuln', $2, 'completed', $3) RETURNING id`

	for name, newerFirst := range map[string]bool{"newer commits first": true, "older commits first": false} {
		t.Run(name, func(t *testing.T) {
			f := newCatalogFixture(t)
			base := time.Now().UTC().Truncate(time.Microsecond)
			ref := mustScan[string](t, f.db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
				VALUES ($1, 'a.tgz', 'raw') RETURNING id`, f.repo)

			firstAt, secondAt := base, base.Add(-time.Minute)
			if !newerFirst {
				firstAt, secondAt = secondAt, firstAt
			}

			ctx := context.Background()

			tx, err := f.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = tx.Rollback() }()

			var first, second string
			if err := tx.QueryRowContext(ctx, insert, ref, "grype", firstAt).Scan(&first); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)

			go func() { done <- f.db.QueryRowContext(ctx, insert, ref, "trivy", secondAt).Scan(&second) }()

			deadline := time.Now().Add(10 * time.Second)
			for countRows(t, f.pg, `SELECT count(*) FROM pg_stat_activity
					WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("the second writer did not wait for the first")
				}

				time.Sleep(10 * time.Millisecond)
			}

			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}

			want := first
			if !newerFirst {
				want = second
			}

			got := mustScan[string](t, f.db, `SELECT string_agg(id::text, ',') FROM scan_jobs
				WHERE artifact_ref_id = $1 AND is_latest`, ref)
			if got != want {
				t.Fatalf("latest = %s, want %s", got, want)
			}
		})
	}
}
