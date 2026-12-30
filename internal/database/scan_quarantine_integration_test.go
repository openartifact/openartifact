// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// quarantineSetter stores a decision and returns the state and the revision of
// the scan it answers with.
type quarantineSetter = func(ctx context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time) (bool, time.Time, error)

// answerOf makes a quarantineSetter of the setter of one scan type.
func answerOf[T any](
	set func(ctx context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time) (*T, error),
	read func(*T) (bool, time.Time),
) quarantineSetter {
	return func(ctx context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time) (bool, time.Time, error) {
		r, err := set(ctx, repoID, id, quarantined, unchangedSince)
		if err != nil {
			return false, time.Time{}, err
		}

		held, at := read(r)

		return held, at, nil
	}
}

// secretScanOf reads the stored secret scan of an artifact.
func secretScanOf(t *testing.T, pg *PostgresDB, repoID, artifactID string) *models.SecretScanResult {
	t.Helper()

	scans, err := pg.ListSecretScanResults(t.Context(), repoID, false)
	if err != nil {
		t.Fatal(err)
	}

	i := slices.IndexFunc(scans, func(s *models.SecretScanResult) bool { return s.ArtifactID == artifactID })
	if i < 0 {
		t.Fatalf("no secret scan of %q", artifactID)
	}

	return scans[i]
}

// A quarantine decision conditional on the scan being unchanged is stored only
// while the caller's revision is the latest, for every scan type.
func TestScanQuarantineKeepsALaterDecision(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	repo := seedRepo(t, pg.GetDB(), "quarantine-decisions", "raw")
	ctx := t.Context()
	now := time.Now()

	vuln := &models.VulnScanResult{
		RepositoryID: repo,
		ArtifactID:   "a",
		Ecosystem:    "npm",
		Scanner:      "osv",
		ScanStatus:   "completed",
		ScannedAt:    &now,
	}
	license := &models.LicenseScanResult{RepositoryID: repo, ArtifactID: "a", ScanStatus: "completed", ScannedAt: &now}
	secret := &models.SecretScanResult{RepositoryID: repo, ArtifactID: "a", ScanStatus: "clean", ScannedAt: &now}

	if err := errors.Join(
		pg.CreateVulnScanResult(ctx, vuln), pg.CreateLicenseScanResult(ctx, license), pg.CreateSecretScanResult(ctx, secret),
	); err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		set      quarantineSetter
		id       string
		notFound error
		rescan   func() error
		held     func() (bool, time.Time)
	}{
		"vuln": {
			answerOf(
				pg.SetVulnScanQuarantine,
				func(r *models.VulnScanResult) (bool, time.Time) { return r.Quarantined, r.UpdatedAt },
			),
			vuln.ID,
			ErrVulnScanNotFound,
			func() error { return pg.CreateVulnScanResult(ctx, vuln) },
			func() (bool, time.Time) {
				r, err := pg.GetVulnScanResult(ctx, repo, "a")
				if err != nil {
					t.Fatal(err)
				}

				return r.Quarantined, r.UpdatedAt
			},
		},
		"license": {
			answerOf(
				pg.SetLicenseScanQuarantine,
				func(r *models.LicenseScanResult) (bool, time.Time) { return r.Quarantined, r.UpdatedAt },
			),
			license.ID,
			ErrLicenseScanNotFound,
			func() error { license.Quarantined = true; return pg.CreateLicenseScanResult(ctx, license) },
			func() (bool, time.Time) {
				r, err := pg.GetLicenseScanResult(ctx, repo, "a")
				if err != nil {
					t.Fatal(err)
				}

				return r.Quarantined, r.UpdatedAt
			},
		},
		"secret": {
			answerOf(
				pg.SetSecretScanQuarantine,
				func(r *models.SecretScanResult) (bool, time.Time) { return r.Quarantined, r.UpdatedAt },
			),
			secret.ID,
			ErrSecretScanNotFound,
			func() error { return pg.CreateSecretScanResult(ctx, secret) },
			func() (bool, time.Time) {
				r := secretScanOf(t, pg, repo, "a")

				return r.Quarantined, r.UpdatedAt
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			state, mine, err := tt.set(ctx, repo, tt.id, true, nil)
			if err != nil || !state {
				t.Fatalf("quarantine: returned state = %v, err = %v", state, err)
			}

			if held, at := tt.held(); !held || !at.Equal(mine) {
				t.Fatalf("after quarantine: held = %v, updated_at = %v, want %v", held, at, mine)
			}

			// Another administrator quarantines what is quarantined already.
			_, theirs, err := tt.set(ctx, repo, tt.id, true, nil)
			if err != nil {
				t.Fatal(err)
			}

			if _, _, err := tt.set(ctx, repo, tt.id, false, &mine); !errors.Is(err, ErrScanChanged) {
				t.Errorf("release after a later decision: err = %v, want ErrScanChanged", err)
			}

			if err := tt.rescan(); err != nil {
				t.Fatal(err)
			}

			if _, _, err := tt.set(ctx, repo, tt.id, false, &theirs); !errors.Is(err, ErrScanChanged) {
				t.Errorf("release after a re-scan: err = %v, want ErrScanChanged", err)
			}

			held, latest := tt.held()
			if !held {
				t.Fatal("a refused release cleared the quarantine")
			}

			if state, _, err := tt.set(ctx, repo, tt.id, false, &latest); err != nil || state {
				t.Errorf("release of the latest revision: returned state = %v, err = %v", state, err)
			}

			if held, _ := tt.held(); held {
				t.Error("still quarantined after the release")
			}

			if _, _, err := tt.set(ctx, "77777777-7777-7777-7777-777777777777", tt.id, true, nil); !errors.Is(err, tt.notFound) {
				t.Errorf("through another repository: err = %v, want %v", err, tt.notFound)
			}
		})
	}
}

// Of many decisions made on the same revision at once, one is stored.
func TestScanQuarantineConditionIsAtomic(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	repo := seedRepo(t, pg.GetDB(), "quarantine-decisions", "raw")
	ctx := t.Context()
	now := time.Now()

	res := &models.VulnScanResult{
		RepositoryID: repo,
		ArtifactID:   "a",
		Ecosystem:    "npm",
		Scanner:      "osv",
		ScanStatus:   "completed",
		ScannedAt:    &now,
	}
	if err := pg.CreateVulnScanResult(ctx, res); err != nil {
		t.Fatal(err)
	}

	first, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg     sync.WaitGroup
		stored atomic.Int32
	)

	for range 8 {
		wg.Go(func() {
			switch _, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, false, &first.UpdatedAt); {
			case err == nil:
				stored.Add(1)
			case !errors.Is(err, ErrScanChanged):
				t.Errorf("unexpected error: %v", err)
			}
		})
	}

	wg.Wait()

	if stored.Load() != 1 {
		t.Errorf("stored decisions = %d, want 1", stored.Load())
	}
}

// Every writer of a scan's job and result locks the job first, so that a
// decision, the end of a scan, a re-scan and a delete of the same scan wait for
// each other and never deadlock: while another transaction holds the job, none
// of them may hold the result.
func TestScanWritersLockTheJobFirst(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	db := pg.GetDB()
	repo := seedRepo(t, db, "scan-lock-order", "raw")
	ctx := t.Context()
	now := time.Now()

	writers := map[string]func(res *models.VulnScanResult) error{
		"end of a scan": func(res *models.VulnScanResult) error { return pg.UpdateVulnScanResult(ctx, res) },
		"re-scan":       func(res *models.VulnScanResult) error { return pg.CreateVulnScanResult(ctx, res) },
		"delete":        func(res *models.VulnScanResult) error { return pg.DeleteVulnScanResult(ctx, repo, res.ID) },
		"quarantine": func(res *models.VulnScanResult) error {
			_, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, true, nil)
			return err
		},
	}

	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			res := &models.VulnScanResult{
				RepositoryID: repo, ArtifactID: name, Ecosystem: "npm", Scanner: "osv", ScanStatus: "completed", ScannedAt: &now,
			}
			if err := pg.CreateVulnScanResult(ctx, res); err != nil {
				t.Fatal(err)
			}

			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = tx.Rollback() }()

			var holder int

			if err := tx.QueryRowContext(ctx, `
				SELECT pg_backend_pid() FROM scan_jobs
				WHERE id = (SELECT scan_job_id FROM vuln_results WHERE id = $1) FOR UPDATE`, res.ID).Scan(&holder); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)

			go func() { done <- write(res) }()

			waitBlockedBy(t, db, holder)

			var id string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM vuln_results WHERE id = $1 FOR UPDATE NOWAIT`, res.ID).Scan(&id); err != nil {
				t.Errorf("the writer holds the result while it waits for the job: %v", err)
			}

			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}

			if err := <-done; err != nil {
				t.Errorf("write after the job was free: %v", err)
			}
		})
	}
}

// waitBlockedBy waits until a backend waits for a lock the backend pid holds.
func waitBlockedBy(t *testing.T, db *sql.DB, pid int) {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var blocked bool
		if err := db.QueryRowContext(t.Context(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}

		if blocked {
			return
		}
	}

	t.Fatal("the writer never waited for the job")
}

// The end of a scan stores its findings and keeps a quarantine decided while it ran.
func TestUpdateVulnScanResultKeepsTheQuarantine(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "scan-completion", "raw")
	ctx := t.Context()

	res := &models.VulnScanResult{RepositoryID: repo, ArtifactID: "a", Ecosystem: "npm", Scanner: "osv", ScanStatus: "scanning"}
	if err := pg.CreateVulnScanResult(ctx, res); err != nil {
		t.Fatal(err)
	}

	if _, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, true, nil); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	res.ScanStatus, res.ScannedAt, res.VulnCount, res.HighCount = "completed", &now, 1, 1
	res.Vulnerabilities = []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}

	if err := pg.UpdateVulnScanResult(ctx, res); err != nil {
		t.Fatal(err)
	}

	got, err := pg.GetVulnScanResultByID(ctx, repo, res.ID)
	if err != nil {
		t.Fatal(err)
	}

	if got == nil || !got.Quarantined || got.ScanStatus != "completed" || got.ScannedAt == nil || got.HighCount != 1 ||
		len(got.Vulnerabilities) != 1 {
		t.Errorf("stored scan = %+v", got)
	}
}

// The lists of license scans, secret scans and SBOMs keep to the artifacts asked
// for, within the repository.
func TestScanListsOfArtifacts(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := t.Context()
	repo, other := seedRepo(t, pg.GetDB(), "scan-lists", "raw"), seedRepo(t, pg.GetDB(), "scan-lists-other", "raw")
	now := time.Now()

	for _, at := range []struct{ repo, artifact string }{{repo, "a"}, {repo, "b"}, {repo, "c"}, {other, "a"}} {
		if err := errors.Join(
			pg.CreateLicenseScanResult(ctx, &models.LicenseScanResult{
				RepositoryID: at.repo, ArtifactID: at.artifact, ScanStatus: "completed", ScannedAt: &now,
			}),
			pg.CreateSecretScanResult(ctx, &models.SecretScanResult{
				RepositoryID: at.repo, ArtifactID: at.artifact, ScanStatus: "clean", ScannedAt: &now,
			}),
			pg.CreateSBOMReport(ctx, &models.SBOMReport{
				RepositoryID: at.repo, ArtifactID: at.artifact, Format: "cyclonedx", SpecVersion: "1.6",
				BlobSHA256: strings.Repeat("a", 64), BlobSizeBytes: 1, GeneratedAt: now,
			}),
		); err != nil {
			t.Fatal(err)
		}
	}

	ids := []string{"a", "c", "none"}

	check := func(what string, got []string, err error) {
		t.Helper()

		slices.Sort(got)

		if err != nil || !slices.Equal(got, []string{"a", "c"}) {
			t.Errorf("%s of %v = %v, %v", what, ids, got, err)
		}
	}

	licenses, total, err := pg.ListLicenseScanResultsPage(ctx, repo, ids, 1, 1)
	if err != nil || total != 2 || len(licenses) != 1 {
		t.Errorf("second page of license scans = %d of %d, %v; want 1 of 2", len(licenses), total, err)
	}

	licenses, _, err = pg.ListLicenseScanResultsPage(ctx, repo, ids, 10, 0)
	check("license scans", artifactsOf(licenses, func(r *models.LicenseScanResult) string { return r.ArtifactID }), err)

	secrets, err := pg.ListArtifactSecretScanResults(ctx, repo, ids, false)
	check("secret scans", artifactsOf(secrets, func(r *models.SecretScanResult) string { return r.ArtifactID }), err)

	sboms, err := pg.ListArtifactSBOMReports(ctx, repo, ids)
	check("SBOMs", artifactsOf(sboms, func(r *models.SBOMReport) string { return r.ArtifactID }), err)

	if all, err := pg.ListSBOMReports(ctx, repo); err != nil || len(all) != 3 {
		t.Errorf("SBOMs of the repository = %d, %v; want 3", len(all), err)
	}
}

func artifactsOf[T any](results []T, id func(T) string) []string {
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, id(r))
	}

	return out
}
