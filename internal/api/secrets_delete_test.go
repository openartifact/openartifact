// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

const secretScanID = "66666666-6666-4666-8666-666666666666"

// secretScanStoreDB keeps secret scans per repository, like the real store.
type secretScanStoreDB struct {
	SecretsStore

	scans map[string][]*models.SecretScanResult
}

func (db *secretScanStoreDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	return &models.Repository{ID: testRepoID, Name: name, Format: "raw"}, nil
}

func (db *secretScanStoreDB) ListSecretScanResults(_ context.Context, repoID string, _ bool) ([]*models.SecretScanResult, error) {
	return db.scans[repoID], nil
}

func (db *secretScanStoreDB) DeleteSecretScanResult(_ context.Context, repoID, id string) error {
	for i, s := range db.scans[repoID] {
		if s.ID == id {
			db.scans[repoID] = slices.Delete(db.scans[repoID], i, i+1)
			return nil
		}
	}

	return database.ErrSecretScanNotFound
}

func TestSecretsDeleteScanRemovesIt(t *testing.T) {
	db := &secretScanStoreDB{scans: map[string][]*models.SecretScanResult{
		testRepoID: {{ID: secretScanID, ArtifactID: ".env", ScanStatus: "flagged"}},
	}}
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	h := NewSecretsHandler(db, log, nil)

	do := func(method, id string) int {
		return serveAs(func(r chi.Router) {
			h.RegisterRoutes(r, "/api/v1/repositories/{name}")
		}, method, "/api/v1/repositories/raw/secrets/scans/"+id, "").Code
	}

	if code := do(http.MethodGet, secretScanID); code != http.StatusOK {
		t.Fatalf("GET before delete = %d", code)
	}

	if code := do(http.MethodDelete, secretScanID); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", code)
	}

	if code := do(http.MethodGet, secretScanID); code != http.StatusNotFound {
		t.Fatalf("GET after delete = %d, want 404", code)
	}

	if code := do(http.MethodDelete, secretScanID); code != http.StatusNotFound {
		t.Fatalf("second DELETE = %d, want 404", code)
	}

	if code := do(http.MethodDelete, "not-a-uuid"); code != http.StatusNotFound {
		t.Fatalf("DELETE with a bad id = %d, want 404", code)
	}
}

func (db *secretScanStoreDB) SetSecretScanQuarantine(
	_ context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time,
) (time.Time, error) {
	for _, s := range db.scans[repoID] {
		if s.ID != id {
			continue
		}

		if unchangedSince != nil && !s.UpdatedAt.Equal(*unchangedSince) {
			return time.Time{}, database.ErrScanChanged
		}

		s.Quarantined, s.UpdatedAt = quarantined, s.UpdatedAt.Add(time.Microsecond)

		return s.UpdatedAt, nil
	}

	return time.Time{}, database.ErrSecretScanNotFound
}

func (db *secretScanStoreDB) GetSecretScanResult(_ context.Context, repoID, artifactID string) (*models.SecretScanResult, error) {
	for _, s := range db.scans[repoID] {
		if s.ArtifactID == artifactID {
			return s, nil
		}
	}

	return nil, database.ErrSecretScanNotFound
}

// A decision made on condition that the scan is unchanged is refused once
// another one was stored, also one that left the flag as it was.
func TestSecretsQuarantineKeepsALaterDecision(t *testing.T) {
	scan := &models.SecretScanResult{ID: secretScanID, ArtifactID: ".env", ScanStatus: "flagged", UpdatedAt: time.Now()}
	db := &secretScanStoreDB{scans: map[string][]*models.SecretScanResult{testRepoID: {scan}}}
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	h := NewSecretsHandler(db, log, nil)

	post := func(body string) (int, string) {
		rw := serveAs(func(r chi.Router) {
			h.RegisterRoutes(r, "/api/v1/repositories/{name}")
		}, http.MethodPost, "/api/v1/repositories/raw/secrets/scans/"+secretScanID+"/quarantine", body)

		var out struct {
			UpdatedAt string `json:"updated_at"`
		}

		_ = json.Unmarshal(rw.Body.Bytes(), &out)

		return rw.Code, out.UpdatedAt
	}

	release := func(since string) string { return `{"quarantined":false,"if_updated_at":"` + since + `"}` }

	_, mine := post(`{"quarantined":true}`)
	_, theirs := post(`{"quarantined":true}`)

	if code, _ := post(release(mine)); code != http.StatusConflict || !scan.Quarantined {
		t.Fatalf("release after a later decision: status = %d, quarantined = %v", code, scan.Quarantined)
	}

	if code, _ := post(release(theirs)); code != http.StatusOK || scan.Quarantined {
		t.Fatalf("release of the latest decision: status = %d, quarantined = %v", code, scan.Quarantined)
	}

	if code, _ := post(`{"quarantined":false,"if_updated_at":"yesterday"}`); code != http.StatusBadRequest {
		t.Fatalf("malformed if_updated_at: status = %d", code)
	}
}

// The quarantine body must say which way to go: an empty one is a 400 and
// leaves the scan alone, and releasing a scan that is not quarantined leaves
// no artifact.released event.
func TestSecretsQuarantineRequiresTheState(t *testing.T) {
	rows := recordAudit(t)
	scan := &models.SecretScanResult{ID: secretScanID, ArtifactID: ".env", ScanStatus: "flagged"}
	db := &secretScanStoreDB{scans: map[string][]*models.SecretScanResult{testRepoID: {scan}}}
	log, _ := newBundlesScansEnv(t, &bundlesScansMockDB{})
	h := NewSecretsHandler(db, log, nil)

	post := func(body string) int {
		return serveAs(func(r chi.Router) {
			h.RegisterRoutes(r, "/api/v1/repositories/{name}")
		}, http.MethodPost, "/api/v1/repositories/raw/secrets/scans/"+secretScanID+"/quarantine", body).Code
	}

	for _, body := range []string{"", "{}", `{"quarantine":true}`} {
		if code := post(body); code != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400", body, code)
		}
	}

	if post(`{"quarantined":false}`) != http.StatusOK || scan.Quarantined {
		t.Fatalf("no-op release: quarantined = %v", scan.Quarantined)
	}

	if post(`{"quarantined":true}`) != http.StatusOK || !scan.Quarantined {
		t.Fatalf("quarantine: quarantined = %v", scan.Quarantined)
	}

	if post(`{"quarantined":false}`) != http.StatusOK || scan.Quarantined {
		t.Fatalf("release: quarantined = %v", scan.Quarantined)
	}

	wantAudit(t, rows(), audit.ActionArtifactQuarantined, audit.ActionArtifactReleased)
}
