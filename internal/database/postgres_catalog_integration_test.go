// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

type catalogFixture struct {
	pg   *PostgresDB
	db   *sql.DB
	repo string
	seed *quotaSeeder
	// ids maps "name@version" to the package file id.
	ids map[string]string
}

// seedNPMVersion stores one npm version with a blob of the given size.
func (f *catalogFixture) seedNPMVersion(t *testing.T, name, version string, size int64, created time.Time) {
	t.Helper()

	f.ids[name+"@"+version] = seedPackageFile(t, f.pg, packageSeed{
		repo: f.repo, format: "npm", name: name, version: version, filename: name + "-" + version + ".tgz",
		blobSeed: fmt.Sprintf("%s/%s/%s", f.repo, name, version), blobSize: size, created: created,
	})
}

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()

	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()

	repo := seedRepo(t, db, "catalog-npm", "npm")

	return &catalogFixture{pg: pg, db: db, repo: repo, seed: &quotaSeeder{tb: t, pg: pg, repo: repo}, ids: map[string]string{}}
}

// seedCatalog stores alpha 1.0.0 and 2.0.0 and beta 1.0.0, the latest alpha
// scanned with 1 critical, 2 high, 3 medium and 4 low findings.
func seedCatalog(t *testing.T) (*catalogFixture, time.Time) {
	t.Helper()

	f := newCatalogFixture(t)
	base := time.Now().UTC().Truncate(time.Microsecond).Add(-24 * time.Hour)

	f.seedNPMVersion(t, "alpha", "1.0.0", 10, base)
	f.seedNPMVersion(t, "alpha", "2.0.0", 20, base.Add(time.Hour))
	f.seedNPMVersion(t, "beta", "1.0.0", 5, base.Add(2*time.Hour))

	job := seedScanJob(t, f.db, f.repo, f.ids["alpha@2.0.0"], "vuln", "grype", "completed", base.Add(3*time.Hour))
	seedVulnResult(t, f.db, job, `[]`, 1, 2, 3, 4, false)

	return f, base
}

func TestCatalogRollupGroupsVersions(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	rows, total, err := f.pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
		RepoID: f.repo, RepoFormat: "npm", SortByName: true, Page: 1, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	if total != 2 || len(rows) != 2 {
		t.Fatalf("total %d rows %d, want 2", total, len(rows))
	}

	a := rows[0]
	if a.Name != "alpha" || a.LatestVersion != "2.0.0" || a.VersionCount != 2 || a.SizeBytes != 20 ||
		!slices.Equal(a.LatestIDs, []string{f.ids["alpha@2.0.0"]}) {
		t.Fatalf("alpha rollup %+v", a)
	}
}

func TestCatalogRollupFlagged(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	rows, total, err := f.pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
		RepoID: f.repo, RepoFormat: "npm", Flagged: true, Page: 1, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	if total != 1 || len(rows) != 1 || rows[0].Name != "alpha" {
		t.Fatalf("flagged rollup total %d rows %+v", total, rows)
	}
}

func TestCatalogRollupPagePastTheEnd(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	rows, total, err := f.pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{RepoID: f.repo, RepoFormat: "npm", Page: 5, Limit: 10})
	if err != nil || len(rows) != 0 || total != 2 {
		t.Fatalf("rows %d total %d err %v", len(rows), total, err)
	}
}

func TestCatalogArtifactSecurity(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	sec, err := f.pg.ArtifactSecurity(ctx, f.repo, []string{f.ids["alpha@2.0.0"], f.ids["alpha@1.0.0"]})
	if err != nil {
		t.Fatal(err)
	}

	got, ok := sec[f.ids["alpha@2.0.0"]]
	if !ok || got.Critical != 1 || got.High != 2 || got.Medium != 3 || got.Low != 4 || got.ScannedAt == nil || got.Quarantined {
		t.Fatalf("scanned row %+v ok=%v", got, ok)
	}

	if _, ok := sec[f.ids["alpha@1.0.0"]]; ok {
		t.Fatal("an unscanned row must have no entry")
	}
}

func TestCatalogArtifactSecurityResolvesDockerTagDigest(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	ctx := context.Background()
	seed := newQuotaSeeder(t, pg, "catalog-docker", "docker")
	repo := seed.repo
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tagID := seed.queryID(`INSERT INTO docker_tags (repository_id, image, name, manifest_digest)
		VALUES ($1, 'openartifact/oa-scanner', '20261214-4', $2) RETURNING id`, repo, digest)

	job := seedScanJob(t, db, repo, digest, "vuln", "trivy", "completed", time.Now().UTC())
	seedVulnResult(t, db, job, `[]`, 0, 1, 0, 0, false)

	security, err := pg.ArtifactSecurity(ctx, repo, []string{tagID})
	if err != nil {
		t.Fatal(err)
	}

	got, ok := security[tagID]
	if !ok || got.High != 1 || got.ScannedAt == nil || got.Quarantined {
		t.Fatalf("docker tag security = %+v, ok=%v; want one high finding and scanned time", got, ok)
	}
}

// A scan of an image can be recorded under its tag and under its digest: the
// newest one gives the counts, but a clean one hides no quarantine of the other.
func TestCatalogArtifactSecurityQuarantineOverTagAndDigest(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	ctx := context.Background()
	seed := newQuotaSeeder(t, pg, "catalog-quarantine", "docker")
	now := time.Now().UTC()

	result := map[string]string{
		"vuln": `INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count, medium_count,
			low_count, quarantined) VALUES ($1, '[]', $2::int, 0, $2::int, 0, 0, $3)`,
		"secret":  `INSERT INTO secret_results (scan_job_id, findings, finding_count, quarantined) VALUES ($1, '[]', $2::int, $3)`,
		"license": `INSERT INTO license_results (scan_job_id, licenses, quarantined) VALUES ($1, array_fill('MIT'::text, ARRAY[$2::int]), $3)`,
	}

	// scan records a scan of path by scanner, created age ago.
	scan := func(path, scanType, scanner string, age time.Duration, findings int, quarantined bool) {
		job := seedScanJob(t, db, seed.repo, path, scanType, scanner, "completed", now.Add(-age))
		seed.exec(`UPDATE scan_jobs SET created_at = $2 WHERE id = $1`, job, now.Add(-age))
		seed.exec(result[scanType], job, findings, quarantined)
	}

	i := 0
	// image tags a new image and returns the id of the tag and the digest.
	image := func() (string, string) {
		i++
		digest := fmt.Sprintf("sha256:%064x", i)

		return seed.queryID(`INSERT INTO docker_tags (repository_id, image, name, manifest_digest)
			VALUES ($1, 'app', $2, $3) RETURNING id`, seed.repo, fmt.Sprintf("v%d", i), digest), digest
	}

	check := func(t *testing.T, tagID string, findings int64, scanType string, quarantined bool) {
		t.Helper()

		security, err := pg.ArtifactSecurity(ctx, seed.repo, []string{tagID})
		if err != nil {
			t.Fatal(err)
		}

		got := security[tagID]
		if got.Quarantined != quarantined || (scanType == "vuln" && got.High != findings) ||
			(scanType == "secret" && got.Secrets != findings) {
			t.Fatalf("security = %+v, want quarantined=%t and %d findings", got, quarantined, findings)
		}
	}

	for scanType := range result {
		t.Run(scanType+" quarantined tag, newer clean digest", func(t *testing.T) {
			tagID, digest := image()
			scan(tagID, scanType, "a", time.Hour, 3, true)
			scan(digest, scanType, "a", 0, 0, false)
			check(t, tagID, 0, scanType, true)
		})
		t.Run(scanType+" quarantined digest, newer clean tag", func(t *testing.T) {
			tagID, digest := image()
			scan(digest, scanType, "a", time.Hour, 3, true)
			scan(tagID, scanType, "a", 0, 0, false)
			check(t, tagID, 0, scanType, true)
		})
		t.Run(scanType+" superseded job of one ref does not count", func(t *testing.T) {
			tagID, digest := image()
			scan(digest, scanType, "a", time.Hour, 3, true)
			scan(digest, scanType, "b", 0, 1, false)
			check(t, tagID, 1, scanType, false)
		})
	}
}

// The flagged filter keeps the images the list shows as flagged, whether their
// scans are recorded under the tag, the digest or both.
func TestCatalogRollupFlaggedImages(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	ctx := context.Background()
	seed := newQuotaSeeder(t, pg, "catalog-flagged", "docker")
	now := time.Now().UTC()

	tags := map[string]string{}
	digests := map[string]string{}

	for i, name := range []string{
		"clean", "digest-high", "digest-low", "tag-high", "tag-high-digest-clean", "tag-quarantined-digest-clean", "unscanned",
		"tag-high-digest-pending", "tag-high-tag-pending",
	} {
		digests[name] = fmt.Sprintf("sha256:%064x", i+1)
		tags[name] = seed.queryID(`INSERT INTO docker_tags (repository_id, image, name, manifest_digest)
			VALUES ($1, $2, 'v1', $3) RETURNING id`, seed.repo, name, digests[name])
	}

	scan := func(path string, age time.Duration, high, low int, quarantined bool) {
		job := seedScanJob(t, db, seed.repo, path, "vuln", "osv", "completed", now.Add(-age))
		seed.exec(`UPDATE scan_jobs SET created_at = $2 WHERE id = $1`, job, now.Add(-age))
		seedVulnResult(t, db, job, `[]`, 0, high, 0, low, quarantined)
	}

	scan(digests["clean"], 0, 0, 0, false)
	scan(digests["digest-high"], 0, 1, 0, false)
	scan(digests["digest-low"], 0, 0, 1, false)
	scan(tags["tag-high"], 0, 1, 0, false)
	scan(tags["tag-high-digest-clean"], time.Hour, 1, 0, false)
	scan(digests["tag-high-digest-clean"], 0, 0, 0, false)
	scan(tags["tag-quarantined-digest-clean"], time.Hour, 0, 0, true)
	scan(digests["tag-quarantined-digest-clean"], 0, 0, 0, false)

	// A newer job without a result yet hides nothing: the list still shows the finding it has, under either key.
	pending := func(path, scanner string) {
		job := seedScanJob(t, db, seed.repo, path, "vuln", scanner, "pending", now)
		seed.exec(`UPDATE scan_jobs SET completed_at = NULL WHERE id = $1`, job)
	}

	scan(tags["tag-high-digest-pending"], time.Hour, 1, 0, false)
	pending(digests["tag-high-digest-pending"], "osv")
	scan(tags["tag-high-tag-pending"], time.Hour, 1, 0, false)
	pending(tags["tag-high-tag-pending"], "grype")

	rows, total, err := pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
		RepoID: seed.repo, RepoFormat: "docker", Flagged: true, SortByName: true, Page: 1, Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range rows {
		got = append(got, strings.TrimPrefix(r.Name, "catalog-flagged/"))
	}

	want := []string{"digest-high", "tag-high", "tag-high-digest-pending", "tag-high-tag-pending", "tag-quarantined-digest-clean"}
	if !slices.Equal(got, want) || total != len(want) {
		t.Fatalf("flagged images = %v (total %d), want %v", got, total, want)
	}

	security, err := pg.ArtifactSecurity(ctx, seed.repo, slices.Collect(maps.Values(tags)))
	if err != nil {
		t.Fatal(err)
	}

	for name, id := range tags {
		sec := security[id]
		if shown := sec.Critical+sec.High+sec.Secrets > 0 || sec.Quarantined; shown != slices.Contains(got, name) {
			t.Errorf("%s: the list shows flagged=%t, the filter %t", name, shown, !shown)
		}
	}
}

func TestCatalogRepositoryStats(t *testing.T) {
	f, base := seedCatalog(t)
	ctx := context.Background()

	reconcileRepoStats(t, f.pg)

	stats, err := f.pg.RepoCatalogStats(ctx, []string{f.repo})
	if err != nil {
		t.Fatal(err)
	}

	s := stats[f.repo]
	if s.Security.Critical != 1 || s.Security.High != 2 || s.Security.ScannedAt == nil || !s.Security.Flagged() {
		t.Fatalf("security %+v", s.Security)
	}

	if s.LastPublishedAt == nil || s.LastPublishedAt.Before(base) {
		t.Fatalf("last published %v", s.LastPublishedAt)
	}

	if s.PackageCount != 2 {
		t.Fatalf("package count %d, want 2", s.PackageCount)
	}
}

func TestCatalogRecentPackages(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	recent, err := f.pg.ListRecentPackages(ctx, []string{f.repo}, 2)
	if err != nil {
		t.Fatal(err)
	}

	if len(recent) != 2 || recent[0].Name != "beta" || recent[1].Name != "alpha" || recent[1].Version != "2.0.0" ||
		recent[0].Repository != "catalog-npm" {
		t.Fatalf("recent %+v", recent)
	}

	if none, err := f.pg.ListRecentPackages(ctx, nil, 5); err != nil || len(none) != 0 {
		t.Fatalf("no repositories: %v %v", none, err)
	}
}

func TestCatalogComponentDetail(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	d, err := f.pg.GetRepoComponentDetail(ctx, f.repo, f.ids["alpha@2.0.0"])
	if err != nil || d == nil || d.Name != "alpha" || d.Version != "2.0.0" || d.Format != "npm" {
		t.Fatalf("detail %+v err %v", d, err)
	}

	other := seedRepo(t, f.db, "catalog-other", "npm")
	if d, err := f.pg.GetRepoComponentDetail(ctx, other, f.ids["alpha@2.0.0"]); err != nil || d != nil {
		t.Fatalf("foreign repository must not resolve the row: %+v %v", d, err)
	}

	if d, err := f.pg.GetRepoComponentDetail(ctx, f.repo, "not-a-uuid"); err != nil || d != nil {
		t.Fatalf("malformed id: %+v %v", d, err)
	}
}

// The hosted branch lists no file of a trashed repository, whichever
// repository ids the caller passes.
func TestCatalogHostedBranchSkipsTrashedRepository(t *testing.T) {
	f, _ := seedCatalog(t)
	ctx := context.Background()

	if _, err := f.db.ExecContext(ctx, `UPDATE repositories SET deleted_at = now() WHERE id = $1::uuid`, f.repo); err != nil {
		t.Fatal(err)
	}

	recent, err := f.pg.ListRecentPackages(ctx, []string{f.repo}, 10)
	if err != nil || len(recent) != 0 {
		t.Fatalf("recent of a trashed repository = %v, err %v; want none", recent, err)
	}

	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 0 || s.LastPublishedAt != nil {
		t.Fatalf("stats of a trashed repository %+v; want none", s)
	}
}
