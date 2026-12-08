// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestCreateRetainCachedFiles(t *testing.T) {
	const proxy = `"repo_type":"proxy","upstream_url":"https://93.184.216.34/"`

	cases := []struct {
		name     string
		body     string
		wantCode int
		want     bool
	}{
		{"raw proxy on", `{"name":"p","format":"raw",` + proxy + `,"retain_cached_files":true}`, http.StatusCreated, true},
		{"raw proxy off", `{"name":"p","format":"raw",` + proxy + `,"retain_cached_files":false}`, http.StatusCreated, false},
		{"raw proxy absent", `{"name":"p","format":"raw",` + proxy + `}`, http.StatusCreated, false},
		{
			"other proxy format rejected",
			`{"name":"p","format":"npm",` + proxy + `,"retain_cached_files":true}`,
			http.StatusBadRequest,
			false,
		},
		{
			"other proxy format off accepted",
			`{"name":"p","format":"npm",` + proxy + `,"retain_cached_files":false}`,
			http.StatusCreated,
			false,
		},
		{"hosted raw rejected", `{"name":"h","format":"raw","retain_cached_files":true}`, http.StatusBadRequest, false},
		{"raw group rejected", `{"name":"g","format":"raw","repo_type":"group","retain_cached_files":true}`, http.StatusBadRequest, false},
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

				if !strings.Contains(rw.Body.String(), "retain_cached_files") {
					t.Errorf("error does not name the field: %s", rw.Body.String())
				}

				return
			}

			if db.created.RetainCachedFiles != tc.want {
				t.Errorf("RetainCachedFiles = %v, want %v", db.created.RetainCachedFiles, tc.want)
			}
		})
	}
}

func TestPatchRetainCachedFiles(t *testing.T) {
	const upstream = "https://93.184.216.34/"

	cases := []struct {
		name     string
		repo     models.Repository
		body     string
		wantCode int
		want     bool
	}{
		{"raw proxy turns it on", models.Repository{Format: "raw", RepoType: "proxy"}, `{"retain_cached_files":true}`, http.StatusOK, true},
		{
			"raw proxy turns it off",
			models.Repository{Format: "raw", RepoType: "proxy", RetainCachedFiles: true},
			`{"retain_cached_files":false}`,
			http.StatusOK,
			false,
		},
		{
			"untouched stays on",
			models.Repository{Format: "raw", RepoType: "proxy", RetainCachedFiles: true},
			`{"description":"x"}`,
			http.StatusOK,
			true,
		},
		{
			"other proxy format rejected",
			models.Repository{Format: "npm", RepoType: "proxy"},
			`{"retain_cached_files":true}`,
			http.StatusBadRequest,
			false,
		},
		{
			"hosted raw rejected",
			models.Repository{Format: "raw", RepoType: "hosted"},
			`{"retain_cached_files":true}`,
			http.StatusBadRequest,
			false,
		},
		{
			"raw group rejected",
			models.Repository{Format: "raw", RepoType: "group"},
			`{"retain_cached_files":true}`,
			http.StatusBadRequest,
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			repo.ID, repo.Name = "r1", "files"

			if repo.RepoType == "proxy" {
				repo.UpstreamURL = upstream
			}

			rw, updated := patchGroupRepo(t, &repo, tc.body)
			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusOK {
				if updated != nil {
					t.Fatalf("repository was updated despite the error: %+v", updated)
				}

				return
			}

			if updated == nil || updated.RetainCachedFiles != tc.want {
				t.Fatalf("updated = %+v, want RetainCachedFiles %v", updated, tc.want)
			}

			if !strings.Contains(rw.Body.String(), `"retain_cached_files":`+map[bool]string{true: "true", false: "false"}[tc.want]) {
				t.Errorf("response does not report the setting: %s", rw.Body.String())
			}
		})
	}
}
