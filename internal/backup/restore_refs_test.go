// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

type refsDB struct {
	*fakeDB

	bundles []*models.ReleaseBundle
}

func (d *refsDB) CreateReleaseBundle(_ context.Context, b *models.ReleaseBundle) error {
	b.ID = "new-" + b.ID
	d.bundles = append(d.bundles, b)

	return nil
}

func (d *refsDB) CreateVulnScanResult(context.Context, *models.VulnScanResult) error { return nil }

func (d *refsDB) RestoredRowExists(context.Context, string) (bool, error) { return false, nil }

// An archive without the signed manifest restores the bundle unsigned.
func TestRestoreBundleWithoutSignedManifest(t *testing.T) {
	db := &refsDB{fakeDB: newFakeDB("dst")}
	engine, _ := newTestEngine(t, db.fakeDB)
	engine.db = db

	archive := `[{"ID":"b1","Name":"rel","Version":"1","State":"sealed","GPGKeyID":"AB","GPGSignature":"sig"}]`
	if err := engine.restoreSteps()["release_bundles.jsonl"](context.Background(), strings.NewReader(archive),
		newRestoreState()); err != nil {
		t.Fatal(err)
	}

	if len(db.bundles) != 1 || db.bundles[0].GPGSignature != nil || db.bundles[0].GPGKeyID != nil {
		t.Fatalf("restored bundles = %+v, want one without a signature", db.bundles)
	}
}

// A quarantine whose artifact is not in the restored data makes the restore
// report itself incomplete.
func TestRestoreReportsUnplacedQuarantine(t *testing.T) {
	db := &refsDB{fakeDB: newFakeDB("dst")}
	engine, _ := newTestEngine(t, db.fakeDB)
	engine.db = db

	st := newRestoreState()
	st.repoIDMap["old"] = "new"

	archive := `[{"RepositoryID":"old","ArtifactID":"9b2f4b9e-1c1a-4d8f-9d44-7a3c1f0f6a11","Quarantined":true}]`
	if err := engine.restoreSteps()["vuln_scan_results.jsonl"](context.Background(), strings.NewReader(archive), st); err != nil {
		t.Fatal(err)
	}

	if engine.restoreFailures.Load() != 1 {
		t.Fatalf("restore failures = %d, want 1", engine.restoreFailures.Load())
	}
}
