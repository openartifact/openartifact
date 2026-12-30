// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/vuln"
)

const imageDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// imageDB serves one docker repository for the image scan, gate and import tests.
type imageDB struct {
	VulnStore
	auth.EvaluatorStore

	public      bool
	format      string
	targets     []*models.PermissionTarget
	policies    []*models.LicensePolicy
	quarantined bool

	mu     sync.Mutex
	scans  []*models.VulnScanResult
	rescan map[string]bool // result id -> a rescan was requested
}

func (db *imageDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	if name == "missing" {
		return nil, nil
	}

	format := db.format
	if format == "" {
		format = "docker"
	}

	return &models.Repository{ID: testRepoID, Name: name, Format: format, Public: db.public}, nil
}

func (db *imageDB) GetPermissionTargetsForPrincipal(context.Context, string, []string) ([]*models.PermissionTarget, error) {
	return db.targets, nil
}

func (db *imageDB) ListProjectGrantsByUser(context.Context, string) ([]*models.ProjectGrant, error) {
	return nil, nil
}

func (db *imageDB) GetVulnScanResult(_ context.Context, _, artifactID string) (*models.VulnScanResult, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range slices.Backward(db.scans) {
		if s.ArtifactID == artifactID {
			return s, nil
		}
	}

	return nil, nil
}

func (db *imageDB) GetVulnScanResultByScanner(_ context.Context, _, artifactID, scanner string) (*models.VulnScanResult, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range slices.Backward(db.scans) {
		if s.ArtifactID == artifactID && s.Scanner == scanner {
			cp := *s
			cp.RescanRequested = db.rescan[s.ID]

			return &cp, nil
		}
	}

	return nil, nil
}

func (db *imageDB) GetVulnScanResultByID(_ context.Context, _, id string) (*models.VulnScanResult, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range db.scans {
		if s.ID == id {
			return s, nil
		}
	}

	return nil, nil
}

func (db *imageDB) CreateVulnScanResult(_ context.Context, s *models.VulnScanResult) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	for i, old := range db.scans {
		if old.ArtifactID == s.ArtifactID && old.Scanner == s.Scanner {
			s.ID = old.ID
			cp := *s
			db.scans[i] = &cp

			return nil
		}
	}

	s.ID = "00000000-0000-4000-8000-00000000000" + string(rune('0'+len(db.scans)+1))
	cp := *s
	cp.AttemptStartedAt = attemptStart(s)
	db.scans = append(db.scans, &cp)

	return nil
}

func (db *imageDB) StartVulnScanAttempt(_ context.Context, s *models.VulnScanResult, expectedUpdatedAt *time.Time) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	for i, old := range db.scans {
		if old.ArtifactID != s.ArtifactID || old.Scanner != s.Scanner {
			continue
		}
		// As the database: only the version read decides; storeScanning refuses
		// a scan still running within its lease before it gets here.
		if expectedUpdatedAt == nil || !old.UpdatedAt.Equal(*expectedUpdatedAt) {
			return database.ErrVulnScanConflict
		}

		s.ID = old.ID
		cp := *s
		cp.AttemptStartedAt = attemptStart(s)
		db.scans[i] = &cp
		// A new attempt reads the newest SBOM: it meets an earlier request.
		delete(db.rescan, old.ID)
		return nil
	}
	if expectedUpdatedAt != nil {
		return database.ErrVulnScanConflict
	}

	s.ID = "00000000-0000-4000-8000-00000000000" + string(rune('0'+len(db.scans)+1))
	cp := *s
	db.scans = append(db.scans, &cp)
	return nil
}

func (db *imageDB) UpdateVulnScanResult(_ context.Context, s *models.VulnScanResult) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	for i, old := range db.scans {
		if old.ID == s.ID {
			stored := *s
			db.scans[i] = &stored
		}
	}

	return nil
}

func (db *imageDB) DeleteVulnScanResultForAttempt(_ context.Context, _, id, attemptID string) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	// As the database: a request taken meanwhile keeps the row, pending.
	for _, scan := range db.scans {
		if scan.ID == id && scan.AttemptID == attemptID && db.rescan[id] {
			scan.ScanStatus, scan.AttemptID, scan.ScanError = "pending", "", ""
			return nil
		}
	}

	db.scans = slices.DeleteFunc(db.scans, func(scan *models.VulnScanResult) bool {
		return scan.ID == id && scan.AttemptID == attemptID
	})
	return nil
}

func (db *imageDB) RestoreVulnScanResultForAttempt(_ context.Context, before *models.VulnScanResult, attemptID string) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	for i, scan := range db.scans {
		if scan.ID == before.ID && scan.AttemptID == attemptID {
			cp := *before
			db.scans[i] = &cp

			// As the database: a request the attempt met comes back.
			if before.RescanRequested {
				if db.rescan == nil {
					db.rescan = map[string]bool{}
				}

				db.rescan[before.ID] = true
			}
		}
	}
	return nil
}

func (db *imageDB) UpdateVulnScanResultForAttempt(_ context.Context, result *models.VulnScanResult) (bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for i, scan := range db.scans {
		if scan.ID == result.ID && scan.AttemptID == result.AttemptID {
			cp := *result
			db.scans[i] = &cp

			// As the database: the completion never clears a request, and adds
			// one for a scan that is owed again.
			if result.RescanRequested {
				if db.rescan == nil {
					db.rescan = map[string]bool{}
				}

				db.rescan[result.ID] = true
			}

			return true, nil
		}
	}
	return false, nil
}

// RequestVulnRescan and PendingVulnRescan keep the database's rule: only a
// running scan takes a request, an ended one reports it, and only the start of
// the next attempt clears it.
func (db *imageDB) RequestVulnRescan(_ context.Context, _, artifactID, scanner string) (bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range db.scans {
		if s.ArtifactID == artifactID && s.Scanner == scanner && s.ScanStatus == "scanning" {
			if db.rescan == nil {
				db.rescan = map[string]bool{}
			}

			db.rescan[s.ID] = true

			return true, nil
		}
	}

	return false, nil
}

func (db *imageDB) PendingVulnRescan(_ context.Context, resultID string) (bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range db.scans {
		if s.ID == resultID && s.ScanStatus != "scanning" && db.rescan[resultID] {
			return true, nil
		}
	}

	return false, nil
}

// DeferVulnScan keeps the database's rule: a stored result only takes the
// request; an artifact never scanned gets a pending result holding it.
func (db *imageDB) DeferVulnScan(_ context.Context, repoID, artifactID, scanner, packageName, ecosystem string) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.rescan == nil {
		db.rescan = map[string]bool{}
	}

	for _, s := range db.scans {
		if s.ArtifactID == artifactID && s.Scanner == scanner {
			db.rescan[s.ID] = true
			return nil
		}
	}

	now := time.Now()
	s := &models.VulnScanResult{
		ID:           "00000000-0000-4000-8000-00000000000" + string(rune('0'+len(db.scans)+1)),
		RepositoryID: repoID, ArtifactID: artifactID, PackageName: packageName, Ecosystem: ecosystem,
		Scanner: scanner, ScanStatus: "pending", Vulnerabilities: []models.Vulnerability{}, FailedScanners: []string{},
		CreatedAt: now, UpdatedAt: now,
	}
	db.scans = append(db.scans, s)
	db.rescan[s.ID] = true

	return nil
}

// ListVulnRescans keeps the database's rule: an ended scan with a request, or
// a scan still running but last written before abandonedBefore.
func (db *imageDB) ListVulnRescans(
	_ context.Context, ecosystem string, abandonedBefore time.Time, limit int,
) ([]models.VulnRescanTarget, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	var out []models.VulnRescanTarget

	for _, s := range db.scans {
		if !strings.EqualFold(s.Ecosystem, ecosystem) || len(out) == limit {
			continue
		}

		pending := db.rescan[s.ID] && s.ScanStatus != "scanning"
		abandoned := s.ScanStatus == "scanning" && leaseStart(s).Before(abandonedBefore)

		if pending || abandoned {
			out = append(out, models.VulnRescanTarget{RepositoryID: s.RepositoryID, ArtifactID: s.ArtifactID, Scanner: s.Scanner})
		}
	}

	return out, nil
}

func (db *imageDB) IsArtifactQuarantined(context.Context, string, []string) (bool, error) {
	return db.quarantined, nil
}

func (db *imageDB) ListLicensePolicies(context.Context, string) ([]*models.LicensePolicy, error) {
	return db.policies, nil
}

func (db *imageDB) lastScan() *models.VulnScanResult {
	db.mu.Lock()
	defer db.mu.Unlock()

	return db.scans[len(db.scans)-1]
}

// fakeImages serves the components of one image.
type fakeImages struct {
	comps []sbom.Component
}

func (f fakeImages) HasSBOM(context.Context, string, string) (bool, error) {
	return f.comps != nil, nil
}

func (f fakeImages) Components(context.Context, string, string) ([]sbom.Component, error) {
	return f.comps, nil
}

type fakeAttestations struct {
	sum AttestationSummary
}

func (f fakeAttestations) AttestationSummary(context.Context, string, string) (AttestationSummary, error) {
	return f.sum, nil
}

// pkgBackend finds CVE-1 (HIGH) in lodash only.
type pkgBackend struct{}

func (pkgBackend) Name() string { return "osv" }

func (pkgBackend) Scan(_ context.Context, pkg vuln.Package) ([]models.Vulnerability, error) {
	if pkg.Name == "lodash" {
		return []models.Vulnerability{{ID: "CVE-1", Severity: "HIGH"}}, nil
	}

	return nil, nil
}

func newImageHandler(t *testing.T, db *imageDB) *VulnHandler {
	t.Helper()

	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})

	h := NewVulnHandler(db, log, auth.NewEvaluator(db, log, false), nil)
	h.newBackend = func(string) vuln.ScannerBackend { return pkgBackend{} }

	return h
}

func serveImage(h *VulnHandler, p *auth.Principal, method, target, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p != nil {
				r = r.WithContext(middleware.WithPrincipal(r.Context(), p))
			}

			next.ServeHTTP(w, r)
		})
	})
	h.RegisterRoutes(router, "/api/v1/repositories/{name}")

	req := httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body))
	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, req)

	return rw
}

func tokenWith(actions ...string) (*auth.Principal, []*models.PermissionTarget) {
	uid := "11111111-1111-4111-8111-111111111111"

	return &auth.Principal{Username: "ci", UserID: &uid}, []*models.PermissionTarget{
		{ID: "t1", Actions: actions, RepositoryFilter: "*", PathPattern: "*"},
	}
}

func completedScan(id string, vulns ...models.Vulnerability) *models.VulnScanResult {
	now := time.Now()

	return &models.VulnScanResult{
		ID: id, RepositoryID: testRepoID, ArtifactID: imageDigest, Ecosystem: "docker", Scanner: "osv", ScanStatus: "completed",
		Vulnerabilities: vulns, VulnCount: len(vulns), FailedScanners: []string{}, ScannedAt: &now,
	}
}

const (
	gateURL     = "/api/v1/repositories/img/gate?digest=" + imageDigest
	scanGateURL = "/api/v1/repositories/img/vuln/scans/00000000-0000-4000-8000-000000000001/gate?min_priority=high"
	importURL   = "/api/v1/repositories/img/vuln/scans/import"
)

func decodeImageBody(t *testing.T, rw *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var out map[string]any
	if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", rw.Body.String(), err)
	}

	return out
}

func checkResults(t *testing.T, body map[string]any) map[string]bool {
	t.Helper()

	out := map[string]bool{}

	checks, _ := body["checks"].([]any)
	for _, c := range checks {
		m := c.(map[string]any)
		out[m["name"].(string)] = m["pass"].(bool)
	}

	return out
}

func TestDigestGateAggregation(t *testing.T) {
	blockGPL := &models.LicensePolicy{ID: "p1", Name: "no-gpl", Action: "block", Enabled: true, DeniedLicenses: []string{"GPL-3.0-only"}}
	gplImage := fakeImages{comps: []sbom.Component{{Name: "x", Licenses: []string{"GPL-3.0-only"}}}}
	mitImage := fakeImages{comps: []sbom.Component{{Name: "x", Licenses: []string{"MIT"}}}}
	allowMIT := &models.LicensePolicy{ID: "p2", Name: "mit only", Action: "block", Enabled: true, AllowedLicenses: []string{"MIT"}}
	mixedImage := fakeImages{comps: []sbom.Component{
		{Name: "x", Licenses: []string{"MIT"}},
		{Name: "y", Licenses: []string{"GPL-3.0-only"}},
	}}

	tests := []struct {
		name        string
		scans       []*models.VulnScanResult
		quarantined bool
		policies    []*models.LicensePolicy
		images      ImageSBOMs
		att         *AttestationSummary
		query       string
		wantPass    bool
		wantStatus  string
		wantFailing string
		wantChecks  []string
	}{
		{name: "no scan fails with a reason", wantStatus: "none", wantFailing: "vulnerabilities",
			wantChecks: []string{"vulnerabilities", "license", "quarantine"}},
		{name: "clean scan passes", scans: []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			wantPass: true, wantStatus: "completed"},
		{name: "a high finding fails the default criteria", scans: []*models.VulnScanResult{
			completedScan("00000000-0000-4000-8000-000000000001", models.Vulnerability{ID: "CVE-1", Severity: "HIGH"}),
		}, wantStatus: "completed", wantFailing: "vulnerabilities"},
		{name: "a low finding passes the default criteria", scans: []*models.VulnScanResult{
			completedScan("00000000-0000-4000-8000-000000000001", models.Vulnerability{ID: "CVE-1", Severity: "LOW"}),
		}, wantPass: true, wantStatus: "completed"},
		{name: "explicit criteria replace the default", scans: []*models.VulnScanResult{
			completedScan("00000000-0000-4000-8000-000000000001", models.Vulnerability{ID: "CVE-1", Severity: "LOW"}),
		}, query: "&min_priority=low", wantStatus: "completed", wantFailing: "vulnerabilities"},
		{name: "the latest scan decides", scans: []*models.VulnScanResult{
			completedScan("00000000-0000-4000-8000-000000000001", models.Vulnerability{ID: "CVE-1", Severity: "CRITICAL"}),
			completedScan("00000000-0000-4000-8000-000000000002"),
		}, wantPass: true, wantStatus: "completed"},
		{name: "a scan in progress is no pass", scans: []*models.VulnScanResult{
			{ID: "00000000-0000-4000-8000-000000000001", ArtifactID: imageDigest, ScanStatus: "scanning"},
		}, wantStatus: "scanning", wantFailing: "vulnerabilities"},
		{name: "quarantine fails the image", scans: []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			quarantined: true, wantStatus: "completed", wantFailing: "quarantine"},
		{
			name:        "a blocking license in the SBOM fails",
			scans:       []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			policies:    []*models.LicensePolicy{blockGPL},
			images:      gplImage,
			wantStatus:  "completed",
			wantFailing: "license",
		},
		{
			name:       "a compliant SBOM passes the license check",
			scans:      []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			policies:   []*models.LicensePolicy{blockGPL},
			images:     mitImage,
			wantPass:   true,
			wantStatus: "completed",
		},
		{
			name:        "one allowed component does not admit another",
			scans:       []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			policies:    []*models.LicensePolicy{allowMIT},
			images:      mixedImage,
			wantStatus:  "completed",
			wantFailing: "license",
		},
		{
			name:        "a blocking policy without an SBOM fails",
			scans:       []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			policies:    []*models.LicensePolicy{blockGPL},
			wantStatus:  "completed",
			wantFailing: "license",
		},
		{name: "no attestations fails when the lookup is wired", scans: []*models.VulnScanResult{
			completedScan("00000000-0000-4000-8000-000000000001"),
		}, att: &AttestationSummary{}, wantStatus: "completed", wantFailing: "attestations",
			wantChecks: []string{"vulnerabilities", "license", "quarantine", "attestations"}},
		{name: "a failed verification fails", scans: []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			att: &AttestationSummary{Total: 2, Verified: 1, Failed: 1}, wantStatus: "completed", wantFailing: "attestations"},
		{name: "verified attestations pass", scans: []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")},
			att: &AttestationSummary{Total: 2, Verified: 2}, wantPass: true, wantStatus: "completed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &imageDB{scans: tt.scans, quarantined: tt.quarantined, policies: tt.policies}
			h := newImageHandler(t, db)

			if tt.images != nil {
				h.WithImages(tt.images)
			}

			if tt.att != nil {
				h.WithAttestations(fakeAttestations{sum: *tt.att})
			}

			rw := serveImage(h, adminPrincipal(), http.MethodGet, gateURL+tt.query, "")
			if rw.Code != http.StatusOK {
				t.Fatalf("status = %d (%s)", rw.Code, rw.Body.String())
			}

			body := decodeImageBody(t, rw)
			if body["pass"] != tt.wantPass || body["scan_status"] != tt.wantStatus {
				t.Fatalf("pass/scan_status = %v/%v, want %v/%s: %s", body["pass"], body["scan_status"], tt.wantPass, tt.wantStatus, rw.Body)
			}

			results := checkResults(t, body)
			for name, pass := range results {
				if pass != (name != tt.wantFailing) {
					t.Errorf("check %s pass = %v (failing = %q)", name, pass, tt.wantFailing)
				}
			}

			if tt.wantFailing != "" && !strings.HasPrefix(body["reason"].(string), tt.wantFailing+": ") {
				t.Errorf("reason = %v", body["reason"])
			}

			for _, name := range tt.wantChecks {
				if _, ok := results[name]; !ok {
					t.Errorf("check %s missing from %v", name, results)
				}
			}
		})
	}
}

func TestDigestGateRejections(t *testing.T) {
	tests := []struct {
		name   string
		target string
		format string
		want   int
	}{
		{"no digest", "/api/v1/repositories/img/gate", "", http.StatusBadRequest},
		{"bad digest", "/api/v1/repositories/img/gate?digest=latest", "", http.StatusBadRequest},
		{"not a docker repository", gateURL, "npm", http.StatusBadRequest},
		{"unknown repository", "/api/v1/repositories/missing/gate?digest=" + imageDigest, "", http.StatusNotFound},
		{"bad criteria", gateURL + "&epss_min=7", "", http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newImageHandler(t, &imageDB{format: tt.format})

			if rw := serveImage(h, adminPrincipal(), http.MethodGet, tt.target, ""); rw.Code != tt.want {
				t.Fatalf("status = %d, want %d (%s)", rw.Code, tt.want, rw.Body)
			}
		})
	}
}

func TestGateReadAccess(t *testing.T) {
	reader, readTargets := tokenWith("read")
	writer, writeTargets := tokenWith("write")
	scan := completedScan("00000000-0000-4000-8000-000000000001")

	tests := []struct {
		name      string
		principal *auth.Principal
		targets   []*models.PermissionTarget
		public    bool
		want      int
	}{
		{"read token", reader, readTargets, false, http.StatusOK},
		{"token without read", writer, writeTargets, false, http.StatusForbidden},
		{"anonymous on a private repository", &auth.Principal{IsAnonymous: true}, nil, false, http.StatusForbidden},
		{"anonymous on a public repository", &auth.Principal{IsAnonymous: true}, nil, true, http.StatusOK},
		{"no principal", nil, nil, true, http.StatusForbidden},
	}

	for _, tt := range tests {
		for _, target := range []string{gateURL, scanGateURL} {
			t.Run(tt.name+" "+target, func(t *testing.T) {
				h := newImageHandler(t, &imageDB{targets: tt.targets, public: tt.public, scans: []*models.VulnScanResult{scan}})

				if rw := serveImage(h, tt.principal, http.MethodGet, target, ""); rw.Code != tt.want {
					t.Fatalf("status = %d, want %d (%s)", rw.Code, tt.want, rw.Body)
				}
			})
		}
	}
}

func TestScanGateCarriesChecks(t *testing.T) {
	db := &imageDB{scans: []*models.VulnScanResult{completedScan("00000000-0000-4000-8000-000000000001")}}

	rw := serveImage(newImageHandler(t, db), adminPrincipal(), http.MethodGet, scanGateURL, "")
	if rw.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
	}

	body := decodeImageBody(t, rw)
	if results := checkResults(t, body); len(results) != 1 || !results["vulnerabilities"] || body["pass"] != true {
		t.Errorf("body = %v", body)
	}
}

const sarifBody = `{"version":"2.1.0","runs":[{"tool":{"driver":{"rules":[{"id":"CVE-2024-1","properties":{"security-severity":"9.1"}}]}},` +
	`"results":[{"ruleId":"CVE-2024-1","level":"error","message":{"text":"m"}}]}]}`

func scanImportBody(format, digest, result string) string {
	return `{"format":"` + format + `","digest":"` + digest + `","result":` + result + `}`
}

func TestImportScan(t *testing.T) {
	writer, writeTargets := tokenWith("write")
	reader, readTargets := tokenWith("read")

	t.Run("a SARIF scan is stored as a completed external scan and gates", func(t *testing.T) {
		db := &imageDB{targets: writeTargets}
		h := newImageHandler(t, db)

		rw := serveImage(h, writer, http.MethodPost, importURL, scanImportBody("sarif", imageDigest, sarifBody))
		if rw.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
		}

		scan := db.lastScan()
		if scan.Scanner != "external:sarif" || scan.ScanStatus != "completed" || scan.ArtifactID != imageDigest ||
			scan.CriticalCount != 1 || scan.VulnCount != 1 {
			t.Errorf("stored scan = %+v", scan)
		}

		gate := serveImage(h, adminPrincipal(), http.MethodGet, gateURL, "")
		if body := decodeImageBody(t, gate); body["pass"] != false || body["scan_status"] != "completed" {
			t.Errorf("gate after import = %v", body)
		}
	})

	t.Run("the scanner label names the source", func(t *testing.T) {
		db := &imageDB{targets: writeTargets}
		body := `{"format":"oa","digest":"` + imageDigest + `","scanner":"clair","result":{"vulnerabilities":[]}}`

		if rw := serveImage(newImageHandler(t, db), writer, http.MethodPost, importURL, body); rw.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
		}

		if got := db.lastScan().Scanner; got != "external:clair" {
			t.Errorf("scanner = %q", got)
		}
	})

	rejections := []struct {
		name      string
		principal *auth.Principal
		targets   []*models.PermissionTarget
		target    string
		body      string
		format    string
		want      int
	}{
		{
			"read access is not enough",
			reader,
			readTargets,
			importURL,
			scanImportBody("sarif", imageDigest, sarifBody),
			"",
			http.StatusForbidden,
		},
		{
			"anonymous",
			&auth.Principal{IsAnonymous: true},
			nil,
			importURL,
			scanImportBody("sarif", imageDigest, sarifBody),
			"",
			http.StatusForbidden,
		},
		{"unknown repository", writer, writeTargets, "/api/v1/repositories/missing/vuln/scans/import",
			scanImportBody("sarif", imageDigest, sarifBody), "", http.StatusNotFound},
		{
			"not a docker repository",
			writer,
			writeTargets,
			importURL,
			scanImportBody("sarif", imageDigest, sarifBody),
			"npm",
			http.StatusBadRequest,
		},
		{"unknown format", writer, writeTargets, importURL, scanImportBody("xml", imageDigest, `{}`), "", http.StatusUnprocessableEntity},
		{"bad digest", writer, writeTargets, importURL, scanImportBody("sarif", "latest", sarifBody), "", http.StatusUnprocessableEntity},
		{
			"unreadable result",
			writer,
			writeTargets,
			importURL,
			scanImportBody("sarif", imageDigest, `{"version":"1.0"}`),
			"",
			http.StatusUnprocessableEntity,
		},
		{"bad label", writer, writeTargets, importURL,
			`{"format":"oa","digest":"` + imageDigest + `","scanner":"Bad Label","result":{}}`, "", http.StatusUnprocessableEntity},
		{
			"no result",
			writer,
			writeTargets,
			importURL,
			`{"format":"oa","digest":"` + imageDigest + `"}`,
			"",
			http.StatusUnprocessableEntity,
		},
		{"not JSON", writer, writeTargets, importURL, `nope`, "", http.StatusBadRequest},
	}

	for _, tt := range rejections {
		t.Run(tt.name, func(t *testing.T) {
			db := &imageDB{targets: tt.targets, format: tt.format}

			rw := serveImage(newImageHandler(t, db), tt.principal, http.MethodPost, tt.target, tt.body)
			if rw.Code != tt.want {
				t.Fatalf("status = %d, want %d (%s)", rw.Code, tt.want, rw.Body)
			}

			if len(db.scans) != 0 {
				t.Errorf("a rejected import stored %d scan(s)", len(db.scans))
			}
		})
	}
}

func TestImageScanFromIngestedComponents(t *testing.T) {
	const scanURL = "/api/v1/repositories/img/vuln/scan"

	body := func(artifact string) string {
		return `{"ecosystem":"docker","artifact_id":"` + artifact + `","scanner":"osv"}`
	}

	t.Run("scans every covered package of the SBOM", func(t *testing.T) {
		db := &imageDB{}
		h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{
			{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"},
			{Name: "express", PURL: "pkg:npm/express@4.0.0"},
			{Name: "musl", PURL: "pkg:apk/alpine/musl@1.2.3"},
		}})

		rw := serveImage(h, adminPrincipal(), http.MethodPost, scanURL, body(imageDigest))
		if rw.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
		}

		if !h.tasks.Shutdown(10 * time.Second) {
			t.Fatal("scan did not finish")
		}

		scan := db.lastScan()
		if scan.ScanStatus != "completed" || scan.VulnCount != 1 || scan.HighCount != 1 || scan.ArtifactID != imageDigest ||
			scan.Ecosystem != "docker" {
			t.Fatalf("scan = %+v", scan)
		}

		if scan.Vulnerabilities[0].Package != "lodash@4.17.20" || !strings.Contains(scan.ScanError, "1 apk") {
			t.Errorf("finding package = %q, scan error = %q", scan.Vulnerabilities[0].Package, scan.ScanError)
		}
	})

	t.Run("an SBOM without a covered package is a failed scan, never a clean one", func(t *testing.T) {
		db := &imageDB{}
		h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "musl", PURL: "pkg:apk/alpine/musl@1.2.3"}}})

		if rw := serveImage(h, adminPrincipal(), http.MethodPost, scanURL, body(imageDigest)); rw.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
		}

		h.tasks.Shutdown(10 * time.Second)

		if scan := db.lastScan(); scan.ScanStatus != "failed" || scan.ScanError == "" {
			t.Errorf("scan = %+v", scan)
		}
	})

	rejections := []struct {
		name     string
		artifact string
		images   ImageSBOMs
		format   string
		want     int
	}{
		{"no SBOM", imageDigest, fakeImages{}, "", http.StatusUnprocessableEntity},
		{"images not wired", imageDigest, nil, "", http.StatusUnprocessableEntity},
		{"artifact is not a digest", "img:latest", fakeImages{comps: []sbom.Component{{}}}, "", http.StatusBadRequest},
		{"not a docker repository", imageDigest, fakeImages{comps: []sbom.Component{{}}}, "npm", http.StatusBadRequest},
	}

	for _, tt := range rejections {
		t.Run(tt.name, func(t *testing.T) {
			db := &imageDB{format: tt.format}
			h := newImageHandler(t, db)

			if tt.images != nil {
				h.WithImages(tt.images)
			}

			if rw := serveImage(h, adminPrincipal(), http.MethodPost, scanURL, body(tt.artifact)); rw.Code != tt.want {
				t.Fatalf("status = %d, want %d (%s)", rw.Code, tt.want, rw.Body)
			}

			if len(db.scans) != 0 {
				t.Errorf("a refused scan stored a row")
			}
		})
	}
}

// swappableImages serves the components of the newest SBOM; the first read
// waits for release, so an SBOM can be committed after a scan read the old one.
type swappableImages struct {
	mu          sync.Mutex
	comps       []sbom.Component
	reads       int
	read        chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
}

// letGo releases the first read; the test and its cleanup may both call it.
func (f *swappableImages) letGo() {
	f.releaseOnce.Do(func() { close(f.release) })
}

func (f *swappableImages) HasSBOM(context.Context, string, string) (bool, error) { return true, nil }

func (f *swappableImages) Components(context.Context, string, string) ([]sbom.Component, error) {
	f.mu.Lock()
	comps := f.comps
	f.reads++
	first := f.reads == 1
	f.mu.Unlock()

	if first {
		close(f.read)
		<-f.release
	}

	return comps, nil
}

func (f *swappableImages) commit(comps []sbom.Component) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.comps = comps
}

// receiveWithin waits for ch and fails the test at the caller's line once d has passed.
func receiveWithin(t *testing.T, ch <-chan struct{}, d time.Duration, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("timed out after %v waiting for %s", d, what)
	}
}

// An SBOM committed while a scan of the image runs, after that scan read the
// old components, is followed by another scan: the stored result ends up with
// the findings of the newest SBOM, never only those of the stale one.
func TestScanImageDuringARunningScanIsFollowedByARescan(t *testing.T) {
	db := &imageDB{}
	images := &swappableImages{
		comps:   []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}},
		read:    make(chan struct{}),
		release: make(chan struct{}),
	}
	h := newImageHandler(t, db).WithImages(images)
	// However the test ends, the blocked first read gets out and the scans drain.
	t.Cleanup(func() {
		images.letGo()
		h.tasks.Shutdown(10 * time.Second)
	})

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	receiveWithin(t, images.read, 10*time.Second, "the first scan to read the SBOM")

	images.commit([]sbom.Component{{Name: "express", PURL: "pkg:npm/express@4.0.0"}})

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatalf("an SBOM arriving during a scan was refused: %v", err)
	}

	images.letGo()

	deadline := time.Now().Add(10 * time.Second)

	for {
		images.mu.Lock()
		reads := images.reads
		images.mu.Unlock()

		if scan := db.lastScan(); reads == 2 && scan.ScanStatus == "completed" {
			if scan.VulnCount != 0 || len(db.scans) != 1 {
				t.Fatalf("result after the rescan = %+v (%d rows), want the newest SBOM's (no findings) in one row", scan, len(db.scans))
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("no rescan of the newest SBOM: %d component reads, last scan %+v", reads, db.lastScan())
		}

		time.Sleep(10 * time.Millisecond)
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("scans did not finish")
	}

	if len(h.scanSem) != 0 {
		t.Errorf("%d scan slots still taken after the scans ended", len(h.scanSem))
	}
}

func TestImageRescanKeepsTheStoredResult(t *testing.T) {
	const scanURL = "/api/v1/repositories/img/vuln/scan"

	reqBody := `{"ecosystem":"docker","artifact_id":"` + imageDigest + `","scanner":"osv"}`
	lodash := []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}
	express := []sbom.Component{{Name: "express", PURL: "pkg:npm/express@4.0.0"}}

	// scan runs one scan of the image with comps as its SBOM, checks the
	// answer while it runs and returns the stored result once it ended.
	scan := func(t *testing.T, db *imageDB, comps []sbom.Component, check func(map[string]any)) *models.VulnScanResult {
		t.Helper()

		h := newImageHandler(t, db).WithImages(fakeImages{comps: comps})

		rw := serveImage(h, adminPrincipal(), http.MethodPost, scanURL, reqBody)
		if rw.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rw.Code, rw.Body)
		}

		if check != nil {
			check(decodeImageBody(t, rw))
		}

		if !h.tasks.Shutdown(10 * time.Second) {
			t.Fatal("scan did not finish")
		}

		return db.lastScan()
	}

	t.Run("the same findings only move the scan date", func(t *testing.T) {
		db := &imageDB{}
		first := scan(t, db, lodash, nil)
		firstAt := *first.ScannedAt

		second := scan(t, db, lodash, func(resp map[string]any) {
			// While the rescan runs the stored findings stay visible.
			if resp["scan_status"] != "scanning" || resp["vuln_count"] != float64(1) {
				t.Errorf("answer during the rescan = %v, want scanning with the stored finding", resp)
			}
		})

		if len(db.scans) != 1 || second.ID != first.ID {
			t.Fatalf("rescan stored %d rows (ids %q, %q), want the one row reused", len(db.scans), first.ID, second.ID)
		}

		if second.ScanStatus != "completed" || second.VulnCount != 1 || second.HighCount != 1 ||
			!slices.EqualFunc(
				second.Vulnerabilities,
				first.Vulnerabilities,
				func(a, b models.Vulnerability) bool { return a.ID == b.ID && a.Package == b.Package },
			) {
			t.Errorf("rescan changed the findings: %+v", second)
		}

		if !second.ScannedAt.After(firstAt) {
			t.Errorf("scan date %v not moved past %v", second.ScannedAt, firstAt)
		}
	})

	t.Run("different findings replace the stored ones", func(t *testing.T) {
		db := &imageDB{}
		first := scan(t, db, lodash, nil)
		second := scan(t, db, express, nil)

		if len(db.scans) != 1 || second.ID != first.ID {
			t.Fatalf("rescan stored %d rows, want the one row reused", len(db.scans))
		}

		if second.ScanStatus != "completed" || second.VulnCount != 0 || second.HighCount != 0 || len(second.Vulnerabilities) != 0 {
			t.Errorf("rescan kept stale findings: %+v", second)
		}
	})
}

func TestSameScanResult(t *testing.T) {
	at := time.Now()
	a := models.Vulnerability{ID: "CVE-1", Severity: "HIGH", Package: "a@1"}
	b := models.Vulnerability{ID: "CVE-2", Severity: "LOW", Package: "b@1"}
	stored := &models.VulnScanResult{
		ScannedAt:       &at,
		Vulnerabilities: []models.Vulnerability{a, b},
		FailedScanners:  []string{"grype", "trivy"},
	}

	tests := []struct {
		name   string
		stored *models.VulnScanResult
		err    string
		failed []string
		vulns  []models.Vulnerability
		want   bool
	}{
		{"same findings in another order", stored, "", []string{"trivy", "grype"}, []models.Vulnerability{b, a}, true},
		{"a finding less", stored, "", []string{"grype", "trivy"}, []models.Vulnerability{a}, false},
		{
			"a field differs",
			stored,
			"",
			[]string{"grype", "trivy"},
			[]models.Vulnerability{a, {ID: "CVE-2", Severity: "HIGH", Package: "b@1"}},
			false,
		},
		{"another scan error", stored, "scanner down", []string{"grype", "trivy"}, []models.Vulnerability{a, b}, false},
		{"other failed scanners", stored, "", []string{"grype"}, []models.Vulnerability{a, b}, false},
		{"never scanned before", &models.VulnScanResult{}, "", nil, nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sameScanResult(tt.stored, tt.err, tt.failed, tt.vulns); got != tt.want {
				t.Errorf("sameScanResult = %v, want %v", got, tt.want)
			}
		})
	}
}

// The recovery starts again the image scans a stop left behind: one that ended
// with a rescan request no follow-up met, and one abandoned while running. A
// scan still running within its lease is left alone.
// The scan an SBOM starts runs the configured scanners; one that is not
// installed is a recorded failure, not an osv scan.
func TestScanImageRunsTheConfiguredScanners(t *testing.T) {
	db := &imageDB{}
	h := newImageHandler(t, db).
		WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}}).
		WithImageScanners([]string{"trivy"})
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	missing := filepath.Join(t.TempDir(), "trivy")
	h.newBackend = vuln.NewRegistry(log, vuln.Options{CacheDir: t.TempDir(), Trivy: vuln.TrivyOptions{Path: missing}}).Backend

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the scan did not finish")
	}

	scan := db.lastScan()
	if scan.Scanner != "trivy" || scan.ScanStatus != "failed" || !strings.Contains(scan.ScanError, vuln.CodeScannerUnavailable) {
		t.Fatalf("scan = scanner %q status %q error %q, want a failed trivy scan with %s",
			scan.Scanner, scan.ScanStatus, scan.ScanError, vuln.CodeScannerUnavailable)
	}
}

func TestRecoverRescansStartsTheScansAStopLeftBehind(t *testing.T) {
	const (
		otherDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		liveDigest  = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	)

	long := time.Now().Add(-2 * scanLease(vuln.ImageEcosystem))

	pending := completedScan("00000000-0000-4000-8000-000000000001")
	pending.UpdatedAt = long

	abandoned := completedScan("00000000-0000-4000-8000-000000000002")
	abandoned.ArtifactID, abandoned.ScanStatus, abandoned.ScannedAt, abandoned.UpdatedAt = otherDigest, "scanning", nil, long
	abandoned.AttemptID = "0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

	live := completedScan("00000000-0000-4000-8000-000000000003")
	live.ArtifactID, live.ScanStatus, live.ScannedAt, live.UpdatedAt = liveDigest, "scanning", nil, time.Now()

	db := &imageDB{
		scans:  []*models.VulnScanResult{pending, abandoned, live},
		rescan: map[string]bool{pending.ID: true},
	}
	h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})

	h.RecoverRescans(t.Context())

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("scans did not finish")
	}

	db.mu.Lock()
	defer db.mu.Unlock()

	for _, s := range db.scans[:2] {
		if s.ScanStatus != "completed" || s.VulnCount != 1 {
			t.Errorf("scan of %s = %s with %d findings, want completed with the SBOM's finding", s.ArtifactID, s.ScanStatus, s.VulnCount)
		}
	}

	if db.rescan[pending.ID] {
		t.Error("the request is still pending after the scan that meets it ran")
	}

	if db.scans[2].ScanStatus != "scanning" {
		t.Errorf("the live scan was taken over: %+v", db.scans[2])
	}
}

// An SBOM whose scan cannot start (every scan slot taken) is not lost: the
// scan is recorded as owed, the gate sees it pending, and the recovery runs it
// once a slot is free.
func TestScanImageWithoutAFreeSlotIsRecordedAndRecovered(t *testing.T) {
	db := &imageDB{}
	h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})

	for range maxConcurrentVulnScans {
		h.scanSem <- struct{}{}
	}

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatalf("a scan that could not start was not recorded: %v", err)
	}

	if scan := db.lastScan(); scan.ScanStatus != "pending" || !db.rescan[scan.ID] {
		t.Fatalf("stored = %+v (request %t), want a pending result holding the request", scan, db.rescan[scan.ID])
	}

	for range maxConcurrentVulnScans {
		<-h.scanSem
	}

	h.RecoverRescans(t.Context())

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the recovered scan did not finish")
	}

	if scan := db.lastScan(); len(db.scans) != 1 || scan.ScanStatus != "completed" || scan.VulnCount != 1 || db.rescan[scan.ID] {
		t.Fatalf("after the recovery: %+v (%d rows, request %t), want the one row completed with the SBOM's finding",
			scan, len(db.scans), db.rescan[scan.ID])
	}
}

// A scan of an image that is already running answers 409, as for a package,
// releases the slot it reserved and leaves the running scan alone.
func TestImageScanWhileOneRunsIsAConflict(t *testing.T) {
	const scanURL = "/api/v1/repositories/img/vuln/scan"

	running := completedScan("00000000-0000-4000-8000-000000000001")
	running.ScanStatus, running.ScannedAt, running.UpdatedAt = "scanning", nil, time.Now()
	running.AttemptID = "0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

	db := &imageDB{scans: []*models.VulnScanResult{running}}
	h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})

	rw := serveImage(
		h,
		adminPrincipal(),
		http.MethodPost,
		scanURL,
		`{"ecosystem":"docker","artifact_id":"`+imageDigest+`","scanner":"osv"}`,
	)
	if rw.Code != http.StatusConflict || !strings.Contains(rw.Body.String(), `"conflict"`) {
		t.Fatalf("status = %d (%s), want 409 conflict", rw.Code, rw.Body)
	}

	if len(h.scanSem) != 0 {
		t.Error("the refused scan kept its scan slot")
	}

	if scan := db.lastScan(); scan.ScanStatus != "scanning" || scan.AttemptID != running.AttemptID {
		t.Errorf("the running scan was touched: %+v", scan)
	}
}

// Undoing the takeover of an abandoned image scan (its new attempt could not be
// queued) leaves the row failed and asking the rescan recovery for the scan it
// still owes, even when no request was stored; an undo whose attempt a newer
// one took over changes nothing.
func TestUndoneTakeoverOfAnAbandonedImageScanIsRecovered(t *testing.T) {
	abandonedScan := func() *models.VulnScanResult {
		s := completedScan("00000000-0000-4000-8000-000000000001")
		s.ScanStatus, s.ScannedAt = "scanning", nil
		s.UpdatedAt = time.Now().Add(-2 * scanLease(vuln.ImageEcosystem))
		s.AttemptID = "0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

		return s
	}

	t.Run("the undo asks for the scan again", func(t *testing.T) {
		db := &imageDB{scans: []*models.VulnScanResult{abandonedScan()}}
		h := newImageHandler(t, db)

		scan := &models.VulnScanResult{RepositoryID: testRepoID, ArtifactID: imageDigest, PackageName: imageDigest,
			Ecosystem: "docker", Scanner: "osv", ScanStatus: "scanning"}

		undo, err := h.storeScanning(t.Context(), scan, false)
		if err != nil {
			t.Fatal(err)
		}

		if err := undo(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := db.lastScan(); got.ScanStatus != "failed" || !db.rescan[got.ID] {
			t.Fatalf("after the undo: %+v (request %t), want failed and asking for a rescan", got, db.rescan[got.ID])
		}

		if targets, _ := db.ListVulnRescans(t.Context(), "docker", time.Now(), 10); len(targets) != 1 {
			t.Fatalf("recovery lists %+v, want the undone image scan", targets)
		}
	})

	t.Run("a superseded undo changes nothing", func(t *testing.T) {
		db := &imageDB{scans: []*models.VulnScanResult{abandonedScan()}}
		h := newImageHandler(t, db)

		scan := &models.VulnScanResult{RepositoryID: testRepoID, ArtifactID: imageDigest, PackageName: imageDigest,
			Ecosystem: "docker", Scanner: "osv", ScanStatus: "scanning"}

		undo, err := h.storeScanning(t.Context(), scan, false)
		if err != nil {
			t.Fatal(err)
		}

		db.mu.Lock()
		db.scans[0].AttemptID = "1d2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f5a" // a replacement attempt took the row
		db.mu.Unlock()

		if err := undo(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := db.lastScan(); got.ScanStatus != "scanning" || db.rescan[got.ID] {
			t.Fatalf("a superseded undo touched the row: %+v (request %t)", got, db.rescan[got.ID])
		}
	})
}

// flakyImages fails to read the SBOM until healed, with err (default: a
// blob store outage).
type flakyImages struct {
	mu     sync.Mutex
	healed bool
	reads  int
	comps  []sbom.Component
	err    error
}

func (f *flakyImages) HasSBOM(context.Context, string, string) (bool, error) { return true, nil }

func (f *flakyImages) Components(context.Context, string, string) ([]sbom.Component, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++
	if !f.healed && f.err != nil {
		return nil, f.err
	}

	if !f.healed {
		return nil, errors.New("blob store unavailable")
	}

	return f.comps, nil
}

func (f *flakyImages) heal() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.healed = true
}

// An image scan that cannot read its SBOM is stored failed but stays owed: the
// request comes back with the failure (no follow-up at once, which would spin),
// and the rescan recovery scans the image once the SBOM reads again.
func TestImageScanWhoseSBOMCannotBeReadStaysOwed(t *testing.T) {
	db := &imageDB{}
	images := &flakyImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}}
	h := newImageHandler(t, db).WithImages(images)

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the scan did not finish")
	}

	if scan := db.lastScan(); scan.ScanStatus != "failed" || !db.rescan[scan.ID] || images.reads != 1 {
		t.Fatalf("after a failed read: %+v (request %t, %d reads), want failed, owed, read once",
			scan, db.rescan[scan.ID], images.reads)
	}

	images.heal()

	h = newImageHandler(t, db).WithImages(images)
	h.RecoverRescans(t.Context())

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the recovered scan did not finish")
	}

	if scan := db.lastScan(); scan.ScanStatus != "completed" || scan.VulnCount != 1 || db.rescan[scan.ID] {
		t.Fatalf("after the recovery: %+v (request %t), want completed with the finding and no request", scan, db.rescan[scan.ID])
	}
}

// owedDB lists the image as owed whatever its row holds (a listing gone stale),
// can meet the request between the read and the write of a start, and counts
// the starts that were written.
type owedDB struct {
	*imageDB

	staleListing    bool
	meetBeforeWrite bool
	starts          int
}

func (db *owedDB) ListVulnRescans(
	ctx context.Context, ecosystem string, abandonedBefore time.Time, limit int,
) ([]models.VulnRescanTarget, error) {
	if db.staleListing {
		return []models.VulnRescanTarget{{RepositoryID: testRepoID, ArtifactID: imageDigest, Scanner: "osv"}}, nil
	}

	return db.imageDB.ListVulnRescans(ctx, ecosystem, abandonedBefore, limit)
}

func (db *owedDB) GetVulnScanResultByScanner(ctx context.Context, repoID, artifactID, scanner string) (*models.VulnScanResult, error) {
	r, err := db.imageDB.GetVulnScanResultByScanner(ctx, repoID, artifactID, scanner)

	if db.meetBeforeWrite && r != nil {
		// Another scan starts and ends after the read: it meets the request
		// and moves the version.
		db.mu.Lock()
		delete(db.rescan, r.ID)
		db.scans[0].UpdatedAt = time.Now().Add(time.Second)
		db.mu.Unlock()
	}

	return r, err
}

func (db *owedDB) StartVulnScanAttempt(ctx context.Context, s *models.VulnScanResult, expectedUpdatedAt *time.Time) error {
	err := db.imageDB.StartVulnScanAttempt(ctx, s, expectedUpdatedAt)
	if err == nil {
		db.starts++
	}

	return err
}

// The scans nobody asked for just now (the rescan recovery and the follow-up
// of a request) start only over a row that still owes a scan, checked on the
// version the start writes over; a manual scan starts over any ended row.
func TestOwedScansStartOnlyWhileTheRowOwesOne(t *testing.T) {
	recovery := func(t *testing.T, h *VulnHandler, _ *models.VulnScanResult) {
		t.Helper()
		h.RecoverRescans(t.Context())
	}
	followUp := func(t *testing.T, h *VulnHandler, row *models.VulnScanResult) {
		t.Helper()

		// The follow-up runs in the slot of the scan that just ended.
		if !h.reserveScanSlot() {
			t.Fatal("no free scan slot")
		}

		done := *row
		if !h.startFollowUpScan(t.Context(), &done) {
			h.releaseScanSlot()
		}
	}
	manual := func(t *testing.T, h *VulnHandler, _ *models.VulnScanResult) {
		t.Helper()

		if _, err := h.startImageScan(t.Context(), testRepoID, imageDigest, []string{"osv"}, false); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name            string
		requested       bool
		staleListing    bool
		meetBeforeWrite bool
		start           func(*testing.T, *VulnHandler, *models.VulnScanResult)
		wantStarts      int
	}{
		{name: "recovery of a pending request", requested: true, start: recovery, wantStarts: 1},
		{name: "recovery after the request was met", staleListing: true, start: recovery},
		{name: "recovery when the request is met before the write", requested: true, meetBeforeWrite: true, start: recovery},
		{name: "follow-up of a pending request", requested: true, start: followUp, wantStarts: 1},
		{name: "follow-up after the request was met", start: followUp},
		{name: "follow-up when the request is met before the write", requested: true, meetBeforeWrite: true, start: followUp},
		{name: "a manual scan owes nothing to start", start: manual, wantStarts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := completedScan("00000000-0000-4000-8000-000000000001")
			row.UpdatedAt = time.Now().Add(-time.Minute)

			db := &owedDB{imageDB: &imageDB{scans: []*models.VulnScanResult{row}, rescan: map[string]bool{row.ID: tc.requested}},
				staleListing: tc.staleListing, meetBeforeWrite: tc.meetBeforeWrite}
			h := newImageHandler(
				t,
				db.imageDB,
			).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})
			h.db = db

			if tc.start(t, h, row); !h.tasks.Shutdown(10*time.Second) || len(h.scanSem) != 0 {
				t.Fatalf("the scans did not finish or a slot was kept (%d)", len(h.scanSem))
			}

			if db.starts != tc.wantStarts {
				t.Fatalf("starts = %d, want %d", db.starts, tc.wantStarts)
			}
		})
	}
}

// deferCtxDB records the context the deferred scan is written with.
type deferCtxDB struct {
	*imageDB

	ctxErr      error
	hasDeadline bool
	left        time.Duration
}

func (db *deferCtxDB) DeferVulnScan(ctx context.Context, repoID, artifactID, scanner, packageName, ecosystem string) error {
	deadline, ok := ctx.Deadline()
	db.ctxErr, db.hasDeadline, db.left = ctx.Err(), ok, time.Until(deadline)

	return db.imageDB.DeferVulnScan(ctx, repoID, artifactID, scanner, packageName, ecosystem)
}

// The record of a scan that could not start outlives the cancelled ingest, but
// its database wait is bounded.
func TestScanImageRecordsTheScanWithABoundedContext(t *testing.T) {
	db := &deferCtxDB{imageDB: &imageDB{}}
	h := newImageHandler(t, db.imageDB)
	h.db = db

	for range maxConcurrentVulnScans {
		h.scanSem <- struct{}{}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the ingest is over

	if err := h.ScanImage(ctx, testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	switch {
	case db.ctxErr != nil:
		t.Fatalf("the record ran on a dead context: %v", db.ctxErr)
	case !db.hasDeadline || db.left <= 0 || db.left > vulnPersistTimeout:
		t.Fatalf("deadline set %t, %v left; want at most %v", db.hasDeadline, db.left, vulnPersistTimeout)
	case db.lastScan() == nil:
		t.Fatal("the scan was not recorded")
	}
}

// attemptStart is what the database records as the start of s's attempt: now,
// when s starts one.
func attemptStart(s *models.VulnScanResult) *time.Time {
	if s.AttemptID == "" {
		return nil
	}

	now := time.Now()

	return &now
}

// A rescan request moves updated_at of a running row, but not its lease: a scan
// whose attempt started past its lease is taken over and recovered however
// recently a request was written to it.
func TestARescanRequestDoesNotRenewTheLease(t *testing.T) {
	started := time.Now().Add(-2 * scanLease(vuln.ImageEcosystem))

	dead := completedScan("00000000-0000-4000-8000-000000000001")
	dead.ScanStatus, dead.ScannedAt, dead.AttemptID = "scanning", nil, "3a4b5c6d-7e8f-4091-a2b3-c4d5e6f70819"
	dead.AttemptStartedAt = &started
	dead.UpdatedAt = time.Now() // a request was just written to it

	db := &imageDB{scans: []*models.VulnScanResult{dead}, rescan: map[string]bool{dead.ID: true}}
	h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})

	if targets, _ := db.ListVulnRescans(t.Context(), "docker", time.Now().Add(-scanLease(vuln.ImageEcosystem)), 10); len(targets) != 1 {
		t.Fatalf("recovery lists %+v, want the dead scan", targets)
	}

	h.RecoverRescans(t.Context())

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the recovered scan did not finish")
	}

	if got := db.lastScan(); got.ScanStatus != "completed" || got.AttemptID == dead.AttemptID {
		t.Fatalf("after the recovery: %+v, want completed by a new attempt", got)
	}
}

// listCountDB counts the rounds of the rescan recovery.
type listCountDB struct {
	*imageDB

	lists atomic.Int32
}

func (db *listCountDB) ListVulnRescans(
	ctx context.Context, ecosystem string, abandonedBefore time.Time, limit int,
) ([]models.VulnRescanTarget, error) {
	db.lists.Add(1)

	return db.imageDB.ListVulnRescans(ctx, ecosystem, abandonedBefore, limit)
}

// An owed image scan starts once a scan slot is freed, not at the next tick of
// the recovery: a round that found no slot is followed by one when a slot frees.
func TestAFreedSlotStartsTheOwedImageScans(t *testing.T) {
	db := &listCountDB{imageDB: &imageDB{}}
	h := newImageHandler(t, db.imageDB).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})
	h.db = db
	h.rescanWakeGap = 0
	t.Cleanup(func() { h.tasks.Shutdown(10 * time.Second) })

	for range maxConcurrentVulnScans {
		h.scanSem <- struct{}{}
	}

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	h.RunRescanRecovery(time.Hour)

	// The first round runs at once and finds every slot taken.
	waitUntil(t, "the first recovery round", func() bool { return db.lists.Load() >= 1 })

	if scan := db.lastScan(); scan.ScanStatus != "pending" {
		t.Fatalf("scan = %+v, want still pending while no slot is free", scan)
	}

	for range maxConcurrentVulnScans {
		h.freeScanSlot()
	}

	waitUntil(t, "the owed scan to run after a slot was freed", func() bool { return db.lastScan().ScanStatus == "completed" })

	if scan := db.lastScan(); scan.VulnCount != 1 {
		t.Errorf("scan = %+v, want the SBOM's finding", scan)
	}
}

// registerDuringListing records an owed scan while the recovery lists the
// owed ones, as a ScanImage that misses the listing does.
type registerDuringListing struct {
	*imageDB

	h *VulnHandler
}

func (db *registerDuringListing) ListVulnRescans(
	ctx context.Context, ecosystem string, abandonedBefore time.Time, limit int,
) ([]models.VulnRescanTarget, error) {
	db.h.oweRescan()

	return db.imageDB.ListVulnRescans(ctx, ecosystem, abandonedBefore, limit)
}

// An owed scan recorded after every slot was freed still wakes the recovery:
// the freed slots did not see it, so its record checks for a free slot itself.
// With every slot taken it waits for the next freed one. A recovery round
// keeps an owed scan recorded while it listed, which its listing may miss.
func TestAnOwedScanIsNeverLeftToTheNextTick(t *testing.T) {
	woken := func(h *VulnHandler) bool {
		select {
		case <-h.rescanWake:
			return true
		default:
			return false
		}
	}

	t.Run("recorded after the slots were freed", func(t *testing.T) {
		h := newImageHandler(t, &imageDB{})
		h.oweRescan()

		if !woken(h) || !h.rescanOwed.Load() {
			t.Fatal("an owed scan recorded while a slot is free did not wake the recovery")
		}
	})

	t.Run("recorded while every slot is taken", func(t *testing.T) {
		h := newImageHandler(t, &imageDB{})
		for range maxConcurrentVulnScans {
			h.scanSem <- struct{}{}
		}

		h.oweRescan()

		if woken(h) {
			t.Fatal("the recovery was woken while no slot is free")
		}

		h.freeScanSlot()

		if !woken(h) {
			t.Fatal("the freed slot did not wake the recovery")
		}
	})

	t.Run("recorded while the recovery lists", func(t *testing.T) {
		db := &registerDuringListing{imageDB: &imageDB{}}
		h := newImageHandler(t, db.imageDB)
		h.db, db.h = db, h

		h.RecoverRescans(t.Context())

		if !h.rescanOwed.Load() {
			t.Fatal("the recovery round cleared an owed scan recorded while it listed")
		}
	})
}

// stuckBackend reports that a scan started, then fails: at once (broken), or
// only when its context ends (a scan the shutdown cuts short).
type stuckBackend struct {
	started chan struct{}
	once    *sync.Once
	broken  bool
}

func (stuckBackend) Name() string { return "osv" }

func (b stuckBackend) Scan(ctx context.Context, _ vuln.Package) ([]models.Vulnerability, error) {
	b.once.Do(func() { close(b.started) })

	if b.broken {
		return nil, errors.New("scanner crashed")
	}

	<-ctx.Done()

	return nil, ctx.Err()
}

// A shutdown that cuts an image scan short leaves it failed but owed, so the
// rescan recovery runs it again; a scanner that fails on its own keeps the
// failure final.
func TestImageScanCutShortByShutdownStaysOwed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		broken   bool
		wantOwed bool
	}{
		{name: "shutdown during the scan", wantOwed: true},
		{name: "a scanner that fails", broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &imageDB{}
			h := newImageHandler(t, db).WithImages(fakeImages{comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}}})
			backend := stuckBackend{started: make(chan struct{}), once: &sync.Once{}, broken: tc.broken}
			h.newBackend = func(string) vuln.ScannerBackend { return backend }

			if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
				t.Fatal(err)
			}

			receiveWithin(t, backend.started, 10*time.Second, "the scanner to start")

			if tc.broken {
				// The failure is stored before the server stops: the shutdown cuts nothing short.
				waitUntil(t, "the failed scan to be stored", func() bool { return db.lastScan().ScanStatus == "failed" })
			}

			if !h.tasks.Shutdown(10 * time.Second) {
				t.Fatal("the scan did not end")
			}

			scan := db.lastScan()
			if scan.ScanStatus != "failed" || db.rescan[scan.ID] != tc.wantOwed {
				t.Fatalf("stored = %+v (owed %t), want failed and owed %t", scan, db.rescan[scan.ID], tc.wantOwed)
			}

			targets, err := db.ListVulnRescans(t.Context(), "docker", time.Now().Add(-time.Hour), 10)
			if err != nil || (len(targets) == 1) != tc.wantOwed {
				t.Fatalf("recovery lists %+v (%v), want the scan listed: %t", targets, err, tc.wantOwed)
			}
		})
	}
}

// An image whose SBOMs list more packages than a scan reads, or whose last SBOM
// was removed after the scan was accepted, or is damaged, fails for good: reading again would
// find the same, so the scan is not owed and the rescan recovery leaves it
// alone. A new SBOM starts a new scan.
func TestImageScanWithoutAUsableSBOMIsFinal(t *testing.T) {
	for _, tc := range []struct {
		name, guidance string
		err            error
	}{
		{name: "too large", err: imagesbom.ErrTooLarge, guidance: "attach a smaller SBOM"},
		{name: "removed", err: imagesbom.ErrNoSBOM, guidance: "the image has no SBOM"},
		{name: "damaged", err: sbom.ErrUnreadable, guidance: "damaged or missing"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkUnusableSBOMIsFinal(t, tc.err, tc.guidance) })
	}
}

func checkUnusableSBOMIsFinal(t *testing.T, readErr error, guidance string) {
	t.Helper()

	db := &imageDB{}
	images := &flakyImages{
		err:   fmt.Errorf("read: %w", readErr),
		comps: []sbom.Component{{Name: "lodash", PURL: "pkg:npm/lodash@4.17.20"}},
	}
	h := newImageHandler(t, db).WithImages(images)

	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the scan did not finish")
	}

	scan := db.lastScan()
	if scan.ScanStatus != "failed" || db.rescan[scan.ID] || !strings.Contains(scan.ScanError, guidance) {
		t.Fatalf("after an unusable SBOM: %+v (request %t), want failed for good with the guidance", scan, db.rescan[scan.ID])
	}

	h = newImageHandler(t, db).WithImages(images)
	h.RecoverRescans(t.Context())

	if !h.tasks.Shutdown(10*time.Second) || images.reads != 1 {
		t.Fatalf("the recovery read the SBOM again: %d reads, want 1", images.reads)
	}

	// A usable SBOM is attached: its ingest scans the image again.
	images.heal()

	h = newImageHandler(t, db).WithImages(images)
	if err := h.ScanImage(t.Context(), testRepoID, imageDigest); err != nil {
		t.Fatal(err)
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the new scan did not finish")
	}

	if scan := db.lastScan(); scan.ScanStatus != "completed" || scan.VulnCount != 1 {
		t.Fatalf("after a new SBOM: %+v, want completed with the finding", scan)
	}
}
