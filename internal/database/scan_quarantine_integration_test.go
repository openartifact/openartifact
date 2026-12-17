// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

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

	type setter = func(ctx context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time) (time.Time, error)

	tests := map[string]struct {
		set      setter
		id       string
		notFound error
		rescan   func() error
		held     func() (bool, time.Time)
	}{
		"vuln": {
			pg.SetVulnScanQuarantine, vuln.ID, ErrVulnScanNotFound,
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
			pg.SetLicenseScanQuarantine, license.ID, ErrLicenseScanNotFound,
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
			pg.SetSecretScanQuarantine, secret.ID, ErrSecretScanNotFound,
			func() error { return pg.CreateSecretScanResult(ctx, secret) },
			func() (bool, time.Time) {
				r, err := pg.GetSecretScanResult(ctx, repo, "a")
				if err != nil {
					t.Fatal(err)
				}

				return r.Quarantined, r.UpdatedAt
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			mine, err := tt.set(ctx, repo, tt.id, true, nil)
			if err != nil {
				t.Fatal(err)
			}

			if held, at := tt.held(); !held || !at.Equal(mine) {
				t.Fatalf("after quarantine: held = %v, updated_at = %v, want %v", held, at, mine)
			}

			// Another administrator quarantines what is quarantined already.
			theirs, err := tt.set(ctx, repo, tt.id, true, nil)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := tt.set(ctx, repo, tt.id, false, &mine); !errors.Is(err, ErrScanChanged) {
				t.Errorf("release after a later decision: err = %v, want ErrScanChanged", err)
			}

			if err := tt.rescan(); err != nil {
				t.Fatal(err)
			}

			if _, err := tt.set(ctx, repo, tt.id, false, &theirs); !errors.Is(err, ErrScanChanged) {
				t.Errorf("release after a re-scan: err = %v, want ErrScanChanged", err)
			}

			held, latest := tt.held()
			if !held {
				t.Fatal("a refused release cleared the quarantine")
			}

			if _, err := tt.set(ctx, repo, tt.id, false, &latest); err != nil {
				t.Errorf("release of the latest revision: %v", err)
			}

			if held, _ := tt.held(); held {
				t.Error("still quarantined after the release")
			}

			if _, err := tt.set(ctx, "77777777-7777-7777-7777-777777777777", tt.id, true, nil); !errors.Is(err, tt.notFound) {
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

	seen, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg     sync.WaitGroup
		stored atomic.Int32
	)

	for range 8 {
		wg.Go(func() {
			switch _, err := pg.SetVulnScanQuarantine(ctx, repo, res.ID, false, &seen); {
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
