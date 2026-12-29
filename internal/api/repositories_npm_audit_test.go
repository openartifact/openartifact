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

// npm_audit_upstream is off unless set, and only an npm proxy takes it: on
// create and on update.
func TestNPMAuditUpstreamSetting(t *testing.T) {
	const proxy = `"repo_type":"proxy","upstream_url":"https://93.184.216.34/"`

	for _, tc := range []struct {
		name, body string
		wantCode   int
		want       bool
	}{
		{"npm proxy on", `{"name":"p","format":"npm",` + proxy + `,"npm_audit_upstream":true}`, http.StatusCreated, true},
		{"npm proxy default", `{"name":"p","format":"npm",` + proxy + `}`, http.StatusCreated, false},
		{"maven proxy", `{"name":"p","format":"maven",` + proxy + `,"npm_audit_upstream":true}`, http.StatusBadRequest, false},
		{"hosted npm", `{"name":"h","format":"npm","npm_audit_upstream":true}`, http.StatusBadRequest, false},
		{"group npm", `{"name":"g","format":"npm","repo_type":"group","npm_audit_upstream":true}`, http.StatusBadRequest, false},
	} {
		t.Run("create "+tc.name, func(t *testing.T) {
			db := newProxyGroupDB()
			rw := createRepo(t, db, tc.body)

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusCreated {
				if db.created != nil || !strings.Contains(rw.Body.String(), "npm_audit_upstream") {
					t.Fatalf("created %+v, body %s", db.created, rw.Body.String())
				}

				return
			}

			if db.created.NPMAuditUpstream != tc.want {
				t.Errorf("NPMAuditUpstream = %v, want %v", db.created.NPMAuditUpstream, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name, repoType, format, body string
		wantCode                     int
		want                         bool
	}{
		{"turned on", "proxy", "npm", `{"npm_audit_upstream":true}`, http.StatusOK, true},
		{"left alone", "proxy", "npm", `{"description":"x"}`, http.StatusOK, false},
		{"not an npm proxy", "hosted", "npm", `{"npm_audit_upstream":true}`, http.StatusBadRequest, false},
		{"not npm", "proxy", "maven", `{"npm_audit_upstream":true}`, http.StatusBadRequest, false},
	} {
		t.Run("update "+tc.name, func(t *testing.T) {
			db := &updateCapturingDB{repo: &models.Repository{
				ID: "9", Name: "r", Format: tc.format, RepoType: tc.repoType, UpstreamURL: "https://93.184.216.34/",
			}}
			db.targets = adminTargets()

			log := newFixTestLogger(t)
			h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))
			req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repository/r", tc.body)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("name", "r")

			rw := httptest.NewRecorder()
			h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode == http.StatusOK && (db.updated == nil || db.updated.NPMAuditUpstream != tc.want) {
				t.Fatalf("updated = %+v, want NPMAuditUpstream %v", db.updated, tc.want)
			}
		})
	}
}
