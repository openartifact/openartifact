// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/backup"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/pkg/logger"
)

// wantAudit fails unless the rows hold exactly the wanted actions, in order, and
// returns them.
func wantAudit(t *testing.T, rows []*models.AuditLog, actions ...string) []*models.AuditLog {
	t.Helper()

	if got := auditActions(rows); !equalStrings(got, actions) {
		t.Fatalf("audit actions = %v, want %v", got, actions)
	}

	return rows
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// wantMessage fails unless the row's details contain every fragment.
func wantMessage(t *testing.T, row *models.AuditLog, fragments ...string) {
	t.Helper()

	msg := auditMessage(t, row)
	for _, f := range fragments {
		if !strings.Contains(msg, f) {
			t.Errorf("%s details = %q, want it to contain %q", row.Action, msg, f)
		}
	}
}

// revokeTokenDB finds every token and remembers the revocation.
type revokeTokenDB struct {
	tokenLookupMockDBStore

	revoked string
}

func (db *revokeTokenDB) GetTokenByID(_ context.Context, id string) (*models.Token, error) {
	return &models.Token{ID: id, UserID: "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11", Name: "ci"}, nil
}

func (db *revokeTokenDB) RevokeToken(_ context.Context, id string) error {
	db.revoked = id
	return nil
}

// DELETE /admin/tokens/{tokenId} leaves an auth.token_revoked event naming the
// token and its owner.
func TestAdminTokenRevokeIsAudited(t *testing.T) {
	rows := recordAudit(t)

	db := &revokeTokenDB{}
	log := newFixTestLogger(t)
	h := NewAdminTokensHandler(db, log, auth.NewEvaluator(db, log, false))

	const tokenID = "0b5f4a60-5d0a-4a9c-8f1e-3a1f2b9c7d11"

	if rw := serveAs(h.Register, http.MethodDelete, "/api/v1/admin/tokens/"+tokenID, ""); rw.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rw.Code, rw.Body.String())
	}

	got := wantAudit(t, rows(), audit.ActionAuthTokenRevoked)
	wantMessage(t, got[0], "token ci", "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11", "revoked")

	if got[0].ResourceID == nil || *got[0].ResourceID != tokenID {
		t.Errorf("resource id = %v, want %s", got[0].ResourceID, tokenID)
	}
}

// A Dependency-Track settings write is audited without the API key; a per
// repository write and delete also carry the repository.
func TestDependencyTrackConfigChangesAreAudited(t *testing.T) {
	rows := recordAudit(t)

	f := newDTFixture(t)

	f.do(t, http.MethodPut, dtGlobal, `{"enabled":true,"base_url":"`+f.dt.URL+`","api_key":"`+dtSecretKey+`"}`, true)
	f.do(t, http.MethodPut, dtRepo, `{"enabled":true,"api_key":"odt_override_secret"}`, true)
	f.do(t, http.MethodDelete, dtRepo, "", true)

	got := wantAudit(t, rows(),
		audit.ActionDependencyTrackConfigChanged, audit.ActionDependencyTrackConfigChanged, audit.ActionDependencyTrackConfigChanged)
	wantMessage(t, got[0], "global", "enabled=true", "api key replaced")
	wantMessage(t, got[1], "override of libs", "api key replaced")
	wantMessage(t, got[2], "override of libs", "deleted")

	for _, row := range got {
		if strings.Contains(string(row.DetailsJSON), "secret") || strings.Contains(string(row.DetailsJSON), f.dt.URL) {
			t.Errorf("details leak a secret or the URL: %s", row.DetailsJSON)
		}
	}

	if got[0].RepositoryID != nil || got[1].RepositoryID == nil {
		t.Errorf("repository ids = %v, %v: only the per-repository events carry one", got[0].RepositoryID, got[1].RepositoryID)
	}
}

// Cleanup policy changes and manual runs name the policy and the repository.
func TestCleanupPolicyChangesAreAudited(t *testing.T) {
	rows := recordAudit(t)

	db := &cleanupMockDB{}
	runner := &fakeRunner{}
	base := "/api/v1/repositories/r/cleanup-policies"

	create := cleanupRequest(t, db, runner, http.MethodPost, base, `{"name":"keep5","keep_last_n":5}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", create.Code, create.Body.String())
	}

	one := base + "/" + db.policy.ID

	for _, step := range []struct{ method, path, body string }{
		{http.MethodPut, one, `{"enabled":false}`},
		{http.MethodPost, one + "/run", ""},
	} {
		if rw := cleanupRequest(t, db, runner, step.method, step.path, step.body); rw.Code >= http.StatusBadRequest {
			t.Fatalf("%s %s: %d %s", step.method, step.path, rw.Code, rw.Body.String())
		}
	}

	got := wantAudit(t, rows(), audit.ActionCleanupPolicyChanged, audit.ActionCleanupPolicyChanged, audit.ActionCleanupRunStarted)
	wantMessage(t, got[0], "keep5", "created")
	wantMessage(t, got[1], "keep5", "updated")
	wantMessage(t, got[2], "run of cleanup policy keep5 of r started")

	for _, row := range got {
		if row.RepositoryID == nil || *row.RepositoryID != "repo-1" {
			t.Errorf("%s repository id = %v, want repo-1", row.Action, row.RepositoryID)
		}
	}
}

// License policy updates and deletes are audited, naming the policy.
func TestLicensePolicyChangesAreAudited(t *testing.T) {
	rows := recordAudit(t)

	repoID := testRepoID
	db := &bundlesScansMockDB{policy: &models.LicensePolicy{ID: testPolicyID, RepositoryID: &repoID, Name: "no-gpl", Action: "warn"}}
	log, ev := newBundlesScansEnv(t, db)
	h := NewLicenseHandler(db, log, ev, nil, nil)

	path := "/api/v1/repositories/repo/license/policies/" + testPolicyID

	if rw := serveAs(h.RegisterRoutes, http.MethodPut, path, `{"action":"block"}`); rw.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rw.Code, rw.Body.String())
	}

	if rw := serveAs(h.RegisterRoutes, http.MethodDelete, path, ""); rw.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rw.Code, rw.Body.String())
	}

	got := wantAudit(t, rows(), audit.ActionLicensePolicyChanged, audit.ActionLicensePolicyChanged)
	wantMessage(t, got[0], "no-gpl", "updated")
	wantMessage(t, got[1], "no-gpl", "deleted")

	if got[0].RepositoryID == nil || *got[0].RepositoryID != repoID {
		t.Errorf("repository id = %v, want %s", got[0].RepositoryID, repoID)
	}
}

// Accepting a restore archive is audited before the restore runs.
func TestBackupRestoreIsAudited(t *testing.T) {
	rows := recordAudit(t)

	db := &backupMockDB{}
	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	NewBackupHandler(db, log, auth.NewEvaluator(db, log, false), &backup.Engine{}).RegisterAuthed(r)

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)

	part, err := mw.CreateFormFile("file", "nightly.tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	_, _ = part.Write([]byte("not a backup"))

	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/admin/restore", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, req)

	if rw.Code != http.StatusAccepted {
		t.Fatalf("restore: %d %s", rw.Code, rw.Body.String())
	}

	wantMessage(t, wantAudit(t, rows(), audit.ActionBackupRestoreStarted)[0], "nightly.tar.gz", "started")
}

func wantTarget(t *testing.T, row *models.AuditLog, kind, id string) {
	t.Helper()

	if row.ResourceType == nil || *row.ResourceType != kind || row.ResourceID == nil || *row.ResourceID != id {
		t.Errorf("%s target = %v %v, want %s %s", row.Action, row.ResourceType, row.ResourceID, kind, id)
	}
}

// userTokenDB is a token store that knows the owner of the tokens and stores
// what is created.
type userTokenDB struct {
	revokeTokenDB
}

func (*userTokenDB) GetUserByID(_ context.Context, id string) (*models.User, error) {
	return &models.User{ID: id, Username: "jane"}, nil
}

func (*userTokenDB) CreateToken(_ context.Context, tok *models.Token) (*models.Token, error) {
	tok.ID = "tok-1"
	return tok, nil
}

// Creating and revoking a token, by its owner or an administrator, names the
// token and its owner in the audit log and never the secret.
func TestTokenChangesAreAudited(t *testing.T) {
	const (
		owner   = "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"
		tokenID = "0b5f4a60-5d0a-4a9c-8f1e-3a1f2b9c7d11"
	)

	log := newFixTestLogger(t)
	db := &userTokenDB{}
	ev := auth.NewEvaluator(db, log, false)
	admin := NewAdminTokensHandler(db, log, ev).Register
	uid := owner

	self := func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := &auth.Principal{UserID: &uid, Username: "jane", IsLegacy: true}
				next.ServeHTTP(w, r.WithContext(middleware.WithPrincipal(r.Context(), p)))
			})
		})
		NewSelfTokensHandler(db, log, ev).Register(r)
	}

	const body = `{"name":"ci","kind":"access"}`

	for _, tc := range []struct {
		name         string
		register     func(chi.Router)
		method, path string
		body         string
		status       int
		id           string
		actions      []string
	}{
		{"own token created", self, http.MethodPost, "/api/v1/auth/tokens", body, http.StatusCreated, "tok-1", []string{audit.ActionAuthTokenCreated}},
		{
			"created for a user", admin, http.MethodPost, "/api/v1/users/" + owner + "/tokens", body, http.StatusCreated, "tok-1",
			[]string{audit.ActionAuthTokenCreated, audit.ActionTokenCreatedForUser},
		},
		{
			"own token revoked", self, http.MethodDelete, "/api/v1/auth/tokens/" + tokenID, "", http.StatusNoContent, tokenID,
			[]string{audit.ActionAuthTokenRevoked},
		},
		{
			"revoked for a user", admin, http.MethodDelete, "/api/v1/users/" + owner + "/tokens/" + tokenID, "", http.StatusNoContent, tokenID,
			[]string{audit.ActionAuthTokenRevoked},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := recordAudit(t)

			rw := serveAs(func(r chi.Router) { r.Group(tc.register) }, tc.method, tc.path, tc.body)
			if rw.Code != tc.status {
				t.Fatalf("status = %d; body = %s", rw.Code, rw.Body.String())
			}

			got := wantAudit(t, rows(), tc.actions...)
			wantMessage(t, got[0], "token ci", "of jane")
			wantTarget(t, got[0], "token", tc.id)

			var created struct {
				Token string `json:"token"`
			}

			if tc.method == http.MethodPost {
				if err := json.Unmarshal(rw.Body.Bytes(), &created); err != nil || created.Token == "" {
					t.Fatalf("no token in %s: %v", rw.Body.String(), err)
				}

				for _, row := range got {
					if strings.Contains(string(row.DetailsJSON), created.Token) {
						t.Errorf("%s details contain the secret", row.Action)
					}
				}
			}
		})
	}
}

// A repository delete keeps the name in its entry. A permanently deleted
// repository is not referenced: the row could not be written.
func TestRepositoryDeleteIsAudited(t *testing.T) {
	repo := &models.Repository{ID: "0b5f4a60-5d0a-4a9c-8f1e-3a1f2b9c7d11", Name: "libs"}

	for name, tc := range map[string]struct {
		soft    bool
		message string
	}{
		"to the trash": {true, "repository libs moved to trash"},
		"permanently":  {false, "repository libs deleted permanently"},
	} {
		t.Run(name, func(t *testing.T) {
			rows := recordAudit(t)

			auditRepositoryDeleted(adminRequest(nil, http.MethodDelete, "/api/v1/repository/libs", ""), repo, tc.soft)

			got := wantAudit(t, rows(), audit.ActionRepositoryDeleted)
			wantMessage(t, got[0], tc.message)
			wantTarget(t, got[0], "repository", repo.ID)

			if !strings.Contains(string(got[0].DetailsJSON), `"subject":"libs"`) {
				t.Errorf("details = %s, want the name as subject", got[0].DetailsJSON)
			}

			if referenced := got[0].RepositoryID != nil; referenced != tc.soft {
				t.Errorf("entry refers to the repository = %v, want %v", referenced, tc.soft)
			}
		})
	}
}

// The entries the handlers record carry the client address the audit
// middleware resolves, so a trusted proxy's X-Forwarded-For counts.
func TestHandlerAuditEntriesCarryClientIP(t *testing.T) {
	const (
		tokenID = "0b5f4a60-5d0a-4a9c-8f1e-3a1f2b9c7d11"
		client  = "203.0.113.7"
	)

	log := newFixTestLogger(t)
	db := &userTokenDB{}
	uid := "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"
	repo := &models.Repository{ID: tokenID, Name: "libs"}
	proxies := middleware.NewTrustedProxies([]string{"192.0.2.0/24"})

	for _, tc := range []struct {
		action, method, path, body string
	}{
		{audit.ActionAuthTokenCreated, http.MethodPost, "/api/v1/auth/tokens", `{"name":"ci","kind":"access"}`},
		{audit.ActionAuthTokenRevoked, http.MethodDelete, "/api/v1/auth/tokens/" + tokenID, ""},
		{audit.ActionRepositoryDeleted, http.MethodDelete, "/api/v1/repository/libs", ""},
	} {
		t.Run(tc.action, func(t *testing.T) {
			rows := recordAudit(t)

			r := chi.NewRouter()
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					p := &auth.Principal{UserID: &uid, Username: "jane", IsLegacy: true}
					next.ServeHTTP(w, r.WithContext(middleware.WithPrincipal(r.Context(), p)))
				})
			}, middleware.AuditMiddleware(audit.Default(), proxies))
			NewSelfTokensHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)
			r.Delete("/api/v1/repository/{name}", func(w http.ResponseWriter, r *http.Request) {
				auditRepositoryDeleted(r, repo, false)
				w.WriteHeader(http.StatusNoContent)
			})

			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
			req.RemoteAddr = "192.0.2.1:1234"
			req.Header.Set("X-Forwarded-For", client)
			r.ServeHTTP(httptest.NewRecorder(), req)

			got := wantAudit(t, rows(), tc.action, audit.ActionHTTPRequest)
			for _, row := range got {
				if row.IPAddress == nil || *row.IPAddress != client {
					t.Errorf("%s client ip = %v, want %s", row.Action, row.IPAddress, client)
				}
			}
		})
	}
}
