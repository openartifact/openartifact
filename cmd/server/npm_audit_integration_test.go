// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/npmaudit"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repodispatch"
	"github.com/openartifact/openartifact/internal/vuln"
)

const auditPath = "/-/npm/v1/security/advisories/bulk"

// auditUpstream is a registry that records what it is asked about.
type auditUpstream struct {
	mu     sync.Mutex
	asked  []map[string][]string
	auth   []string
	status int
	url    string
}

func newAuditUpstream(t *testing.T) *auditUpstream {
	t.Helper()

	u := &auditUpstream{status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string][]string

		if r.URL.Path != "/up"+auditPath || json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(http.StatusTeapot)
			return
		}

		u.mu.Lock()
		defer u.mu.Unlock()

		u.asked = append(u.asked, body)
		u.auth = append(u.auth, r.Header.Get("Authorization"))

		if u.status != http.StatusOK {
			http.Error(w, "secret upstream detail", u.status)
			return
		}

		out := map[string][]map[string]any{"never-asked": {{"id": 2, "vulnerable_versions": "*"}}}
		for name := range body {
			out[name] = []map[string]any{{"id": 1, "severity": "high", "vulnerable_versions": "<2.0.0"}}
		}

		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	u.url = srv.URL + "/up"

	return u
}

// names returns the sorted names of every request since the last call.
func (u *auditUpstream) names() []string {
	u.mu.Lock()
	defer u.mu.Unlock()

	var out []string

	for _, req := range u.asked {
		for name := range req {
			out = append(out, name)
		}
	}

	u.asked = nil
	slices.Sort(out)

	return out
}

// newAuditServer is newFormatServer with the real RBAC middleware, a proxy
// service and npm audit on; mirror says whether the OSV mirror is on.
func newAuditServer(t *testing.T, mirror bool) *formatServer {
	t.Helper()
	t.Setenv(netutil.EnvAllowPrivate, "true")

	return newFormatServerWith(t,
		func(a *app) func(http.Handler) http.Handler {
			return middleware.RBACMiddleware(middleware.RBACConfig{AllowAnonymousRead: false},
				a.db, auth.NewEvaluator(a.db, a.log, false), a.log)
		},
		func(a *app) *repodispatch.Dispatcher {
			proxySvc := proxy.NewService(a.log, a.db, a.store.blobs).WithCuration(a.db)

			var m npmaudit.Mirror
			if mirror {
				m = vuln.NewMirror(a.db)
			}

			return repodispatch.New(a.log, a.db, proxySvc, auth.NewEvaluator(a.db, a.log, false), a.hostedRouters()).
				WithNPMAudit(npmaudit.New(a.log, a.db, m, proxySvc))
		})
}

func (s *formatServer) npmRepo(r models.Repository) *models.Repository {
	s.t.Helper()

	org := systemOrg
	r.Format, r.ProjectID = cmpOr(r.Format, "npm"), &org

	if err := s.pg.CreateRepository(s.t.Context(), &r); err != nil {
		s.t.Fatalf("create %s: %v", r.Name, err)
	}

	return &r
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

func (s *formatServer) hostedPackage(repo *models.Repository, name string) {
	s.t.Helper()

	if _, err := s.pg.CreateNPMPackage(s.t.Context(), &models.NPMPackage{RepositoryID: repo.ID, FullName: name, Name: name}); err != nil {
		s.t.Fatalf("create package %s: %v", name, err)
	}
}

// readerToken returns a token of a new user that may only read the
// repositories matching filter.
func (s *formatServer) readerToken(name, filter string) string {
	s.t.Helper()
	ctx := s.t.Context()

	user, err := s.pg.CreateUser(ctx, &models.User{Username: name})
	if err != nil {
		s.t.Fatal(err)
	}

	target, err := s.pg.CreatePermissionTarget(ctx, &models.PermissionTarget{
		Name: name, RepositoryFilter: filter, PathPattern: ".*", Actions: []string{"read"},
	})
	if err != nil {
		s.t.Fatal(err)
	}

	if err := s.pg.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
		PermissionTargetID: target.ID, PrincipalType: "user", PrincipalID: user.ID,
	}); err != nil {
		s.t.Fatal(err)
	}

	token, _, err := auth.CreateToken(ctx, s.pg, auth.TokenKindAccess, name, user.ID, nil, nil)
	if err != nil {
		s.t.Fatal(err)
	}

	return token
}

// audit posts body to repo and returns the status and the decoded answer.
func (s *formatServer) audit(repo, token, body string, headers ...string) (int, map[string][]map[string]any, string) {
	s.t.Helper()

	if token != "" {
		headers = append(headers, "Authorization", "Bearer "+token)
	}

	status, _, raw := s.do(http.MethodPost, "/repos/"+repo+auditPath, []byte(body), headers...)

	var out map[string][]map[string]any
	if status == http.StatusOK {
		if err := json.Unmarshal(raw, &out); err != nil {
			s.t.Fatalf("decode %q: %v", raw, err)
		}
	}

	return status, out, string(raw)
}

func (s *formatServer) seedAdvisories() {
	s.t.Helper()

	now := time.Now()
	affected := func(name, events string) []models.OSVAffected {
		return []models.OSVAffected{{
			Ecosystem: "npm", Name: name, NameNorm: name,
			Ranges: json.RawMessage(`[{"type":"SEMVER","events":` + events + `}]`),
		}}
	}

	_, err := s.pg.ApplyOSVAdvisories(s.t.Context(), []models.OSVAdvisory{
		{
			ID: "GHSA-aaaa-bbbb-cccc", Modified: now, Summary: "Prototype pollution", DBSeverity: "MODERATE",
			CWEIDs:   []string{"CWE-1321"},
			Severity: json.RawMessage(`[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]`),
			Affected: affected("lodash", `[{"introduced":"0"},{"fixed":"4.17.5"}]`),
		},
		{ID: "GHSA-with-draw-nnnn", Modified: now, Withdrawn: &now, Affected: affected("lodash", `[{"introduced":"0"}]`)},
		{ID: "MAL-2026-1", Modified: now, Affected: affected("evil", `[{"introduced":"0"}]`)},
	})
	if err != nil {
		s.t.Fatal(err)
	}

	if err := s.pg.SaveOSVMirrorState(s.t.Context(), &models.OSVMirrorState{Ecosystem: "npm", HighWater: &now}); err != nil {
		s.t.Fatal(err)
	}
}

func TestNPMAuditFromMirror(t *testing.T) {
	s := newAuditServer(t, true)
	hosted := s.npmRepo(models.Repository{Name: "hosted", RepoType: "hosted"})
	s.npmRepo(models.Repository{Name: "open", RepoType: "hosted", Public: true})
	s.npmRepo(models.Repository{Name: "files", Format: "raw", RepoType: "hosted", Public: true})
	s.npmRepo(models.Repository{Name: "remote", RepoType: "proxy", UpstreamURL: "https://registry.npmjs.org"})
	group := s.npmRepo(models.Repository{Name: "all", RepoType: "group"})

	if err := s.pg.AddGroupMember(t.Context(), group.ID, hosted.ID, 1); err != nil {
		t.Fatal(err)
	}

	token := s.readerToken("reader", "^(hosted|remote|all|files)$")

	// The mirror is on but has not imported npm yet: an error, not a clean tree.
	status, _, raw := s.audit("hosted", token, `{"lodash":["4.17.4"]}`)
	if status != http.StatusServiceUnavailable || !strings.Contains(raw, "no advisory data") {
		t.Fatalf("before the first import: %d %s", status, raw)
	}

	s.seedAdvisories()

	for _, repo := range []string{"hosted", "remote", "all"} {
		status, got, raw := s.audit(repo, token, `{"lodash":["4.17.4"],"evil":["1.0.0"],"fine":["1.0.0"]}`)
		if status != http.StatusOK || len(got) != 2 || len(got["lodash"]) != 1 || len(got["evil"]) != 1 {
			t.Fatalf("%s: %d %s", repo, status, raw)
		}

		adv := got["lodash"][0]
		cvss, _ := adv["cvss"].(map[string]any)

		if adv["severity"] != "moderate" || adv["vulnerable_versions"] != "<4.17.5" || adv["title"] != "Prototype pollution" ||
			adv["url"] != "https://github.com/advisories/GHSA-aaaa-bbbb-cccc" || adv["id"].(float64) <= 0 ||
			cvss["score"] != 9.8 || !strings.HasPrefix(cvss["vectorString"].(string), "CVSS:3.1/") {
			t.Errorf("%s: advisory %+v", repo, adv)
		}

		if got["evil"][0]["severity"] != "critical" || got["evil"][0]["vulnerable_versions"] != "*" {
			t.Errorf("%s: malicious package %+v", repo, got["evil"][0])
		}
	}

	// A fixed version is clean: the one case an empty answer is right.
	if status, got, raw := s.audit("hosted", token, `{"lodash":["4.17.5"]}`); status != http.StatusOK || len(got) != 0 {
		t.Errorf("fixed version: %d %s", status, raw)
	}

	// npm gzips the request.
	var zipped bytes.Buffer

	zw := gzip.NewWriter(&zipped)
	_, _ = io.WriteString(zw, `{"lodash":["4.17.4"]}`)
	_ = zw.Close()

	if status, got, raw := s.audit("hosted", token, zipped.String(), "Content-Encoding", "gzip"); status != http.StatusOK || len(got) != 1 {
		t.Errorf("gzip: %d %s", status, raw)
	}

	// Read on the repository, anonymous by the repository's read rule.
	for repo, want := range map[string]int{"open": http.StatusOK, "hosted": http.StatusUnauthorized} {
		if status, _, raw := s.audit(repo, "", `{"lodash":["4.17.4"]}`); status != want {
			t.Errorf("anonymous %s = %d, want %d: %s", repo, status, want, raw)
		}
	}

	other := s.readerToken("elsewhere", "^open$")
	if status, _, raw := s.audit("hosted", other, `{}`); status != http.StatusForbidden {
		t.Errorf("no read on the repository = %d: %s", status, raw)
	}

	// The read is for this request only: the reader still cannot write, and a
	// repository of another format has no such path.
	auth := []string{"Authorization", "Bearer " + token}
	if status, _, _ := s.do(
		http.MethodPost,
		"/repos/hosted/-/npm/v1/security/audits",
		[]byte(`{}`),
		auth...); status != http.StatusForbidden {
		t.Errorf("another POST = %d, want 403", status)
	}

	if status, _, _ := s.audit("files", token, `{}`); status != http.StatusNotFound {
		t.Errorf("raw repository = %d, want 404", status)
	}

	for body, want := range map[string]int{
		`[]`:                             http.StatusBadRequest,
		`{"a\u0000":["1"]}`:              http.StatusBadRequest,
		`{"a":[""]}`:                     http.StatusBadRequest,
		`{"a":[` + repeated(1001) + `]}`: http.StatusRequestEntityTooLarge,
		strings.Repeat(" ", 5<<20):       http.StatusRequestEntityTooLarge,
	} {
		if status, _, raw := s.audit("hosted", token, body); status != want {
			t.Errorf("body %.30q = %d, want %d: %s", body, status, want, raw)
		}
	}

	zipped.Reset()
	zw = gzip.NewWriter(&zipped)
	_, _ = io.WriteString(zw, strings.Repeat(" ", 17<<20))
	_ = zw.Close()

	if status, _, raw := s.audit("hosted", token, zipped.String(), "Content-Encoding", "gzip"); status != http.StatusRequestEntityTooLarge {
		t.Errorf("gzip bomb = %d: %s", status, raw)
	}

	if status, _, _ := s.audit("hosted", token, `{}`, "Content-Encoding", "br"); status != http.StatusUnsupportedMediaType {
		t.Errorf("brotli = %d, want 415", status)
	}
}

func repeated(n int) string {
	return strings.TrimSuffix(strings.Repeat(`"1.0.0",`, n), ",")
}

func TestNPMAuditForwarding(t *testing.T) {
	s := newAuditServer(t, false)
	ctx := t.Context()

	up, private, plain := newAuditUpstream(t), newAuditUpstream(t), newAuditUpstream(t)

	// Hosted repositories the caller cannot read still keep their names home.
	secret := s.npmRepo(models.Repository{Name: "secret", RepoType: "hosted"})
	s.hostedPackage(secret, "internal-lib")
	s.hostedPackage(secret, "@acme/tool")

	on := s.npmRepo(models.Repository{
		Name: "on", RepoType: "proxy", Public: true, UpstreamURL: up.url, NPMAuditUpstream: true,
		UpstreamUsername: "bot", CurationMode: curation.ModeDenylist,
	})
	if _, err := s.pg.CreateCurationRule(
		ctx,
		&curation.Rule{RepositoryID: on.ID, Action: curation.ActionBlock, Package: "@corp/*"},
	); err != nil {
		t.Fatal(err)
	}

	off := s.npmRepo(models.Repository{Name: "off", RepoType: "proxy", UpstreamURL: plain.url})
	hidden := s.npmRepo(models.Repository{Name: "hidden", RepoType: "proxy", UpstreamURL: private.url, NPMAuditUpstream: true})
	group := s.npmRepo(models.Repository{Name: "all", RepoType: "group"})

	for i, m := range []*models.Repository{off, on, hidden} {
		if err := s.pg.AddGroupMember(ctx, group.ID, m.ID, i); err != nil {
			t.Fatal(err)
		}
	}

	token := s.readerToken("reader", "^(on|off|all)$")

	const body = `{"left-pad":["1.0.0"],"internal-lib":["1.0.0"],"@acme/tool":["1.0.0"],"@corp/x":["1.0.0"],"@babel/core":["7.0.0"]}`

	want := []string{"@babel/core", "left-pad"}

	// Off by default: nothing is sent and the audit is an error.
	if status, _, raw := s.audit("off", token, body); status != http.StatusServiceUnavailable {
		t.Fatalf("setting off: %d %s", status, raw)
	}

	for _, repo := range []string{"on", "all"} {
		status, got, raw := s.audit(repo, token, body)
		if status != http.StatusOK || len(got) != 2 || len(got["left-pad"]) != 1 {
			t.Fatalf("%s: %d %s", repo, status, raw)
		}

		if asked := up.names(); !slices.Equal(asked, want) {
			t.Errorf("%s: upstream was asked about %v, want %v", repo, asked, want)
		}
	}

	if up.auth[0] != "Basic Ym90Og==" {
		t.Errorf("upstream credentials = %q", up.auth[0])
	}

	// Neither a member without the setting nor one the caller cannot read is
	// asked through the group.
	if names := append(plain.names(), private.names()...); len(names) != 0 {
		t.Errorf("other members were asked about %v", names)
	}

	// Only private names: nothing to ask, so no clean answer either.
	status, _, raw := s.audit("on", token, `{"internal-lib":["1.0.0"],"@corp/x":["1.0.0"]}`)
	if status != http.StatusServiceUnavailable || len(up.names()) != 0 {
		t.Errorf("only private names: %d %s", status, raw)
	}

	up.status = http.StatusInternalServerError

	status, _, raw = s.audit("on", token, body)
	if status != http.StatusBadGateway || strings.Contains(raw, "secret upstream detail") || strings.Contains(raw, up.url) {
		t.Errorf("upstream failure: %d %s", status, raw)
	}

	// A group whose only forwarding member the caller cannot read answers as if
	// it had none.
	blind := s.readerToken("blind", "^all$")
	if status, _, raw := s.audit("all", blind, body); status != http.StatusServiceUnavailable {
		t.Errorf("group without readable members: %d %s", status, raw)
	}

	// The column refuses the setting on a repository that cannot forward.
	bad := &models.Repository{Name: "bad", Format: "npm", RepoType: "hosted", NPMAuditUpstream: true}
	if err := s.pg.CreateRepository(ctx, bad); err == nil {
		t.Error("a hosted repository stored npm_audit_upstream")
	}

	// An update stores it.
	off.NPMAuditUpstream = true
	if err := s.pg.UpdateRepository(ctx, off); err != nil {
		t.Fatal(err)
	}

	if status, _, raw := s.audit("off", token, body); status != http.StatusOK {
		t.Errorf("after turning it on: %d %s", status, raw)
	}

	// The upstream is reached through the SSRF guard.
	t.Setenv(netutil.EnvAllowPrivate, "false")

	if status, _, raw := s.audit("off", token, body); status != http.StatusBadGateway {
		t.Errorf("private upstream address: %d %s", status, raw)
	}

	// A blocked repository answers nothing, and a blocked member takes no part.
	plain.names()

	off.Blocked = true
	if err := s.pg.UpdateRepository(ctx, off); err != nil {
		t.Fatal(err)
	}

	if status, _, raw := s.audit("off", token, body); status != http.StatusForbidden {
		t.Errorf("blocked repository: %d %s", status, raw)
	}

	on.Blocked = true
	if err := s.pg.UpdateRepository(ctx, on); err != nil {
		t.Fatal(err)
	}

	if status, _, raw := s.audit("all", token, body); status != http.StatusServiceUnavailable || len(plain.names()) != 0 {
		t.Errorf("group of blocked members: %d %s", status, raw)
	}
}
