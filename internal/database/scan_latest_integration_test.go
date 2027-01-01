// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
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

			waitForLockWaiter(t, f)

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

func waitForLockWaiter(t *testing.T, f *catalogFixture) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for countRows(t, f.pg, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the second writer did not wait for the first")
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// Deleting, ending or replacing a scan locks its artifact before the scan, so that no two
// of these can wait for each other.
func TestScanWritersLockTheArtifactFirst(t *testing.T) {
	const attempt = "11111111-1111-1111-1111-111111111111"

	for _, tc := range []struct {
		name, scanType, result string
		write                  func(ctx context.Context, pg *PostgresDB, repo, id string) error
		left                   int
	}{
		{"vuln", "vuln", "vuln_results", func(ctx context.Context, pg *PostgresDB, repo, id string) error {
			return pg.DeleteVulnScanResult(ctx, repo, id)
		}, 0},
		{"vuln attempt", "vuln", "vuln_results", func(ctx context.Context, pg *PostgresDB, repo, id string) error {
			return pg.DeleteVulnScanResultForAttempt(ctx, repo, id, attempt)
		}, 0},
		{"vuln end", "vuln", "vuln_results", func(ctx context.Context, pg *PostgresDB, _, id string) error {
			now := time.Now()
			_, err := pg.UpdateVulnScanResultForAttempt(ctx, &models.VulnScanResult{
				ID: id, AttemptID: attempt, Scanner: "osv", ScanStatus: "completed", ScannedAt: &now,
			})

			return err
		}, 1},
		{"secret", "secret", "secret_results", func(ctx context.Context, pg *PostgresDB, repo, id string) error {
			return pg.DeleteSecretScanResult(ctx, repo, id)
		}, 0},
		{"osv match", "vuln", "vuln_results", func(ctx context.Context, pg *PostgresDB, repo, _ string) error {
			_, err := pg.SaveOSVScanResult(ctx, &models.VulnScanResult{RepositoryID: repo, ArtifactID: "a.tgz"}, false)
			return err
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCatalogFixture(t)
			ctx := context.Background()
			ref := mustScan[string](t, f.db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
				VALUES ($1, 'a.tgz', 'raw') RETURNING id`, f.repo)
			job := mustScan[string](t, f.db, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, scan_attempt_id)
				VALUES ($1, $2, 'osv', 'completed', $3) RETURNING id`, ref, tc.scanType, attempt)
			result := mustScan[string](t, f.db, `INSERT INTO `+tc.result+` (scan_job_id) VALUES ($1) RETURNING id`, job)

			tx, err := f.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = tx.Rollback() }()

			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM artifact_refs WHERE id = $1 FOR NO KEY UPDATE`, ref); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)

			go func() { done <- tc.write(ctx, f.pg, f.repo, result) }()

			waitForLockWaiter(t, f)

			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM scan_jobs WHERE id = $1 FOR UPDATE NOWAIT`, job); err != nil {
				t.Errorf("the waiting writer already holds the scan: %v", err)
			}

			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}

			if n := countRows(t, f.pg, `SELECT count(*) FROM scan_jobs`); n != tc.left {
				t.Fatalf("%d scans left, want %d", n, tc.left)
			}
		})
	}
}
