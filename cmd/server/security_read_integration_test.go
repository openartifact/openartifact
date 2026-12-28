// SPDX-FileCopyrightText: 2026 Gianluca Boiano <morf3089@gmail.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

// securityServer is the whole server, routes and middleware as in production,
// over a fresh database holding two repositories with the same kinds of scan
// results. "alpha" belongs to project "team", "beta" to the system project.
type securityServer struct {
	t   *testing.T
	app *app
	pg  *database.PostgresDB
	url string
}

func newSecurityServer(t *testing.T) *securityServer {
	t.Helper()

	freshDatabase(t)

	// Every server registers its metrics once per registry: give this one its
	// own, or the next test booting a server panics.
	registerer, gatherer := prometheus.DefaultRegisterer, prometheus.DefaultGatherer
	registry := prometheus.NewRegistry()
	prometheus.DefaultRegisterer, prometheus.DefaultGatherer = registry, registry

	t.Cleanup(func() { prometheus.DefaultRegisterer, prometheus.DefaultGatherer = registerer, gatherer })
	t.Setenv("OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD", strongPassword)
	t.Setenv("ALLOW_ANONYMOUS_READ", "true")

	a, err := newApp(options{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(a.close)

	for _, step := range []func() error{
		a.setupTelemetry, a.openDatabase,
		func() error { _, err := a.migrate(); return err },
		a.initCore, a.setupStorage,
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	a.setupServedStore()
	a.setupWorkers()

	if err := a.setupFeatures(); err != nil {
		t.Fatal(err)
	}

	srv, err := a.buildHTTP()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = a.shutdown(srv, nil) })

	ts := httptest.NewServer(a.web.router)
	t.Cleanup(ts.Close)

	return &securityServer{t: t, app: a, pg: a.db, url: ts.URL}
}

func (s *securityServer) must(err error) {
	s.t.Helper()

	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *securityServer) do(token, method, path, body string) (int, string) {
	s.t.Helper()

	req, err := http.NewRequestWithContext(s.t.Context(), method, s.url+path, strings.NewReader(body))
	s.must(err)

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	s.must(err)

	defer func() { _ = resp.Body.Close() }()

	out, err := io.ReadAll(resp.Body)
	s.must(err)

	return resp.StatusCode, string(out)
}

func (s *securityServer) token(userID, kind string, scopes ...string) string {
	s.t.Helper()

	raw, _, err := auth.CreateToken(context.Background(), s.pg, kind, "t"+kind+userID+strings.Join(scopes, ""), userID, scopes, nil)
	s.must(err)

	return raw
}

func (s *securityServer) user(name string) string {
	s.t.Helper()

	u, err := s.pg.CreateUser(context.Background(), &models.User{Username: name})
	s.must(err)

	return u.ID
}

// serviceAccount creates a service account through the API and returns its id.
func (s *securityServer) serviceAccount(admin, name string) string {
	s.t.Helper()

	code, out := s.do(admin, http.MethodPost, "/api/v1/service-accounts", `{"name":"`+name+`"}`)
	if code != http.StatusCreated {
		s.t.Fatalf("create service account = %d %s", code, out)
	}

	var sa struct{ ID string }

	s.must(json.Unmarshal([]byte(out), &sa))

	return sa.ID
}

// target creates a permission target through the API, as an operator would,
// assigns it to userID when one is given and returns its id.
func (s *securityServer) target(admin, name, repos, userID string, actions ...string) string {
	s.t.Helper()

	body, err := json.Marshal(map[string]any{"name": name, "repository_filter": repos, "path_pattern": "*", "actions": actions})
	s.must(err)

	code, out := s.do(admin, http.MethodPost, "/api/v1/permission-targets", string(body))
	if code != http.StatusCreated {
		s.t.Fatalf("create target %s = %d %s", name, code, out)
	}

	var target struct{ ID string }

	s.must(json.Unmarshal([]byte(out), &target))

	if userID != "" {
		code, out = s.do(admin, http.MethodPost, "/api/v1/permission-targets/"+target.ID+"/assignments",
			`{"principal_type":"user","principal_id":"`+userID+`"}`)
		if code >= http.StatusMultipleChoices {
			s.t.Fatalf("assign target %s = %d %s", name, code, out)
		}
	}

	return target.ID
}

// repoResults holds the ids of one repository's stored results.
type repoResults struct{ vuln, license, secret, sbom, statement string }

// seed stores one vulnerability, license and secret result, one SBOM and one
// VEX statement for the artifact "<repo>-marker" of the repository.
func (s *securityServer) seed(repoName, projectID string) repoResults {
	s.t.Helper()

	ctx := context.Background()
	repo := &models.Repository{Name: repoName, Format: "raw", RepoType: "hosted", ProjectID: &projectID}
	s.must(s.pg.CreateRepository(ctx, repo))

	db := s.pg.GetDB()
	scan := func(kind, scanner string) string {
		var id string

		artifact := repoName + "-marker"
		s.must(db.QueryRowContext(ctx, `INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, $2, 'raw')
			ON CONFLICT (repository_id, artifact_path) DO UPDATE SET format = EXCLUDED.format RETURNING id`,
			repo.ID, artifact).Scan(&id))
		s.must(db.QueryRowContext(ctx, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at)
			VALUES ($1, $2, $3, 'completed', now()) RETURNING id`, id, kind, scanner).Scan(&id))

		return id
	}

	var out repoResults

	s.must(db.QueryRowContext(ctx, `INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count,
		medium_count, low_count, package_name, package_version, ecosystem)
		VALUES ($1, '[{"id":"CVE-2024-1","severity":"CRITICAL","package":"`+repoName+`-marker"}]', 1, 1, 0, 0, 0,
		'`+repoName+`-marker', '1.0', 'npm') RETURNING id`, scan("vuln", "osv")).Scan(&out.vuln))
	s.must(db.QueryRowContext(ctx, `INSERT INTO license_results (scan_job_id, licenses, quarantined)
		VALUES ($1, '{GPL-3.0-only}', true) RETURNING id`, scan("license", "license")).Scan(&out.license))
	s.must(db.QueryRowContext(ctx, `INSERT INTO secret_results (scan_job_id, findings, finding_count)
		VALUES ($1, '[{"type":"aws-key","description":"AWS access key","severity":"high"}]', 1) RETURNING id`,
		scan("secret", "secrets")).Scan(&out.secret))

	doc := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.5","metadata":{"component":{"name":"` + repoName + `-marker"}}}`)
	sha, err := s.app.store.blobs.Put(ctx, bytes.NewReader(doc), nil)
	s.must(err)

	report := &models.SBOMReport{
		RepositoryID: repo.ID, ArtifactID: repoName + "-marker", Format: "cyclonedx", SpecVersion: "1.5",
		ContentType: "application/json", BlobSHA256: sha, BlobSizeBytes: int64(len(doc)), ComponentCount: 1,
	}
	s.must(s.pg.CreateSBOMReport(ctx, report))
	out.sbom = report.ID

	statement := &models.VEXStatement{
		RepositoryID: repo.ID, ArtifactID: repoName + "-marker", VulnID: "CVE-2024-1", Status: "under_investigation",
	}
	s.must(s.pg.UpsertVEXStatement(ctx, statement))
	out.statement = statement.ID

	return out
}

// expectation of one principal on the security routes.
type securityPrincipal struct {
	name, token string
	// repos whose per-repository security results the principal reads.
	results []string
	// findings are the repositories of its findings; nil means 403.
	findings []string
}

func TestSecurityReadRoutes(t *testing.T) {
	s := newSecurityServer(t)
	ctx := context.Background()

	adminUser, err := s.pg.GetUserByUsername(ctx, "admin")
	s.must(err)

	admin := s.token(adminUser.ID, auth.TokenKindAccess)

	project := &models.Project{Name: "team"}
	s.must(s.pg.CreateProject(ctx, project))

	var system string

	s.must(s.pg.GetDB().QueryRowContext(ctx, `SELECT id FROM projects WHERE name = 'system'`).Scan(&system))

	ids := map[string]repoResults{"alpha": s.seed("alpha", project.ID), "beta": s.seed("beta", system)}

	reader := s.serviceAccount(admin, "sr-bot")
	srTarget := s.target(admin, "sr-alpha", "alpha", reader, "security_read")

	readOnly := s.user("read-only")
	s.target(admin, "read-both", "alpha|beta", readOnly, "read")

	maintainer := s.user("maint")
	s.must(s.pg.AddProjectMember(ctx, project.ID, maintainer, models.ProjectRoleMaintainer))

	// Maintains alpha's project and reads beta's security results: both add up.
	both := s.user("both")
	s.must(s.pg.AddProjectMember(ctx, project.ID, both, models.ProjectRoleMaintainer))
	s.target(admin, "sr-beta", "beta", both, "security_read")

	nobody := s.user("nobody")

	principals := []securityPrincipal{
		{name: "security_read", token: s.token(reader, auth.TokenKindAccess), results: []string{"alpha"}, findings: []string{"alpha"}},
		{name: "read only", token: s.token(readOnly, auth.TokenKindAccess)},
		// The owner is a global admin, the token only holds security_read on alpha.
		{
			name: "scoped token", token: s.token(adminUser.ID, auth.TokenKindAccess, srTarget),
			results: []string{"alpha"}, findings: []string{"alpha"},
		},
		// A scope never adds what the owner does not have.
		{name: "scoped token of a reader", token: s.token(readOnly, auth.TokenKindAccess, srTarget)},
		{name: "deploy token", token: s.token(reader, auth.TokenKindDeploy)},
		{name: "maintainer", token: s.token(maintainer, auth.TokenKindAccess), findings: []string{"alpha"}},
		{name: "maintainer and security_read", token: s.token(both, auth.TokenKindAccess), results: []string{"beta"},
			findings: []string{"alpha", "beta"}},
		{name: "admin", token: admin, results: []string{"alpha", "beta"}, findings: []string{"alpha", "beta"}},
		{name: "no grant", token: s.token(nobody, auth.TokenKindAccess)},
		{name: "anonymous"},
	}

	repoReads := []string{
		"vuln/scans", "vuln/scans/{vuln}", "vuln/scans/{vuln}/export?format=json",
		"license/scans", "license/scans/{license}",
		"secrets/scans", "secrets/scans/export?format=json", "secrets/scans/{secret}", "secrets/scans/{secret}/export?format=csv",
		"sbom", "sbom/{sbom}", "sbom/{sbom}/download",
		"vex", "vex/statements",
	}
	findingReads := []string{
		"/api/v1/security/findings", "/api/v1/security/findings/summary",
		"/api/v1/security/findings/export?format=csv", "/api/v1/security/findings/export?format=json",
		"/api/v1/security/findings/export?format=vex", "/api/v1/security/findings?repo=beta",
		"/api/v1/security/findings?q=beta",
	}
	// Every write of security results, quarantine and VEX decisions, scans,
	// pushes and settings, plus artifacts.
	repoWrites := []struct{ method, path, body string }{
		{http.MethodPost, "vuln/scan", `{}`},
		{http.MethodPost, "vuln/scans/import", `{}`},
		{http.MethodPost, "vuln/scans/{vuln}/quarantine", `{"quarantined":true}`},
		{http.MethodDelete, "vuln/scans/{vuln}", ""},
		{http.MethodPost, "license/scan", `{}`},
		{http.MethodPost, "license/scans/{license}/quarantine", `{"quarantined":false}`},
		{http.MethodGet, "license/policies", ""},
		{http.MethodPost, "license/policies", `{}`},
		{http.MethodPut, "license/policies/{sbom}", `{}`},
		{http.MethodDelete, "license/policies/{sbom}", ""},
		{http.MethodPost, "secrets/scan", `{}`},
		{http.MethodPost, "secrets/scans/{secret}/quarantine", `{"quarantined":true}`},
		{http.MethodDelete, "secrets/scans/{secret}", ""},
		{http.MethodPost, "sbom/generate", `{}`},
		{http.MethodDelete, "sbom/{sbom}", ""},
		{http.MethodPost, "sbom/{sbom}/attach", `{}`},
		{http.MethodPost, "vex/attach", `{}`},
		{http.MethodPut, "vex/statements", `{}`},
		{http.MethodDelete, "vex/statements/{statement}", ""},
		{http.MethodGet, "vex/suggestions", ""},
		{http.MethodPost, "vex/suggestions/{sbom}/accept", `{}`},
		{http.MethodPost, "vex/suggestions/{sbom}/dismiss", `{}`},
		{http.MethodPost, "dependency-track/push", `{}`},
		{http.MethodPut, "dependency-track", `{}`},
		{http.MethodPost, "packages", `{}`},
		{http.MethodDelete, "packages/{sbom}", ""},
	}
	globalRefused := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/vuln/scans", ""},
		{http.MethodGet, "/api/v1/security/health", ""},
		{http.MethodPatch, "/api/v1/repository/alpha", `{"description":"x"}`},
		{http.MethodDelete, "/api/v1/repository/alpha", ""},
		{http.MethodPost, "/api/v1/permission-targets", `{}`},
		{http.MethodPut, "/repos/alpha/file.txt", "x"},
		{http.MethodDelete, "/repos/alpha/file.txt", ""},
	}

	maintainerWrites := map[string]bool{"vuln/scans/import": true, "packages": true, "packages/{sbom}": true}

	expand := func(repo, path string) string {
		r := ids[repo]

		return "/api/v1/repositories/" + repo + "/" + strings.NewReplacer(
			"{vuln}", r.vuln, "{license}", r.license, "{secret}", r.secret, "{sbom}", r.sbom, "{statement}", r.statement,
		).Replace(path)
	}

	for _, p := range principals {
		t.Run(p.name, func(t *testing.T) {
			s := &securityServer{t: t, app: s.app, pg: s.pg, url: s.url}
			denied := http.StatusForbidden

			if p.token == "" {
				denied = http.StatusUnauthorized
			}

			for _, repo := range []string{"alpha", "beta"} {
				for _, route := range repoReads {
					path := expand(repo, route)
					code, body := s.do(p.token, http.MethodGet, path, "")
					want := denied

					if slices.Contains(p.results, repo) {
						want = http.StatusOK
					}

					if code != want {
						t.Errorf("GET %s = %d, want %d: %s", path, code, want, body)
					}
				}
			}

			for _, path := range findingReads {
				code, body := s.do(p.token, http.MethodGet, path, "")
				if p.findings == nil {
					if code != denied {
						t.Errorf("GET %s = %d, want %d: %s", path, code, denied, body)
					}

					continue
				}

				if code != http.StatusOK {
					t.Errorf("GET %s = %d, want 200: %s", path, code, body)
				}

				if !slices.Contains(p.findings, "beta") && strings.Contains(body, "beta") {
					t.Errorf("GET %s leaks beta: %s", path, body)
				}
			}

			if p.findings != nil {
				s.checkFindings(p)
			}

			// What an admin or maintainer may write is their existing access.
			if p.name == "admin" {
				return
			}

			for _, repo := range []string{"alpha", "beta"} {
				for _, w := range repoWrites {
					path := expand(repo, w.path)
					// A maintainer keeps what it administers on its own repository.
					if strings.HasPrefix(p.name, "maintainer") && repo == "alpha" && maintainerWrites[w.path] {
						continue
					}

					if code, body := s.do(p.token, w.method, path, w.body); code != denied {
						t.Errorf("%s %s = %d, want %d: %s", w.method, path, code, denied, body)
					}
				}
			}

			for _, w := range globalRefused {
				want := denied

				switch {
				case strings.HasPrefix(p.name, "maintainer") && strings.Contains(w.path, "alpha"):
					continue
				// Someone who cannot see the repository is told it is unknown.
				case strings.HasPrefix(w.path, "/api/v1/repository/") && p.results == nil && p.name != "read only" &&
					p.token != "":
					want = http.StatusNotFound
				}

				if code, body := s.do(p.token, w.method, w.path, w.body); code != want {
					t.Errorf("%s %s = %d, want %d: %s", w.method, w.path, code, want, body)
				}
			}
		})
	}

	sr := principals[0].token

	t.Run("an id of another repository is not found", func(t *testing.T) {
		for _, path := range []string{"vuln/scans/{id}", "vuln/scans/{id}/export?format=json"} {
			p := "/api/v1/repositories/alpha/" + strings.Replace(path, "{id}", ids["beta"].vuln, 1)
			if code, body := s.do(sr, http.MethodGet, p, ""); code != http.StatusNotFound {
				t.Errorf("GET %s = %d, want 404: %s", p, code, body)
			}
		}
	})

	t.Run("an unknown repository is refused, not revealed", func(t *testing.T) {
		if code, body := s.do(sr, http.MethodGet, "/api/v1/repositories/nope/sbom", ""); code != http.StatusForbidden {
			t.Errorf("GET = %d, want 403: %s", code, body)
		}
	})

	t.Run("it does not grant read", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/repository/alpha", "/repos/alpha/alpha-marker", "/api/v1/repositories/alpha/security/summary",
			"/api/v1/repositories/alpha/gate",
		} {
			if code, body := s.do(sr, http.MethodGet, path, ""); code != http.StatusForbidden {
				t.Errorf("GET %s = %d, want 403: %s", path, code, body)
			}
		}

		if code, body := s.do(sr, http.MethodGet, "/api/v1/repositories", ""); code != http.StatusOK || strings.Contains(body, "alpha") {
			t.Errorf("GET /api/v1/repositories = %d %s, want an empty list", code, body)
		}
	})

	t.Run("a narrower path pattern is refused", func(t *testing.T) {
		code, body := s.do(admin, http.MethodPost, "/api/v1/permission-targets",
			`{"name":"narrow","repository_filter":"beta","path_pattern":"team/.*","actions":["security_read"]}`)
		if code != http.StatusBadRequest {
			t.Errorf("create = %d, want 400: %s", code, body)
		}
	})

	t.Run("every security route is in the table", func(t *testing.T) {
		var listed []string

		for _, r := range repoReads {
			path, _, _ := strings.Cut(r, "?")
			listed = append(listed, "GET "+path)
		}

		for _, w := range repoWrites {
			listed = append(listed, w.method+" "+w.path)
		}

		for i := range listed {
			listed[i] = routeParams.ReplaceAllString(listed[i], "{id}")
		}

		s.must(chi.Walk(s.app.web.authed, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			rest, ok := strings.CutPrefix(route, "/api/v1/repositories/{name}/")
			if !ok {
				return nil
			}

			switch first, _, _ := strings.Cut(rest, "/"); first {
			case "vuln", "license", "secrets", "sbom", "vex":
			default:
				return nil
			}

			// The CI gate is a read-access route; the scanner list is an
			// administration route.
			if strings.HasSuffix(rest, "/gate") || rest == "vuln/scanners" {
				return nil
			}

			if key := method + " " + routeParams.ReplaceAllString(strings.TrimSuffix(rest, "/"), "{id}"); !slices.Contains(listed, key) {
				t.Errorf("security route %q is not covered", key)
			}

			return nil
		}))
	})

	t.Run("revoking the assignment takes effect at once", func(t *testing.T) {
		code, body := s.do(admin, http.MethodDelete,
			"/api/v1/permission-targets/"+srTarget+"/assignments?principal_type=user&principal_id="+reader, "")
		if code >= http.StatusMultipleChoices {
			t.Fatalf("unassign = %d %s", code, body)
		}

		if code, body := s.do(sr, http.MethodGet, "/api/v1/security/findings", ""); code != http.StatusForbidden {
			t.Errorf("findings after revoke = %d, want 403: %s", code, body)
		}
	})

	t.Run("who filled a proxy cache stays with administrators", func(t *testing.T) {
		// Made a proxy before the server first looks it up.
		ids["mirror"] = s.seed("mirror", system)
		// The scan of a cached file is keyed by its cache entry.
		_, err := s.pg.GetDB().ExecContext(ctx, `WITH repo AS (
			UPDATE repositories SET repo_type = 'proxy' WHERE name = 'mirror' RETURNING id
		), entry AS (
			INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, expires_at, filled_at, filled_actor_type, filled_by, filled_ip)
			SELECT id, 'mirror-marker', 'blob', now() + interval '1 hour', now(), 'user', 'someone', '192.0.2.1' FROM repo
			RETURNING id, repository_id
		)
		UPDATE artifact_refs SET artifact_path = entry.id::text FROM entry
		WHERE artifact_refs.repository_id = entry.repository_id`)
		s.must(err)
		s.target(admin, "sr-mirror", "mirror", reader, "security_read")

		path := expand("mirror", "vuln/scans/{vuln}")
		for token, want := range map[string]bool{admin: true, sr: false} {
			code, body := s.do(token, http.MethodGet, path, "")
			if code != http.StatusOK || strings.Contains(body, "192.0.2.1") != want {
				t.Errorf("GET %s = %d, origin address wanted %v: %s", path, code, want, body)
			}
		}
	})
}

// checkFindings walks the findings one at a time, so a cursor is used, and
// compares the repositories and totals with what p may see.
func (s *securityServer) checkFindings(p securityPrincipal) {
	s.t.Helper()

	var (
		repos  []string
		cursor string
	)

	for range 20 {
		code, body := s.do(p.token, http.MethodGet, "/api/v1/security/findings?limit=1&cursor="+cursor, "")
		if code != http.StatusOK {
			s.t.Fatalf("findings page = %d %s", code, body)
		}

		var page struct {
			Findings   []struct{ Repository string }
			NextCursor string `json:"next_cursor"`
		}

		s.must(json.Unmarshal([]byte(body), &page))

		for _, f := range page.Findings {
			repos = append(repos, f.Repository)
		}

		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}

	// Each repository holds three findings.
	want := 3 * len(p.findings)
	if len(repos) != want {
		s.t.Errorf("findings = %v, want %d of %v", repos, want, p.findings)
	}

	for _, r := range repos {
		if !slices.Contains(p.findings, r) {
			s.t.Errorf("finding of %s, which %s may not see", r, p.name)
		}
	}

	code, body := s.do(p.token, http.MethodGet, "/api/v1/security/findings/summary", "")

	var summary struct {
		ByType map[string]struct {
			Total int `json:"total"`
		} `json:"by_type"`
		TotalRepositories int `json:"total_repositories"`
	}

	if code != http.StatusOK {
		s.t.Fatalf("summary = %d %s", code, body)
	}

	s.must(json.Unmarshal([]byte(body), &summary))

	if got := summary.ByType["vuln"].Total; got != len(p.findings) {
		s.t.Errorf("vuln total = %d, want %d: %s", got, len(p.findings), body)
	}

	if summary.TotalRepositories > len(p.findings) {
		s.t.Errorf("summary counts repositories out of scope: %s", body)
	}
}

// routeParams matches the path parameters of a route or of a path of the table.
var routeParams = regexp.MustCompile(`\{[a-z]+\}`)
