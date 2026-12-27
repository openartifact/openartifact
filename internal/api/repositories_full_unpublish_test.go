// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

func TestRepositoryCreateAllowFullUnpublish(t *testing.T) {
	log := newFixTestLogger(t)

	for _, tc := range []struct {
		name string
		body string
		code int
		want bool
	}{
		{"default off", `{"name":"a","format":"npm"}`, http.StatusCreated, false},
		{"hosted npm", `{"name":"a","format":"npm","allow_full_unpublish":true}`, http.StatusCreated, true},
		{"other format", `{"name":"a","format":"raw","allow_full_unpublish":true}`, http.StatusBadRequest, false},
		{"npm proxy", `{"name":"a","format":"npm","repo_type":"proxy","allow_full_unpublish":true}`, http.StatusBadRequest, false},
		{"npm group", `{"name":"a","format":"npm","repo_type":"group","allow_full_unpublish":true}`, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeTrashDB{targets: adminOnlyTargets()}
			created := &models.Repository{}
			capture := &captureCreateDB{fakeTrashDB: db, created: created}
			h := NewRepositoriesHandler(capture, log, auth.NewEvaluator(capture, log, false))

			rw := httptest.NewRecorder()
			h.handleCreate(rw, trashRequest(http.MethodPost, "/api/v1/repositories", tc.body))

			if rw.Code != tc.code {
				t.Fatalf("status = %d, want %d; body = %s", rw.Code, tc.code, rw.Body.String())
			}

			if tc.code != http.StatusCreated {
				if got := errorCode(t, rw); got != "validation_failed" {
					t.Errorf("code = %q", got)
				}

				return
			}

			var resp map[string]any
			if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}

			if created.AllowFullUnpublish != tc.want || resp["allow_full_unpublish"] != tc.want {
				t.Errorf("stored %v, response %v, want %v", created.AllowFullUnpublish, resp["allow_full_unpublish"], tc.want)
			}
		})
	}
}

func TestRepositoryUpdateAllowFullUnpublish(t *testing.T) {
	log := newFixTestLogger(t)

	for _, tc := range []struct {
		name     string
		format   string
		repoType string
		start    bool
		body     string
		code     int
		want     bool
	}{
		{"turn on", "npm", "hosted", false, `{"allow_full_unpublish":true}`, http.StatusOK, true},
		{"turn off", "npm", "hosted", true, `{"allow_full_unpublish":false}`, http.StatusOK, false},
		{"absent keeps", "npm", "hosted", true, `{"description":"x"}`, http.StatusOK, true},
		{"other format", "raw", "hosted", false, `{"allow_full_unpublish":true}`, http.StatusBadRequest, false},
		{"npm proxy", "npm", "proxy", false, `{"allow_full_unpublish":true}`, http.StatusBadRequest, false},
		{"npm group", "npm", "group", false, `{"allow_full_unpublish":true}`, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeTrashDB{
				targets: adminOnlyTargets(),
				repos: map[string]*models.Repository{"app": {
					ID: trashRepoID, Name: "app", Format: tc.format, RepoType: tc.repoType, AllowFullUnpublish: tc.start,
				}},
			}
			capture := &captureUpdateDB{fakeTrashDB: db}
			h := NewRepositoriesHandler(capture, log, auth.NewEvaluator(capture, log, false))
			r := chi.NewRouter()
			r.Patch("/api/v1/repository/{name}", h.handleUpdate)

			rw := serve(r, trashRequest(http.MethodPatch, "/api/v1/repository/app", tc.body))
			if rw.Code != tc.code {
				t.Fatalf("status = %d, want %d; body = %s", rw.Code, tc.code, rw.Body.String())
			}

			if tc.code != http.StatusOK {
				if got := errorCode(t, rw); got != "validation_failed" {
					t.Errorf("code = %q", got)
				}

				return
			}

			var resp map[string]any
			if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}

			if capture.updated == nil || capture.updated.AllowFullUnpublish != tc.want || resp["allow_full_unpublish"] != tc.want {
				t.Errorf("stored %+v, response %v, want %v", capture.updated, resp["allow_full_unpublish"], tc.want)
			}
		})
	}
}
