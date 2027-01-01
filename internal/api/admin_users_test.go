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
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

// userPatchMockDBStore is what userPatchMockDB is used as.
type userPatchMockDBStore interface {
	AdminUsersStore
	auth.EvaluatorStore
}

// userPatchMockDB holds one user and records what UpdateUser stores.
type userPatchMockDB struct {
	userPatchMockDBStore

	user    models.User
	updated *models.User
}

func (db *userPatchMockDB) GetUserByID(context.Context, string) (*models.User, error) {
	u := db.user

	return &u, nil
}

// applyUserPatch mirrors what PatchUser writes: only the columns named in patch.
func applyUserPatch(u models.User, patch database.UserPatch) *models.User {
	if patch.SetEmail {
		u.Email = patch.Email
	}

	if patch.FullName != nil {
		u.FullName = patch.FullName
	}

	if patch.Disabled != nil {
		u.Disabled = *patch.Disabled
	}

	if patch.MustChangePassword != nil {
		u.MustChangePassword = *patch.MustChangePassword
	}

	if patch.PasswordHash != nil {
		u.PasswordHash = patch.PasswordHash
	}

	return &u
}

func (db *userPatchMockDB) PatchUser(_ context.Context, _ string, patch database.UserPatch) (*models.User, error) {
	db.updated = applyUserPatch(db.user, patch)

	return db.updated, nil
}

// PATCH {"email": ""} clears the address (NULL) instead of storing "": the
// unique email index would otherwise reject the second user that clears theirs
// with a misleading 409.
func TestAdminUsersPatchEmptyEmailClearsIt(t *testing.T) {
	const id = "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"

	email := "old@example.com"

	for _, tc := range []struct {
		name  string
		body  string
		email *string
	}{
		{"empty clears", `{"email":""}`, nil},
		{"address is stored", `{"email":"new@example.com"}`, new("new@example.com")},
		{"omitted keeps", `{"full_name":"x"}`, &email},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &userPatchMockDB{user: models.User{ID: id, Username: "someone", Email: &email}}
			log := newFixTestLogger(t)
			r := chi.NewRouter()
			NewAdminUsersHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/api/v1/users/"+id, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != http.StatusOK {
				t.Fatalf("PATCH = %d, want 200: %s", rw.Code, rw.Body.String())
			}

			if db.updated == nil {
				t.Fatal("PatchUser was not called")
			}

			switch got := db.updated.Email; {
			case tc.email == nil && got != nil:
				t.Errorf("stored email = %q, want NULL", *got)
			case tc.email != nil && (got == nil || *got != *tc.email):
				t.Errorf("stored email = %v, want %q", got, *tc.email)
			}
		})
	}
}

type ssoLoginMockDB struct {
	userPatchMockDBStore

	user  *models.User
	login *models.SSOLoginGroups
}

func (db *ssoLoginMockDB) GetUserByID(context.Context, string) (*models.User, error) {
	return db.user, nil
}

func (db *ssoLoginMockDB) GetSSOLoginGroups(context.Context, string) (*models.SSOLoginGroups, error) {
	return db.login, nil
}

func TestAdminUsersSSOLogin(t *testing.T) {
	const id = "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"

	human := &models.User{ID: id, Username: "someone"}
	login := &models.SSOLoginGroups{
		ProviderSlug: "entra",
		ClaimPresent: true,
		Total:        1,
		Groups:       []models.SSOLoginGroup{{Name: "CORP-devs"}},
	}

	for _, tc := range []struct {
		name string
		db   ssoLoginMockDB
		code int
		body string
	}{
		{"recorded", ssoLoginMockDB{user: human, login: login}, http.StatusOK, `"groups":[{"name":"CORP-devs"}]`},
		{"never signed in through SSO", ssoLoginMockDB{user: human}, http.StatusOK, `"login":null`},
		{"unknown user", ssoLoginMockDB{}, http.StatusNotFound, `not_found`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := newFixTestLogger(t)
			r := chi.NewRouter()
			NewAdminUsersHandler(&tc.db, log, auth.NewEvaluator(&tc.db, log, false)).Register(r)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/users/"+id+"/sso-login", nil)
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != tc.code || !strings.Contains(rw.Body.String(), tc.body) {
				t.Errorf("GET = %d %s, want %d with %s", rw.Code, rw.Body.String(), tc.code, tc.body)
			}
		})
	}
}

func TestAdminUserLocalPasswordCapability(t *testing.T) {
	const id = "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"
	const fixtureHash = "never-serialize-fixture-hash"

	for _, tc := range []struct {
		name string
		hash *string
	}{
		{"local password", new(fixtureHash)},
		{"passwordless", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &userPatchMockDB{user: models.User{
				ID: id, Username: "test-user", PasswordHash: tc.hash, MustChangePassword: true,
			}}
			log := newFixTestLogger(t)
			r := chi.NewRouter()
			NewAdminUsersHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)

			for _, method := range []string{http.MethodGet, http.MethodPatch} {
				req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/users/"+id,
					strings.NewReader(`{"full_name":"Changed"}`))
				req.Header.Set("Content-Type", "application/json")
				req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))
				rw := httptest.NewRecorder()
				r.ServeHTTP(rw, req)

				if rw.Code != http.StatusOK {
					t.Fatalf("%s = %d: %s", method, rw.Code, rw.Body.String())
				}

				var resp map[string]any
				if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}

				if resp["has_local_password"] != (tc.hash != nil) || resp["must_change_password"] != true {
					t.Fatalf("incorrect local password capability or stored policy: %v", resp)
				}

				if _, found := resp["password_hash"]; found || strings.Contains(rw.Body.String(), fixtureHash) {
					t.Fatal("response exposed hash")
				}
			}

			if db.updated == nil || !db.updated.MustChangePassword {
				t.Fatal("ordinary edit lost stored password-change policy")
			}
		})
	}
}
