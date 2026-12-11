// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

func TestCreateSkipMetadataOnlyFindings(t *testing.T) {
	const proxy = `"repo_type":"proxy","upstream_url":"https://93.184.216.34/"`

	cases := []struct {
		name     string
		body     string
		wantCode int
		want     bool
	}{
		{"maven proxy on", `{"name":"p","format":"maven",` + proxy + `,"skip_metadata_only_findings":true}`, http.StatusCreated, true},
		{"maven proxy absent", `{"name":"p","format":"maven",` + proxy + `}`, http.StatusCreated, false},
		{"hosted rejected", `{"name":"h","format":"maven","skip_metadata_only_findings":true}`, http.StatusBadRequest, false},
		{"hosted off accepted", `{"name":"h","format":"maven","skip_metadata_only_findings":false}`, http.StatusCreated, false},
		{
			"group rejected",
			`{"name":"g","format":"maven","repo_type":"group","skip_metadata_only_findings":true}`,
			http.StatusBadRequest,
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newProxyGroupDB()
			rw := createRepo(t, db, tc.body)

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusCreated {
				if db.created != nil {
					t.Fatal("repository was created despite the error")
				}

				if !strings.Contains(rw.Body.String(), "skip_metadata_only_findings") {
					t.Errorf("error does not name the field: %s", rw.Body.String())
				}

				return
			}

			if db.created.SkipMetadataOnlyFindings != tc.want {
				t.Errorf("SkipMetadataOnlyFindings = %v, want %v", db.created.SkipMetadataOnlyFindings, tc.want)
			}
		})
	}
}

func TestPatchSkipMetadataOnlyFindings(t *testing.T) {
	cases := []struct {
		name        string
		repo        models.Repository
		body        string
		wantCode    int
		want        bool
		wantRematch bool
	}{
		{
			"proxy turns it on",
			models.Repository{Format: "maven", RepoType: "proxy"},
			`{"skip_metadata_only_findings":true}`,
			http.StatusOK,
			true,
			true,
		},
		{
			"proxy turns it off",
			models.Repository{Format: "maven", RepoType: "proxy", SkipMetadataOnlyFindings: true},
			`{"skip_metadata_only_findings":false}`, http.StatusOK, false, true,
		},
		{
			"same value changes no finding",
			models.Repository{Format: "maven", RepoType: "proxy", SkipMetadataOnlyFindings: true},
			`{"skip_metadata_only_findings":true}`, http.StatusOK, true, false,
		},
		{
			"untouched stays on",
			models.Repository{Format: "maven", RepoType: "proxy", SkipMetadataOnlyFindings: true},
			`{"description":"x"}`, http.StatusOK, true, false,
		},
		{
			"hosted rejected",
			models.Repository{Format: "maven", RepoType: "hosted"},
			`{"skip_metadata_only_findings":true}`,
			http.StatusBadRequest,
			false,
			false,
		},
		{
			"group rejected",
			models.Repository{Format: "maven", RepoType: "group"},
			`{"skip_metadata_only_findings":true}`,
			http.StatusBadRequest,
			false,
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			repo.ID, repo.Name = "r1", "central"

			if repo.RepoType == "proxy" {
				repo.UpstreamURL = "https://93.184.216.34/"
			}

			db := &updateCapturingDB{repo: &repo}
			db.targets = adminTargets()

			log := newFixTestLogger(t)
			h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))

			req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repositories/central", tc.body)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("name", "central")

			rw := httptest.NewRecorder()
			h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusOK {
				if db.updated != nil {
					t.Fatalf("repository was updated despite the error: %+v", db.updated)
				}

				return
			}

			if db.updated == nil || db.updated.SkipMetadataOnlyFindings != tc.want {
				t.Fatalf("updated = %+v, want SkipMetadataOnlyFindings %v", db.updated, tc.want)
			}

			if db.change.RematchFindings != tc.wantRematch {
				t.Errorf(
					"RematchFindings = %v, want %v (a changed setting changes which versions have findings)",
					db.change.RematchFindings,
					tc.wantRematch,
				)
			}
		})
	}
}
