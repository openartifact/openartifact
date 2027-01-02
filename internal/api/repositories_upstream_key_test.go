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

const testKeyURL = "https://93.184.216.34/pks/lookup?op=get&search=0xABCD"

// Only a deb proxy takes upstream_key_urls, and only a URL the proxy may fetch.
func TestCreateUpstreamKeyURLs(t *testing.T) {
	const proxy = `"repo_type":"proxy","upstream_url":"https://93.184.216.34/debian"`

	for _, tc := range []struct {
		name, body string
		wantCode   int
		want       string
	}{
		{"deb proxy", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["` + testKeyURL + `"]}`, http.StatusCreated, testKeyURL},
		{
			"several", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["` + testKeyURL + `","` + testKeyURL + `2"]}`,
			http.StatusCreated, testKeyURL + " " + testKeyURL + "2",
		},
		{
			"listed twice", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["` + testKeyURL + `","` + testKeyURL + `"]}`,
			http.StatusBadRequest, "",
		},
		{"empty entry", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":[""]}`, http.StatusBadRequest, ""},
		{"unset", `{"name":"p","format":"deb",` + proxy + `}`, http.StatusCreated, ""},
		{"rpm proxy", `{"name":"p","format":"rpm",` + proxy + `,"upstream_key_urls":["` + testKeyURL + `"]}`, http.StatusBadRequest, ""},
		{"hosted deb", `{"name":"p","format":"deb","upstream_key_urls":["` + testKeyURL + `"]}`, http.StatusBadRequest, ""},
		{"loopback", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["http://127.0.0.1/gpg"]}`, http.StatusBadRequest, ""},
		{"not http", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["file:///etc/passwd"]}`, http.StatusBadRequest, ""},
		{
			"credentials", `{"name":"p","format":"deb",` + proxy + `,"upstream_key_urls":["https://u:p@93.184.216.34/gpg"]}`,
			http.StatusBadRequest, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newProxyGroupDB()
			rw := createRepo(t, db, tc.body)

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusCreated {
				if db.created != nil || !strings.Contains(rw.Body.String(), "upstream_key_urls") {
					t.Fatalf("created %+v, body %s", db.created, rw.Body.String())
				}

				return
			}

			if strings.Join(db.created.UpstreamKeyURLs, " ") != tc.want {
				t.Errorf("UpstreamKeyURLs = %v, want %q", db.created.UpstreamKeyURLs, tc.want)
			}
		})
	}
}

func TestUpdateUpstreamKeyURLs(t *testing.T) {
	const old = "https://93.184.216.34/old.asc"

	for _, tc := range []struct {
		name, format, body string
		wantCode           int
		want               string
	}{
		{"changed", "deb", `{"upstream_key_urls":["` + testKeyURL + `"]}`, http.StatusOK, testKeyURL},
		{"cleared", "deb", `{"upstream_key_urls":[]}`, http.StatusOK, ""},
		{"left alone", "deb", `{"description":"x"}`, http.StatusOK, old},
		{"private address", "deb", `{"upstream_key_urls":["http://10.0.0.1/gpg"]}`, http.StatusBadRequest, ""},
		{"not deb", "maven", `{"upstream_key_urls":["` + testKeyURL + `"]}`, http.StatusBadRequest, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &updateCapturingDB{repo: &models.Repository{
				ID: "9", Name: "r", Format: tc.format, RepoType: "proxy",
				UpstreamURL: "https://93.184.216.34/debian", UpstreamKeyURLs: []string{old},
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

			if tc.wantCode == http.StatusOK && (db.updated == nil || strings.Join(db.updated.UpstreamKeyURLs, " ") != tc.want) {
				t.Fatalf("updated = %+v, want key URL %q", db.updated, tc.want)
			}
		})
	}
}
