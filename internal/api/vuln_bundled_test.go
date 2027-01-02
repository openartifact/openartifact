// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/webhook"
)

// lodashScanner finds something in lodash only.
type lodashScanner struct{}

func (lodashScanner) Name() string { return "osv" }

func (lodashScanner) Scan(_ context.Context, pkg vuln.Package) ([]models.Vulnerability, error) {
	if pkg.Name == "lodash" {
		return []models.Vulnerability{{ID: "CVE-1", Severity: "CRITICAL"}}, nil
	}

	return nil, nil
}

// bundledFile serves one package file; err fails its reading.
type bundledFile struct {
	storage.BlobStore

	data []byte
	err  error
}

func (f bundledFile) GetRepoComponentBlob(context.Context, string, string) (*models.ComponentBlob, error) {
	return &models.ComponentBlob{Format: "npm", Filename: "app.tgz", SHA256: "x"}, nil
}

func (f bundledFile) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.data)), f.err
}

func bundledArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)

	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}

		_, _ = w.Write([]byte(content))
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// A finding in a bundled dependency is stored and shown, and changes nothing that
// a gate, a policy or a webhook reads.
func TestScanFindsBundledDependenciesWithoutBlocking(t *testing.T) {
	data := bundledArchive(t, map[string]string{
		"node_modules/lodash/package.json": `{"name":"lodash","version":"4.17.20"}`,
		"node_modules/app/package.json":    `{"name":"app","version":"1"}`,
	})
	db := eventsDB{newScanPolicyDB()}
	pub := &recordingPublisher{}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{"osv": lodashScanner{}})
	h.db = db
	h.WithPublisher(pub).WithBundled(bundledFile{data: data}, bundledFile{data: data})

	scan := &models.VulnScanResult{
		ID: testScanID, AttemptID: testAttemptID, RepositoryID: testRepoID, ArtifactID: "a", Scanner: "osv",
		Ecosystem: "npm", PackageName: "app", PackageVersion: "1",
	}
	if _, err := h.performScan(t.Context(), scan, vuln.Package{Name: "app", Version: "1", Ecosystem: "npm"}); err != nil {
		t.Fatal(err)
	}

	if scan.VulnCount+scan.CriticalCount+len(scan.Vulnerabilities) != 0 || scan.Quarantined || scan.ScanStatus != "completed" {
		t.Errorf("the scan of the package itself = %+v", scan)
	}

	wantEvents(t, "bundled finding", pub, webhook.EventScanCompleted)

	// The package itself is not one of its dependencies.
	if scan.Bundled == nil || scan.Bundled.Status != "completed" || scan.Bundled.Scanned != 1 || len(scan.Bundled.Vulnerabilities) != 1 {
		t.Fatalf("bundled = %+v", scan.Bundled)
	}

	resp, err := h.bundledResponse(t.Context(), scan.Bundled)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(resp.Vulnerabilities)
	if err != nil {
		t.Fatal(err)
	}

	var got []struct {
		ID, Package, Priority string
		Paths                 []string
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0].ID != "CVE-1" || got[0].Package != "lodash@4.17.20" || got[0].Priority != "critical" ||
		!slices.Equal(got[0].Paths, []string{"node_modules/lodash"}) {
		t.Errorf("response = %s", raw)
	}
}

func TestBundledOutcomeStatus(t *testing.T) {
	errRead := errors.New("read failed")
	module := map[string]string{"node_modules/lodash/package.json": `{"name":"lodash","version":"4.17.20"}`}

	for _, tt := range []struct {
		name, ecosystem string
		file            bundledFile
		scanner         vuln.ScannerBackend
		want            string // "" for none
	}{
		{"nothing bundled", "npm", bundledFile{data: bundledArchive(t, map[string]string{"a": "b"})}, lodashScanner{}, "completed"},
		{"no archive", "npm", bundledFile{data: []byte("text")}, lodashScanner{}, "unsupported"},
		{"unreadable", "npm", bundledFile{err: errRead}, lodashScanner{}, "failed"},
		{"broken scanner", "npm", bundledFile{data: bundledArchive(t, module)}, stubScanner{name: "osv", err: errScannerBroke}, "failed"},
		{"an image", "docker", bundledFile{}, lodashScanner{}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newScanPolicyVulnHandler(t, newScanPolicyDB(), map[string]vuln.ScannerBackend{"osv": tt.scanner})
			h.WithBundled(tt.file, tt.file)

			got := h.bundledOutcome(t.Context(), &models.VulnScanResult{Scanner: "osv", Ecosystem: tt.ecosystem})
			if (got == nil) != (tt.want == "") || got != nil && got.Status != tt.want {
				t.Errorf("bundledOutcome = %+v, want status %q", got, tt.want)
			}
		})
	}
}
