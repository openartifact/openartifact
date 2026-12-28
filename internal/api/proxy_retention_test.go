// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

type proxyCacheMockDB struct {
	*repoCreateMockDB

	repos   map[string]*models.Repository
	files   map[string][]models.ProxyCacheKey // by repository id
	held    []string
	deleted []string
	usage   []*int
}

func (db *proxyCacheMockDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	return db.repos[name], nil
}

func (db *proxyCacheMockDB) GetProxyCacheFile(_ context.Context, repoID, id string) (*models.ProxyCacheKey, error) {
	for _, f := range db.files[repoID] {
		if f.ID == id {
			return &f, nil
		}
	}

	return nil, nil
}

func (db *proxyCacheMockDB) ListProxyCacheFiles(_ context.Context, repoID, prefix, after string, _ int) ([]models.ProxyCacheKey, error) {
	var out []models.ProxyCacheKey

	for _, f := range db.files[repoID] {
		if strings.HasPrefix(f.CacheKey, prefix) && f.CacheKey > after {
			out = append(out, f)
		}
	}

	return out, nil
}

func (db *proxyCacheMockDB) QuarantinedKeys(_ context.Context, _ string, ids []string) ([]string, error) {
	var out []string

	for _, id := range ids {
		if slices.Contains(db.held, id) {
			out = append(out, id)
		}
	}

	return out, nil
}

func (db *proxyCacheMockDB) DeleteProxyCacheFiles(_ context.Context, _ string, ids []string) ([]models.RemovedProxyCacheFile, error) {
	db.deleted = append(db.deleted, ids...)

	out := make([]models.RemovedProxyCacheFile, len(ids))
	for i, id := range ids {
		out[i] = models.RemovedProxyCacheFile{BlobKey: "blob-" + id, SizeBytes: 10}
	}

	return out, nil
}

func (db *proxyCacheMockDB) ProxyRetentionUsage(_ context.Context, _ string, maxAge, maxIdle *int) (int64, int64, error) {
	db.usage = []*int{maxAge, maxIdle}
	return 2, 20, nil
}

func (db *proxyCacheMockDB) BlobReferenceCount(context.Context, string) (int, error) { return 0, nil }

const (
	cachedFileID = "11111111-1111-1111-1111-111111111111"
	cachedSumID  = "22222222-2222-2222-2222-222222222222"
	cachedNextID = "33333333-3333-3333-3333-333333333333"
	foreignID    = "44444444-4444-4444-4444-444444444444"
)

func newProxyCacheMock() *proxyCacheMockDB {
	idle := 45

	return &proxyCacheMockDB{
		repoCreateMockDB: &repoCreateMockDB{targets: adminTargets()},
		repos: map[string]*models.Repository{
			"npm":    {ID: "p", Name: "npm", Format: "npm", RepoType: "proxy", CacheMaxIdleDays: &idle},
			"hosted": {ID: "h", Name: "hosted", Format: "npm", RepoType: "hosted"},
		},
		files: map[string][]models.ProxyCacheKey{
			"p": {
				{ID: cachedFileID, CacheKey: "left-pad/-/left-pad-1.0.0.tgz"},
				{ID: cachedNextID, CacheKey: "left-pad/-/left-pad-1.0.0-rc.1.tgz"},
			},
			"other": {{ID: foreignID, CacheKey: "left-pad/-/left-pad-2.0.0.tgz"}},
		},
	}
}

func proxyCacheRequest(t *testing.T, db *proxyCacheMockDB, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	log := newFixTestLogger(t)
	r := chi.NewRouter()
	NewProxyCacheHandler(db, log, auth.NewEvaluator(db, log, false), formattest.NewBlobStore()).RegisterAuthed(r)

	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, req)

	return rw
}

func TestProxyCacheRemoval(t *testing.T) {
	const base = "/api/v1/repositories/npm/proxy-cache"

	for _, tc := range []struct {
		name, method, target string
		held                 []string
		status               int
		deleted              []string
	}{
		{name: "one file", method: http.MethodDelete, target: base + "/" + cachedFileID, status: 200, deleted: []string{cachedFileID}},
		{name: "a file of another repository", method: http.MethodDelete, target: base + "/" + foreignID, status: 404},
		{name: "a quarantined file", method: http.MethodDelete, target: base + "/" + cachedFileID, held: []string{cachedFileID}, status: 409},
		{
			name: "a version leaves its pre-release", method: http.MethodDelete,
			target: base + "?package=left-pad&version=1.0.0", status: 200, deleted: []string{cachedFileID},
		},
		{name: "a version with nothing cached", method: http.MethodDelete, target: base + "?package=left-pad&version=9.9.9", status: 404},
		{name: "no version", method: http.MethodDelete, target: base + "?package=left-pad", status: 400},
		{
			name: "a hosted repository", method: http.MethodDelete,
			target: "/api/v1/repositories/hosted/proxy-cache/" + cachedFileID, status: 400,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newProxyCacheMock()
			db.held = tc.held

			rw := proxyCacheRequest(t, db, adminRequest(nil, tc.method, tc.target, ""))
			if rw.Code != tc.status || !slices.Equal(db.deleted, tc.deleted) {
				t.Fatalf("status %d, deleted %v; want %d, %v: %s", rw.Code, db.deleted, tc.status, tc.deleted, rw.Body)
			}
		})
	}
}

func TestProxyCacheRemovalNeedsRepositoryAdmin(t *testing.T) {
	db := newProxyCacheMock()
	db.targets = nil

	for _, target := range []string{"npm/proxy-cache/" + cachedFileID, "missing/proxy-cache/" + cachedFileID} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/api/v1/repositories/"+target, nil)

		if rw := proxyCacheRequest(t, db, req); rw.Code != http.StatusForbidden || len(db.deleted) != 0 {
			t.Errorf("%s: status %d, deleted %v; want 403 and nothing", target, rw.Code, db.deleted)
		}
	}
}

func TestProxyCacheRetentionDryRun(t *testing.T) {
	const target = "/api/v1/repositories/npm/proxy-cache/retention/dry-run"

	for body, want := range map[string]struct{ age, idle int }{
		``:                          {0, 45}, // the stored settings
		`{"cache_max_age_days":10}`: {10, 0},
	} {
		db := newProxyCacheMock()

		rw := proxyCacheRequest(t, db, adminRequest(nil, http.MethodPost, target, body))
		if rw.Code != http.StatusOK || rw.Body.String() != `{"files":2,"bytes":20}`+"\n" {
			t.Fatalf("%q: %d %s", body, rw.Code, rw.Body)
		}

		for i, days := range []int{want.age, want.idle} {
			if got := db.usage[i]; (got == nil) != (days == 0) || got != nil && *got != days {
				t.Errorf("%q: setting %d = %v, want %d", body, i, got, days)
			}
		}

		if len(db.deleted) != 0 {
			t.Errorf("a dry run deleted %v", db.deleted)
		}
	}

	rw := proxyCacheRequest(t, newProxyCacheMock(), adminRequest(nil, http.MethodPost, target, `{"cache_max_idle_days":0}`))
	if rw.Code != http.StatusBadRequest {
		t.Errorf("zero days: status %d, want 400", rw.Code)
	}
}

func TestRepositoryCreateValidatesCacheRetention(t *testing.T) {
	for body, status := range map[string]int{
		`{"name":"a","format":"npm","repo_type":"proxy","upstream_url":"https://1.1.1.1","cache_max_idle_days":90}`:                            201,
		`{"name":"b","format":"npm","repo_type":"proxy","upstream_url":"https://1.1.1.1","cache_max_idle_days":0}`:                             400,
		`{"name":"c","format":"npm","repo_type":"proxy","upstream_url":"https://1.1.1.1","cache_max_age_days":-1}`:                             400,
		`{"name":"d","format":"npm","cache_max_age_days":30}`:                                                                                  400,
		`{"name":"e","format":"npm","repo_type":"group","cache_max_idle_days":30}`:                                                             400,
		`{"name":"f","format":"raw","repo_type":"proxy","upstream_url":"https://1.1.1.1","retain_cached_files":true,"cache_max_idle_days":30}`: 400,
	} {
		if rw := createRepo(t, newProxyGroupDB(), body); rw.Code != status {
			t.Errorf("%s: status %d, want %d: %s", body, rw.Code, status, rw.Body)
		}
	}
}

// Updates are validated against the stored settings, so neither of the two
// conflicting ones can be added to the other.
func TestRepositoryUpdateValidatesCacheRetention(t *testing.T) {
	thirty := 30
	proxyRepo := func() *models.Repository {
		return &models.Repository{ID: "r1", Name: "files", Format: "raw", RepoType: "proxy", UpstreamURL: "https://1.1.1.1"}
	}
	retaining := proxyRepo()
	retaining.RetainCachedFiles = true
	expiring := proxyRepo()
	expiring.CacheMaxIdleDays = &thirty

	for name, tc := range map[string]struct {
		repo   *models.Repository
		body   string
		status int
		idle   any
	}{
		"set":                       {proxyRepo(), `{"cache_max_idle_days":30}`, 200, float64(30)},
		"absent leaves it":          {expiring, `{"description":"x"}`, 200, float64(30)},
		"null switches it off":      {expiring, `{"cache_max_idle_days":null}`, 200, nil},
		"retention on a retainer":   {retaining, `{"cache_max_idle_days":30}`, 400, nil},
		"retain on a retention one": {expiring, `{"cache_max_idle_days":30,"retain_cached_files":true}`, 400, nil},
		"hosted": {
			&models.Repository{ID: "r2", Name: "files", Format: "raw", RepoType: "hosted"},
			`{"cache_max_age_days":30}`, 400, nil,
		},
	} {
		repo := *tc.repo

		status, out := patchRepo(t, &repoPresignDB{repo: &repo, targets: adminTargets()}, tc.body)
		if status != tc.status || status == 200 && out["cache_max_idle_days"] != tc.idle {
			t.Errorf("%s: status %d, cache_max_idle_days %v; want %d, %v", name, status, out["cache_max_idle_days"], tc.status, tc.idle)
		}
	}
}
