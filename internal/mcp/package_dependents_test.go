// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func dependentsFixtureDB() *mockDB {
	db := fixtureDB()
	db.repos = append(db.repos, &models.Repository{ID: "r-mvn", Name: "libs", Format: "maven", RepoType: "hosted"})
	db.dependents = []models.PackageDependent{
		{ID: "d1", Name: "com.acme:app", Version: "2.0", DeclaredVersion: "1.2.0", Scope: "compile"},
		{ID: "d2", Name: "com.acme:tool", Version: "1.0", DeclaredVersion: "[1.0,2.0)", Scope: "test"},
	}

	return db
}

func TestGetPackageDependents(t *testing.T) {
	db := dependentsFixtureDB()
	db.incompleteSources = 2
	h := newHarness(t, db)

	out := h.callJSON(t, "get_package_dependents", map[string]any{"repository": "libs", "package": "org.example:lib", "version": "1.2.0"})

	deps, _ := out["dependents"].([]any)
	if len(deps) != 2 || out["has_more"] != false || out["incomplete_sources"] != float64(2) || out["package"] != "org.example:lib" ||
		out["limit"] != float64(defaultDependentsLimit) {
		t.Fatalf("result %v", out)
	}

	if d, _ := deps[1].(map[string]any); d["id"] != "d2" || d["name"] != "com.acme:tool" || d["declared_version"] != "[1.0,2.0)" ||
		d["scope"] != "test" {
		t.Fatalf("dependent %v", d)
	}

	want := models.PackageDependentsOptions{RepoID: "r-mvn", Name: "org.example:lib", Version: "1.2.0", Limit: defaultDependentsLimit + 1}
	if db.dependentOpts != want {
		t.Fatalf("query %+v, want %+v", db.dependentOpts, want)
	}
}

func TestGetPackageDependentsPaging(t *testing.T) {
	cases := []struct {
		name     string
		args     map[string]any
		wantIDs  []string
		wantMore bool
		offset   int
		limit    int
	}{
		{"first page of two", map[string]any{"limit": 1}, []string{"d1"}, true, 0, 2},
		{"second page", map[string]any{"limit": 1, "page": 2}, []string{"d2"}, false, 1, 2},
		{"limit is capped", map[string]any{"limit": 100000}, []string{"d1", "d2"}, false, 0, maxDependentsLimit + 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := dependentsFixtureDB()
			h := newHarness(t, db)

			tc.args["repository"], tc.args["package"] = "libs", "org.example:lib"
			out := h.callJSON(t, "get_package_dependents", tc.args)

			var ids []string

			for _, d := range out["dependents"].([]any) {
				ids = append(ids, d.(map[string]any)["id"].(string))
			}

			if !slices.Equal(ids, tc.wantIDs) || out["has_more"] != tc.wantMore ||
				db.dependentOpts.Offset != tc.offset || db.dependentOpts.Limit != tc.limit {
				t.Fatalf("ids %v result %v query %+v", ids, out, db.dependentOpts)
			}
		})
	}
}

func TestGetPackageDependentsRefusesOtherFormats(t *testing.T) {
	h := newHarness(t, dependentsFixtureDB())

	text, isErr := h.call(t, "get_package_dependents", map[string]any{"repository": "web-npm", "package": "left-pad"})
	if !isErr || text != errNotMaven.Error() {
		t.Fatalf("got (%q, %v)", text, isErr)
	}
}
