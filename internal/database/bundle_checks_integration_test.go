// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/database/models"
)

// checkedDraft is a draft bundle with one raw item and one passed check.
type checkedDraft struct {
	t      *testing.T
	pg     *PostgresDB
	repoID string
	id     string
}

func newCheckedDraft(t *testing.T, pg *PostgresDB, repoID, version string) *checkedDraft {
	t.Helper()

	b := &models.ReleaseBundle{Name: "shop", Version: version, State: models.BundleStateDraft, CreatedBy: "admin"}
	if err := pg.CreateReleaseBundle(context.Background(), b); err != nil {
		t.Fatal(err)
	}

	d := &checkedDraft{t: t, pg: pg, repoID: repoID, id: b.ID}
	if err := d.add("first"); err != nil {
		t.Fatal(err)
	}

	d.report()

	return d
}

func (d *checkedDraft) add(labels ...string) error {
	items := make([]*models.ReleaseBundleItem, len(labels))
	for i, label := range labels {
		items[i] = &models.ReleaseBundleItem{
			BundleID: d.id, SourceRepoID: d.repoID, SHA256: digest(label), ArtifactPath: label, Format: "raw", SizeBytes: 1,
			AddedAt: time.Now(),
		}
	}

	return d.pg.AddBundleItems(context.Background(), d.id, items)
}

func (d *checkedDraft) setBOM(label string) error {
	if _, err := d.pg.GetDB().ExecContext(context.Background(),
		`INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES ($1, 1, $2) ON CONFLICT DO NOTHING`, digest(label), digest(label)); err != nil {
		return err
	}

	_, err := d.pg.SetReleaseBundleBOM(context.Background(), &models.BundleBOM{
		BundleID: d.id, SHA256: digest(label), SizeBytes: 1, SpecVersion: "1.6", UploadedBy: "admin", UploadedAt: time.Now(),
	})

	return err
}

func (d *checkedDraft) report() {
	d.t.Helper()

	c := &models.BundleCheck{BundleID: d.id, Name: "conforma", Status: models.BundleCheckSuccess}
	if err := d.pg.UpsertBundleCheck(context.Background(), c); err != nil {
		d.t.Fatalf("UpsertBundleCheck: %v", err)
	}
}

func (d *checkedDraft) checks() int {
	d.t.Helper()

	got, err := d.pg.ListBundleChecks(context.Background(), d.id)
	if err != nil {
		d.t.Fatal(err)
	}

	return len(got)
}

// A check vouches for the content it was reported for: a draft that changes
// loses its checks, and one that stays the same keeps them.
func TestBundleChecksGoWithTheContent(t *testing.T) {
	ctx := context.Background()
	pg := newQuotaTestDB(t, 4)
	repoID := newQuotaRepo(t, pg, "checks-src", 0, 0)

	withBOM := func(d *checkedDraft) error {
		err := d.setBOM("bom")
		d.report()

		return err
	}

	for i, tc := range []struct {
		name    string
		prepare func(*checkedDraft) error
		change  func(*checkedDraft) error
		want    int
	}{
		{"item added", nil, func(d *checkedDraft) error { return d.add("first", "second") }, 0},
		{"item added again", nil, func(d *checkedDraft) error { return d.add("first") }, 1},
		{"item removed", nil, func(d *checkedDraft) error { return pg.RemoveBundleItem(ctx, d.id, digest("first")) }, 0},
		{"missing item removed", nil, func(d *checkedDraft) error { return pg.RemoveBundleItem(ctx, d.id, digest("other")) }, 1},
		{"BOM attached", nil, func(d *checkedDraft) error { return d.setBOM("bom") }, 0},
		{"BOM replaced", withBOM, func(d *checkedDraft) error { return d.setBOM("other bom") }, 0},
		{"same BOM attached", withBOM, func(d *checkedDraft) error { return d.setBOM("bom") }, 1},
		{"BOM removed", withBOM, func(d *checkedDraft) error {
			_, err := pg.DeleteReleaseBundleBOM(ctx, d.id)
			return err
		}, 0},
		{"no BOM to remove", nil, func(d *checkedDraft) error {
			_, err := pg.DeleteReleaseBundleBOM(ctx, d.id)
			return err
		}, 1},
		{"sealed", nil, func(d *checkedDraft) error {
			ok, err := pg.SealReleaseBundle(ctx, d.id, "admin", time.Now(), nil)
			if err == nil && !ok {
				err = ErrBundleNotDraft
			}

			return err
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCheckedDraft(t, pg, repoID, "1.0."+string(rune('0'+i)))

			if tc.prepare != nil {
				if err := tc.prepare(d); err != nil {
					t.Fatal(err)
				}
			}

			if err := tc.change(d); err != nil {
				t.Fatal(err)
			}

			if got := d.checks(); got != tc.want {
				t.Errorf("checks = %d, want %d", got, tc.want)
			}
		})
	}
}

// A report waits for a change of the draft that is under way, and a change for
// a report: whichever commits last, no check from before the change survives it.
func TestBundleCheckWaitsForContentChange(t *testing.T) {
	ctx := context.Background()
	pg := newQuotaTestDB(t, 4)
	d := newCheckedDraft(t, pg, newQuotaRepo(t, pg, "checks-lock", 0, 0), "1.0.0")

	tx, err := pg.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockDraftBundle(ctx, tx, d.id); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		done <- pg.UpsertBundleCheck(ctx, &models.BundleCheck{BundleID: d.id, Name: "late", Status: models.BundleCheckSuccess})
	}()

	waiting := func() bool {
		var n int
		if err := pg.GetDB().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%bundle_checks%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n > 0
	}

	for deadline := time.Now().Add(10 * time.Second); !waiting(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the report did not wait for the change")
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatalf("UpsertBundleCheck after the change: %v", err)
	}

	err = pg.UpsertBundleCheck(ctx, &models.BundleCheck{BundleID: uuid.NewString(), Name: "x", Status: models.BundleCheckSuccess})
	if !errors.Is(err, ErrBundleNotFound) {
		t.Errorf("report for a missing bundle = %v, want ErrBundleNotFound", err)
	}
}
