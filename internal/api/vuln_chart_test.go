// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
)

const (
	hostedChartID = "11111111-2222-3333-4444-555555555555"
	cachedChartID = "11111111-2222-3333-4444-666666666666"
	npmFileID     = "11111111-2222-3333-4444-777777777777"
	cachedIndexID = "11111111-2222-3333-4444-888888888888"
	renamedID     = "11111111-2222-3333-4444-999999999999"
	collidingID   = "11111111-2222-3333-4444-aaaaaaaaaaaa"
	replacedID    = "11111111-2222-3333-4444-bbbbbbbbbbbb"
	provenanceID  = "11111111-2222-3333-4444-cccccccccccc"
)

// chartScanDB adds the listing rows a chart scan looks up.
type chartScanDB struct {
	*scanPolicyDB
}

func (chartScanDB) GetRepoComponentBlob(_ context.Context, repoID, id string) (*models.ComponentBlob, error) {
	if repoID != testRepoID {
		return nil, nil
	}

	return map[string]*models.ComponentBlob{
		hostedChartID: {Format: "helm", Name: "app", Version: "1.0.0", Filename: "app-1.0.0.tgz", SHA256: "hosted"},
		cachedChartID: {Format: "helm", Name: "charts/app-1.0.0.tgz", Filename: "charts/app-1.0.0.tgz", SHA256: "cached"},
		cachedIndexID: {Format: "helm", Name: "index.yaml", Filename: "index.yaml", SHA256: "index"},
		renamedID:     {Format: "helm", Name: "charts/latest.tgz", Filename: "charts/latest.tgz", SHA256: "renamed"},
		collidingID:   {Format: "helm", Name: "charts/app-1.0.0-0a1b2c3d.tgz", Filename: "charts/app-1.0.0-0a1b2c3d.tgz", SHA256: "colliding"},
		replacedID:    {Format: "helm", Name: "charts/old.tgz", Filename: "charts/old.tgz", SHA256: "new content"},
		provenanceID:  {Format: "helm", Name: "charts/app-1.0.0.tgz.prov", Filename: "charts/app-1.0.0.tgz.prov", SHA256: "prov"},
		npmFileID:     {Format: "npm", Name: "app", Version: "1.0.0", Filename: "app-1.0.0.tgz", SHA256: "npm"},
	}[id], nil
}

// GetProxyCacheEntry knows the release of the files whose name does not say it;
// charts/app-1.0.0.tgz was cached before releases were recorded.
func (chartScanDB) GetProxyCacheEntry(_ context.Context, repoID, key string) (*models.ProxyCacheEntry, error) {
	blob, ok := map[string]string{
		"charts/latest.tgz":             "renamed",
		"charts/app-1.0.0-0a1b2c3d.tgz": "colliding",
		"charts/old.tgz":                "old content",
		"charts/app-1.0.0.tgz.prov":     "prov",
	}[key]
	if repoID != testRepoID || !ok {
		return nil, nil
	}

	return &models.ProxyCacheEntry{Release: &models.ProxyRelease{Blob: blob, Name: "app", Version: "1.0.0"}}, nil
}

func TestVulnScan_Chart(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		wantFile   string // "" when the request is refused
		wantError  string
	}{
		{name: "hosted", body: scanBody(hostedChartID, "app", "1.0.0", "helm", `["trivy"]`), wantFile: "hosted"},
		{name: "cached by a proxy", body: scanBody(cachedChartID, "app", "1.0.0", "helm", `["trivy"]`), wantFile: "cached"},
		{name: "cached, named as listed", body: scanBody(cachedChartID, "charts/app-1.0.0.tgz", "", "helm", `["trivy"]`), wantFile: "cached"},
		{name: "another cached file", body: scanBody(cachedChartID, "charts/app-2.0.0.tgz", "", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "cached index", body: scanBody(cachedIndexID, "index.yaml", "", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "file name without a version", body: scanBody(renamedID, "app", "1.0.0", "helm", `["trivy"]`), wantFile: "renamed"},
		{name: "file name without a version, as listed", body: scanBody(renamedID, "charts/latest.tgz", "", "helm", `["trivy"]`), wantFile: "renamed"},
		{name: "file name without a version, another version", body: scanBody(renamedID, "app", "2.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "file name with a hash", body: scanBody(collidingID, "charts/app-1.0.0-0a1b2c3d.tgz", "", "helm", `["trivy"]`), wantFile: "colliding"},
		{name: "file name with a hash as the version", body: scanBody(collidingID, "app", "1.0.0-0a1b2c3d", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "release of other content", body: scanBody(replacedID, "app", "1.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "provenance file", body: scanBody(provenanceID, "charts/app-1.0.0.tgz.prov", "", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "hosted without a version", body: scanBody(hostedChartID, "app", "", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "other scanners are left out", body: scanBody(hostedChartID, "app", "1.0.0", "helm", `["osv","grype","trivy"]`), wantFile: "hosted"},
		{name: "no scanner for charts", body: scanBody(hostedChartID, "app", "1.0.0", "helm", `["osv"]`), wantError: "not supported by the requested scanners"},
		{name: "another version", body: scanBody(hostedChartID, "app", "2.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "another cached version", body: scanBody(cachedChartID, "app", "2.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "not a chart", body: scanBody(npmFileID, "app", "1.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
		{name: "not a listing id", body: scanBody("app@1.0.0", "app", "1.0.0", "helm", `["trivy"]`), wantError: "stored chart"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := chartScanDB{newScanPolicyDB()}
			rec := &scanRecorder{calls: map[string]vuln.Package{}}
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{"trivy": rec.backend("trivy")})
			h.db = db

			rw := serveAs(func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") },
				http.MethodPost, "/api/v1/repositories/repo/vuln/scan", tt.body)

			if tt.wantError != "" {
				if rw.Code != http.StatusBadRequest || !strings.Contains(rw.Body.String(), tt.wantError) || len(db.created) != 0 {
					t.Errorf("status = %d (%s), stored %d; want 400 %q and nothing stored", rw.Code, rw.Body, len(db.created), tt.wantError)
				}

				return
			}

			if rw.Code != http.StatusOK {
				t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
			}

			if stored := waitVulnUpdate(t, db.scanPolicyDB); stored.Scanner != "trivy" || stored.ScanStatus != "completed" ||
				stored.PackageName != "app" || stored.PackageVersion != "1.0.0" {
				t.Errorf("stored scan = %+v, want app 1.0.0 completed by trivy", stored)
			}

			if !slices.Equal(rec.ran(), []string{"trivy"}) || rec.calls["trivy"].File != tt.wantFile {
				t.Errorf("trivy scanned %+v, want file %q", rec.calls["trivy"], tt.wantFile)
			}
		})
	}
}
