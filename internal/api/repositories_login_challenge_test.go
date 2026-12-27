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

func TestPatchLoginChallenge(t *testing.T) {
	tests := []struct {
		name     string
		repoType string
		before   bool
		body     string
		status   int
		want     bool
	}{
		{"group on", "group", false, `{"login_challenge":true}`, http.StatusOK, true},
		{"group off", "group", true, `{"login_challenge":false}`, http.StatusOK, false},
		{"group absent keeps it", "group", true, `{"description":"x"}`, http.StatusOK, true},
		{"proxy refused", "proxy", false, `{"login_challenge":true}`, http.StatusBadRequest, false},
		{"hosted refused", "hosted", false, `{"login_challenge":false}`, http.StatusBadRequest, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &models.Repository{ID: "r1", Name: "g", Format: "npm", RepoType: tt.repoType, LoginChallenge: tt.before}
			if tt.repoType == "proxy" {
				repo.UpstreamURL = "https://93.184.216.34/"
			}

			rw, updated := patchGroupRepo(t, repo, tt.body)
			if rw.Code != tt.status {
				t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
			}

			if tt.status != http.StatusOK {
				if updated != nil {
					t.Errorf("updated %+v, want none", updated)
				}

				return
			}

			field := `"login_challenge":false`
			if tt.want {
				field = `"login_challenge":true`
			}

			if updated == nil || updated.LoginChallenge != tt.want || !strings.Contains(rw.Body.String(), field) {
				t.Errorf("updated %+v body %s", updated, rw.Body.String())
			}
		})
	}
}

func TestCreateLoginChallenge(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		status int
	}{
		{"group", `{"name":"g","format":"maven","repo_type":"group","login_challenge":true}`, http.StatusCreated},
		{"hosted refused", `{"name":"h","format":"maven","login_challenge":true}`, http.StatusBadRequest},
		{
			"proxy refused",
			`{"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/","login_challenge":true}`,
			http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newProxyGroupDB()

			rw := createRepo(t, db, tt.body)
			if rw.Code != tt.status {
				t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
			}

			if created := db.created != nil && db.created.LoginChallenge; created != (tt.status == http.StatusCreated) {
				t.Errorf("created %+v", db.created)
			}
		})
	}
}
