// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/licensepolicy/policytest"
	"github.com/openartifact/openartifact/internal/secrets"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/webhook"
)

// eventsDB lets the vuln handler read the repository a scan belongs to.
type eventsDB struct{ *scanPolicyDB }

func (db eventsDB) GetRepositoryByID(_ context.Context, id string) (*models.Repository, error) {
	return &models.Repository{ID: id, Name: "repo", Format: "npm", RepoType: "hosted"}, nil
}

type dockerEventsDB struct {
	eventsDB

	tags []*models.DockerTag
	err  error
}

func (db dockerEventsDB) GetRepositoryByID(_ context.Context, id string) (*models.Repository, error) {
	return &models.Repository{ID: id, Name: "repo", Format: "docker", RepoType: "hosted"}, nil
}

func (db dockerEventsDB) ListDockerTagsByDigest(context.Context, string, string) ([]*models.DockerTag, error) {
	return db.tags, db.err
}

// eventNames lists the events a publisher saw, in order.
func eventNames(p *recordingPublisher) []string {
	var out []string
	for _, e := range p.all() {
		out = append(out, e.event)
	}

	return out
}

func wantEvents(t *testing.T, what string, p *recordingPublisher, want ...string) {
	t.Helper()

	got := eventNames(p)
	if len(got) != len(want) {
		t.Fatalf("%s: events = %v, want %v", what, got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: events = %v, want %v", what, got, want)
		}
	}
}

func TestVulnScanEmitsScanEvents(t *testing.T) {
	tests := []struct {
		name     string
		backends map[string]vuln.ScannerBackend
		scanners string
		want     []string
		total    int
	}{
		{
			"findings", map[string]vuln.ScannerBackend{"osv": stubScanner{name: "osv", vulns: []models.Vulnerability{
				{ID: "GHSA-1", Severity: "CRITICAL"}, {ID: "GHSA-2", Severity: "HIGH"},
			}}}, "osv", []string{webhook.EventScanCompleted, webhook.EventVulnerabilityFound}, 2,
		},
		{"clean", map[string]vuln.ScannerBackend{"osv": stubScanner{name: "osv"}}, "osv", []string{webhook.EventScanCompleted}, 0},
		{
			"failed scanner", map[string]vuln.ScannerBackend{"osv": stubScanner{name: "osv", err: errScannerBroke}}, "osv",
			[]string{webhook.EventScanCompleted}, 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := eventsDB{newScanPolicyDB()}
			pub := &recordingPublisher{}
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, tt.backends)
			h.db = db
			h.WithPublisher(pub)

			_, _ = h.performScan(t.Context(), &models.VulnScanResult{
				ID: testScanID, AttemptID: testAttemptID, RepositoryID: testRepoID, ArtifactID: "a@1", Scanner: tt.scanners,
				Ecosystem: "npm", PackageName: "a", PackageVersion: "1",
			}, vuln.Package{Name: "a", Version: "1", Ecosystem: "npm"})

			wantEvents(t, tt.name, pub, tt.want...)

			scan, _ := pub.all()[0].payload["scan"].(map[string]any)
			counts, _ := scan["counts"].(map[string]any)

			if scan["kind"] != string(webhook.ScanKindVulnerability) || scan["id"] != testScanID || counts["total"] != tt.total {
				t.Errorf("scan block = %v", scan)
			}

			if pub.all()[0].repoID != testRepoID {
				t.Errorf("event repository id = %q", pub.all()[0].repoID)
			}
		})
	}
}

func TestVulnImageScanAuditsFindingsForEachLiveTag(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	rows := recordAudit(t)
	db := dockerEventsDB{
		eventsDB: eventsDB{newScanPolicyDB()},
		tags: []*models.DockerTag{
			{ID: "tag-1", Image: "openartifact/oa-scanner", Name: "20261214-4"},
			{ID: "tag-2", Image: "openartifact/oa-scanner", Name: "stable"},
			{ID: "tag-3", Name: "latest"},
		},
	}
	h := &VulnHandler{db: db, log: newFixTestLogger(t)}

	h.announceScan(t.Context(), &models.VulnScanResult{
		RepositoryID: testRepoID, ArtifactID: digest,
		Ecosystem: "docker", ScanStatus: "completed", VulnCount: 1, HighCount: 1,
	})

	got := rows()
	if len(got) != 3 {
		t.Fatalf("audit rows = %d, want one per live tag", len(got))
	}

	for i, row := range got {
		if row.Action != audit.ActionScanVulnDetected || row.RepositoryID == nil || *row.RepositoryID != testRepoID ||
			row.ResourceType == nil || *row.ResourceType != "docker_tag" {
			t.Errorf("audit row %d = %+v", i, row)
		}

		details := parseAuditDetails(row.DetailsJSON)
		pkg := "repo"
		if db.tags[i].Image != "" {
			pkg += "/" + db.tags[i].Image
		}
		subject := pkg
		if db.tags[i].Name != "" {
			subject += " " + db.tags[i].Name
		}
		if want := "1 vulnerability found (0 critical, 1 high, 0 medium, 0 low) in " + digest; details.Message != want {
			t.Errorf("audit message %d = %q, want %q", i, details.Message, want)
		}

		if details.Package != pkg || details.Version != db.tags[i].Name || details.Subject != subject {
			t.Errorf("audit details %d = %+v", i, details)
		}
	}
}

func TestVulnImageScanAuditsTheDigestWithoutReadableTags(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)

	for name, err := range map[string]error{"no live tag": nil, "tag lookup fails": errScannerBroke} {
		t.Run(name, func(t *testing.T) {
			rows := recordAudit(t)
			h := &VulnHandler{db: dockerEventsDB{eventsDB: eventsDB{newScanPolicyDB()}, err: err}, log: newFixTestLogger(t)}

			h.announceScan(t.Context(), &models.VulnScanResult{
				RepositoryID: testRepoID, ArtifactID: digest, PackageName: digest,
				Ecosystem: "docker", ScanStatus: "completed", VulnCount: 2, HighCount: 2,
			})

			got := rows()
			if len(got) != 1 {
				t.Fatalf("audit rows = %d, want one for the digest", len(got))
			}

			entry := resolveAuditEntries(t.Context(), noAuditNames{}, newFixTestLogger(t), got)[0]
			if got[0].Action != audit.ActionScanVulnDetected || derefOr(got[0].ResourceID) != digest ||
				entry.subject == nil || entry.subject.Kind != "package" || derefOr(entry.subject.Name) != digest || entry.subject.Version != "" {
				t.Errorf("row = %+v, subject = %+v", got[0], entry.subject)
			}
		})
	}
}

// stuckAuditStore is an audit store whose inserts never end before release.
type stuckAuditStore struct{ release chan struct{} }

func (s stuckAuditStore) InsertAuditLog(context.Context, *models.AuditLog) error {
	<-s.release
	return nil
}

// A full audit buffer makes every event wait; the events of one scan share one
// time limit, also for an image with many tags.
func TestAnnounceScanIsBoundedForManyTags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := stuckAuditStore{release: make(chan struct{})}
		l := audit.NewLogger(store, newFixTestLogger(t), nil, 1)
		audit.SetDefault(l)

		defer func() {
			audit.SetDefault(nil)
			close(store.release)
			_ = l.Shutdown(context.Background())
		}()

		db := dockerEventsDB{eventsDB: eventsDB{newScanPolicyDB()}}
		for i := range 100 {
			db.tags = append(db.tags, &models.DockerTag{ID: strconv.Itoa(i), Name: strconv.Itoa(i)})
		}

		h := &VulnHandler{db: db, log: newFixTestLogger(t)}
		start := time.Now()

		// An import has no deadline of its own.
		h.announceScan(context.Background(), &models.VulnScanResult{
			RepositoryID: testRepoID, ArtifactID: "sha256:" + strings.Repeat("a", 64),
			Ecosystem: "docker", ScanStatus: "completed", VulnCount: 1, HighCount: 1,
		})

		// The event under way when the time is up may still wait for its turn.
		if took := time.Since(start); took < announceTimeout || took > announceTimeout+3*time.Second {
			t.Errorf("announcing took %v, want about %v", took, announceTimeout)
		}
	})
}

// Findings are mentioned even when no time is left.
func TestAnnounceScanAlwaysRecordsTheFirstEvent(t *testing.T) {
	rows := recordAudit(t)
	db := dockerEventsDB{eventsDB: eventsDB{newScanPolicyDB()}, tags: []*models.DockerTag{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}}
	h := &VulnHandler{db: db, log: newFixTestLogger(t)}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	h.announceScan(ctx, &models.VulnScanResult{
		RepositoryID: testRepoID, ArtifactID: "sha256:" + strings.Repeat("a", 64),
		Ecosystem: "docker", ScanStatus: "completed", VulnCount: 1, HighCount: 1,
	})

	if got := rows(); len(got) != 1 {
		t.Errorf("audit rows = %d, want 1", len(got))
	}
}

// noAuditNames resolves no name, as for a subject with no row of its own.
type noAuditNames struct{}

func (noAuditNames) ResolveAuditNames(context.Context, models.AuditNameRefs) (*models.AuditNames, error) {
	return models.NewAuditNames(), nil
}

func TestLicenseScanEmitsEvents(t *testing.T) {
	block := policytest.Policy("block", nil, []string{"GPL-3.0"})

	tests := []struct {
		name   string
		policy *models.LicensePolicy
		runs   int
		want   []string
	}{
		{"no policy", nil, 1, []string{webhook.EventScanCompleted}},
		{"warn policy", policytest.Policy("warn", nil, []string{"GPL-3.0"}), 1, []string{webhook.EventScanCompleted}},
		{"block quarantines", block, 1, []string{webhook.EventScanCompleted, webhook.EventQuarantineChanged}},
		{
			"a repeat scan does not announce the same quarantine twice", block, 2,
			[]string{webhook.EventScanCompleted, webhook.EventQuarantineChanged, webhook.EventScanCompleted},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newScanPolicyDB()
			db.props["license"] = "GPL-3.0"

			if tt.policy != nil {
				db.policies = []*models.LicensePolicy{tt.policy}
			}

			pub := &recordingPublisher{}
			h := newLicenseHandlerFor(t, db).WithPublisher(pub)

			for range tt.runs {
				runLicenseScan(t, h)
			}

			wantEvents(t, tt.name, pub, tt.want...)
		})
	}
}

func TestLicenseQuarantineReviewEmitsOnlyChanges(t *testing.T) {
	db := newScanPolicyDB()
	db.props["license"] = "GPL-3.0"
	db.policies = []*models.LicensePolicy{policytest.Policy("block", nil, []string{"GPL-3.0"})}

	pub := &recordingPublisher{}
	h := newLicenseHandlerFor(t, db).WithPublisher(pub)
	runLicenseScan(t, h)

	path := "/api/v1/repositories/repo/license/scans/" + quarantineScanID + "/quarantine"

	for _, body := range []string{`{"quarantined":false}`, `{"quarantined":false}`, `{"quarantined":true}`} {
		if rw := serveAs(h.RegisterRoutes, http.MethodPost, path, body); rw.Code != http.StatusOK {
			t.Fatalf("%s: status = %d (%s)", body, rw.Code, rw.Body.String())
		}
	}

	wantEvents(t, "review", pub,
		webhook.EventScanCompleted, webhook.EventQuarantineChanged, // the scan quarantines
		webhook.EventQuarantineChanged, // release
		webhook.EventQuarantineChanged) // quarantined again

	states := []string{}

	for _, e := range pub.all()[1:] {
		q, _ := e.payload["quarantine"].(map[string]any)
		s, _ := q["state"].(string)
		states = append(states, s)

		if e.payload["event"] != webhook.EventQuarantineChanged || e.repoID != testRepoID {
			t.Errorf("event = %+v", e)
		}
	}

	if want := []string{"quarantined", "released", "quarantined"}; !slices.Equal(states, want) {
		t.Errorf("states = %v, want %v", states, want)
	}
}

func TestPropertiesLicenseKeyEmitsEvents(t *testing.T) {
	db := newScanPolicyDB()
	db.policies = []*models.LicensePolicy{policytest.Policy("block", nil, []string{"GPL-3.0"})}
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	pub := &recordingPublisher{}
	h := NewPropertiesHandler(log, db, nil).WithPublisher(pub)
	register := func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") }
	url := "/api/v1/repositories/repo/artifacts/leftpad@1.0.0/properties"

	if rw := serveAs(register, http.MethodPatch, url, `{"team":"blue"}`); rw.Code != http.StatusOK {
		t.Fatalf("status = %d", rw.Code)
	}

	wantEvents(t, "unrelated property", pub)

	if rw := serveAs(register, http.MethodPatch, url, `{"license":"GPL-3.0"}`); rw.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rw.Code, rw.Body.String())
	}

	wantEvents(t, "license property", pub, webhook.EventScanCompleted, webhook.EventQuarantineChanged)
}

// secretEventsDB stores the scan a secret scan request creates.
type secretEventsDB struct{ *secretScanStoreDB }

func (db secretEventsDB) CreateSecretScanResult(_ context.Context, r *models.SecretScanResult) error {
	r.ID = secretScanID
	db.scans[r.RepositoryID] = append(db.scans[r.RepositoryID], r)

	return nil
}

func TestSecretsEmitEvents(t *testing.T) {
	db := secretEventsDB{&secretScanStoreDB{scans: map[string][]*models.SecretScanResult{}}}
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	pub := &recordingPublisher{}
	h := NewSecretsHandler(db, log, secrets.NewScanner(log)).WithPublisher(pub)
	register := func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") }
	base := "/api/v1/repositories/raw/secrets/"

	body := `{"artifact_id":".env","content":"-----BEGIN RSA PRIVATE KEY-----"}`
	if rw := serveAs(register, http.MethodPost, base+"scan", body); rw.Code != http.StatusOK {
		t.Fatalf("scan: status = %d (%s)", rw.Code, rw.Body.String())
	}

	wantEvents(t, "scan", pub, webhook.EventScanCompleted)

	scan, _ := pub.all()[0].payload["scan"].(map[string]any)
	if scan["kind"] != string(webhook.ScanKindSecret) || scan["status"] != "flagged" {
		t.Errorf("scan block = %v", scan)
	}

	for _, q := range []string{`{"quarantined":true}`, `{"quarantined":true}`, `{"quarantined":false}`} {
		if rw := serveAs(register, http.MethodPost, base+"scans/"+secretScanID+"/quarantine", q); rw.Code != http.StatusOK {
			t.Fatalf("%s: status = %d (%s)", q, rw.Code, rw.Body.String())
		}
	}

	wantEvents(t, "review", pub, webhook.EventScanCompleted, webhook.EventQuarantineChanged, webhook.EventQuarantineChanged)
}
