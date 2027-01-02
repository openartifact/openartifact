// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// seedScanJob inserts an artifact ref and a scan job of the given type and
// returns the job id.
func seedScanJob(t *testing.T, db *sql.DB, repoID, path, scanType, scanner, status string, completedAt time.Time) string {
	t.Helper()

	refID := mustScan[string](t, db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
		VALUES ($1, $2, 'raw') ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path RETURNING id`,
		repoID, path)

	return mustScan[string](t, db, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $5) RETURNING id`, refID, scanType, scanner, status, completedAt)
}

func seedVulnResult(t *testing.T, db *sql.DB, jobID, vulns string, crit, high, medium, low int, quarantined bool) string {
	t.Helper()

	return mustScan[string](
		t,
		db,
		`INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count, medium_count, low_count,
		quarantined, package_name, package_version, ecosystem)
		VALUES ($1, $2::jsonb, $3, $4, $5, $6, $7, $8, '', '', 'npm') RETURNING id`,
		jobID,
		vulns,
		crit+high+medium+low,
		crit,
		high,
		medium,
		low,
		quarantined,
	)
}

// securityFixture is a database with findings of every type in two projects.
type securityFixture struct {
	pg                 *PostgresDB
	db                 *sql.DB
	repoA, repoB       string
	projectA, projectB string
	ids                map[string]string // label -> result id
	now                time.Time
}

func newSecurityFixture(t *testing.T) *securityFixture {
	t.Helper()

	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	f := &securityFixture{pg: pg, db: db, ids: map[string]string{}, now: time.Now().UTC().Truncate(time.Microsecond)}

	f.repoA = seedRepo(t, db, "npm-main", "npm")
	f.repoB = seedRepo(t, db, "pypi-main", "pypi")
	f.projectA = mustScan[string](t, db, `SELECT project_id FROM repositories WHERE id = $1`, f.repoA)
	f.projectB = mustScan[string](t, db, `SELECT project_id FROM repositories WHERE id = $1`, f.repoB)

	done := func(ago time.Duration) time.Time { return f.now.Add(-ago) }

	// repo A: a critical+high vulnerability result, a clean one, a quarantined
	// license, a secret result and an AI quarantine recommendation.
	job := seedScanJob(t, db, f.repoA, "lodash@4.0.0", "vuln", "osv", "completed", done(time.Hour))
	f.ids["lodash"] = seedVulnResult(t, db, job,
		`[{"id":"CVE-8","severity":"HIGH","cvss":7.5},{"id":"CVE-9","severity":"CRITICAL","cvss":9.8}]`, 1, 1, 0, 0, false)

	job = seedScanJob(t, db, f.repoA, "clean@1.0.0", "vuln", "osv", "completed", done(time.Minute))
	f.ids["clean"] = seedVulnResult(t, db, job, `[]`, 0, 0, 0, 0, false)

	job = seedScanJob(t, db, f.repoA, "gpl-lib@1.0.0", "license", "license", "completed", done(2*time.Hour))
	f.ids["license"] = mustScan[string](t, db, `INSERT INTO license_results (scan_job_id, licenses, quarantined)
		VALUES ($1, '{GPL-3.0-only}', true) RETURNING id`, job)

	job = seedScanJob(t, db, f.repoA, "leaky@1.0.0", "secret", "secrets", "completed", done(3*time.Hour))
	f.ids["secret"] = mustScan[string](t, db, `INSERT INTO secret_results (scan_job_id, findings, finding_count)
		VALUES ($1, '[{"type":"aws-key","description":"AWS access key","severity":"high"},{"type":"x","severity":"weird"}]', 2) RETURNING id`, job)

	job = seedScanJob(t, db, f.repoA, "evil@2.0.0", "ai", "ai", "completed", done(4*time.Hour))
	f.ids["ai"] = mustScan[string](
		t,
		db,
		`INSERT INTO ai_results (scan_job_id, summary, security_notes, quarantine_recommended, artifact_name, artifact_version)
		VALUES ($1, 'looks fine', E'Downloads a payload at install time.\nSecond line', true, 'evil', '2.0.0') RETURNING id`,
		job,
	)

	// repo B: a high vulnerability fully resolved by a VEX decision.
	job = seedScanJob(t, db, f.repoB, "requests@2.0", "vuln", "osv", "completed", done(5*time.Hour))
	f.ids["requests"] = seedVulnResult(t, db, job, `[{"id":"CVE-5","severity":"HIGH"}]`, 0, 1, 0, 0, false)
	mustExec(t, db, `INSERT INTO vex_statements (repository_id, artifact_id, vuln_id, status, justification)
		VALUES ($1, 'requests@2.0', 'cve-5', 'not_affected', 'component_not_present')`, f.repoB)

	// a failed scan and a repository nobody scanned
	seedScanJob(t, db, f.repoB, "broken@1", "vuln", "osv", "failed", done(time.Hour))
	seedRepo(t, db, "raw-unscanned", "raw")
	mustExec(t, db, `INSERT INTO repo_stats (repository_id, package_count) SELECT id, 1 FROM repositories`)

	return f
}

func findingIDs(page *models.FindingPage) []string {
	ids := make([]string, 0, len(page.Findings))
	for _, f := range page.Findings {
		ids = append(ids, f.ID)
	}

	return ids
}

func listAll(t *testing.T, f *securityFixture, p models.FindingListParams) *models.FindingPage {
	t.Helper()

	if p.Types == nil {
		p.Types = models.FindingTypes()
	}

	if p.Limit == 0 {
		p.Limit = 50
	}

	if !p.Scope.All && p.Scope.ProjectIDs == nil {
		p.Scope.All = true
	}

	page, err := f.pg.ListSecurityFindings(context.Background(), p)
	if err != nil {
		t.Fatalf("ListSecurityFindings: %v", err)
	}

	return page
}

func TestSecurityFindings_ListOrderAndContent(t *testing.T) {
	f := newSecurityFixture(t)
	page := listAll(t, f, models.FindingListParams{})

	// critical vuln, high secret, high AI, high license (quarantined) and the suppressed
	// high vuln: severity rank DESC, then newest scan.
	want := []string{f.ids["lodash"], f.ids["license"], f.ids["secret"], f.ids["ai"], f.ids["requests"]}
	if got := findingIDs(page); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	if page.Next != nil {
		t.Fatalf("Next = %+v, want nil on the last page", page.Next)
	}

	byID := map[string]*models.Finding{}
	for _, fd := range page.Findings {
		byID[fd.ID] = fd
	}

	checkFindingDetails(t, f, byID)
}

func TestSecurityFindings_DockerImageUsesTaggedName(t *testing.T) {
	f := newSecurityFixture(t)
	repoID := seedRepo(t, f.db, "docker-main", "docker")
	digest := "sha256:" + strings.Repeat("a", 64)
	refID := mustScan[string](t, f.db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
		VALUES ($1, $2, 'docker') RETURNING id`, repoID, digest)
	jobID := mustScan[string](t, f.db, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at, created_at)
		VALUES ($1, 'vuln', 'osv', 'completed', now(), now()) RETURNING id`, refID)
	resultID := mustScan[string](t, f.db, `INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count,
		high_count, medium_count, low_count, package_name, package_version, ecosystem)
		VALUES ($1, '[{"id":"GHSA-1234","severity":"CRITICAL"}]', 1, 1, 0, 0, 0, $2, '', 'docker') RETURNING id`,
		jobID, digest)
	mustExec(t, f.db, `INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, 'team/api', 'stable', $2)`,
		repoID, digest)

	untaggedDigest := "sha256:" + strings.Repeat("b", 64)
	untaggedRefID := mustScan[string](t, f.db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
		VALUES ($1, $2, 'docker') RETURNING id`, repoID, untaggedDigest)
	untaggedJobID := mustScan[string](
		t,
		f.db,
		`INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at, created_at)
		VALUES ($1, 'vuln', 'osv', 'completed', now(), now()) RETURNING id`,
		untaggedRefID,
	)
	untaggedResultID := mustScan[string](t, f.db, `INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count,
		high_count, medium_count, low_count, package_name, package_version, ecosystem)
		VALUES ($1, '[{"id":"GHSA-5678","severity":"HIGH"}]', 1, 0, 1, 0, 0, $2, '', 'docker') RETURNING id`,
		untaggedJobID, untaggedDigest)

	uuidArtifactID := "00000000-0000-4000-8000-000000000001"
	uuidRefID := mustScan[string](t, f.db, `INSERT INTO artifact_refs (repository_id, artifact_path, format)
		VALUES ($1, $2, 'docker') RETURNING id`, repoID, uuidArtifactID)
	uuidJobID := mustScan[string](t, f.db, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at, created_at)
		VALUES ($1, 'vuln', 'osv', 'completed', now(), now()) RETURNING id`, uuidRefID)
	uuidResultID := mustScan[string](t, f.db, `INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count,
		high_count, medium_count, low_count, package_name, package_version, ecosystem)
		VALUES ($1, '[{"id":"GHSA-UUID","severity":"LOW"}]', 1, 0, 0, 0, 1, $2, '', 'docker') RETURNING id`,
		uuidJobID, uuidArtifactID)
	// The listing id of a tag resolves to the tag's image and name.
	mustExec(t, f.db, `INSERT INTO docker_tags (id, repository_id, image, name, manifest_digest) VALUES ($1, $2, 'team/web', 'v1', $3)`,
		uuidArtifactID, repoID, "sha256:"+strings.Repeat("c", 64))

	// A UUID that names no tag (a purged one) resolves to nothing.
	orphanArtifactID := "00000000-0000-4000-8000-000000000002"
	orphanResultID := seedVulnResult(t, f.db, seedScanJob(t, f.db, repoID, orphanArtifactID, "vuln", "osv", "completed", f.now),
		`[{"id":"GHSA-ORPHAN","severity":"LOW"}]`,
		0, 0, 0, 1, false)
	mustExec(t, f.db, `UPDATE vuln_results SET package_name = $2, ecosystem = 'docker' WHERE id = $1`, orphanResultID, orphanArtifactID)

	page := listAll(t, f, models.FindingListParams{Types: []string{models.FindingVuln}})
	foundTagged, foundUUID := false, false
	for _, finding := range page.Findings {
		switch finding.ID {
		case resultID:
			foundTagged = true
			if finding.PackageName != "docker-main/team/api" || finding.PackageVersion != "stable" || finding.ArtifactID != digest {
				t.Fatalf("Docker finding = %+v, want docker-main/team/api@stable with artifact %s", finding, digest)
			}
		case untaggedResultID:
			t.Fatalf("finding of a digest no tag or manifest has is listed: %+v", finding)
		case uuidResultID:
			foundUUID = true
			if finding.PackageName != "docker-main/team/web" || finding.PackageVersion != "v1" {
				t.Fatalf("Docker UUID finding = %+v, want docker-main/team/web@v1", finding)
			}
		case orphanResultID:
			t.Fatalf("finding of a purged tag id is listed: %+v", finding)
		}
	}

	if !foundTagged || !foundUUID {
		t.Fatalf("findings found: tagged=%t, uuid=%t", foundTagged, foundUUID)
	}
}

// A finding of a digest no live tag points to is shown, and found by the text
// filter, under the image of its live manifest and the digest.
func TestSecurityFindings_UntaggedImageUsesManifestName(t *testing.T) {
	f := newSecurityFixture(t)
	repoID := seedRepo(t, f.db, "docker-main", "docker")
	mustExec(t, f.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('e', 64), 3, repeat('e', 64))`)

	manifest := func(image, digest string) {
		mustExec(t, f.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
			VALUES ($1, $2, $3, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('e', 64)))`,
			repoID, image, digest)
	}
	finding := func(digest string) string {
		id := seedVulnResult(t, f.db, seedScanJob(t, f.db, repoID, digest, "vuln", "osv", "completed", f.now),
			`[{"id":"GHSA-1234","severity":"HIGH"}]`, 0, 1, 0, 0, false)
		mustExec(t, f.db, `UPDATE vuln_results SET package_name = $2, package_version = '', ecosystem = 'docker' WHERE id = $1`, id, digest)

		return id
	}
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	old, current, root, shared, trashed := digest("1"), digest("2"), digest("3"), digest("4"), digest("5")

	manifest("team/api", old)
	manifest("team/api", current)
	manifest("", root)
	manifest("zeta", shared)
	manifest("alpha", shared)
	// One statement, one updated_at: the image name decides.
	mustExec(t, f.db, `UPDATE docker_manifests SET updated_at = now() WHERE digest = $1`, shared)
	manifest("gone", trashed)
	mustExec(t, f.db, `UPDATE docker_manifests SET deleted_at = now() WHERE image = 'gone'`)
	// The tag was pushed again: it has left the old digest.
	mustExec(t, f.db, `INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, 'team/api', 'latest', $2)`,
		repoID, current)

	ids := map[string]string{}
	for _, d := range []string{old, current, root, shared, trashed} {
		ids[finding(d)] = d
	}

	shown := func(q string) map[string]string {
		out := map[string]string{}
		for _, fd := range listAll(t, f, models.FindingListParams{Q: q, Types: []string{models.FindingVuln}}).Findings {
			if d, ok := ids[fd.ID]; ok {
				out[d] = fd.PackageName + "@" + fd.PackageVersion
			}
		}

		return out
	}

	for q, want := range map[string]map[string]string{
		"": {
			old:     "docker-main/team/api@" + old,
			current: "docker-main/team/api@latest",
			root:    "docker-main@" + root,
			shared:  "docker-main/alpha@" + shared,
		},
		"team/api":               {old: "docker-main/team/api@" + old, current: "docker-main/team/api@latest"},
		"docker-main@sha256:333": {root: "docker-main@" + root},
		"alpha@":                 {shared: "docker-main/alpha@" + shared},
		"gone@":                  {},
	} {
		t.Run("q="+q, func(t *testing.T) {
			if got := shown(q); !maps.Equal(got, want) {
				t.Errorf("findings = %v, want %v", got, want)
			}
		})
	}
}

// An image is untagged when no live tag has its digest, neither directly nor
// through a live index that lists it. The list flag, the list filter and the
// summary agree on it.
func TestSecurityFindings_Untagged(t *testing.T) {
	f := newSecurityFixture(t)
	repoID, npmID := seedRepo(t, f.db, "docker-main", "docker"), seedRepo(t, f.db, "npm-digest", "npm")
	mustExec(t, f.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('e', 64), 3, repeat('e', 64))`)

	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	manifest := func(d string, children ...string) {
		id := mustScan[string](t, f.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
			VALUES ($1, 'api', $2, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('e', 64)))
			RETURNING id`, repoID, d)
		for _, c := range children {
			mustExec(t, f.db, `INSERT INTO docker_manifest_refs (manifest_id, repository_id, image, kind, digest)
				VALUES ($1, $2, 'api', 'manifest', $3)`, id, repoID, c)
		}
	}
	tag := func(name, d string) {
		mustExec(
			t,
			f.db,
			`INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, 'api', $2, $3)`,
			repoID,
			name,
			d,
		)
	}

	names := map[string]string{}
	scan := func(name, repo, d string) {
		id := seedVulnResult(t, f.db, seedScanJob(t, f.db, repo, d, "vuln", "osv", "completed", f.now),
			`[{"id":"GHSA-1234","severity":"HIGH"}]`, 0, 1, 0, 0, false)
		mustExec(t, f.db, `UPDATE vuln_results SET package_name = $2, package_version = '' WHERE id = $1`, id, d)
		names[id] = name
	}

	for name, d := range map[string]string{
		"tagged": digest("1"), "moved": digest("2"), "tag trashed": digest("3"),
		"platform": digest("4"), "old platform": digest("5"), "shared platform": digest("6"), "platform of a trashed index": digest("7"),
	} {
		manifest(d)
		scan(name, repoID, d)
	}
	// Not a docker repository: a digest-like path is no image.
	scan("npm", npmID, digest("9"))

	manifest(digest("a"), digest("4"), digest("6"))
	manifest(digest("b"), digest("5"), digest("6"))
	manifest(digest("c"), digest("7"))
	tag("1.0", digest("1"))
	tag("old", digest("3"))
	mustExec(t, f.db, `UPDATE docker_tags SET deleted_at = now() WHERE name = 'old'`)
	tag("multi", digest("a"))
	tag("gone", digest("c"))
	mustExec(t, f.db, `UPDATE docker_manifests SET deleted_at = now() WHERE digest = $1`, digest("c"))

	untagged := []string{"moved", "old platform", "platform of a trashed index", "tag trashed"}
	tagged := []string{"npm", "platform", "shared platform", "tagged"}
	yes, no := true, false

	for _, tc := range []struct {
		name   string
		filter *bool
		want   []string
	}{
		{"any", nil, slices.Sorted(slices.Values(slices.Concat(untagged, tagged)))},
		{"untagged only", &yes, untagged},
		{"tagged only", &no, tagged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := models.FindingFilter{Scope: models.FindingScope{All: true}, Untagged: tc.filter}
			for _, repo := range []string{"docker-main", "npm-digest"} {
				filter.Repo = repo

				var got, want []string

				for _, fd := range listAll(t, f, models.FindingListParams{FindingFilter: filter}).Findings {
					got = append(got, names[fd.ID])
					if flagged := slices.Contains(untagged, names[fd.ID]); fd.Untagged != flagged {
						t.Errorf("%s: Untagged = %t, want %t", names[fd.ID], fd.Untagged, flagged)
					}
				}

				slices.Sort(got)

				for _, n := range tc.want {
					if (n == "npm") == (repo == "npm-digest") {
						want = append(want, n)
					}
				}

				if !slices.Equal(got, want) {
					t.Errorf("%s: findings = %v, want %v", repo, got, want)
				}

				s, err := f.pg.SecurityFindingsSummary(context.Background(), filter)
				if err != nil {
					t.Fatalf("summary: %v", err)
				}

				wantUntagged := len(untagged)
				if repo == "npm-digest" {
					wantUntagged = 0
				}

				if v := s.ByType["vuln"]; v.Total != len(want) || v.High != len(want) || v.Untagged != wantUntagged {
					t.Errorf("%s: summary = %+v, want total %d, untagged %d", repo, v, len(want), wantUntagged)
				}
			}
		})
	}
}

// The text filter matches the image name and tag a finding is shown with, and
// only those: not a deleted tag, nor a tag of the same digest elsewhere.
func TestSecurityFindings_SearchMatchesTheImageTag(t *testing.T) {
	f := newSecurityFixture(t)
	repoID, otherID := seedRepo(t, f.db, "docker-main", "docker"), seedRepo(t, f.db, "docker-other", "docker")

	image := func(repo, digest string) string {
		id := seedVulnResult(t, f.db, seedScanJob(t, f.db, repo, digest, "vuln", "osv", "completed", f.now),
			`[{"id":"GHSA-1234","severity":"HIGH"}]`, 0, 1, 0, 0, false)
		mustExec(t, f.db, `UPDATE vuln_results SET package_name = $2, package_version = '', ecosystem = 'docker' WHERE id = $1`, id, digest)

		return id
	}
	tag := func(repo, image, name, digest string) {
		mustExec(t, f.db, `INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, $2, $3, $4)`,
			repo, image, name, digest)
	}

	digest, second := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	api, web, other := image(repoID, digest), image(repoID, second), image(otherID, digest)

	tag(repoID, "team/api", "stable", digest)
	tag(repoID, "team/web", "v1", second)
	tag(repoID, "team/web", "retired", second)
	mustExec(t, f.db, `UPDATE docker_tags SET deleted_at = now() WHERE name = 'retired'`)
	tag(otherID, "", "edge", digest)

	for q, want := range map[string][]string{
		"team/api":                    {api},
		"STABLE":                      {api},
		"docker-main/team/api@stable": {api},
		"api@sta":                     {api},
		"team/web@v1":                 {web},
		"retired":                     nil,
		"docker-other@edge":           {other},
		"team/%":                      nil,
	} {
		t.Run(q, func(t *testing.T) {
			// Pages of one: the filter has to apply before the page is cut.
			var got []string
			for _, fd := range listAll(t, f, models.FindingListParams{Q: q, Types: []string{models.FindingVuln}, Limit: 1}).Findings {
				got = append(got, fd.ID)
			}

			if !slices.Equal(got, want) {
				t.Fatalf("q %q = %v, want %v", q, got, want)
			}
		})
	}
}

func checkFindingDetails(t *testing.T, f *securityFixture, byID map[string]*models.Finding) {
	t.Helper()

	lodash := byID[f.ids["lodash"]]
	if lodash.Type != "vuln" || lodash.Repository != "npm-main" || lodash.Format != "npm" ||
		lodash.PackageName != "lodash" || lodash.PackageVersion != "4.0.0" || lodash.Severity() != "critical" ||
		lodash.Critical != 1 || lodash.High != 1 || lodash.Status != "open" || lodash.Title != "CVE-9" || lodash.Scanner != "osv" {
		t.Fatalf("lodash finding = %+v", lodash)
	}

	checkOtherFindingDetails(t, f, byID)
}

func checkOtherFindingDetails(t *testing.T, f *securityFixture, byID map[string]*models.Finding) {
	t.Helper()

	if lic := byID[f.ids["license"]]; lic.Status != "quarantined" || !lic.Quarantined || lic.Title != "GPL-3.0-only" ||
		lic.Severity() != "high" {
		t.Fatalf("license finding = %+v", lic)
	}

	// the "weird" severity counts as low
	if sec := byID[f.ids["secret"]]; sec.High != 1 || sec.Low != 1 || sec.Title != "AWS access key" {
		t.Fatalf("secret finding = %+v", sec)
	}

	if ai := byID[f.ids["ai"]]; ai.Title != "Downloads a payload at install time." || ai.PackageName != "evil" ||
		ai.PackageVersion != "2.0.0" {
		t.Fatalf("ai finding = %+v", ai)
	}

	if req := byID[f.ids["requests"]]; req.Status != "suppressed" || req.VEXStatus != models.VEXNotAffected {
		t.Fatalf("requests finding = %+v", req)
	}
}

func TestSecurityFindings_Filters(t *testing.T) {
	f := newSecurityFixture(t)

	cases := []struct {
		name string
		p    models.FindingListParams
		want []string
	}{
		{"type vuln", models.FindingListParams{Types: []string{"vuln"}}, []string{"lodash", "requests"}},
		{"types license+ai", models.FindingListParams{Types: []string{"license", "ai"}}, []string{"license", "ai"}},
		{"severity critical", models.FindingListParams{Severity: "critical"}, []string{"lodash"}},
		{"severity high is exact", models.FindingListParams{Severity: "high"}, []string{"license", "secret", "ai", "requests"}},
		{"status suppressed", models.FindingListParams{Status: "suppressed"}, []string{"requests"}},
		{"status quarantined", models.FindingListParams{Status: "quarantined"}, []string{"license"}},
		{"status open", models.FindingListParams{Status: "open"}, []string{"lodash", "secret", "ai"}},
		{"repo", models.FindingListParams{Repo: "pypi-main"}, []string{"requests"}},
		{"project", models.FindingListParams{Project: "p-pypi-main"}, []string{"requests"}},
		{"q package", models.FindingListParams{Q: "LODASH@4"}, []string{"lodash"}},
		{"q repository", models.FindingListParams{Q: "pypi"}, []string{"requests"}},
		{"q wildcard is literal", models.FindingListParams{Q: "%"}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var want []string
			for _, l := range tc.want {
				want = append(want, f.ids[l])
			}

			got := findingIDs(listAll(t, f, tc.p))
			if len(got) == 0 && len(want) == 0 {
				return
			}

			// the order is the contract's; filters only remove rows
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestSecurityFindings_Scope(t *testing.T) {
	f := newSecurityFixture(t)

	got := findingIDs(listAll(t, f, models.FindingListParams{Scope: models.FindingScope{ProjectIDs: []string{f.projectB}}}))
	if !slices.Equal(got, []string{f.ids["requests"]}) {
		t.Fatalf("project B scope = %v", got)
	}

	empty := listAll(t, f, models.FindingListParams{Scope: models.FindingScope{ProjectIDs: []string{}}})
	if len(empty.Findings) != 0 {
		t.Fatalf("an empty scope must see nothing, got %v", findingIDs(empty))
	}

	// a repo filter outside the scope matches nothing
	out := listAll(t, f, models.FindingListParams{Scope: models.FindingScope{ProjectIDs: []string{f.projectA}}, Repo: "pypi-main"})
	if len(out.Findings) != 0 {
		t.Fatalf("repo outside the scope = %v", findingIDs(out))
	}
}

func TestSecurityFindings_KeysetPaging(t *testing.T) {
	f := newSecurityFixture(t)
	all := findingIDs(listAll(t, f, models.FindingListParams{}))

	var got []string

	var after *models.FindingCursor

	for range 10 {
		page := listAll(t, f, models.FindingListParams{Limit: 2, After: after})
		got = append(got, findingIDs(page)...)

		if page.Next == nil {
			break
		}

		after = page.Next
	}

	if !slices.Equal(got, all) {
		t.Fatalf("paged = %v, all = %v", got, all)
	}
}

func TestSecurityFindings_InvalidFilter(t *testing.T) {
	f := newSecurityFixture(t)

	for _, p := range []models.FindingListParams{
		{Types: []string{"nope"}, Limit: 5},
		{Types: models.FindingTypes(), Severity: "urgent", Limit: 5},
		{Types: models.FindingTypes(), Status: "gone", Limit: 5},
		{Types: models.FindingTypes(), Limit: 0},
	} {
		if _, err := f.pg.ListSecurityFindings(context.Background(), p); !errors.Is(err, ErrInvalidFindingFilter) {
			t.Fatalf("%+v: err = %v, want ErrInvalidFindingFilter", p, err)
		}
	}
}

func TestSecurityFindings_Summary(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()

	s, err := f.pg.SecurityFindingsSummary(ctx, models.FindingFilter{Scope: models.FindingScope{All: true}})
	if err != nil {
		t.Fatalf("summary: %v", err)
	}

	if v := s.ByType["vuln"]; v.Total != 2 || v.Critical != 1 || v.High != 1 {
		t.Fatalf("vuln = %+v", v)
	}

	if l := s.ByType["license"]; l.Total != 1 || l.High != 1 || l.Quarantined != 1 {
		t.Fatalf("license = %+v", l)
	}

	if a := s.ByType["ai"]; a.Total != 1 || a.High != 1 || a.Quarantined != 0 {
		t.Fatalf("ai = %+v", a)
	}

	// two scanned repositories of three (a failed scan does not count)
	if s.TotalRepositories != 3 || s.ScannedRepositories != 2 {
		t.Fatalf("coverage = %d/%d", s.ScannedRepositories, s.TotalRepositories)
	}

	if s.LastScanAt == nil || !s.LastScanAt.Equal(f.now.Add(-time.Minute)) {
		t.Fatalf("LastScanAt = %v", s.LastScanAt)
	}

	scoped, err := f.pg.SecurityFindingsSummary(ctx, models.FindingFilter{Scope: models.FindingScope{ProjectIDs: []string{f.projectB}}})
	if err != nil {
		t.Fatalf("scoped summary: %v", err)
	}

	if scoped.ByType["vuln"].Total != 1 || scoped.ByType["license"].Total != 0 || scoped.TotalRepositories != 1 {
		t.Fatalf("scoped = %+v", scoped)
	}
}

// An empty repository cannot be scanned, so it is not counted; one that holds an
// artifact no scan was requested for (no artifact_refs row) is.
func TestSecurityCoverage_EmptyRepositories(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()

	coverage := func(wantScanned, wantTotal int) {
		t.Helper()
		reconcileRepoStats(t, pg)

		s, err := pg.SecurityFindingsSummary(ctx, models.FindingFilter{Scope: models.FindingScope{All: true}})
		if err != nil {
			t.Fatalf("summary: %v", err)
		}

		st, err := pg.SecurityHealthStats(ctx)
		if err != nil {
			t.Fatalf("health stats: %v", err)
		}

		if s.ScannedRepositories != wantScanned || s.TotalRepositories != wantTotal || st.UnscannedRepositories != wantTotal-wantScanned {
			t.Fatalf("coverage = %d/%d, unscanned = %d, want %d/%d",
				s.ScannedRepositories, s.TotalRepositories, st.UnscannedRepositories, wantScanned, wantTotal)
		}
	}

	repo := seedRepo(t, pg.GetDB(), "npm-main", "npm")
	seedRepo(t, pg.GetDB(), "raw-empty", "raw")
	coverage(0, 0)

	file := seedPackageFile(t, pg, packageSeed{repo: repo, format: "npm", name: "lodash", version: "4.0.0", filename: "lodash-4.0.0.tgz"})
	coverage(0, 1)

	seedScanJob(t, pg.GetDB(), repo, file, "vuln", "osv", "completed", time.Now())
	coverage(1, 1)
}

func TestSecurityHealthStats(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()

	seedScanJob(t, f.db, f.repoB, "queued@1", "vuln", "osv", "pending", f.now)
	// a failure older than 24 hours (an update trigger would reset updated_at, so insert it)
	refID := mustScan[string](
		t,
		f.db,
		`INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, 'old-fail@1', 'raw') RETURNING id`,
		f.repoB,
	)
	mustExec(t, f.db, `INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, updated_at)
		VALUES ($1, 'vuln', 'osv', 'failed', now() - interval '2 days')`, refID)

	st, err := f.pg.SecurityHealthStats(ctx)
	if err != nil {
		t.Fatalf("health stats: %v", err)
	}

	if st.ScansPending != 1 || st.ScansFailed24h != 1 || st.UnscannedRepositories != 1 || st.LastScanAt == nil {
		t.Fatalf("stats = %+v", st)
	}

	last, err := f.pg.LatestFinishedDependencyTrackPush(ctx)
	if err != nil || last != nil {
		t.Fatalf("no push yet: %v, %v", last, err)
	}

	mustExec(
		t,
		f.db,
		`INSERT INTO dependency_track_pushes (repository_id, artifact_id, state) VALUES ($1, 'a@1', 'done'), ($1, 'b@1', 'running')`,
		f.repoA,
	)

	last, err = f.pg.LatestFinishedDependencyTrackPush(ctx)
	if err != nil || last == nil || !last.OK || last.At.IsZero() {
		t.Fatalf("latest push = %+v, %v", last, err)
	}
}

func TestRepoSecuritySummary(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()

	s, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "", "", nil)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}

	if s.VulnCritical != 1 || s.VulnHigh != 1 || s.LicenseViolations != 1 || s.SecretCount != 2 ||
		s.AIQuarantineRecommended != 1 || s.Quarantined != 1 || s.ScannedAt == nil || !s.ScannedAt.Equal(f.now.Add(-time.Minute)) {
		t.Fatalf("repo A = %+v", s)
	}

	pkg, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "lodash", "4.0.0", nil)
	if err != nil {
		t.Fatalf("package summary: %v", err)
	}

	if pkg.VulnCritical != 1 || pkg.LicenseViolations != 0 || pkg.SecretCount != 0 || pkg.Quarantined != 0 {
		t.Fatalf("lodash = %+v", pkg)
	}

	none, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "lodash", "9.9.9", nil)
	if err != nil {
		t.Fatalf("unknown version: %v", err)
	}

	if none.ScannedAt != nil || none.VulnCritical != 0 {
		t.Fatalf("unknown version = %+v", none)
	}
}

// A docker image is scanned from its SBOM under its manifest digest, not under
// a package and version: the summary of a version counts the digests it is given.
func TestRepoSecuritySummary_ImageDigests(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()

	digest := "sha256:" + strings.Repeat("ab", 32)
	job := seedScanJob(t, f.db, f.repoA, digest, "vuln", "osv,trivy", "completed", f.now.Add(-30*time.Second))
	seedVulnResult(t, f.db, job, `[{"id":"CVE-1","severity":"HIGH"},{"id":"CVE-2","severity":"HIGH"}]`, 0, 2, 0, 0, false)

	without, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "app/web", "1.0", nil)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}

	if without.VulnHigh != 0 || without.ScannedAt != nil {
		t.Fatalf("without digests = %+v, want nothing", without)
	}

	with, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "app/web", "1.0", []string{digest})
	if err != nil {
		t.Fatalf("summary with digest: %v", err)
	}

	if with.VulnHigh != 2 || with.ScannedAt == nil || !with.ScannedAt.Equal(f.now.Add(-30*time.Second)) {
		t.Fatalf("with digest = %+v", with)
	}

	// The package's own results are still counted next to the image's.
	both, err := f.pg.RepoSecuritySummary(ctx, f.repoA, "lodash", "4.0.0", []string{digest})
	if err != nil {
		t.Fatalf("summary of both: %v", err)
	}

	if both.VulnCritical != 1 || both.VulnHigh != 3 {
		t.Fatalf("lodash + image = %+v", both)
	}

	// A digest of another repository counts nothing here.
	other, err := f.pg.RepoSecuritySummary(ctx, f.repoB, "app/web", "1.0", []string{digest})
	if err != nil || other.VulnHigh != 0 {
		t.Fatalf("other repository = %+v, %v", other, err)
	}
}

// A proxy lists a cached file by its path and without a version, while a scan of
// it records the package's own name and version, or only the row id. Both
// findings carry the path, and the summary of the listed file counts both.
func TestSecurityFindings_ProxyFileCarriesItsPath(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	repo := seedRepo(t, f.db, "debian-proxy", "deb")
	other := seedRepo(t, f.db, "debian-other", "deb")

	const path = "pool/main/c/curl/curl_7.88.1-10+deb12u5_amd64.deb"

	cached := mustScan[string](t, f.db, `INSERT INTO proxy_cache_entries (repository_id, cache_key, status_code, expires_at)
		VALUES ($1, $2, 200, now()) RETURNING id`, repo, path)

	vulnID := seedVulnResult(t, f.db, seedScanJob(t, f.db, repo, cached, "vuln", "osv", "completed", f.now),
		`[{"id":"CVE-1","severity":"HIGH"}]`, 0, 1, 0, 0, false)
	mustExec(t, f.db, `UPDATE vuln_results SET package_name = 'curl', package_version = '7.88.1-10+deb12u5' WHERE id = $1`, vulnID)

	secretID := mustScan[string](t, f.db, `INSERT INTO secret_results (scan_job_id, findings, finding_count)
		VALUES ($1, '[{"type":"aws-key","severity":"high"}]', 1) RETURNING id`,
		seedScanJob(t, f.db, repo, cached, "secret", "secrets", "completed", f.now))

	want := map[string][3]string{
		vulnID:   {"curl", "7.88.1-10+deb12u5", path},
		secretID: {path, "", path},
	}

	for _, fd := range listAll(t, f, models.FindingListParams{}).Findings {
		w, ok := want[fd.ID]
		if !ok {
			if fd.Path != "" {
				t.Errorf("finding %s of no cached file has path %q", fd.ID, fd.Path)
			}

			continue
		}

		if got := [3]string{fd.PackageName, fd.PackageVersion, fd.Path}; got != w {
			t.Errorf("finding = %q, want %q", got, w)
		}

		delete(want, fd.ID)
	}

	if len(want) != 0 {
		t.Errorf("findings not listed: %v", want)
	}

	s, err := f.pg.RepoSecuritySummary(ctx, repo, path, "", nil)
	if err != nil || s.VulnHigh != 1 || s.SecretCount != 1 || s.ScannedAt == nil {
		t.Errorf("summary of the cached file = %+v, %v", s, err)
	}

	s, err = f.pg.RepoSecuritySummary(ctx, other, path, "", nil)
	if err != nil || s.VulnHigh != 0 || s.SecretCount != 0 {
		t.Errorf("summary of another repository = %+v, %v", s, err)
	}
}

// A scan started from a package page records the package row id as artifact_id:
// the finding must carry the package's name and version, never the id.
func TestSecurityFindings_ResolvesPackageRowIDs(t *testing.T) {
	f := newSecurityFixture(t)

	blob := mustScan[string](t, f.db,
		`INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('b', 64), 3, repeat('b', 64)) RETURNING id`)
	pkgID := mustScan[string](t, f.db, `INSERT INTO packages (repository_id, format, name, name_key)
		VALUES ($1, 'pypi', 'data-pipeline', 'data-pipeline') RETURNING id`, f.repoB)
	verID := mustScan[string](t, f.db, `INSERT INTO package_versions (package_id, repository_id, version, version_key)
		VALUES ($1, $2, '2.3.1', '2.3.1') RETURNING id`, pkgID, f.repoB)
	pkg := mustScan[string](t, f.db,
		`INSERT INTO package_files (version_id, repository_id, path, filename, blob_id)
		 VALUES ($1, $2, 'data-pipeline/2.3.1/data_pipeline-2.3.1.tar.gz', 'data_pipeline-2.3.1.tar.gz', $3) RETURNING id`, verID, f.repoB, blob)
	purged := "00000000-0000-4000-8000-000000000001"

	job := seedScanJob(t, f.db, f.repoB, pkg, "license", "license", "completed", f.now)
	lic := mustScan[string](t, f.db, `INSERT INTO license_results (scan_job_id, licenses, quarantined)
		VALUES ($1, '{AGPL-3.0-only}', true) RETURNING id`, job)
	job = seedScanJob(t, f.db, f.repoB, purged, "secret", "secrets", "completed", f.now)
	gone := mustScan[string](t, f.db, `INSERT INTO secret_results (scan_job_id, findings, finding_count)
		VALUES ($1, '[{"type":"aws-key","severity":"high"}]', 1) RETURNING id`, job)

	byID := map[string]*models.Finding{}
	for _, fd := range listAll(t, f, models.FindingListParams{}).Findings {
		byID[fd.ID] = fd
	}

	if got := byID[lic]; got == nil || got.PackageName != "data-pipeline" || got.PackageVersion != "2.3.1" || got.ArtifactID != pkg {
		t.Fatalf("license finding of a package row id = %+v, want data-pipeline@2.3.1", got)
	}

	if got := byID[gone]; got != nil {
		t.Fatalf("finding of a purged package is listed: %+v", got)
	}

	// name@version artifact ids keep working untouched
	if got := byID[f.ids["lodash"]]; got.PackageName != "lodash" {
		t.Fatalf("lodash = %+v", got)
	}

	// the text filter matches the resolved name and version of those findings
	for q, want := range map[string]bool{"data-pipe": true, "DATA-PIPELINE@2.3": true, "2.3.1": true, "left-pad": false} {
		got := false

		for _, fd := range listAll(t, f, models.FindingListParams{Q: q}).Findings {
			got = got || fd.ID == lic
		}

		if got != want {
			t.Errorf("q=%q finds the license finding of data-pipeline@2.3.1 = %v, want %v", q, got, want)
		}
	}
}

// Only a canonical UUID can be a row id. PostgreSQL refuses the URN form, which
// must not fail the list: such a finding keeps the name its scan recorded.
func TestSecurityFindings_ArtifactIDInURNForm(t *testing.T) {
	f := newSecurityFixture(t)

	const urn = "urn:uuid:00000000-0000-4000-8000-000000000002"

	named := seedVulnResult(t, f.db, seedScanJob(t, f.db, f.repoA, urn, "vuln", "osv", "completed", f.now),
		`[{"id":"CVE-1","severity":"HIGH"}]`, 0, 1, 0, 0, false)
	mustExec(t, f.db, `UPDATE vuln_results SET package_name = 'left-pad', package_version = '1.3.0' WHERE id = $1`, named)

	unnamed := mustScan[string](t, f.db, `INSERT INTO secret_results (scan_job_id, findings, finding_count)
		VALUES ($1, '[{"type":"aws-key","severity":"high"}]', 1) RETURNING id`,
		seedScanJob(t, f.db, f.repoA, urn, "secret", "secrets", "completed", f.now))

	got := map[string][3]string{}
	for _, fd := range listAll(t, f, models.FindingListParams{}).Findings {
		got[fd.ID] = [3]string{fd.PackageName, fd.PackageVersion, fd.Path}
	}

	for id, want := range map[string][3]string{named: {"left-pad", "1.3.0", ""}, unnamed: {urn, "", ""}} {
		if got[id] != want {
			t.Errorf("finding = %q, want %q", got[id], want)
		}
	}
}

func repoHighCount(t *testing.T, f *securityFixture, repoID string) int64 {
	t.Helper()

	rows, err := f.pg.q.RepoSecurityCounts(context.Background(), []string{repoID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("counts: %v %v", rows, err)
	}

	return rows[0].High
}

func summaryHighCount(t *testing.T, f *securityFixture, repo string) int {
	t.Helper()

	s, err := f.pg.SecurityFindingsSummary(context.Background(), models.FindingFilter{Scope: models.FindingScope{All: true}, Repo: repo})
	if err != nil {
		t.Fatalf("summary: %v", err)
	}

	return s.ByType[models.FindingVuln].High
}

// A finding of an artifact clients can no longer fetch is not an open finding:
// not in the inbox, its summary or the repository counts. Trash hides it until
// the artifact is restored; the scan rows stay either way.
func TestSecurityFindings_HideGoneArtifacts(t *testing.T) {
	f := newSecurityFixture(t)
	repo := seedRepo(t, f.db, "docker-gone", "docker")
	blob := mustScan[string](t, f.db,
		`INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('c', 64), 3, repeat('c', 64)) RETURNING id`)
	pkgID := mustScan[string](t, f.db, `INSERT INTO packages (repository_id, format, name, name_key)
		VALUES ($1, 'pypi', 'trashme', 'trashme') RETURNING id`, f.repoB)
	verID := mustScan[string](t, f.db, `INSERT INTO package_versions (package_id, repository_id, version, version_key)
		VALUES ($1, $2, '1.0', '1.0') RETURNING id`, pkgID, f.repoB)
	file := mustScan[string](t, f.db, `INSERT INTO package_files (version_id, repository_id, path, filename, blob_id)
		VALUES ($1, $2, 'trashme/1.0/trashme-1.0.tar.gz', 'trashme-1.0.tar.gz', $3) RETURNING id`, verID, f.repoB, blob)

	trashed := seedVulnResult(t, f.db, seedScanJob(t, f.db, f.repoB, file, "vuln", "osv", "completed", f.now),
		`[{"id":"CVE-T","severity":"HIGH"}]`, 0, 1, 0, 0, false)
	purged := seedVulnResult(
		t,
		f.db,
		seedScanJob(t, f.db, f.repoB, "00000000-0000-4000-8000-0000000000aa", "vuln", "osv", "completed", f.now),
		`[{"id":"CVE-P","severity":"HIGH"}]`,
		0,
		1,
		0,
		0,
		false,
	)

	liveDigest, goneDigest, manifestOnly := "sha256:"+strings.Repeat(
		"1",
		64,
	), "sha256:"+strings.Repeat(
		"2",
		64,
	), "sha256:"+strings.Repeat(
		"3",
		64,
	)
	mustExec(
		t,
		f.db,
		`INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, 'app', 'v1', $2)`,
		repo,
		liveDigest,
	)

	image := func(digest string) string {
		return seedVulnResult(t, f.db, seedScanJob(t, f.db, repo, digest, "vuln", "osv", "completed", f.now),
			`[{"id":"CVE-I","severity":"HIGH"}]`, 0, 1, 0, 0, false)
	}
	live, gone := image(liveDigest), image(goneDigest)

	mustExec(t, f.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('d', 64), 3, repeat('d', 64))`)
	mustExec(t, f.db, `INSERT INTO docker_manifests (repository_id, digest, media_type, blob_id)
		VALUES ($1, $2, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('d', 64)))`, repo, manifestOnly)
	byManifest := image(manifestOnly)

	listed := func() map[string]bool {
		out := map[string]bool{}
		for _, fd := range listAll(t, f, models.FindingListParams{Types: []string{models.FindingVuln}}).Findings {
			out[fd.ID] = true
		}

		return out
	}
	counts := func(repoID string) int64 { return repoHighCount(t, f, repoID) }
	summaryHigh := func() int { return summaryHighCount(t, f, "pypi-main") }

	got := listed()
	if !got[trashed] || got[purged] || !got[live] || got[gone] || !got[byManifest] {
		t.Fatalf(
			"listed = trashed:%t purged:%t live:%t gone:%t manifest:%t",
			got[trashed],
			got[purged],
			got[live],
			got[gone],
			got[byManifest],
		)
	}

	// requests@2.0 (raw counts ignore VEX) and the live trashme; the purged one is not counted.
	if h, s := counts(f.repoB), summaryHigh(); h != 2 || s != 2 {
		t.Fatalf("pypi-main high: counts %d summary %d, want 2 and 2", h, s)
	}

	if h := counts(repo); h != 2 {
		t.Fatalf("docker high = %d, want 2 (live tag and live manifest)", h)
	}

	mustExec(t, f.db, `UPDATE package_files SET deleted_at = now() WHERE id = $1`, file)

	if got := listed(); got[trashed] {
		t.Fatal("finding of a trashed package is listed")
	}

	if h, s := counts(f.repoB), summaryHigh(); h != 1 || s != 1 {
		t.Fatalf("pypi-main high after trash: counts %d summary %d, want 1 and 1", h, s)
	}

	mustExec(t, f.db, `UPDATE package_files SET deleted_at = NULL WHERE id = $1`, file)

	if got := listed(); !got[trashed] {
		t.Fatal("finding of a restored package is not listed again")
	}

	if h, s := counts(f.repoB), summaryHigh(); h != 2 || s != 2 {
		t.Fatalf("pypi-main after restore: counts %d summary %d, want 2 and 2", h, s)
	}

	// The tag is retired and the manifest garbage-collected: the images go.
	mustExec(t, f.db, `UPDATE docker_tags SET deleted_at = now() WHERE repository_id = $1`, repo)
	mustExec(t, f.db, `DELETE FROM docker_manifests WHERE repository_id = $1`, repo)

	if got := listed(); got[live] || got[byManifest] {
		t.Fatal("image findings without a live tag or manifest are listed")
	}

	if h := counts(repo); h != 0 {
		t.Fatalf("docker high after gc = %d, want 0", h)
	}

	// The scans themselves are kept.
	if n := mustScan[int](t, f.db, `SELECT count(*) FROM vuln_results WHERE id = ANY($1::uuid[])`, "{"+purged+","+gone+"}"); n != 2 {
		t.Fatalf("stored scans = %d, want 2", n)
	}
}

// RepoSecurityCounts has the rule of artifact_ref_is_live written out as joins.
// Both must agree on every kind of artifact path.
func TestRepoSecurityCountsMatchArtifactRefIsLive(t *testing.T) {
	f := newSecurityFixture(t)
	image := seedRepo(t, f.db, "docker-paths", "docker")
	other := seedRepo(t, f.db, "docker-other", "docker")
	hosted := f.repoB
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	blob := mustScan[string](t, f.db,
		`INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('c', 64), 3, repeat('c', 64)) RETURNING id`)
	pkg := mustScan[string](t, f.db,
		`INSERT INTO packages (repository_id, format, name, name_key) VALUES ($1, 'pypi', 'paths', 'paths') RETURNING id`, hosted)
	version := mustScan[string](t, f.db, `INSERT INTO package_versions (package_id, repository_id, version, version_key)
		VALUES ($1, $2, '1.0', '1.0') RETURNING id`, pkg, hosted)
	file := func(name string, deleted bool) string {
		return mustScan[string](t, f.db, `INSERT INTO package_files (version_id, repository_id, path, filename, blob_id, deleted_at)
			VALUES ($1, $2, $3, $3, $4, CASE WHEN $5 THEN now() END) RETURNING id`, version, hosted, name, blob, deleted)
	}
	tag := func(repo, name, d string, deleted bool) string {
		return mustScan[string](t, f.db, `INSERT INTO docker_tags (repository_id, image, name, manifest_digest, deleted_at)
			VALUES ($1, 'app', $2, $3, CASE WHEN $4 THEN now() END) RETURNING id`, repo, name, d, deleted)
	}
	manifest := func(repo, img, d string, deleted bool) {
		mustExec(t, f.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id, deleted_at)
			VALUES ($1, $2, $3, 'application/vnd.oci.image.manifest.v1+json', $4, CASE WHEN $5 THEN now() END)`, repo, img, d, blob, deleted)
	}

	liveFile, trashedFile := file("live.whl", false), file("trashed.whl", true)
	cached := mustScan[string](t, f.db, `INSERT INTO proxy_cache_entries (repository_id, cache_key, status_code, expires_at)
		VALUES ($1, 'cached.whl', 200, now()) RETURNING id`, hosted)
	liveTag, retiredTag := tag(image, "v1", digest("1"), false), tag(image, "v0", digest("2"), true)
	foreignTag := tag(other, "v1", digest("3"), false)

	// A digest with a live tag and two live manifests still counts once.
	manifest(image, "app", digest("1"), false)
	manifest(image, "app2", digest("1"), false)
	manifest(image, "app", digest("4"), false)
	manifest(image, "app", digest("5"), true)

	const goneRow = "00000000-0000-4000-8000-0000000000aa"

	paths := map[string][]string{
		hosted: {
			liveFile, strings.ToUpper(liveFile), trashedFile, cached, liveTag, goneRow, "paths@1.0", "sha256:short",
			digest("1"), digest("9"), digest("A"),
		},
		image: {
			liveTag, retiredTag, foreignTag, liveFile, goneRow, "app:v1", digest("1"), digest("2"), digest("3"), digest("4"),
			digest("5"), digest("9"), digest("A"),
		},
	}

	high := 1

	for _, repo := range []string{hosted, image} {
		for i, path := range paths[repo] {
			// A power of two each, so the sum tells which artifacts were counted.
			job := seedScanJob(t, f.db, repo, path, "vuln", "osv", "completed", f.now.Add(time.Duration(i)*time.Minute))
			seedVulnResult(t, f.db, job, `[]`, 0, high, 0, 0, false)

			high *= 2
		}
	}

	repos := []string{f.repoA, hosted, image, other}

	rows, err := f.pg.q.RepoSecurityCounts(t.Context(), repos)
	if err != nil || len(rows) != len(repos) {
		t.Fatalf("RepoSecurityCounts = %d rows, %v, want %d", len(rows), err, len(repos))
	}

	for _, row := range rows {
		var (
			wantHigh    int64
			wantScanned *time.Time
		)

		if err := f.db.QueryRowContext(t.Context(), `SELECT COALESCE(sum(vr.high_count), 0), max(sj.completed_at) FILTER (WHERE sj.status = 'completed')
			FROM artifact_refs ref JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id AND sj.scan_type IN ('vuln', 'secret', 'license')
			LEFT JOIN vuln_results vr ON vr.scan_job_id = sj.id AND sj.is_latest
			WHERE ref.repository_id = $1 AND artifact_ref_is_live(ref.repository_id, ref.artifact_path)`, row.RepositoryID,
		).
			Scan(&wantHigh, &wantScanned); err != nil {
			t.Fatal(err)
		}

		if row.High != wantHigh {
			t.Errorf("repository %s: high = %b, want %b", row.RepositoryID, row.High, wantHigh)
		}

		if got := row.ScannedAt; (got == nil) != (wantScanned == nil) || got != nil && !got.Equal(*wantScanned) {
			t.Errorf("repository %s: scanned at %v, want %v", row.RepositoryID, got, wantScanned)
		}
	}
}

// seedExploitFindings adds a low-severity result whose vulnerability is in the
// KEV catalog and a medium one with an EPSS score above the threshold, newer
// than the fixture's results.
func seedExploitFindings(t *testing.T, f *securityFixture) {
	t.Helper()

	job := seedScanJob(t, f.db, f.repoA, "kevpkg@1.0.0", "vuln", "osv", "completed", f.now.Add(-30*time.Minute))
	f.ids["kev"] = seedVulnResult(t, f.db, job, `[{"id":"CVE-1","severity":"LOW"}]`, 0, 0, 0, 1, false)
	mustExec(t, f.db, `UPDATE vuln_results SET kev_count = 1, max_epss = 0.02 WHERE id = $1`, f.ids["kev"])

	job = seedScanJob(t, f.db, f.repoA, "epsspkg@1.0.0", "vuln", "osv", "completed", f.now.Add(-20*time.Minute))
	f.ids["epss"] = seedVulnResult(t, f.db, job, `[{"id":"CVE-2","severity":"MEDIUM"}]`, 0, 0, 1, 0, false)
	mustExec(t, f.db, `UPDATE vuln_results SET max_epss = 0.3 WHERE id = $1`, f.ids["epss"])
}

func TestSecurityFindings_PriorityOrder(t *testing.T) {
	f := newSecurityFixture(t)
	seedExploitFindings(t, f)

	const threshold = 0.1

	severity := findingIDs(listAll(t, f, models.FindingListParams{Sort: models.FindingSortSeverity, EPSSThreshold: threshold}))
	if k := slices.Index(severity, f.ids["kev"]); k < slices.Index(severity, f.ids["lodash"]) {
		t.Fatalf("sort=severity must ignore KEV: %v", severity)
	}

	byPriority := listAll(t, f, models.FindingListParams{Sort: models.FindingSortPriority, EPSSThreshold: threshold})
	got := findingIDs(byPriority)

	// KEV first (rank 6, although low), the EPSS row next (rank 5, although
	// medium), then the critical vulnerability and the rest in severity order.
	if len(got) < 4 || got[0] != f.ids["kev"] || got[1] != f.ids["epss"] || got[2] != f.ids["lodash"] {
		t.Fatalf("priority order = %v", got)
	}

	if byPriority.Findings[0].SortRank != 6 || byPriority.Findings[1].SortRank != 5 || byPriority.Findings[2].SortRank != 4 {
		t.Fatalf("sort ranks = %d %d %d", byPriority.Findings[0].SortRank, byPriority.Findings[1].SortRank, byPriority.Findings[2].SortRank)
	}

	if k := byPriority.Findings[0]; k.KEVCount != 1 || k.MaxEPSS == nil || k.SeverityRank != 1 {
		t.Fatalf("kev finding aggregates = %+v", k)
	}

	// the same set as the severity order, nothing lost or duplicated
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(severity))) {
		t.Fatalf("priority %v and severity %v list different findings", got, severity)
	}

	// an EPSS score below the threshold does not lift a row
	low := findingIDs(listAll(t, f, models.FindingListParams{Sort: models.FindingSortPriority, EPSSThreshold: 0.5}))
	if low[1] == f.ids["epss"] {
		t.Fatalf("EPSS 0.3 must not rank above a critical one at threshold 0.5: %v", low)
	}
}

func TestSecurityFindings_PriorityKeysetPaging(t *testing.T) {
	f := newSecurityFixture(t)
	seedExploitFindings(t, f)

	params := models.FindingListParams{Sort: models.FindingSortPriority, EPSSThreshold: 0.1}
	all := findingIDs(listAll(t, f, params))

	for _, limit := range []int{1, 2, 3} {
		var got []string

		p := params
		p.Limit = limit

		for range 20 {
			page := listAll(t, f, p)
			got = append(got, findingIDs(page)...)

			if page.Next == nil {
				break
			}

			if page.Next.Sort != models.FindingSortPriority {
				t.Fatalf("cursor sort = %q", page.Next.Sort)
			}

			p.After = page.Next
		}

		if !slices.Equal(got, all) {
			t.Fatalf("limit %d: paged = %v, all = %v", limit, got, all)
		}
	}
}

func TestSecurityFindings_ExploitFilters(t *testing.T) {
	f := newSecurityFixture(t)
	seedExploitFindings(t, f)

	yes, no := true, false
	epss, big := 0.1, 0.9
	kevRank, epssRank, criticalRank, lowRank := 6, 5, 4, 1

	cases := []struct {
		name string
		p    models.FindingListParams
		want []string
	}{
		{"kev true", models.FindingListParams{KEV: &yes}, []string{"kev"}},
		{
			"kev false drops only the KEV row",
			models.FindingListParams{KEV: &no, Types: []string{"vuln"}},
			[]string{"lodash", "epss", "requests"},
		},
		{"epss_min", models.FindingListParams{EPSSMin: &epss}, []string{"epss"}},
		{"epss_min above every score", models.FindingListParams{EPSSMin: &big}, nil},
		{"priority kev", models.FindingListParams{PriorityRank: &kevRank}, []string{"kev"}},
		{"priority epss", models.FindingListParams{PriorityRank: &epssRank}, []string{"epss"}},
		{"priority critical is exact", models.FindingListParams{PriorityRank: &criticalRank}, []string{"lodash"}},
		{"priority low excludes the KEV row", models.FindingListParams{PriorityRank: &lowRank}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.p.EPSSThreshold = 0.1

			var want []string
			for _, l := range tc.want {
				want = append(want, f.ids[l])
			}

			got := findingIDs(listAll(t, f, tc.p))
			slices.Sort(got)
			slices.Sort(want)

			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}
