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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/pkg/logger"
)

const testConnectorID = "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11"

// issueConnectorsTestStore is IssueConnectorsStore plus what the evaluator reads.
type issueConnectorsTestStore interface {
	IssueConnectorsStore
	GetPermissionTargetByName(ctx context.Context, name string) (*models.PermissionTarget, error)
	GetPermissionTargetsForPrincipal(ctx context.Context, userID string, groupIDs []string) ([]*models.PermissionTarget, error)
	GetPermissionTargetsByIDs(ctx context.Context, ids []string) ([]*models.PermissionTarget, error)
	GetProjectByName(ctx context.Context, name string) (*models.Project, error)
	ListProjectGrantsByUser(ctx context.Context, userID string) ([]*models.ProjectGrant, error)
	ListPublicRepositoryNames(ctx context.Context) ([]string, error)
}

// issueConnectorsMockDB keeps one connector, like the store's rows would.
type issueConnectorsMockDB struct {
	issueConnectorsTestStore

	stored *models.IssueConnector
	retry  int64
	dup    bool
}

func (db *issueConnectorsMockDB) CreateIssueConnector(_ context.Context, c *models.IssueConnector) error {
	if db.dup {
		return &pgconn.PgError{Code: "23505"}
	}

	c.ID = testConnectorID
	db.stored = c

	return nil
}

func (db *issueConnectorsMockDB) GetIssueConnector(_ context.Context, id string) (*models.IssueConnector, error) {
	if db.stored == nil || db.stored.ID != id {
		return nil, nil
	}

	cp := *db.stored

	return &cp, nil
}

func (db *issueConnectorsMockDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	if name == "npm-hosted" {
		return &models.Repository{ID: "11111111-1111-4111-8111-111111111111", Name: name}, nil
	}

	return nil, nil
}

// PatchIssueConnector mirrors the store: only the columns named in patch change.
func (db *issueConnectorsMockDB) PatchIssueConnector(
	_ context.Context, id string, patch database.IssueConnectorPatch,
) (*models.IssueConnector, error) {
	if db.stored == nil || db.stored.ID != id {
		return nil, nil
	}

	c := *db.stored

	if patch.Name != nil {
		c.Name = *patch.Name
	}

	if patch.BaseURL != nil {
		c.BaseURL = *patch.BaseURL
	}

	if patch.Enabled != nil {
		c.Enabled = *patch.Enabled
	}

	if patch.Username != nil {
		c.Username = *patch.Username
	}

	if patch.SetCredentials {
		c.CredentialsEnc = patch.CredentialsEnc
	}

	if patch.Labels != nil {
		c.Labels = patch.Labels
	}

	if patch.MinSeverity != nil {
		c.MinSeverity = *patch.MinSeverity
	}

	if patch.MaxRetries != nil {
		c.MaxRetries = *patch.MaxRetries
	}

	db.stored = &c

	return &c, nil
}

func (db *issueConnectorsMockDB) CountIssueLinksByStatus(context.Context, string) (map[string]int64, error) {
	return map[string]int64{models.IssueLinkFailed: 2}, nil
}

func (db *issueConnectorsMockDB) RetryFailedIssueLinks(context.Context, string) (int64, error) {
	return db.retry, nil
}

func (db *issueConnectorsMockDB) ListIssueLinks(_ context.Context, _, _ string, _ int) ([]*models.IssueLink, error) {
	return nil, nil
}

func newIssueConnectorsTestHandler(t *testing.T, db *issueConnectorsMockDB) (*IssueConnectorsHandler, http.Handler, *http.Request) {
	t.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatalf("new logger: %v", err)
	}

	h := NewIssueConnectorsHandler(db, log, auth.NewEvaluator(db, log, false))
	r := chi.NewRouter()
	h.RegisterAuthed(r)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

	return h, r, req
}

func doIssueConnectorRequest(t *testing.T, r http.Handler, base *http.Request, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(base.Context(), method, path, strings.NewReader(body))
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, req)

	return rw
}

const issueConnectorsPath = "/api/v1/admin/issue-connectors"

func TestIssueConnectorCreateDefaultsAndNeverReturnsCredentials(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	db := &issueConnectorsMockDB{}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodPost, issueConnectorsPath,
		`{"name":" sec ","kind":"jira","base_url":"http://127.0.0.1:9/jira/","project":"SEC","credentials":"tok3n",`+
			`"username":"a@b.c","labels":["x"," x ","","y"],"repository":"npm-hosted"}`)
	if rw.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}

	if strings.Contains(rw.Body.String(), "tok3n") || strings.Contains(rw.Body.String(), "credentials_enc") {
		t.Fatalf("response leaks the credentials: %s", rw.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	if resp["has_credentials"] != true || resp["name"] != "sec" || resp["enabled"] != true || resp["min_severity"] != "high" ||
		resp["max_retries"] != float64(5) || resp["base_url"] != "http://127.0.0.1:9/jira" ||
		resp["repository_id"] != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected response: %v", resp)
	}

	if labels, _ := resp["labels"].([]any); len(labels) != 2 {
		t.Fatalf("labels not cleaned: %v", resp["labels"])
	}

	if db.stored.CredentialsEnc == "" {
		t.Fatal("credentials not stored")
	}
}

func TestIssueConnectorCreateValidation(t *testing.T) {
	// 127.0.0.1 is internal: without the private-address opt-in it is refused.
	cases := map[string]string{
		"unknown kind":      `{"name":"a","kind":"gitlab","base_url":"https://93.184.216.34","project":"SEC","credentials":"t"}`,
		"no name":           `{"kind":"jira","base_url":"https://93.184.216.34","project":"SEC","credentials":"t"}`,
		"jira without url":  `{"name":"a","kind":"jira","project":"SEC","credentials":"t"}`,
		"bad jira project":  `{"name":"a","kind":"jira","base_url":"https://93.184.216.34","project":"sec","credentials":"t"}`,
		"bad github repo":   `{"name":"a","kind":"github","project":"justarepo","credentials":"t"}`,
		"no credentials":    `{"name":"a","kind":"github","project":"o/r"}`,
		"bad severity":      `{"name":"a","kind":"github","project":"o/r","credentials":"t","min_severity":"HIGH"}`,
		"internal base url": `{"name":"a","kind":"jira","base_url":"http://127.0.0.1:8080","project":"SEC","credentials":"t"}`,
		"url with userinfo": `{"name":"a","kind":"jira","base_url":"https://u:p@93.184.216.34","project":"SEC","credentials":"t"}`,
		"unknown repo":      `{"name":"a","kind":"github","project":"o/r","credentials":"t","repository":"nope"}`,
		"too many labels":   `{"name":"a","kind":"github","project":"o/r","credentials":"t","labels":["1","2","3","4","5","6","7","8","9","10","11","12","13","14","15","16","17","18","19","20","21"]}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			db := &issueConnectorsMockDB{}
			_, r, base := newIssueConnectorsTestHandler(t, db)

			rw := doIssueConnectorRequest(t, r, base, http.MethodPost, issueConnectorsPath, body)
			if rw.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rw.Code, rw.Body.String())
			}

			if db.stored != nil {
				t.Fatal("an invalid connector was stored")
			}
		})
	}
}

func TestIssueConnectorCreateGitHubDefaultsToTheGitHubAPI(t *testing.T) {
	db := &issueConnectorsMockDB{}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodPost, issueConnectorsPath,
		`{"name":"gh","kind":"github","project":"acme/security","credentials":"t","max_retries":99}`)
	if rw.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}

	if db.stored.BaseURL != "https://api.github.com" || db.stored.MaxRetries != maxIssueConnectorTries {
		t.Fatalf("stored base %q retries %d", db.stored.BaseURL, db.stored.MaxRetries)
	}
}

func TestIssueConnectorCreateDuplicateName(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	db := &issueConnectorsMockDB{dup: true}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodPost, issueConnectorsPath,
		`{"name":"a","kind":"github","base_url":"http://127.0.0.1:9","project":"o/r","credentials":"t"}`)
	if rw.Code != http.StatusConflict {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}
}

func TestIssueConnectorPatchChangesOnlyWhatIsSent(t *testing.T) {
	db := &issueConnectorsMockDB{stored: &models.IssueConnector{
		ID: testConnectorID, Name: "a", Kind: models.IssueConnectorJira, Project: "SEC", Enabled: true,
		BaseURL: "https://93.184.216.34", CredentialsEnc: "old", MinSeverity: "high", MaxRetries: 5, Username: "u",
	}}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodPatch, issueConnectorsPath+"/"+testConnectorID,
		`{"enabled":false,"min_severity":"critical","kind":"github","project":"o/r"}`)
	if rw.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}

	c := db.stored
	if c.Enabled || c.MinSeverity != "critical" || c.CredentialsEnc != "old" || c.Username != "u" ||
		c.Kind != models.IssueConnectorJira || c.Project != "SEC" {
		t.Fatalf("unexpected connector after patch: %+v", c)
	}

	rw = doIssueConnectorRequest(t, r, base, http.MethodPatch, issueConnectorsPath+"/"+testConnectorID, `{"credentials":"new"}`)
	if rw.Code != http.StatusOK || db.stored.CredentialsEnc == "old" || db.stored.CredentialsEnc == "" ||
		strings.Contains(rw.Body.String(), "new") {
		t.Fatalf("credentials not replaced quietly: %d %s (%q)", rw.Code, rw.Body.String(), db.stored.CredentialsEnc)
	}

	for _, body := range []string{`{"credentials":""}`, `{"min_severity":"urgent"}`, `{"name":" "}`, `{"base_url":"ftp://x"}`} {
		if rw := doIssueConnectorRequest(
			t,
			r,
			base,
			http.MethodPatch,
			issueConnectorsPath+"/"+testConnectorID,
			body,
		); rw.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", body, rw.Code)
		}
	}
}

func TestIssueConnectorGetCountsLinksAndUnknownIs404(t *testing.T) {
	db := &issueConnectorsMockDB{stored: &models.IssueConnector{ID: testConnectorID, Name: "a", Kind: models.IssueConnectorGitHub}}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodGet, issueConnectorsPath+"/"+testConnectorID, "")
	if rw.Code != http.StatusOK || !strings.Contains(rw.Body.String(), `"links":{"failed":2,"pending":0,"synced":0}`) {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}

	rw = doIssueConnectorRequest(t, r, base, http.MethodGet, issueConnectorsPath+"/22222222-2222-4222-8222-222222222222", "")
	if rw.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rw.Code)
	}

	rw = doIssueConnectorRequest(t, r, base, http.MethodGet, issueConnectorsPath+"/"+testConnectorID+"/links?status=weird", "")
	if rw.Code != http.StatusBadRequest {
		t.Fatalf("links status filter: %d", rw.Code)
	}
}

func TestIssueConnectorNonAdminForbidden(t *testing.T) {
	db := &issueConnectorsMockDB{stored: &models.IssueConnector{ID: testConnectorID}}
	_, r, base := newIssueConnectorsTestHandler(t, db)
	base = base.WithContext(middleware.WithPrincipal(base.Context(), &auth.Principal{IsAnonymous: true}))

	for _, c := range []struct{ method, path string }{
		{http.MethodGet, issueConnectorsPath},
		{http.MethodPost, issueConnectorsPath},
		{http.MethodGet, issueConnectorsPath + "/" + testConnectorID},
		{http.MethodPatch, issueConnectorsPath + "/" + testConnectorID},
		{http.MethodDelete, issueConnectorsPath + "/" + testConnectorID},
		{http.MethodGet, issueConnectorsPath + "/" + testConnectorID + "/links"},
		{http.MethodPost, issueConnectorsPath + "/" + testConnectorID + "/test"},
		{http.MethodPost, issueConnectorsPath + "/" + testConnectorID + "/retry"},
	} {
		if rw := doIssueConnectorRequest(t, r, base, c.method, c.path, "{}"); rw.Code != http.StatusForbidden {
			t.Errorf("%s %s: status = %d, want 403", c.method, c.path, rw.Code)
		}
	}
}

func TestIssueConnectorTestReportsTrackerOutcome(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	status := http.StatusOK
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/2/project/SEC" || r.Header.Get("Authorization") != "Bearer tok3n" {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}

		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"key":"SEC"}`))
	}))
	t.Cleanup(tracker.Close)

	db := &issueConnectorsMockDB{stored: &models.IssueConnector{
		ID: testConnectorID, Kind: models.IssueConnectorJira, BaseURL: tracker.URL, Project: "SEC", CredentialsEnc: "tok3n",
	}}
	h, r, base := newIssueConnectorsTestHandler(t, db)
	h.client = tracker.Client()

	path := issueConnectorsPath + "/" + testConnectorID + "/test"

	rw := doIssueConnectorRequest(t, r, base, http.MethodPost, path, "")
	if rw.Code != http.StatusOK || !strings.Contains(rw.Body.String(), `"ok":true`) {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}

	status = http.StatusUnauthorized

	rw = doIssueConnectorRequest(t, r, base, http.MethodPost, path, "")
	if rw.Code != http.StatusOK || !strings.Contains(rw.Body.String(), `"ok":false`) || !strings.Contains(rw.Body.String(), "HTTP 401") {
		t.Fatalf("a rejected credential must be reported in the body: %d %s", rw.Code, rw.Body.String())
	}

	if strings.Contains(rw.Body.String(), "tok3n") {
		t.Fatalf("response leaks the credentials: %s", rw.Body.String())
	}
}

func TestIssueConnectorRetryReportsCount(t *testing.T) {
	db := &issueConnectorsMockDB{stored: &models.IssueConnector{ID: testConnectorID}, retry: 3}
	_, r, base := newIssueConnectorsTestHandler(t, db)

	rw := doIssueConnectorRequest(t, r, base, http.MethodPost, issueConnectorsPath+"/"+testConnectorID+"/retry", "")
	if rw.Code != http.StatusAccepted || !strings.Contains(rw.Body.String(), `"retried":3`) {
		t.Fatalf("status = %d: %s", rw.Code, rw.Body.String())
	}
}
