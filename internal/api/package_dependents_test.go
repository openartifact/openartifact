// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
)

// dependentsDB serves one package row and records the dependents query.
type dependentsDB struct {
	detailDB

	dependents []models.PackageDependent
	incomplete int
	opts       models.PackageDependentsOptions
}

func (db *dependentsDB) CountIncompletePackageDependencySources(context.Context, []string) (int, error) {
	return db.incomplete, nil
}

func (db *dependentsDB) ListPackageDependents(_ context.Context, opts models.PackageDependentsOptions) ([]models.PackageDependent, error) {
	db.opts = opts

	// Serve the window the query asks for, as the database does.
	from := min(opts.Offset, len(db.dependents))
	to := min(from+opts.Limit, len(db.dependents))

	return db.dependents[from:to], nil
}

// ListRepositories serves the one repository of the mock.
func (db *dependentsDB) ListRepositories(_ context.Context, page, _ int, format string) ([]*models.Repository, error) {
	if page > 1 || db.repo == nil || db.repo.Format != format {
		return nil, nil
	}

	return []*models.Repository{db.repo}, nil
}

type dependentsBody struct {
	Package    string `json:"package"`
	Version    string `json:"version"`
	Page       int    `json:"page"`
	Limit      int    `json:"limit"`
	HasMore    bool   `json:"has_more"`
	Incomplete int    `json:"incomplete_sources"`
	Dependents []struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		Version         string `json:"version"`
		DeclaredVersion string `json:"declared_version"`
		Scope           string `json:"scope"`
		Path            string `json:"path"`
	} `json:"dependents"`
}

func getDependents(
	t *testing.T,
	db *dependentsDB,
	targets []*models.PermissionTarget,
	target string,
) (*httptest.ResponseRecorder, dependentsBody) {
	t.Helper()

	h := newCatalogHandler(t, &db.catalogDB, targets)
	h.db = db

	router := chi.NewRouter()
	router.Get("/api/v1/repositories/{name}/packages/dependents", h.handleDependentsByName)
	router.Get("/api/v1/repositories/{name}/packages/{id}/dependents", h.handlePackageDependents)

	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, adminRequest(nil, http.MethodGet, target, ""))

	var body dependentsBody
	if rw.Code == http.StatusOK {
		if err := json.Unmarshal(rw.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}

	return rw, body
}

func hostedDependentsDB() *dependentsDB {
	return &dependentsDB{
		repo:   &models.Repository{ID: "r1", Name: "libs", Format: "maven", RepoType: "hosted"},
		detail: &models.ComponentDetail{ID: "p1", Format: "maven", Name: "org.example:lib", Version: "1.2.0"},
		dependents: []models.PackageDependent{
			{ID: "d1", Name: "com.acme:app", Version: "2.0", DeclaredVersion: "1.2.0", Scope: "compile"},
			{ID: "d2", Name: "com.acme:tool", Version: "1.0", DeclaredVersion: "[1.0,2.0)", Scope: "test"},
		},
	}
}

const hostedDependentsURL = "/api/v1/repositories/libs/packages/p1/dependents"

// Hosted rows are looked up by their own name; with no version filter every
// declared version is listed.
func TestPackageDependentsHosted(t *testing.T) {
	db := hostedDependentsDB()

	rw, body := getDependents(t, db, adminTargets(), hostedDependentsURL)
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	if !slices.Equal(db.opts.Readable, []string{"r1"}) || db.opts.Name != "org.example:lib" || db.opts.Version != "" {
		t.Fatalf("query %+v", db.opts)
	}

	if body.Package != "org.example:lib" || len(body.Dependents) != 2 || body.HasMore || body.Incomplete != 0 {
		t.Fatalf("body %+v", body)
	}

	if d := body.Dependents[1]; d.ID != "d2" || d.Name != "com.acme:tool" || d.DeclaredVersion != "[1.0,2.0)" || d.Scope != "test" {
		t.Fatalf("dependent %+v", d)
	}
}

// The version filter and the paging go to the query as given; the page size is
// one more than asked so the handler can tell that another page follows.
func TestPackageDependentsPaging(t *testing.T) {
	cases := []struct {
		query     string
		offset    int
		limit     int
		version   string
		wantIDs   []string
		wantMore  bool
		wantPage  int
		wantLimit int
	}{
		{"?limit=1", 0, 2, "", []string{"d1"}, true, 1, 1},
		{"?version=1.2.0&page=2&limit=1", 1, 2, "1.2.0", []string{"d2"}, false, 2, 1},
		{"?limit=100000", 0, maxDependentsLimit + 1, "", []string{"d1", "d2"}, false, 1, maxDependentsLimit},
		{"?page=0&limit=0", 0, 2, "", []string{"d1"}, true, 1, 1},
	}

	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			db := hostedDependentsDB()

			rw, body := getDependents(t, db, adminTargets(), hostedDependentsURL+tc.query)
			if rw.Code != http.StatusOK {
				t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
			}

			if db.opts.Offset != tc.offset || db.opts.Limit != tc.limit || db.opts.Version != tc.version {
				t.Fatalf("query %+v", db.opts)
			}

			var ids []string
			for _, d := range body.Dependents {
				ids = append(ids, d.ID)
			}

			if !slices.Equal(ids, tc.wantIDs) || body.HasMore != tc.wantMore || body.Page != tc.wantPage || body.Limit != tc.wantLimit ||
				body.Version != tc.version {
				t.Fatalf("body %+v", body)
			}
		})
	}
}

func TestPackageDependentsProxyUsesCacheKeyCoordinates(t *testing.T) {
	db := &dependentsDB{
		repo:   &models.Repository{ID: "r1", Name: "central", Format: "maven", RepoType: "proxy"},
		detail: &models.ComponentDetail{ID: "p1", Format: "maven", Name: "org/example/lib/1.2.0/lib-1.2.0.pom"},
	}

	rw, body := getDependents(t, db, adminTargets(), "/api/v1/repositories/central/packages/p1/dependents")
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	if db.opts.Name != "org.example:lib" || body.Package != "org.example:lib" || body.Dependents == nil {
		t.Fatalf("query %+v body %+v", db.opts, body)
	}

	// A cached file that is no package file has no dependents to look up.
	db.detail.Name = "maven-metadata-central.xml"

	if rw, _ := getDependents(
		t,
		db,
		adminTargets(),
		"/api/v1/repositories/central/packages/p1/dependents",
	); rw.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rw.Code)
	}
}

func TestPackageDependentsRejects(t *testing.T) {
	maven := func(format string) *dependentsDB {
		return &dependentsDB{
			repo:   &models.Repository{ID: "r1", Name: "libs", Format: format, RepoType: "hosted"},
			detail: &models.ComponentDetail{ID: "p1", Format: format, Name: "org.example:lib", Version: "1.0"},
		}
	}

	cases := []struct {
		name    string
		db      *dependentsDB
		targets func() []*models.PermissionTarget
		target  string
		want    int
	}{
		{"unknown package", maven("maven"), adminTargets, "/api/v1/repositories/libs/packages/nope/dependents", http.StatusNotFound},
		{"unknown repository", maven("maven"), adminTargets, "/api/v1/repositories/nope/packages/p1/dependents", http.StatusNotFound},
		{"not maven", maven("npm"), adminTargets, "/api/v1/repositories/libs/packages/p1/dependents", http.StatusBadRequest},
		{
			"version too long", maven("maven"), adminTargets,
			"/api/v1/repositories/libs/packages/p1/dependents?version=" + longVersion(), http.StatusBadRequest,
		},
		{
			"no read permission", maven("maven"),
			func() []*models.PermissionTarget {
				return []*models.PermissionTarget{{RepositoryFilter: `other`, PathPattern: `.*`, Actions: []string{"read"}}}
			},
			"/api/v1/repositories/libs/packages/p1/dependents", http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rw, _ := getDependents(t, tc.db, tc.targets(), tc.target); rw.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rw.Code, tc.want, rw.Body.String())
			}
		})
	}
}

// A finding names its package by coordinates or, of a proxy, by the path of a
// file; both find the same dependents.
func TestPackageDependentsByName(t *testing.T) {
	cases := []struct {
		query         string
		want          int
		name, version string
	}{
		{"?package=org.example:lib&version=1.2.0", http.StatusOK, "org.example:lib", "1.2.0"},
		{"?package=org/example/lib/1.2.0/lib-1.2.0.jar", http.StatusOK, "org.example:lib", "1.2.0"},
		{"?package=org.example", http.StatusBadRequest, "", ""},
		{"", http.StatusBadRequest, "", ""},
		{"?package=g:" + strings.Repeat("a", maxDependentsNameLen), http.StatusBadRequest, "", ""},
		{"?package=org/example/maven-metadata.xml", http.StatusNotFound, "", ""},
		{"?package=org/example/lib/" + longVersion() + "/lib-" + longVersion() + ".pom", http.StatusBadRequest, "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			db := hostedDependentsDB()

			rw, _ := getDependents(t, db, adminTargets(), "/api/v1/repositories/libs/packages/dependents"+tc.query)
			if rw.Code != tc.want || db.opts.Name != tc.name || db.opts.Version != tc.version {
				t.Fatalf("status %d (%s) query %+v", rw.Code, rw.Body.String(), db.opts)
			}
		})
	}

	// Asking by name needs read access like asking by row.
	other := func() []*models.PermissionTarget {
		return []*models.PermissionTarget{{RepositoryFilter: `other`, PathPattern: `.*`, Actions: []string{"read"}}}
	}
	if rw, _ := getDependents(
		t,
		hostedDependentsDB(),
		other(),
		"/api/v1/repositories/libs/packages/dependents?package=g:a",
	); rw.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rw.Code)
	}
}

// A grant limited to some paths shows nothing of the repository, even when its
// pattern matches the empty path and so lets the caller see the repository.
func TestPackageDependentsNeedReadOfTheWholeRepository(t *testing.T) {
	for pattern, want := range map[string][]string{`^($|org/allowed/.*)`: {}, `.*`: {"r1"}, `*`: {"r1"}} {
		db := hostedDependentsDB()
		targets := []*models.PermissionTarget{{RepositoryFilter: `libs`, PathPattern: pattern, Actions: []string{"read"}}}

		rw, _ := getDependents(t, db, targets, "/api/v1/repositories/libs/packages/dependents?package=g:a")
		if rw.Code != http.StatusOK || !slices.Equal(db.opts.Readable, want) {
			t.Errorf("%s: status %d, readable %v, want %v", pattern, rw.Code, db.opts.Readable, want)
		}
	}
}

func longVersion() string { return strings.Repeat("1", maxDependentsVersionLen+1) }

// The count of poms read incompletely is reported with every page, so a client
// can tell an empty list from one that may be missing dependents.
func TestPackageDependentsReportsIncompleteSources(t *testing.T) {
	db := hostedDependentsDB()
	db.incomplete = 3

	rw, body := getDependents(t, db, adminTargets(), hostedDependentsURL)
	if rw.Code != http.StatusOK || body.Incomplete != 3 {
		t.Fatalf("status %d body %+v", rw.Code, body)
	}
}

// A proxy dependent carries the upstream path of its cached pom, the name its
// package page is addressed by; a hosted one has none.
func TestPackageDependentsProxyRowsCarryTheCachedPath(t *testing.T) {
	db := &dependentsDB{
		repo:   &models.Repository{ID: "r1", Name: "central", Format: "maven", RepoType: "proxy"},
		detail: &models.ComponentDetail{ID: "p1", Format: "maven", Name: "org/example/lib/1.2.0/lib-1.2.0.pom"},
		dependents: []models.PackageDependent{
			{
				ID:              "d1",
				Name:            "com.acme:app",
				Version:         "2.0",
				DeclaredVersion: "1.2.0",
				Scope:           "compile",
				CachePath:       "com/acme/app/2.0/app-2.0.pom",
			},
		},
	}

	_, body := getDependents(t, db, adminTargets(), "/api/v1/repositories/central/packages/p1/dependents")
	if len(body.Dependents) != 1 || body.Dependents[0].Path != "com/acme/app/2.0/app-2.0.pom" {
		t.Fatalf("body %+v", body)
	}

	_, body = getDependents(t, hostedDependentsDB(), adminTargets(), hostedDependentsURL)
	if body.Dependents[0].Path != "" {
		t.Fatalf("hosted dependent has a path: %+v", body.Dependents[0])
	}
}
