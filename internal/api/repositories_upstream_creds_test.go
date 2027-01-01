// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

type updateCapturingDB struct {
	repoCreateMockDB

	repo    *models.Repository
	cached  *models.Repository // what GetRepositoryByName still serves, nil: repo
	updated *models.Repository
	change  database.RepositorySettingsChange
}

func (db *updateCapturingDB) GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error) {
	if db.cached != nil {
		cp := *db.cached

		return &cp, nil
	}

	return db.GetRepositoryByNameUncached(ctx, name)
}

func (db *updateCapturingDB) GetRepositoryByNameUncached(context.Context, string) (*models.Repository, error) {
	cp := *db.repo

	return &cp, nil
}

func (db *updateCapturingDB) UpdateRepositorySettings(
	_ context.Context,
	repo *models.Repository,
	change database.RepositorySettingsChange,
) error {
	db.updated, db.change = repo, change
	return nil
}

func patchProxy(t *testing.T, body string) *models.Repository {
	t.Helper()

	rw, updated := patchProxyRepo(t, &models.Repository{
		ID: "r1", Name: "px", Format: "maven", RepoType: "proxy",
		UpstreamURL: "https://93.184.216.34/maven", UpstreamUsername: "svc", UpstreamPasswordEnc: "stored-secret",
	}, body)

	if rw.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", rw.Code, rw.Body.String())
	}

	if updated == nil {
		t.Fatal("repository was not updated")
	}

	return updated
}

// patchProxyRepo sends body as a PATCH of repo and returns the response and
// the repository as saved (nil when nothing was saved).
func patchProxyRepo(t *testing.T, repo *models.Repository, body string) (*httptest.ResponseRecorder, *models.Repository) {
	t.Helper()

	db := &updateCapturingDB{repo: repo}
	db.targets = adminTargets()

	log := newFixTestLogger(t)
	h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))

	req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repositories/px", body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", "px")

	rw := httptest.NewRecorder()
	h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

	return rw, db.updated
}

func TestPatchUpstreamDropsStoredPasswordWhenRetargeted(t *testing.T) {
	cases := []struct {
		name, body string
		wantKept   bool
	}{
		{"new host", `{"upstream_url":"https://93.184.216.35/maven"}`, false},
		{"new scheme", `{"upstream_url":"http://93.184.216.34/maven","upstream_username":""}`, false},
		{"new port", `{"upstream_url":"https://93.184.216.34:8443/maven"}`, false},
		{"new username", `{"upstream_username":"other"}`, false},
		{"new host, password re-entered", `{"upstream_url":"https://93.184.216.35/maven","upstream_password":"fresh"}`, true},
		{"same origin, other path", `{"upstream_url":"https://93.184.216.34:443/other"}`, true},
		{"same username", `{"upstream_username":"svc","cache_ttl_seconds":60}`, true},
		{"unrelated field", `{"description":"x"}`, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := patchProxy(t, c.body).UpstreamPasswordEnc

			if c.wantKept && got == "" {
				t.Fatal("password was dropped")
			}

			if !c.wantKept && got != "" {
				t.Fatalf("stored password survived a retarget: %q", got)
			}

			if c.name == "new host, password re-entered" && got == "stored-secret" {
				t.Fatal("stored password was not replaced by the re-entered one")
			}
		})
	}
}

func patchGroupRepo(t *testing.T, repo *models.Repository, body string) (*httptest.ResponseRecorder, *models.Repository) {
	t.Helper()

	db := &updateCapturingDB{repo: repo}
	db.targets = adminTargets()

	log := newFixTestLogger(t)
	h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))

	req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repositories/g", body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", repo.Name)

	rw := httptest.NewRecorder()
	h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

	return rw, db.updated
}

// TestPatchKeepsSettingsChangedOnAnotherReplica: the settings a PATCH does not
// name are written back as the database holds them, not as the auth cache of this
// replica remembers them.
func TestPatchKeepsSettingsChangedOnAnotherReplica(t *testing.T) {
	stale := &models.Repository{ID: "r1", Name: "files", Format: "raw", RepoType: "hosted", Description: "old"}
	stored := *stale
	stored.TrashRetentionDays, stored.ImmutableReleases = new(30), true

	db := &updateCapturingDB{repo: &stored, cached: stale}
	db.targets = adminTargets()

	log := newFixTestLogger(t)
	h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))

	req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repository/files", `{"description":"new"}`)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", "files")

	rw := httptest.NewRecorder()
	h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

	if rw.Code != http.StatusOK || db.updated == nil {
		t.Fatalf("status %d, body %s", rw.Code, rw.Body.String())
	}

	if got := db.updated; got.Description != "new" || !got.ImmutableReleases ||
		got.TrashRetentionDays == nil || *got.TrashRetentionDays != 30 {
		t.Errorf("saved description %q, immutable releases %v, trash retention %v; want new, true, 30",
			got.Description, got.ImmutableReleases, got.TrashRetentionDays)
	}
}

func TestPatchMergeProxyVersions(t *testing.T) {
	rw, updated := patchGroupRepo(
		t,
		&models.Repository{ID: "g1", Name: "g", Format: "npm", RepoType: "group"},
		`{"merge_proxy_versions":true}`,
	)
	if rw.Code != http.StatusOK || updated == nil || !updated.MergeProxyVersions {
		t.Fatalf("group: status %d updated %+v body %s", rw.Code, updated, rw.Body.String())
	}

	if !strings.Contains(rw.Body.String(), `"merge_proxy_versions":true`) {
		t.Errorf("response lacks merge_proxy_versions: %s", rw.Body.String())
	}

	rw, updated = patchGroupRepo(
		t,
		&models.Repository{ID: "g2", Name: "g", Format: "npm", RepoType: "group", MergeProxyVersions: true},
		`{"merge_proxy_versions":false}`,
	)
	if rw.Code != http.StatusOK || updated == nil || updated.MergeProxyVersions {
		t.Errorf("clearing: status %d updated %+v", rw.Code, updated)
	}

	rw, updated = patchGroupRepo(
		t,
		&models.Repository{ID: "p1", Name: "g", Format: "npm", RepoType: "proxy", UpstreamURL: "https://93.184.216.34/"},
		`{"merge_proxy_versions":true}`,
	)
	if rw.Code != http.StatusBadRequest || updated != nil {
		t.Errorf("proxy: status %d updated %+v, want 400 and no update", rw.Code, updated)
	}
}

func TestCreateMergeProxyVersions(t *testing.T) {
	db := newProxyGroupDB()
	if rw := createRepo(
		t,
		db,
		`{"name":"g","format":"maven","repo_type":"group","merge_proxy_versions":true}`,
	); rw.Code != http.StatusCreated || db.created == nil ||
		!db.created.MergeProxyVersions {
		t.Fatalf("group create: %d %s", rw.Code, rw.Body.String())
	}

	db = newProxyGroupDB()
	if rw := createRepo(
		t,
		db,
		`{"name":"h","format":"maven","merge_proxy_versions":true}`,
	); rw.Code != http.StatusBadRequest ||
		db.created != nil {
		t.Errorf("hosted create: %d %s", rw.Code, rw.Body.String())
	}

	db = newProxyGroupDB()
	if rw := createRepo(
		t,
		db,
		`{"name":"g2","format":"maven","repo_type":"group"}`,
	); rw.Code != http.StatusCreated ||
		db.created.MergeProxyVersions {
		t.Errorf("default must be hosted-wins: %d %s", rw.Code, rw.Body.String())
	}
}

func TestRepositoryResponseNeverCarriesUpstreamPassword(t *testing.T) {
	const secret = "stored-secret"

	cases := []struct {
		name    string
		enc     string
		wantSet bool
	}{
		{"password stored", secret, true},
		{"no password", "", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := &models.Repository{
				ID: "r1", Name: "px", Format: "maven", RepoType: "proxy",
				UpstreamURL: "https://93.184.216.34/maven", UpstreamUsername: "svc", UpstreamPasswordEnc: c.enc,
			}

			raw, err := json.Marshal(RepositoryToResponse(repo))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "upstream_password\"") {
				t.Fatalf("response carries the password: %s", raw)
			}

			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			if got["upstream_username"] != "svc" {
				t.Errorf("upstream_username = %v", got["upstream_username"])
			}

			if set, _ := got["upstream_password_set"].(bool); set != c.wantSet {
				t.Errorf("upstream_password_set = %v, want %v", got["upstream_password_set"], c.wantSet)
			}
		})
	}
}

func TestUpstreamCredentialsNeedHTTPS(t *testing.T) {
	const refused = "upstream credentials need an https upstream_url"

	t.Run("create", func(t *testing.T) {
		for _, c := range []struct {
			name, fields string
			private      bool
			want         int
		}{
			{"http with username and password", `"upstream_url":"http://93.184.216.34/repo/","upstream_username":"u","upstream_password":"p"`, false, http.StatusBadRequest},
			{"http with a token", `"upstream_url":"http://93.184.216.34/repo/","upstream_password":"tok"`, false, http.StatusBadRequest},
			{"http without credentials", `"upstream_url":"http://93.184.216.34/repo/"`, false, http.StatusCreated},
			{"https with credentials", `"upstream_url":"https://93.184.216.34/repo/","upstream_username":"u","upstream_password":"p"`, false, http.StatusCreated},
			// A loopback upstream needs private upstreams allowed; its credentials
			// never leave the machine.
			{"loopback http with credentials", `"upstream_url":"http://127.0.0.1/repo/","upstream_username":"u","upstream_password":"p"`, true, http.StatusCreated},
		} {
			t.Run(c.name, func(t *testing.T) {
				if c.private {
					t.Setenv(netutil.EnvAllowPrivate, "true")
				}

				db := newProxyGroupDB()
				rw := createRepo(t, db, `{"name":"p","format":"maven","repo_type":"proxy",`+c.fields+`}`)

				if rw.Code != c.want {
					t.Errorf("status %d, want %d; body %s", rw.Code, c.want, rw.Body.String())
				}

				if c.want == http.StatusBadRequest && (db.created != nil || !strings.Contains(rw.Body.String(), refused)) {
					t.Errorf("created %v, body %s", db.created != nil, rw.Body.String())
				}
			})
		}
	})

	t.Run("update", func(t *testing.T) {
		httpsProxy := func() *models.Repository {
			return &models.Repository{
				ID: "r1", Name: "px", Format: "maven", RepoType: "proxy",
				UpstreamURL: "https://93.184.216.34/maven", UpstreamUsername: "svc", UpstreamPasswordEnc: "stored-secret",
			}
		}
		// Saved before the rule existed.
		legacy := func() *models.Repository {
			r := httpsProxy()
			r.UpstreamURL = "http://93.184.216.34/maven"

			return r
		}

		for _, c := range []struct {
			name string
			repo func() *models.Repository
			body string
			want int
		}{
			{"to http, keeping the username", httpsProxy, `{"upstream_url":"http://93.184.216.34/maven"}`, http.StatusBadRequest},
			{"to http, password re-entered", httpsProxy, `{"upstream_url":"http://93.184.216.34/maven","upstream_password":"p"}`, http.StatusBadRequest},
			{"to http, credentials cleared", httpsProxy, `{"upstream_url":"http://93.184.216.34/maven","upstream_username":""}`, http.StatusOK},
			{"legacy: new password", legacy, `{"upstream_password":"p"}`, http.StatusBadRequest},
			{"legacy: moved to https", legacy, `{"upstream_url":"https://93.184.216.34/maven","upstream_password":"p"}`, http.StatusOK},
			{"legacy: unrelated field", legacy, `{"description":"x"}`, http.StatusOK},
			{"legacy: same url sent again", legacy, `{"upstream_url":"http://93.184.216.34/maven"}`, http.StatusBadRequest},
		} {
			t.Run(c.name, func(t *testing.T) {
				rw, saved := patchProxyRepo(t, c.repo(), c.body)

				if rw.Code != c.want {
					t.Errorf("status %d, want %d; body %s", rw.Code, c.want, rw.Body.String())
				}

				if c.want == http.StatusBadRequest && (saved != nil || !strings.Contains(rw.Body.String(), refused)) {
					t.Errorf("saved %v, body %s", saved != nil, rw.Body.String())
				}
			})
		}
	})
}
