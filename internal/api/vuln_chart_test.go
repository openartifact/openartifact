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
		npmFileID:     {Format: "npm", Name: "app", Version: "1.0.0", Filename: "app-1.0.0.tgz", SHA256: "npm"},
	}[id], nil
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
