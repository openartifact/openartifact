// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

type recordedFindings struct {
	connectorID string
	keys        []string
	resolve     bool
}

type fakeSyncStore struct {
	connectors []*models.IssueConnector
	scan       *models.VulnScanResult
	recorded   []recordedFindings
}

func (f *fakeSyncStore) GetRepositoryByID(context.Context, string) (*models.Repository, error) {
	return &models.Repository{ID: "r1", Name: "npm-hosted", Format: "npm"}, nil
}

func (f *fakeSyncStore) GetVulnScanResult(context.Context, string, string) (*models.VulnScanResult, error) {
	return f.scan, nil
}

func (f *fakeSyncStore) ListEnabledIssueConnectorsForRepo(context.Context, string) ([]*models.IssueConnector, error) {
	return f.connectors, nil
}

func (f *fakeSyncStore) RecordIssueFindings(
	_ context.Context, connectorID, _, _ string, findings map[string]models.IssueFinding, resolve bool,
) (int64, error) {
	f.recorded = append(f.recorded, recordedFindings{connectorID, slices.Sorted(maps.Keys(findings)), resolve})
	return 0, nil
}

func testLogger(t *testing.T) *logger.Logger {
	t.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	return log
}

func scanWith(status string, vulns ...models.Vulnerability) *models.VulnScanResult {
	return &models.VulnScanResult{
		ArtifactID: "lib@1.0.0", PackageName: "lib", PackageVersion: "1.0.0", Scanner: "osv", ScanStatus: status, Vulnerabilities: vulns,
	}
}

func TestSyncRecordsFindingsAtOrAboveMinSeverityPerConnector(t *testing.T) {
	db := &fakeSyncStore{
		connectors: []*models.IssueConnector{
			{ID: "high", MinSeverity: SeverityHigh},
			{ID: "low", MinSeverity: SeverityLow},
		},
		scan: scanWith("completed",
			models.Vulnerability{ID: "CVE-1", Severity: "CRITICAL"},
			models.Vulnerability{ID: "CVE-2", Severity: "MEDIUM"},
			models.Vulnerability{ID: "CVE-3", Severity: "UNKNOWN"},
			models.Vulnerability{ID: "CVE-4", Severity: "LOW", Package: "openssl"},
			models.Vulnerability{ID: "", Severity: "CRITICAL"},
		),
	}

	if err := NewSyncer(db, testLogger(t)).Sync(context.Background(), "r1", "lib@1.0.0"); err != nil {
		t.Fatal(err)
	}

	want := []recordedFindings{
		{"high", []string{"CVE-1"}, true},
		{"low", []string{"CVE-1", "CVE-2", "CVE-4|openssl"}, true},
	}
	if !slices.EqualFunc(db.recorded, want, func(a, b recordedFindings) bool {
		return a.connectorID == b.connectorID && slices.Equal(a.keys, b.keys) && a.resolve == b.resolve
	}) {
		t.Fatalf("recorded %+v, want %+v", db.recorded, want)
	}
}

func TestSyncOfAPartialScanNeverResolves(t *testing.T) {
	db := &fakeSyncStore{
		connectors: []*models.IssueConnector{{ID: "c", MinSeverity: SeverityHigh}},
		scan:       scanWith("partial", models.Vulnerability{ID: "CVE-1", Severity: "HIGH"}),
	}

	if err := NewSyncer(db, testLogger(t)).Sync(context.Background(), "r1", "a"); err != nil {
		t.Fatal(err)
	}

	if len(db.recorded) != 1 || db.recorded[0].resolve {
		t.Fatalf("recorded %+v: a partial scan may miss findings, so it must not close issues", db.recorded)
	}
}

func TestSyncIgnoresScansThatDidNotFinish(t *testing.T) {
	for _, status := range []string{"failed", "pending", "running", ""} {
		db := &fakeSyncStore{connectors: []*models.IssueConnector{{ID: "c", MinSeverity: SeverityHigh}}, scan: scanWith(status)}

		if err := NewSyncer(db, testLogger(t)).Sync(context.Background(), "r1", "a"); err != nil {
			t.Fatal(err)
		}

		if len(db.recorded) != 0 {
			t.Fatalf("status %q: a scan that did not finish changed the links: %+v", status, db.recorded)
		}
	}

	db := &fakeSyncStore{connectors: []*models.IssueConnector{{ID: "c"}}}
	if err := NewSyncer(db, testLogger(t)).Sync(context.Background(), "r1", "a"); err != nil || len(db.recorded) != 0 {
		t.Fatalf("no scan: err %v, recorded %+v", err, db.recorded)
	}
}

func TestSyncOfACleanCompletedScanResolvesEverything(t *testing.T) {
	db := &fakeSyncStore{connectors: []*models.IssueConnector{{ID: "c", MinSeverity: SeverityHigh}}, scan: scanWith("completed")}

	if err := NewSyncer(db, testLogger(t)).Sync(context.Background(), "r1", "a"); err != nil {
		t.Fatal(err)
	}

	if len(db.recorded) != 1 || len(db.recorded[0].keys) != 0 || !db.recorded[0].resolve {
		t.Fatalf("recorded %+v: a clean scan must resolve the open links", db.recorded)
	}
}
