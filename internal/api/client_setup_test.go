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
	"github.com/openartifact/openartifact/internal/middleware"
)

// clientSetupDB serves a fixed set of repositories; the embedded store denies
// every non-admin principal, which has no grants.
type clientSetupDB struct {
	repoAccessDB
}

func (*clientSetupDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	switch name {
	case "web":
		return &models.Repository{ID: "r-web", Name: "web", Format: "npm", RepoType: "hosted"}, nil
	case "mirror":
		return &models.Repository{ID: "r-mirror", Name: "mirror", Format: "go", RepoType: "proxy"}, nil
	case "tf":
		return &models.Repository{ID: "r-tf", Name: "tf", Format: "terraform", RepoType: "hosted"}, nil
	default:
		return nil, nil
	}
}

func clientSetupRequest(t *testing.T, principal *auth.Principal, path string) *httptest.ResponseRecorder {
	t.Helper()

	db := &clientSetupDB{}
	log := newFixTestLogger(t)
	r := chi.NewRouter()
	NewClientSetupHandler(db, log, auth.NewEvaluator(db, log, false), "https://oa.example.com/").RegisterAuthed(r)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody)
	req = req.WithContext(middleware.WithPrincipal(req.Context(), principal))

	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, req)

	return rw
}

func TestClientSetup(t *testing.T) {
	admin := &auth.Principal{Username: "admin", IsLegacy: true}

	t.Run("every client of the format with its snippets and credential places", func(t *testing.T) {
		rw := clientSetupRequest(t, admin, "/api/v1/repositories/web/client-setup")
		if rw.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rw.Code, rw.Body.String())
		}

		got := decodeResp[ClientSetupResponse](t, rw)
		if got.Repository != "web" || got.Format != "npm" || got.Type != "hosted" {
			t.Fatalf("identity = %+v", got)
		}

		if want := "https://oa.example.com/repos/web"; got.BaseURL != want {
			t.Fatalf("base_url = %q, want %q", got.BaseURL, want)
		}

		var names []string
		for _, c := range got.Clients {
			names = append(names, c.Client)

			if !strings.Contains(c.Configure, got.BaseURL) {
				t.Errorf("%s configure lacks the base URL: %q", c.Client, c.Configure)
			}

			if c.Credentials == nil || len(c.Credentials.Env) == 0 || len(c.Credentials.Files) == 0 || c.Credentials.Note == "" {
				t.Errorf("%s has no credential placement: %+v", c.Client, c.Credentials)
			}
		}

		if strings.Join(names, ",") != "npm,pnpm,yarn" {
			t.Fatalf("clients = %v", names)
		}

		if strings.Contains(rw.Body.String(), "{{") {
			t.Fatalf("an unrendered placeholder leaked: %s", rw.Body.String())
		}
	})
}

func TestClientSetupSelection(t *testing.T) {
	admin := &auth.Principal{Username: "admin", IsLegacy: true}

	t.Run("client filter ignores case and keeps the snippets", func(t *testing.T) {
		rw := clientSetupRequest(t, admin, "/api/v1/repositories/web/client-setup?client=NPM")
		if rw.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rw.Code, rw.Body.String())
		}

		got := decodeResp[ClientSetupResponse](t, rw)
		if len(got.Clients) != 1 || got.Clients[0].Client != "npm" {
			t.Fatalf("clients = %+v", got.Clients)
		}

		if want := "npm config set registry https://oa.example.com/repos/web/"; !strings.Contains(got.Clients[0].Configure, want) {
			t.Fatalf("configure = %q, want it to contain %q", got.Clients[0].Configure, want)
		}
	})

	t.Run("a proxy gets its own snippets", func(t *testing.T) {
		rw := clientSetupRequest(t, admin, "/api/v1/repositories/mirror/client-setup?client=go")
		got := decodeResp[ClientSetupResponse](t, rw)

		if got.Type != "proxy" || len(got.Clients) != 1 || strings.Contains(got.Clients[0].Configure, "GONOSUMDB") {
			t.Fatalf("proxy setup = %+v", got)
		}
	})

	t.Run("two clients of a format keep distinct credential places", func(t *testing.T) {
		got := decodeResp[ClientSetupResponse](t, clientSetupRequest(t, admin, "/api/v1/repositories/tf/client-setup"))
		if len(got.Clients) != 2 || got.Clients[0].Credentials.Files[0] == got.Clients[1].Credentials.Files[0] {
			t.Fatalf("clients = %+v", got.Clients)
		}
	})
}

func TestClientSetupRefusals(t *testing.T) {
	admin := &auth.Principal{Username: "admin", IsLegacy: true}

	for _, tc := range []struct {
		name      string
		principal *auth.Principal
		path      string
		want      int
	}{
		{"unknown client", admin, "/api/v1/repositories/web/client-setup?client=bun", http.StatusNotFound},
		{"unknown repository", admin, "/api/v1/repositories/ghost/client-setup", http.StatusNotFound},
		{"no read access", &auth.Principal{Username: "bob", UserID: new("22222222-2222-4222-8222-222222222222")},
			"/api/v1/repositories/web/client-setup", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rw := clientSetupRequest(t, tc.principal, tc.path); rw.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.want, rw.Body.String())
			}
		})
	}
}
