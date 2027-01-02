// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

// catalogDB serves canned catalog aggregates over the repository list mock.
type catalogDB struct {
	repositoriesListMockDB

	stats       map[string]models.RepoStats
	statsCalls  int
	rollup      []models.PackageRollup
	rollupOpts  models.PackageRollupOptions
	security    map[string]models.ArtifactSecurity
	recent      []models.RecentPackage
	recentRepos []string
	recentLimit int
	repo        *models.Repository
	cachedFiles []models.CachedProxyFile
}

// ListProjectGrantsByUser is not exercised by the tests.
func (*catalogDB) ListProjectGrantsByUser(context.Context, string) ([]*models.ProjectGrant, error) {
	return nil, nil
}

func (db *catalogDB) RepoCatalogStats(_ context.Context, ids []string) (map[string]models.RepoStats, error) {
	db.statsCalls++

	out := map[string]models.RepoStats{}

	for _, id := range ids {
		out[id] = db.stats[id]
	}

	return out, nil
}

func (db *catalogDB) ListRepoPackageRollup(_ context.Context, opts models.PackageRollupOptions) ([]models.PackageRollup, int, error) {
	db.rollupOpts = opts
	return db.rollup, len(db.rollup), nil
}

func (db *catalogDB) ArtifactSecurity(context.Context, string, []string) (map[string]models.ArtifactSecurity, error) {
	return db.security, nil
}

func (db *catalogDB) ListRecentPackages(_ context.Context, ids []string, limit int) ([]models.RecentPackage, error) {
	db.recentRepos, db.recentLimit = ids, limit
	return db.recent, nil
}

func (db *catalogDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	if db.repo != nil && db.repo.Name == name {
		return db.repo, nil
	}

	return nil, nil
}

func newCatalogHandler(t *testing.T, db *catalogDB, targets []*models.PermissionTarget) *RepositoriesHandler {
	t.Helper()

	db.targets = targets
	log := newFixTestLogger(t)

	return NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))
}

func serveCatalog(h *RepositoriesHandler, target string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Get("/api/v1/repositories", h.handleList)
	router.Get("/api/v1/packages/recent", h.handleRecentPackages)
	router.Get("/api/v1/repositories/{name}/proxy-packages", h.handleProxyPackages)
	router.Get("/api/v1/repositories/{name}/packages", h.handlePackages)

	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, target, ""))

	return rw
}

func listedNames(t *testing.T, rw *httptest.ResponseRecorder) []string {
	t.Helper()

	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	var body struct {
		Repositories []struct {
			Name string `json:"name"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	names := make([]string, 0, len(body.Repositories))
	for _, r := range body.Repositories {
		names = append(names, r.Name)
	}

	return names
}

func catalogRepos() (*catalogDB, []string) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	older := now.Add(-48 * time.Hour)
	scanned := now.Add(-time.Hour)

	db := &catalogDB{
		repos: []*models.Repository{
			{ID: "r1", Name: "alpha", Format: "npm", RepoType: "hosted"},
			{ID: "r2", Name: "beta", Format: "npm", RepoType: "hosted"},
			{ID: "r3", Name: "gamma-npm", Format: "npm", RepoType: "hosted"},
		},
		stats: map[string]models.RepoStats{
			"r1": {
				PackageCount: 3, SizeBytes: 100, LastPublishedAt: &older,
				Security: models.RepoSecurity{ScannedAt: &scanned},
				Quota:    models.RepoQuotaUsage{UsedBytes: 100},
			},
			"r2": {
				PackageCount: 7, SizeBytes: 900, LastPublishedAt: &now,
				Security: models.RepoSecurity{SecurityCounts: models.SecurityCounts{Critical: 2}, ScannedAt: &scanned},
				Quota:    models.RepoQuotaUsage{LimitBytes: 1000, UsedBytes: 900},
			},
			"r3": {SizeBytes: 500, Quota: models.RepoQuotaUsage{UsedBytes: 500}},
		},
	}

	return db, []string{"alpha", "beta", "gamma-npm"}
}

func TestRepositoriesListStatsAndFilters(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  []string
		code  int
	}{
		{name: "default keeps list order", query: "", want: []string{"alpha", "beta", "gamma-npm"}},
		{name: "name substring", query: "q=ETA", want: []string{"beta"}},
		{name: "flagged", query: "flagged=true", want: []string{"beta"}},
		{name: "near quota", query: "near_quota=true", want: []string{"beta"}},
		{name: "near quota with a higher threshold", query: "near_quota=true&quota_threshold=0.95", want: nil},
		{name: "unscanned", query: "unscanned=true", want: []string{"gamma-npm"}},
		{name: "sort by size", query: "sort=size", want: []string{"beta", "gamma-npm", "alpha"}},
		{name: "sort by last published", query: "sort=last_published", want: []string{"beta", "alpha", "gamma-npm"}},
		{name: "sort by name", query: "sort=name", want: []string{"alpha", "beta", "gamma-npm"}},
		{name: "bad sort", query: "sort=weird", code: http.StatusBadRequest},
		{name: "bad flag", query: "flagged=maybe", code: http.StatusBadRequest},
		{name: "bad threshold", query: "quota_threshold=2", code: http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := catalogRepos()
			h := newCatalogHandler(t, db, adminTargets())

			rw := serveCatalog(h, "/api/v1/repositories?"+tc.query)
			if tc.code != 0 {
				if rw.Code != tc.code {
					t.Fatalf("status %d, want %d", rw.Code, tc.code)
				}

				return
			}

			if got := listedNames(t, rw); !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Fatalf("names %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRepositoriesListStatsShapeAndNoNPlusOne(t *testing.T) {
	db, _ := catalogRepos()
	h := newCatalogHandler(t, db, adminTargets())

	rw := serveCatalog(h, "/api/v1/repositories?page=1&limit=10")

	var body struct {
		Total        int `json:"total"`
		Repositories []struct {
			Name  string `json:"name"`
			Stats struct {
				PackageCount    int64   `json:"package_count"`
				SizeBytes       int64   `json:"size_bytes"`
				LastPublishedAt *string `json:"last_published_at"`
				Security        struct {
					Critical  int64   `json:"critical"`
					ScannedAt *string `json:"scanned_at"`
				} `json:"security"`
				Quota struct {
					LimitBytes *int64 `json:"limit_bytes"`
					UsedBytes  int64  `json:"used_bytes"`
				} `json:"quota"`
			} `json:"stats"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if body.Total != 3 || len(body.Repositories) != 3 {
		t.Fatalf("total %d items %d", body.Total, len(body.Repositories))
	}

	beta := body.Repositories[1]
	if beta.Name != "beta" || beta.Stats.PackageCount != 7 || beta.Stats.SizeBytes != 900 || beta.Stats.Security.Critical != 2 ||
		beta.Stats.Security.ScannedAt == nil || beta.Stats.LastPublishedAt == nil ||
		beta.Stats.Quota.LimitBytes == nil || *beta.Stats.Quota.LimitBytes != 1000 || beta.Stats.Quota.UsedBytes != 900 {
		t.Fatalf("beta stats %+v", beta.Stats)
	}

	if gamma := body.Repositories[2]; gamma.Stats.Quota.LimitBytes != nil || gamma.Stats.LastPublishedAt != nil ||
		gamma.Stats.Security.ScannedAt != nil {
		t.Fatalf("unlimited, never published, unscanned repository must omit those fields: %+v", gamma.Stats)
	}

	if db.statsCalls != 1 {
		t.Fatalf("stats queried %d times for a page, want one grouped query", db.statsCalls)
	}
}

func TestRepositoriesListStatsRespectReadPermission(t *testing.T) {
	db, _ := catalogRepos()
	h := newCatalogHandler(t, db, []*models.PermissionTarget{{RepositoryFilter: `beta`, PathPattern: `.*`, Actions: []string{"read"}}})

	if got := listedNames(t, serveCatalog(h, "/api/v1/repositories?sort=size")); !slices.Equal(got, []string{"beta"}) {
		t.Fatalf("names %v", got)
	}
}

func TestPackagesRollup(t *testing.T) {
	scanned := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	db := &catalogDB{
		repo: &models.Repository{ID: "r1", Name: "pkgs", Format: "npm"},
		rollup: []models.PackageRollup{
			{
				Format:        "npm",
				Name:          "@acme/widget",
				LatestVersion: "2.0.0",
				VersionCount:  4,
				SizeBytes:     55,
				UpdatedAt:     scanned,
				LatestIDs:     []string{"a", "b"},
			},
			{Format: "npm", Name: "plain", LatestVersion: "1.0.0", VersionCount: 1, LatestIDs: []string{"c"}},
		},
		security: map[string]models.ArtifactSecurity{
			"a": {SecurityCounts: models.SecurityCounts{Critical: 1, Low: 2}, ScannedAt: &scanned},
			"b": {SecurityCounts: models.SecurityCounts{High: 3}},
		},
	}
	h := newCatalogHandler(t, db, adminTargets())

	rw := serveCatalog(h, "/api/v1/repositories/pkgs/packages?group=package&flagged=true&sort=name&q=wid")
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	if o := db.rollupOpts; o.RepoID != "r1" || !o.Flagged || !o.SortByName || o.Query != "wid" {
		t.Fatalf("rollup options %+v", o)
	}

	var body struct {
		Total    int `json:"total"`
		Packages []struct {
			Name          string `json:"name"`
			LatestVersion string `json:"latest_version"`
			VersionCount  int    `json:"version_count"`
			SizeBytes     int64  `json:"size_bytes"`
			Security      struct {
				Critical, High, Low int64
			} `json:"security"`
			ScannedAt *string `json:"scanned_at"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	first, second := body.Packages[0], body.Packages[1]
	if body.Total != 2 || first.LatestVersion != "2.0.0" || first.VersionCount != 4 || first.SizeBytes != 55 ||
		first.Security.Critical != 1 || first.Security.High != 3 || first.Security.Low != 2 || first.ScannedAt == nil {
		t.Fatalf("rollup row %+v (total %d)", first, body.Total)
	}

	if second.ScannedAt != nil || second.Security.Critical != 0 {
		t.Fatalf("unscanned package must have no scanned_at and zero counts: %+v", second)
	}
}

func TestPackagesRollupRejectsBadParams(t *testing.T) {
	db := &catalogDB{repo: &models.Repository{ID: "r1", Name: "pkgs", Format: "npm"}}
	h := newCatalogHandler(t, db, adminTargets())

	for _, q := range []string{"group=version", "flagged=true", "group=package&flagged=perhaps"} {
		if rw := serveCatalog(h, "/api/v1/repositories/pkgs/packages?"+q); rw.Code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400", q, rw.Code)
		}
	}
}

func TestPackagesRollupReadPermission(t *testing.T) {
	db := &catalogDB{repo: &models.Repository{ID: "r1", Name: "pkgs", Format: "npm"}}
	h := newCatalogHandler(t, db, []*models.PermissionTarget{{RepositoryFilter: `other`, PathPattern: `.*`, Actions: []string{"read"}}})

	if rw := serveCatalog(h, "/api/v1/repositories/pkgs/packages?group=package"); rw.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rw.Code)
	}
}

func TestRecentPackages(t *testing.T) {
	created := time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)

	newDB := func() *catalogDB {
		return &catalogDB{
			repos: []*models.Repository{
				{ID: "r1", Name: "readable", Format: "npm"},
				{ID: "r2", Name: "writable", Format: "npm"},
				{ID: "r3", Name: "secret", Format: "npm"},
			},
			recent: []models.RecentPackage{{Repository: "writable", Format: "npm", Name: "left-pad", Version: "1.0.0", CreatedAt: created}},
		}
	}
	targets := []*models.PermissionTarget{
		{RepositoryFilter: `readable`, PathPattern: `.*`, Actions: []string{"read"}},
		{RepositoryFilter: `writable`, PathPattern: `.*`, Actions: []string{"read", "write"}},
	}

	t.Run("readable repositories only", func(t *testing.T) {
		db := newDB()
		h := newCatalogHandler(t, db, targets)

		rw := serveCatalog(h, "/api/v1/packages/recent?limit=5")
		if rw.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
		}

		if !slices.Equal(db.recentRepos, []string{"r1", "r2"}) || db.recentLimit != 5 {
			t.Fatalf("queried repos %v limit %d", db.recentRepos, db.recentLimit)
		}

		var body struct {
			Packages []struct {
				Repository string `json:"repository"`
				Name       string `json:"name"`
				Version    string `json:"version"`
				CreatedAt  string `json:"created_at"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil || len(body.Packages) != 1 ||
			body.Packages[0].Repository != "writable" || body.Packages[0].CreatedAt == "" {
			t.Fatalf("body %s err %v", rw.Body.String(), err)
		}
	})

	t.Run("mine narrows to writable repositories", func(t *testing.T) {
		db := newDB()
		h := newCatalogHandler(t, db, targets)

		if rw := serveCatalog(h, "/api/v1/packages/recent?mine=true"); rw.Code != http.StatusOK {
			t.Fatalf("status %d", rw.Code)
		}

		if !slices.Equal(db.recentRepos, []string{"r2"}) || db.recentLimit != defaultRecentLimit {
			t.Fatalf("queried repos %v limit %d", db.recentRepos, db.recentLimit)
		}
	})

	t.Run("limit is capped and bad mine rejected", func(t *testing.T) {
		db := newDB()
		h := newCatalogHandler(t, db, targets)

		serveCatalog(h, "/api/v1/packages/recent?limit=9999")

		if db.recentLimit != maxRecentLimit {
			t.Fatalf("limit %d, want %d", db.recentLimit, maxRecentLimit)
		}

		if rw := serveCatalog(h, "/api/v1/packages/recent?mine=x"); rw.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rw.Code)
		}
	})
}

// detailDB serves one package version with its files.
type detailDB struct {
	catalogDB

	detail *models.ComponentDetail
	prov   *models.ProxyCacheProvenance

	stats      models.VersionDownloads
	statsCalls []string
}

func (db *detailDB) GetProxyCacheProvenance(_ context.Context, repoID, id string) (*models.ProxyCacheProvenance, error) {
	if repoID == "r1" && db.prov != nil && db.prov.ID == id {
		return db.prov, nil
	}

	return nil, nil
}

func (db *detailDB) GetRepoComponentDetail(_ context.Context, repoID, id string) (*models.ComponentDetail, error) {
	if repoID == "r1" && db.detail != nil && db.detail.ID == id {
		return db.detail, nil
	}

	return nil, nil
}

func (db *detailDB) VersionDownloadStats(_ context.Context, repoID, versionID string) (models.VersionDownloads, error) {
	db.statsCalls = append(db.statsCalls, repoID+"/"+versionID)
	return db.stats, nil
}

func TestPackageDetailDownloadCounts(t *testing.T) {
	last := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	for _, tc := range []struct {
		format, kind string
		tracked      bool
	}{
		{"apk", "hosted", true},
		{"cargo", "hosted", true},
		{"conda", "hosted", true},
		{"gitlfs", "hosted", true},
		{"nix", "hosted", true},
		{"nuget", "hosted", true},
		{"pypi", "hosted", true},
		{"terraform", "hosted", true},
		{"pypi", "proxy", false},
		{"cargo", "group", false},
		{"npm", "hosted", true},
		{"maven", "hosted", true},
		// Docker counts pulls per tag and digest, not per listed file.
		{"docker", "hosted", false},
	} {
		t.Run(tc.format+"/"+tc.kind, func(t *testing.T) {
			db := &detailDB{
				repo: &models.Repository{ID: "r1", Name: "pkgs", Format: tc.format, RepoType: tc.kind},
				detail: &models.ComponentDetail{
					ID: "p1", VersionID: "v1", Format: tc.format, Name: "demo",
					Files: []models.ComponentFile{{ID: "p1"}, {ID: "p2", DownloadCount: 17}},
				},
				stats: models.VersionDownloads{Total: 17, LastDownloadedAt: &last},
			}
			rw := servePackageDetail(t, db)

			var body struct {
				Files            []map[string]any
				DownloadCount    *float64 `json:"download_count"`
				LastDownloadedAt *string  `json:"last_downloaded_at"`
			}
			if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil || len(body.Files) != 2 {
				t.Fatalf("unexpected response: %s", rw.Body.String())
			}
			for i, want := range []float64{0, 17} {
				got, ok := body.Files[i]["download_count"]
				if ok != tc.tracked || (ok && got != want) {
					t.Errorf("file %d: download_count = %v, want tracked=%t, count=%v", i, got, tc.tracked, want)
				}
			}

			if !tc.tracked {
				if body.DownloadCount != nil || body.LastDownloadedAt != nil || len(db.statsCalls) != 0 {
					t.Errorf(
						"untracked version reports %v / %v (stats queried: %v)",
						body.DownloadCount,
						body.LastDownloadedAt,
						db.statsCalls,
					)
				}

				return
			}

			if body.DownloadCount == nil || *body.DownloadCount != 17 ||
				body.LastDownloadedAt == nil || *body.LastDownloadedAt != "2026-03-04T05:06:07Z" ||
				!slices.Equal(db.statsCalls, []string{"r1/v1"}) {
				t.Errorf("version stats = %v / %v (queried %v), want 17 / 2026-03-04T05:06:07Z for r1/v1",
					body.DownloadCount, body.LastDownloadedAt, db.statsCalls)
			}
		})
	}
}

// A tracked version nobody downloaded reports a zero total and no timestamp.
func TestPackageDetailDownloadCountsZero(t *testing.T) {
	db := &detailDB{
		repo:   &models.Repository{ID: "r1", Name: "pkgs", Format: "cargo", RepoType: "hosted"},
		detail: &models.ComponentDetail{ID: "p1", VersionID: "v1", Format: "cargo", Name: "demo"},
	}
	rw := servePackageDetail(t, db)

	var body map[string]any
	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	if got, ok := body["download_count"]; !ok || got != float64(0) {
		t.Errorf("download_count = %v (present %t), want 0", got, ok)
	}

	if _, ok := body["last_downloaded_at"]; ok {
		t.Errorf("last_downloaded_at present: %s", rw.Body.String())
	}
}

func servePackageDetail(t *testing.T, db *detailDB) *httptest.ResponseRecorder {
	t.Helper()

	h := newCatalogHandler(t, &db.catalogDB, adminTargets())
	h.db = db
	router := chi.NewRouter()
	router.Get("/api/v1/repositories/{name}/packages/{id}", h.handlePackageDetail)
	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, "/api/v1/repositories/pkgs/packages/p1", ""))

	return rw
}

func TestPackageDetail(t *testing.T) {
	db := &detailDB{
		repo: &models.Repository{ID: "r1", Name: "pkgs", Format: "npm"},
		rollup: []models.PackageRollup{
			{Format: "npm", Name: "widget", LatestVersion: "2.0.0", VersionCount: 3},
		},
		detail: &models.ComponentDetail{
			ID: "p1", Format: "npm", Name: "widget", Version: "1.0.0", Filename: "widget-1.0.0.tgz",
			Info:        map[string]string{"main": "index.js", "author": "me"},
			Deps:        []byte(`{"dependencies":{"left-pad":"^1.0.0"}}`),
			DepsDecoder: "npm-manifest",
			Files:       []models.ComponentFile{{ID: "p1", Filename: "widget-1.0.0.tgz"}},
		},
	}
	h := newCatalogHandler(t, &db.catalogDB, adminTargets())
	h.db = db

	router := chi.NewRouter()
	router.Get("/api/v1/repositories/{name}/packages/{id}", h.handlePackageDetail)

	get := func(target string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, target, ""))

		return rw
	}

	rw := get("/api/v1/repositories/pkgs/packages/p1")
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	var body struct {
		Name          string `json:"name"`
		VersionCount  int    `json:"version_count"`
		LatestVersion string `json:"latest_version"`
		Metadata      []struct{ Key, Value string }
		Files         []struct{ ID string }
		Dependencies  []struct{ Name string }
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if body.Name != "widget" || body.VersionCount != 3 || body.LatestVersion != "2.0.0" {
		t.Fatalf("body %+v", body)
	}

	if len(body.Metadata) != 2 || body.Metadata[0].Key != "author" {
		t.Fatalf("metadata must be sorted by key: %+v", body.Metadata)
	}

	if len(body.Files) != 1 || body.Files[0].ID != "p1" {
		t.Fatalf("the files of the detail are listed: %+v", body.Files)
	}

	if len(body.Dependencies) != 1 || body.Dependencies[0].Name != "left-pad" {
		t.Fatalf("dependencies %+v", body.Dependencies)
	}

	if rw := get("/api/v1/repositories/pkgs/packages/unknown"); rw.Code != http.StatusNotFound {
		t.Fatalf("unknown id: status %d, want 404", rw.Code)
	}
}

func TestPackageDetailReadPermission(t *testing.T) {
	db := &detailDB{repo: &models.Repository{ID: "r1", Name: "pkgs", Format: "npm"}}
	h := newCatalogHandler(
		t,
		&db.catalogDB,
		[]*models.PermissionTarget{{RepositoryFilter: `other`, PathPattern: `.*`, Actions: []string{"read"}}},
	)
	h.db = db

	router := chi.NewRouter()
	router.Get("/api/v1/repositories/{name}/packages/{id}", h.handlePackageDetail)

	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, "/api/v1/repositories/pkgs/packages/p1", ""))

	if rw.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rw.Code)
	}
}

func TestPackageDetailCacheOrigin(t *testing.T) {
	filled := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	touched := filled.Add(48 * time.Hour)

	newDB := func(repoType string, origin *models.ProxyCacheOrigin) *detailDB {
		return &detailDB{
			repo: &models.Repository{ID: "r1", Name: "central", Format: "maven", RepoType: repoType},
			detail: &models.ComponentDetail{
				ID: "p1", Format: "maven", Name: "org.example:lib", Version: "1.0", Filename: "lib-1.0.jar",
				Files: []models.ComponentFile{{ID: "p1", Filename: "lib-1.0.jar"}},
			},
			prov: &models.ProxyCacheProvenance{ID: "p1", CachedAt: filled, Origin: origin, LastDownloadedAt: &touched},
		}
	}

	get := func(db *detailDB, targets []*models.PermissionTarget) map[string]any {
		h := newCatalogHandler(t, &db.catalogDB, targets)
		h.db = db

		router := chi.NewRouter()
		router.Get("/api/v1/repositories/{name}/packages/{id}", h.handlePackageDetail)

		rw := httptest.NewRecorder()
		router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, "/api/v1/repositories/central/packages/p1", ""))

		if rw.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
		}

		var body map[string]any
		if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}

		return body
	}

	origin := &models.ProxyCacheOrigin{
		FilledAt:  filled,
		ActorType: models.ProxyActorToken,
		Username:  "ci-bot",
		TokenID:   "tok-1",
		IP:        "203.0.113.9",
		UserAgent: "Gradle/8.5",
	}
	reader := []*models.PermissionTarget{{RepositoryFilter: `.*`, PathPattern: `.*`, Actions: []string{"read"}}}

	t.Run("an administrator sees who populated the cache", func(t *testing.T) {
		got, ok := get(newDB("proxy", origin), adminTargets())["cache_origin"].(map[string]any)
		if !ok {
			t.Fatal("no cache_origin")
		}

		want := map[string]any{
			"cached_at": filled.Format(time.RFC3339Nano), "filled_at": filled.Format(time.RFC3339Nano), "actor_type": "token",
			"username": "ci-bot", "token_id": "tok-1", "client_ip": "203.0.113.9", "user_agent": "Gradle/8.5",
			"last_downloaded_at": touched.Format(time.RFC3339Nano),
		}
		if !maps.Equal(got, want) {
			t.Errorf("cache_origin = %v, want %v", got, want)
		}
	})

	t.Run("a file cached before the origin was recorded reports it unknown", func(t *testing.T) {
		got, ok := get(newDB("proxy", nil), adminTargets())["cache_origin"].(map[string]any)
		if !ok || got["filled_at"] != nil || got["actor_type"] != nil || got["client_ip"] != "" {
			t.Fatalf("cache_origin = %v, want null filled_at and actor_type", got)
		}
	})

	t.Run("a reader of the repository does not see user names and addresses", func(t *testing.T) {
		if _, ok := get(newDB("proxy", origin), reader)["cache_origin"]; ok {
			t.Error("cache_origin is shown to a caller who does not administer the repository")
		}
	})

	t.Run("a hosted repository has none", func(t *testing.T) {
		if _, ok := get(newDB("hosted", origin), adminTargets())["cache_origin"]; ok {
			t.Error("cache_origin on a hosted package")
		}
	})
}
