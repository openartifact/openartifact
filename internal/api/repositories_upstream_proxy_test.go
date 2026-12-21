// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

const (
	customProxyURL    = "http://proxy.corp.example:3128"
	customProxyTLSURL = "https://proxy.corp.example:3129"
)

func upstreamProxyTestKey(t *testing.T) {
	t.Helper()
	t.Setenv(crypto.EnvKey, "upstream-proxy-test-key-0123456789abcdef")

	if err := crypto.InitFromEnv(); err != nil {
		t.Fatal(err)
	}
}

type proxyTestStore interface {
	RepositoriesStore
	auth.EvaluatorStore
}

func proxyHandler(t *testing.T, db proxyTestStore, envProxy bool) *RepositoriesHandler {
	t.Helper()

	log := newFixTestLogger(t)

	return NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false)).
		WithUpstreamEnvProxy(envProxy).WithUpstreamCustomProxies([]string{customProxyURL + "/", customProxyTLSURL})
}

func createProxyRepo(t *testing.T, envProxy bool, body string) (*httptest.ResponseRecorder, *models.Repository) {
	t.Helper()

	db := newProxyGroupDB()
	h := proxyHandler(t, db, envProxy)
	rw := httptest.NewRecorder()
	h.handleCreate(rw, adminRequest(&db.repoCreateMockDB, http.MethodPost, "/api/v1/repositories", body))

	return rw, db.created
}

func TestCreateUpstreamProxy(t *testing.T) {
	upstreamProxyTestKey(t)

	const base = `"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/"`

	for _, tc := range []struct {
		name     string
		envProxy bool
		body     string
		wantCode int
		wantMode string
		wantURL  string
		wantErr  string
	}{
		{"default is inherit", false, `{` + base + `}`, http.StatusCreated, "inherit", "", ""},
		{"direct", false, `{` + base + `,"upstream_proxy_mode":"direct"}`, http.StatusCreated, "direct", "", ""},
		{"proxy with the global proxy on", true, `{` + base + `,"upstream_proxy_mode":"proxy"}`, http.StatusCreated, "proxy", "", ""},
		{
			"proxy without the global proxy", false, `{` + base + `,"upstream_proxy_mode":"proxy"}`,
			http.StatusBadRequest, "", "", "workers.proxyUpstreamEnvProxy",
		},
		{
			"custom, allowed, trailing slash trimmed", false,
			`{` + base + `,"upstream_proxy_mode":"custom","upstream_proxy_url":"` + customProxyTLSURL + `/","upstream_proxy_username":"svc","upstream_proxy_password":"pw"}`,
			http.StatusCreated, "custom", customProxyTLSURL, "",
		},
		{
			"custom, plain http without credentials", false,
			`{` + base + `,"upstream_proxy_mode":"custom","upstream_proxy_url":"` + customProxyURL + `"}`,
			http.StatusCreated, "custom", customProxyURL, "",
		},
		{
			"custom, credentials to a plain http proxy", false,
			`{` + base + `,"upstream_proxy_mode":"custom","upstream_proxy_url":"` + customProxyURL + `","upstream_proxy_username":"svc","upstream_proxy_password":"pw"}`,
			http.StatusBadRequest, "", "", "https upstream_proxy_url",
		},
		{
			"custom, not allowed", false,
			`{` + base + `,"upstream_proxy_mode":"custom","upstream_proxy_url":"http://evil.example:3128"}`,
			http.StatusBadRequest, "", "", "workers.proxyUpstreamCustomProxies",
		},
		{
			"custom, other port", false,
			`{` + base + `,"upstream_proxy_mode":"custom","upstream_proxy_url":"http://proxy.corp.example:3129"}`,
			http.StatusBadRequest, "", "", "workers.proxyUpstreamCustomProxies",
		},
		{
			"custom without url", false, `{` + base + `,"upstream_proxy_mode":"custom"}`,
			http.StatusBadRequest, "", "", "upstream_proxy_url",
		},
		{
			"url without custom mode", false, `{` + base + `,"upstream_proxy_mode":"direct","upstream_proxy_url":"` + customProxyURL + `"}`,
			http.StatusBadRequest, "", "", "only valid with upstream_proxy_mode custom",
		},
		{
			"username without a mode", false, `{` + base + `,"upstream_proxy_username":"svc"}`,
			http.StatusBadRequest, "", "", "only valid with upstream_proxy_mode custom",
		},
		{"unknown mode", false, `{` + base + `,"upstream_proxy_mode":"socks"}`, http.StatusBadRequest, "", "", "upstream_proxy_mode"},
		{
			"hosted repository", false, `{"name":"h","format":"maven","upstream_proxy_mode":"direct"}`,
			http.StatusBadRequest, "", "", "proxy repositories",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw, created := createProxyRepo(t, tc.envProxy, tc.body)
			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusCreated {
				if created != nil {
					t.Error("repository created despite the error")
				}

				if !strings.Contains(rw.Body.String(), tc.wantErr) {
					t.Errorf("error %s does not mention %q", rw.Body.String(), tc.wantErr)
				}

				return
			}

			if mode := created.UpstreamProxyMode; mode != tc.wantMode && (tc.wantMode != "inherit" || mode != "") {
				t.Errorf("mode = %q, want %q", created.UpstreamProxyMode, tc.wantMode)
			}

			if created.UpstreamProxyURL != tc.wantURL {
				t.Errorf("url = %q, want %q", created.UpstreamProxyURL, tc.wantURL)
			}

			var resp responses.RepositoryResponse
			if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}

			if strings.Contains(rw.Body.String(), `"pw"`) || strings.Contains(rw.Body.String(), "enc:") {
				t.Errorf("the proxy password is in the response: %s", rw.Body.String())
			}

			if wantSet := created.UpstreamProxyPasswordEnc != ""; resp.UpstreamProxyPasswordSet != wantSet {
				t.Errorf("upstream_proxy_password_set = %v, want %v", resp.UpstreamProxyPasswordSet, wantSet)
			}

			if tc.wantMode == "custom" && created.UpstreamProxyUsername != "" &&
				(created.UpstreamProxyPasswordEnc == "" || created.UpstreamProxyPasswordEnc == "pw") {
				t.Errorf("proxy password not encrypted: %q", created.UpstreamProxyPasswordEnc)
			}
		})
	}
}

// A project maintainer (a delegated actor) may not choose how a repository
// reaches the network.
func TestCreateUpstreamProxyDelegatedActorForbidden(t *testing.T) {
	for _, body := range []string{
		`{"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/","upstream_proxy_mode":"direct"}`,
		`{"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/","upstream_proxy_url":"` + customProxyURL + `"}`,
		`{"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/","upstream_proxy_username":"u"}`,
		`{"name":"p","format":"maven","repo_type":"proxy","upstream_url":"https://93.184.216.34/","upstream_proxy_password":"pw"}`,
	} {
		var b createRepositoryBody
		if err := json.Unmarshal([]byte(body), &b); err != nil {
			t.Fatal(err)
		}

		db := newProxyGroupDB()
		h := proxyHandler(t, db, true)
		id := "plain-1"
		actor := &auth.Principal{UserID: &id, Username: "plain"}

		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/projects/p/repositories", nil)
		req = req.WithContext(middleware.WithPrincipal(req.Context(), actor))
		rw := httptest.NewRecorder()

		h.createRepository(rw, req, &b, &models.Project{ID: "pr1", Name: "p"}, actor)

		if rw.Code != http.StatusForbidden || db.created != nil {
			t.Errorf("%s: status %d, created %v; want 403 and nothing created", body, rw.Code, db.created)
		}
	}
}

// delegatedDB is a store whose principals are maintainers of project "pr1".
type delegatedDB struct{ *updateCapturingDB }

func (delegatedDB) ListProjectGrantsByUser(context.Context, string) ([]*models.ProjectGrant, error) {
	return []*models.ProjectGrant{{ProjectID: "pr1", Role: models.ProjectRoleMaintainer}}, nil
}

func patchUpstreamProxy(
	t *testing.T, repo *models.Repository, envProxy, delegated bool, body string,
) (*httptest.ResponseRecorder, *models.Repository) {
	t.Helper()

	db := &updateCapturingDB{repo: repo}
	db.targets = adminTargets()

	if delegated {
		// A maintainer of the repository's project, not a global administrator.
		db.targets = nil
		projectID := "pr1"
		repo.ProjectID = &projectID
	}

	var store proxyTestStore = db
	if delegated {
		store = delegatedDB{db}
	}

	h := proxyHandler(t, store, envProxy)

	req := adminRequest(&db.repoCreateMockDB, http.MethodPatch, "/api/v1/repositories/px", body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", "px")

	rw := httptest.NewRecorder()
	h.handleUpdate(rw, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))

	return rw, db.updated
}

func TestPatchUpstreamProxy(t *testing.T) {
	upstreamProxyTestKey(t)

	enc, err := crypto.Encrypt("stored-pw")
	if err != nil {
		t.Fatal(err)
	}

	inherit := func() *models.Repository {
		return &models.Repository{
			ID: "r1", Name: "px", Format: "maven", RepoType: "proxy", UpstreamURL: "https://93.184.216.34/maven",
			UpstreamProxyMode: models.UpstreamProxyInherit,
		}
	}
	custom := func() *models.Repository {
		r := inherit()
		r.UpstreamProxyMode, r.UpstreamProxyURL = models.UpstreamProxyCustom, customProxyTLSURL
		r.UpstreamProxyUsername, r.UpstreamProxyPasswordEnc = "svc", enc

		return r
	}

	type saved struct {
		mode, url, username string
		password            int // passNone, passKept or passNew
	}

	const (
		passNone = iota // no proxy password stored
		passKept        // the stored password is untouched
		passNew         // a new password was stored
	)

	for _, tc := range []struct {
		name     string
		repo     *models.Repository
		envProxy bool
		body     string
		wantCode int
		want     saved
	}{
		{
			"inherit to custom", inherit(), false,
			`{"upstream_proxy_mode":"custom","upstream_proxy_url":"` + customProxyTLSURL + `","upstream_proxy_username":"svc","upstream_proxy_password":"pw"}`,
			http.StatusOK, saved{"custom", customProxyTLSURL, "svc", passNew},
		},
		{
			"mode change clears the credentials", custom(), false, `{"upstream_proxy_mode":"direct"}`,
			http.StatusOK, saved{"direct", "", "", passNone},
		},
		{
			"unrelated change keeps the proxy password", custom(), false, `{"description":"x"}`,
			http.StatusOK, saved{"custom", customProxyTLSURL, "svc", passKept},
		},
		{
			"new username drops the password", custom(), false, `{"upstream_proxy_username":"other"}`,
			http.StatusOK, saved{"custom", customProxyTLSURL, "other", passNone},
		},
		{
			"new username with a new password keeps it", custom(), false,
			`{"upstream_proxy_username":"other","upstream_proxy_password":"fresh"}`,
			http.StatusOK, saved{"custom", customProxyTLSURL, "other", passNew},
		},
		{
			"moving the credentials to a plain http proxy", custom(), false,
			`{"upstream_proxy_url":"` + customProxyURL + `"}`, http.StatusBadRequest, saved{},
		},
		{"proxy mode needs the global proxy", inherit(), false, `{"upstream_proxy_mode":"proxy"}`, http.StatusBadRequest, saved{}},
		{
			"proxy mode with the global proxy", inherit(), true, `{"upstream_proxy_mode":"proxy"}`,
			http.StatusOK, saved{"proxy", "", "", passNone},
		},
		{
			"custom url not allowed", inherit(), false,
			`{"upstream_proxy_mode":"custom","upstream_proxy_url":"http://evil.example:3128"}`, http.StatusBadRequest, saved{},
		},
		{"custom mode without a url", inherit(), false, `{"upstream_proxy_mode":"custom"}`, http.StatusBadRequest, saved{}},
		{"url sent while not custom", inherit(), false, `{"upstream_proxy_url":"` + customProxyURL + `"}`, http.StatusBadRequest, saved{}},
		{
			"hosted repository", &models.Repository{ID: "h1", Name: "px", Format: "maven", RepoType: "hosted"}, false,
			`{"upstream_proxy_mode":"direct"}`, http.StatusBadRequest, saved{},
		},
		{
			"direct re-validates the stored upstream (a name that does not resolve)",
			&models.Repository{
				ID: "r2", Name: "px", Format: "maven", RepoType: "proxy", UpstreamURL: "https://repo.upstream.invalid/maven",
				UpstreamProxyMode: models.UpstreamProxyEnv,
			}, true,
			`{"upstream_proxy_mode":"direct"}`, http.StatusBadRequest, saved{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw, got := patchUpstreamProxy(t, tc.repo, tc.envProxy, false, tc.body)
			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusOK {
				if got != nil {
					t.Error("repository updated despite the error")
				}

				return
			}

			if strings.Contains(rw.Body.String(), "stored-pw") || strings.Contains(rw.Body.String(), "enc:") {
				t.Errorf("a proxy password is in the response: %s", rw.Body.String())
			}

			pass := passNew

			switch got.UpstreamProxyPasswordEnc {
			case "":
				pass = passNone
			case enc:
				pass = passKept
			}

			if have := (saved{got.UpstreamProxyMode, got.UpstreamProxyURL, got.UpstreamProxyUsername, pass}); have != tc.want {
				t.Errorf("saved %+v, want %+v", have, tc.want)
			}
		})
	}
}

func TestPatchUpstreamProxyDelegatedActorForbidden(t *testing.T) {
	for _, body := range []string{
		`{"upstream_proxy_mode":"direct"}`,
		`{"upstream_proxy_url":"` + customProxyURL + `"}`,
		`{"upstream_proxy_username":"u"}`,
		`{"upstream_proxy_password":"pw"}`,
	} {
		repo := &models.Repository{
			ID: "r1", Name: "px", Format: "maven", RepoType: "proxy", UpstreamURL: "https://93.184.216.34/maven",
			UpstreamProxyMode: models.UpstreamProxyInherit,
		}

		rw, got := patchUpstreamProxy(t, repo, true, true, body)
		if rw.Code != http.StatusForbidden || got != nil {
			t.Errorf("%s: status %d, updated %v; want 403 and no update (%s)", body, rw.Code, got, rw.Body.String())
		}
	}

	// The same delegated actor can still edit everything else.
	repo := &models.Repository{ID: "r1", Name: "px", Format: "maven", RepoType: "proxy", UpstreamURL: "https://93.184.216.34/maven"}
	if rw, got := patchUpstreamProxy(t, repo, true, true, `{"description":"x"}`); rw.Code != http.StatusOK || got == nil {
		t.Errorf("a delegated edit without proxy fields: status %d (%s)", rw.Code, rw.Body.String())
	}
}
