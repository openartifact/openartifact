// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

func TestCreateRepositoryUpstreamURLs(t *testing.T) {
	cases := []struct {
		name, fields, wantErr string
	}{
		{"two hosts", `"format":"raw","upstream_urls":["https://b.example/","https://a.example"]`, ""},
		{
			"with upstream_url",
			`"format":"raw","upstream_url":"https://93.184.216.34","upstream_urls":["https://a.example"]`,
			errUpstreamURLsBoth,
		},
		{"with credentials", `"format":"raw","upstream_username":"u","upstream_urls":["https://a.example"]`, errUpstreamURLsCreds},
		{"other format", `"format":"npm","upstream_urls":["https://a.example"]`, errUpstreamURLsRaw},
		{"path", `"format":"raw","upstream_urls":["https://a.example/dir"]`, "scheme and host only"},
		{"query", `"format":"raw","upstream_urls":["https://a.example?x=1"]`, "scheme and host only"},
		{"shell characters", `"format":"raw","upstream_urls":["https://a.example$(id)"]`, "scheme and host only"},
		{"same host twice", `"format":"raw","upstream_urls":["https://a.example","http://A.example"]`, "twice"},
		{"metadata address", `"format":"raw","upstream_urls":["http://169.254.169.254"]`, "not allowed"},
		{"private address", `"format":"raw","upstream_urls":["http://10.0.0.1"]`, "not allowed"},
		{"empty", `"format":"raw","upstream_urls":[]`, "upstream_url is required"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := newFixTestLogger(t)
			db := &repoCreateMockDB{targets: adminTargets()}
			h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false))
			rw := httptest.NewRecorder()
			h.handleCreate(rw, adminRequest(db, http.MethodPost, "/api/v1/repositories", `{"name":"r","repo_type":"proxy",`+c.fields+`}`))

			if c.wantErr != "" {
				if rw.Code != http.StatusBadRequest || !strings.Contains(rw.Body.String(), c.wantErr) || db.created != nil {
					t.Fatalf("status %d body %s, want 400 with %q", rw.Code, rw.Body.String(), c.wantErr)
				}

				return
			}

			if rw.Code != http.StatusCreated ||
				!strings.Contains(rw.Body.String(), `"upstream_urls":["https://a.example","https://b.example/"]`) {
				t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
			}
		})
	}
}

func TestPatchUpstreamURLs(t *testing.T) {
	single := models.Repository{ID: "r1", Name: "px", Format: "raw", RepoType: "proxy", UpstreamURL: "https://93.184.216.34"}
	withCreds := single
	withCreds.UpstreamUsername, withCreds.UpstreamPasswordEnc = "svc", "stored-secret"
	several := single
	several.UpstreamURL, several.UpstreamURLs = "", []string{"https://a.example"}

	cases := []struct {
		name, body, wantErr string
		repo                models.Repository
		wantURL             string
		wantURLs            []string
		wantPassword        string
	}{
		{name: "url to list", repo: single, body: `{"upstream_urls":["https://b.example"]}`, wantURLs: []string{"https://b.example"}},
		{name: "list to url", repo: several, body: `{"upstream_url":"https://93.184.216.35"}`, wantURL: "https://93.184.216.35"},
		{
			name:     "longer list",
			repo:     several,
			body:     `{"upstream_urls":["https://a.example","https://b.example"]}`,
			wantURLs: []string{"https://a.example", "https://b.example"},
		},
		{
			name:     "stored sorted",
			repo:     several,
			body:     `{"upstream_urls":["https://c.example","https://a.example","https://b.example"]}`,
			wantURLs: []string{"https://a.example", "https://b.example", "https://c.example"},
		},
		{name: "unrelated field", repo: several, body: `{"description":"x"}`, wantURLs: several.UpstreamURLs},
		{name: "proxy mode", repo: several, body: `{"upstream_proxy_mode":"direct"}`, wantURLs: several.UpstreamURLs},
		{name: "emptied list", repo: several, body: `{"upstream_urls":[]}`, wantErr: errUpstreamURLsEmpty},
		{
			name:    "both",
			repo:    single,
			body:    `{"upstream_urls":["https://b.example"],"upstream_url":"https://93.184.216.34"}`,
			wantErr: errUpstreamURLsBoth,
		},
		{name: "stored credentials", repo: withCreds, body: `{"upstream_urls":["https://b.example"]}`, wantErr: errUpstreamURLsCreds},
		{name: "credentials added", repo: several, body: `{"upstream_password":"x"}`, wantErr: errUpstreamURLsCreds},
		{
			name:     "credentials cleared",
			repo:     withCreds,
			body:     `{"upstream_urls":["https://b.example"],"upstream_username":""}`,
			wantURLs: []string{"https://b.example"},
		},
		{
			name:         "empty list on a url",
			repo:         withCreds,
			body:         `{"upstream_urls":[]}`,
			wantURL:      single.UpstreamURL,
			wantPassword: "stored-secret",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rw, got := patchProxyRepo(t, &c.repo, c.body)

			if c.wantErr != "" {
				if rw.Code != http.StatusBadRequest || !strings.Contains(rw.Body.String(), c.wantErr) || got != nil {
					t.Fatalf("status %d body %s, want 400 with %q", rw.Code, rw.Body.String(), c.wantErr)
				}

				return
			}

			if rw.Code != http.StatusOK || got == nil {
				t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
			}

			if got.UpstreamURL != c.wantURL || !slices.Equal(got.UpstreamURLs, c.wantURLs) || got.UpstreamPasswordEnc != c.wantPassword {
				t.Errorf("saved url %q urls %v password %q", got.UpstreamURL, got.UpstreamURLs, got.UpstreamPasswordEnc)
			}
		})
	}
}
