// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// reconcileRepoStats runs reconcile passes until nothing is left to do and
// returns the repositories recomputed.
func reconcileRepoStats(t *testing.T, pg *PostgresDB) int {
	t.Helper()

	total := 0

	for range 20 {
		n, err := pg.ReconcileRepoStats(context.Background(), 50, time.Hour, true)
		if err != nil {
			t.Fatalf("ReconcileRepoStats: %v", err)
		}

		total += n

		if n < 50 {
			return total
		}
	}

	t.Fatal("ReconcileRepoStats did not settle")

	return total
}

func repoStatsOf(t *testing.T, pg *PostgresDB, repo string) models.RepoStats {
	t.Helper()

	stats, err := pg.RepoCatalogStats(context.Background(), []string{repo})
	if err != nil {
		t.Fatalf("RepoCatalogStats: %v", err)
	}

	return stats[repo]
}

func dirtyMarks(t *testing.T, pg *PostgresDB) int {
	t.Helper()

	return countRows(t, pg, `SELECT count(*) FROM repo_stats_dirty`)
}

// The stored figures lag the data until the worker's next pass and then follow
// every kind of write: upload, delete, trash, restore and scan.
//
//nolint:gocyclo,cyclop // one subtest per kind of change over one shared fixture
func TestRepoStatsFollowTheData(t *testing.T) {
	registerFixtures(t)

	ctx := context.Background()
	f, base := seedCatalog(t)

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 0 || s.LastPublishedAt != nil || s.Security.Critical != 0 {
		t.Fatalf("before the first pass the figures must read as zeros, got %+v", s)
	}

	reconcileRepoStats(t, f.pg)

	s := repoStatsOf(t, f.pg, f.repo)
	if s.PackageCount != 2 || s.Security.Critical != 1 || s.Security.High != 2 ||
		s.LastPublishedAt == nil || !s.LastPublishedAt.Equal(base.Add(2*time.Hour)) || s.Security.ScannedAt == nil {
		t.Fatalf("seeded figures %+v", s)
	}

	if n := dirtyMarks(t, f.pg); n != 0 {
		t.Fatalf("%d marks left after the pass", n)
	}

	t.Run("upload", func(t *testing.T) {
		f.seedNPMVersion(t, "gamma", "1.0.0", 7, base.Add(5*time.Hour))
		reconcileRepoStats(t, f.pg)

		s := repoStatsOf(t, f.pg, f.repo)
		if s.PackageCount != 3 || s.LastPublishedAt == nil || !s.LastPublishedAt.Equal(base.Add(5*time.Hour)) {
			t.Fatalf("after an upload: %+v", s)
		}
	})

	t.Run("a new version of a known package is not a new package", func(t *testing.T) {
		f.seedNPMVersion(t, "gamma", "1.1.0", 7, base.Add(6*time.Hour))
		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 3 || !s.LastPublishedAt.Equal(base.Add(6*time.Hour)) {
			t.Fatalf("after a second version: %+v", s)
		}
	})

	t.Run("trash and restore", func(t *testing.T) {
		f.pg.SetTrashRetentionDays(7)

		for _, v := range []string{"gamma@1.0.0", "gamma@1.1.0"} {
			if _, err := f.pg.TrashRows(ctx, f.repo, models.TrashKindNPM, []string{f.ids[v]}, "alice"); err != nil {
				t.Fatalf("trash %s: %v", v, err)
			}
		}

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 2 || !s.LastPublishedAt.Equal(base.Add(2*time.Hour)) {
			t.Fatalf("after trashing every version of a package: %+v", s)
		}

		if _, err := f.pg.RestoreTrash(ctx, models.TrashKindNPM, f.ids["gamma@1.0.0"]); err != nil {
			t.Fatalf("restore: %v", err)
		}

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 3 {
			t.Fatalf("after a restore: %+v", s)
		}
	})

	t.Run("delete", func(t *testing.T) {
		if _, err := f.pg.deleteFiles(ctx, f.repo, []string{f.ids["gamma@1.0.0"], f.ids["gamma@1.1.0"]}); err != nil {
			t.Fatalf("delete: %v", err)
		}

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 2 || !s.LastPublishedAt.Equal(base.Add(2*time.Hour)) {
			t.Fatalf("after a delete: %+v", s)
		}
	})

	t.Run("a trashed repository counts nothing and comes back whole", func(t *testing.T) {
		if _, err := f.pg.TrashRepository(ctx, f.repo, "alice"); err != nil {
			t.Fatalf("trash repository: %v", err)
		}

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 0 {
			t.Fatalf("trashed repository: %+v", s)
		}

		if _, err := f.pg.RestoreTrash(ctx, models.TrashKindRepository, f.repo); err != nil {
			t.Fatalf("restore repository: %v", err)
		}

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 2 {
			t.Fatalf("restored repository: %+v", s)
		}
	})

	t.Run("scan", func(t *testing.T) {
		secret := seedScanJob(t, f.db, f.repo, "beta-1.0.0.tgz", "secret", "gitleaks", "completed", base.Add(7*time.Hour))
		mustExec(t, f.db,
			`INSERT INTO secret_results (scan_job_id, findings, finding_count, quarantined) VALUES ($1, '[]', 3, true)`, secret)
		reconcileRepoStats(t, f.pg)

		s := repoStatsOf(t, f.pg, f.repo)
		if s.Security.Secrets != 3 || s.Security.Quarantined != 1 || !s.Security.Flagged() ||
			s.Security.ScannedAt == nil || !s.Security.ScannedAt.Equal(base.Add(7*time.Hour)) {
			t.Fatalf("after a secret scan: %+v", s.Security)
		}

		// A newer vulnerability scan of the same artifact with other findings
		// replaces the older one; the older one stops counting.
		newer := seedScanJob(t, f.db, f.repo, f.ids["alpha@2.0.0"], "vuln", "trivy", "completed", base.Add(8*time.Hour))
		seedVulnResult(t, f.db, newer, `[]`, 0, 0, 0, 5, false)
		reconcileRepoStats(t, f.pg)

		s = repoStatsOf(t, f.pg, f.repo)
		if s.Security.Critical != 0 || s.Security.High != 0 || s.Security.Low != 5 {
			t.Fatalf("after a newer vulnerability scan: %+v", s.Security)
		}

		// Deleting the vulnerability scans takes their counts away.
		mustExec(t, f.db, `DELETE FROM scan_jobs WHERE scan_type = 'vuln'`)
		reconcileRepoStats(t, f.pg)

		if s = repoStatsOf(t, f.pg, f.repo); s.Security.Low != 0 || s.Security.Secrets != 3 {
			t.Fatalf("after deleting the vulnerability scans: %+v", s.Security)
		}
	})
}

// The size of a proxy repository is that of its cached files: a blob cached under
// several keys counts once, a cached 404 not at all, and the quota counter stays
// out of it.
func TestRepoStatsProxyCacheSize(t *testing.T) {
	ctx := context.Background()
	f := newCatalogFixture(t)
	proxy := seedRepo(t, f.db, "cache-size", "docker")
	mustExec(t, f.db, `UPDATE repositories SET repo_type = 'proxy', upstream_url = 'https://registry.example.com' WHERE id = $1`, proxy)

	project := mustScan[string](t, f.db, `SELECT project_id FROM repositories WHERE id = $1`, proxy)
	digestA, digestB := strings.Repeat("a", 64), strings.Repeat("b", 64)

	cache := func(key, blob string, status int, size int64) {
		t.Helper()
		mustExec(t, f.db, `
			INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, size_bytes, expires_at)
			VALUES ($1, $2, NULLIF($3, ''), $4, $5, now() + interval '1 hour')`, proxy, key, blob, status, size)
	}

	check := func(when string, want int64) {
		t.Helper()
		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, proxy); s.SizeBytes != want || s.Quota.UsedBytes != 0 {
			t.Fatalf("%s: size %d, quota use %d; want %d and 0", when, s.SizeBytes, s.Quota.UsedBytes, want)
		}

		repo, err := f.pg.GetRepositoryUsage(ctx, proxy)
		if err != nil {
			t.Fatalf("GetRepositoryUsage: %v", err)
		}

		if repo.CacheSizeBytes != want {
			t.Fatalf("%s: repository usage cache size %d, want %d", when, repo.CacheSizeBytes, want)
		}

		usage, err := f.pg.GetProjectUsage(ctx, project)
		if err != nil {
			t.Fatalf("GetProjectUsage: %v", err)
		}

		if usage.SizeBytes != 0 || usage.CacheSizeBytes != want || len(usage.Repositories) != 1 || usage.Repositories[0].SizeBytes != want {
			t.Fatalf("%s: project usage %+v, want %d cached and nothing metered", when, usage, want)
		}

		list, err := f.pg.ListProjectStats(ctx, []string{project})
		if err != nil {
			t.Fatalf("ListProjectStats: %v", err)
		}

		if st := list[project]; st == nil || st.SizeBytes != 0 || st.CacheSizeBytes != want {
			t.Fatalf("%s: project list stats %+v, want %d cached and nothing metered", when, st, want)
		}
	}

	check("nothing cached", 0)

	cache("library/alpine/manifests/3", digestA, 200, 100)
	cache("library/alpine/manifests/sha256:"+digestA, digestA, 200, 100)
	cache("library/alpine/blobs/sha256:"+digestB, digestB, 200, 4000)
	cache("library/missing/manifests/1", "", 404, 0)
	check("after a pull", 4100)

	mustExec(t, f.db, `DELETE FROM proxy_cache_entries WHERE repository_id = $1 AND blob_key = $2`, proxy, digestB)
	check("after an eviction", 100)
}

// A proxy cache that cannot be measured holds back neither the security counts of
// the other repositories nor the other figures of the batch: the last known size
// stays, and only the proxy waits for the next pass.
func TestRepoStatsSurviveAFailedCacheMeasurement(t *testing.T) {
	ctx := context.Background()
	f := newCatalogFixture(t)
	proxy := seedRepo(t, f.db, "cache-broken", "npm")
	mustExec(t, f.db, `UPDATE repositories SET repo_type = 'proxy', upstream_url = 'https://registry.example.com' WHERE id = $1`, proxy)

	cache := func(blob string, size int64) {
		t.Helper()
		mustExec(t, f.db, `
			INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, size_bytes, expires_at)
			VALUES ($1, $2, $2, 200, $3, now() + interval '1 hour')`, proxy, strings.Repeat(blob, 64), size)
	}

	cache("a", 100)
	reconcileRepoStats(t, f.pg)

	// Two sizes whose sum does not fit a bigint make the aggregate fail.
	cache("b", math.MaxInt64)

	job := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "grype", "completed", time.Now().UTC())
	seedVulnResult(t, f.db, job, `[{"id":"CVE-1","severity":"critical"}]`, 1, 0, 0, 0, false)

	if n, err := f.pg.ReconcileRepoStats(ctx, 50, time.Hour, true); !errors.Is(err, ErrProxyCacheNotMeasured) || n != 2 {
		t.Fatalf("ReconcileRepoStats = %d, %v; want both repositories stored and the measurement error", n, err)
	}

	if s := repoStatsOf(t, f.pg, f.repo); s.Security.Critical != 1 {
		t.Errorf("security counts %+v, want the new critical finding", s.Security)
	}

	if s := repoStatsOf(t, f.pg, proxy); s.SizeBytes != 100 || s.PackageCount != 2 {
		t.Errorf("proxy: size %d, %d packages; want the last known 100 and 2", s.SizeBytes, s.PackageCount)
	}

	// The repository's usage view does not measure the cache itself either.
	usage, err := f.pg.GetRepositoryUsage(ctx, proxy)
	if err != nil {
		t.Fatalf("GetRepositoryUsage: %v", err)
	}

	if usage.CacheSizeBytes != 100 || usage.PackageCount != 2 || usage.VersionCount != 2 || usage.LastPublishedAt == nil {
		t.Errorf("repository usage %+v, want the last known 100 bytes cached, 2 packages and 2 versions", usage)
	}

	// The rest of the pass leaves the proxy alone, the next one tries it again.
	if n, err := f.pg.ReconcileRepoStats(ctx, 50, time.Hour, false); err != nil || n != 0 {
		t.Errorf("ReconcileRepoStats without retries = %d, %v; want nothing left to do", n, err)
	}

	if n, err := f.pg.ReconcileRepoStats(ctx, 50, time.Hour, true); !errors.Is(err, ErrProxyCacheNotMeasured) || n != 1 {
		t.Errorf("ReconcileRepoStats = %d, %v; want only the proxy retried", n, err)
	}

	mustExec(
		t,
		f.db,
		`UPDATE proxy_cache_entries SET size_bytes = 50 WHERE repository_id = $1 AND blob_key = $2`,
		proxy,
		strings.Repeat("b", 64),
	)
	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, proxy); s.SizeBytes != 150 {
		t.Errorf("size %d after the repair, want 150", s.SizeBytes)
	}
}

// During a rolling upgrade a replica of the release before cache sizes can claim a
// proxy's marks: it stores every figure but the cache size and moves refreshed_at.
// The next pass measures the cache instead of trusting the row for an hour. The
// first round is also what an upgrade leaves behind: a proxy's row, fresh, with
// no measured size and no mark (migrations 037 and 038 seed none).
func TestRepoStatsMeasureTheCacheAfterAnOldReplica(t *testing.T) {
	f := newCatalogFixture(t)
	proxy := seedRepo(t, f.db, "cache-rolling", "npm")
	mustExec(t, f.db, `UPDATE repositories SET repo_type = 'proxy', upstream_url = 'https://registry.example.com' WHERE id = $1`, proxy)

	var want int64

	// In the first round the size was never measured, in the second one it was
	// measured before the old replica's pass.
	for i, size := range []int64{100, 4000} {
		want += size

		mustExec(t, f.db, `
			INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, size_bytes, expires_at)
			VALUES ($1, $2, $2, 200, $3, now() + interval '1 hour')`, proxy, strings.Repeat(string(rune('a'+i)), 64), size)

		mustExec(t, f.db, `DELETE FROM repo_stats_dirty`)
		mustExec(t, f.db, `
			INSERT INTO repo_stats (repository_id, package_count, refreshed_at) VALUES ($1, 1, now())
			ON CONFLICT (repository_id) DO UPDATE SET package_count = EXCLUDED.package_count, refreshed_at = EXCLUDED.refreshed_at`, proxy)

		reconcileRepoStats(t, f.pg)

		if s := repoStatsOf(t, f.pg, proxy); s.SizeBytes != want {
			t.Fatalf("round %d: size %d after the next pass, want %d", i+1, s.SizeBytes, want)
		}

		if n := reconcileRepoStats(t, f.pg); n != 0 {
			t.Fatalf("round %d: a measured proxy was recomputed again (%d repositories)", i+1, n)
		}
	}
}

// A group stores nothing: what is pulled through it is cached by the proxy member
// that served it, so a project with a group, its hosted member and its proxy
// members counts every member once and the group not at all. Each proxy reports
// its whole cache, so a file that two of them hold counts in both.
func TestProjectUsageCountsGroupMembersOnce(t *testing.T) {
	ctx := context.Background()
	f := newCatalogFixture(t)
	hosted := seedRepo(t, f.db, "group-usage", "npm")
	project := mustScan[string](t, f.db, `SELECT project_id FROM repositories WHERE id = $1`, hosted)

	mustExec(t, f.db, `
		INSERT INTO storage_quotas (repository_id, current_size_bytes, current_artifact_count) VALUES ($1, 1000, 1)
		ON CONFLICT (repository_id) DO UPDATE SET current_size_bytes = 1000, current_artifact_count = 1`, hosted)

	add := func(name, repoType string) string {
		t.Helper()

		return mustScan[string](t, f.db, `
			INSERT INTO repositories (name, format, project_id, repo_type, upstream_url)
			VALUES ($1, 'npm', $2, $3::text, CASE WHEN $3::text = 'proxy' THEN 'https://registry.example.com' END) RETURNING id`,
			name, project, repoType)
	}

	first, second, group := add("group-usage-p1", "proxy"), add("group-usage-p2", "proxy"), add("group-usage-all", "group")
	for i, member := range []string{hosted, first, second} {
		mustExec(
			t,
			f.db,
			`INSERT INTO repository_group_members (group_repo_id, member_repo_id, priority) VALUES ($1, $2, $3)`,
			group,
			member,
			i,
		)
	}

	shared := strings.Repeat("c", 64)

	for _, e := range []struct {
		repo, blob string
		size       int64
	}{{first, strings.Repeat("a", 64), 200}, {first, shared, 30}, {second, strings.Repeat("b", 64), 4000}, {second, shared, 30}} {
		mustExec(t, f.db, `
			INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, size_bytes, expires_at)
			VALUES ($1, $2, $2, 200, $3, now() + interval '1 hour')`, e.repo, e.blob, e.size)
	}

	reconcileRepoStats(t, f.pg)

	usage, err := f.pg.GetProjectUsage(ctx, project)
	if err != nil {
		t.Fatalf("GetProjectUsage: %v", err)
	}

	want := map[string]int64{hosted: 1000, first: 230, second: 4030, group: 0}
	if len(usage.Repositories) != len(want) {
		t.Fatalf("%d repositories in the usage, want %d", len(usage.Repositories), len(want))
	}

	for _, r := range usage.Repositories {
		if r.SizeBytes != want[r.RepositoryID] {
			t.Errorf("%s: size %d, want %d", r.Name, r.SizeBytes, want[r.RepositoryID])
		}
	}

	if usage.SizeBytes != 1000 || usage.CacheSizeBytes != 4260 {
		t.Errorf("project usage: %d metered, %d cached; want 1000 and 4260", usage.SizeBytes, usage.CacheSizeBytes)
	}

	list, err := f.pg.ListProjectStats(ctx, []string{project})
	if err != nil {
		t.Fatalf("ListProjectStats: %v", err)
	}

	if st := list[project]; st == nil || st.SizeBytes != 1000 || st.CacheSizeBytes != 4260 {
		t.Errorf("project list stats %+v, want 1000 metered and 4260 cached", st)
	}
}

// Only the latest job of a type counts: a second secret scan of the same
// artifact (another scanner configuration) must not double the findings.
func TestRepoStatsCountOnlyTheLatestJobOfAType(t *testing.T) {
	f, base := seedCatalog(t)

	old := seedScanJob(t, f.db, f.repo, "beta-1.0.0.tgz", "secret", "gitleaks", "completed", base.Add(3*time.Hour))
	mustExec(t, f.db, `INSERT INTO secret_results (scan_job_id, findings, finding_count) VALUES ($1, '[]', 4)`, old)

	latest := seedScanJob(t, f.db, f.repo, "beta-1.0.0.tgz", "secret", "trufflehog", "completed", base.Add(4*time.Hour))
	mustExec(t, f.db, `INSERT INTO secret_results (scan_job_id, findings, finding_count) VALUES ($1, '[]', 2)`, latest)

	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, f.repo); s.Security.Secrets != 2 {
		t.Fatalf("secrets = %d, want 2 (the latest job only)", s.Security.Secrets)
	}
}

// The reconcile pass repairs figures no write announced: a row that drifted is
// recomputed once it is older than the drift age, and one that was never
// computed is filled in.
func TestRepoStatsReconcileRepairsDrift(t *testing.T) {
	ctx := context.Background()
	f, _ := seedCatalog(t)
	other := seedRepo(t, f.db, "catalog-other", "npm")

	reconcileRepoStats(t, f.pg)

	// Corrupt the row and lose the marks: a fresh row is trusted.
	mustExec(t, f.db, `UPDATE repo_stats SET package_count = 99 WHERE repository_id = $1`, f.repo)
	mustExec(t, f.db, `DELETE FROM repo_stats_dirty`)
	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 99 {
		t.Fatalf("a fresh unmarked row must be left alone, got %d", s.PackageCount)
	}

	// Aged past the drift age it is recomputed.
	mustExec(t, f.db, `UPDATE repo_stats SET refreshed_at = now() - interval '2 hours' WHERE repository_id = $1`, f.repo)

	if n := reconcileRepoStats(t, f.pg); n != 1 {
		t.Fatalf("recomputed %d repositories, want 1", n)
	}

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 2 {
		t.Fatalf("after the drift pass: %d packages, want 2", s.PackageCount)
	}

	// A repository without any row is filled in even without a mark.
	mustExec(t, f.db, `DELETE FROM repo_stats WHERE repository_id = $1`, other)
	mustExec(t, f.db, `DELETE FROM repo_stats_dirty`)

	if n, err := f.pg.ReconcileRepoStats(ctx, 50, time.Hour, true); err != nil || n != 1 {
		t.Fatalf("ReconcileRepoStats = %d, %v; want the one repository without a row", n, err)
	}

	if got := countRows(t, f.pg, `SELECT count(*) FROM repo_stats WHERE repository_id = $1`, other); got != 1 {
		t.Fatalf("%d rows for the empty repository, want 1", got)
	}

	if n := reconcileRepoStats(t, f.pg); n != 0 {
		t.Fatalf("a settled database recomputed %d repositories", n)
	}
}

// A pass that fails leaves the marks it claimed, and a repository deleted
// while marked is dropped without error.
func TestRepoStatsMarksSurviveAFailedPassAndDeletedRepositories(t *testing.T) {
	f, _ := seedCatalog(t)
	reconcileRepoStats(t, f.pg)

	f.seedNPMVersion(t, "delta", "1.0.0", 1, time.Now().UTC())

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := f.pg.ReconcileRepoStats(cancelled, 50, time.Hour, true); err == nil {
		t.Fatal("a cancelled pass must fail")
	}

	if n := dirtyMarks(t, f.pg); n == 0 {
		t.Fatal("the failed pass lost the marks")
	}

	gone := seedRepo(t, f.db, "catalog-gone", "npm")
	mustExec(t, f.db, `DELETE FROM repositories WHERE id = $1`, gone)
	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != 3 {
		t.Fatalf("after the retried pass: %+v", s)
	}

	if n := dirtyMarks(t, f.pg); n != 0 {
		t.Fatalf("%d marks left", n)
	}
}

// writeNPMPackage stores one npm version; unlike seedPackageFile it reports an
// error, for use in goroutines.
func writeNPMPackage(pg *PostgresDB, repo, name string, created time.Time) error {
	sum := sha256.Sum256([]byte(repo + "/" + name))
	sha := hex.EncodeToString(sum[:])
	filename := name + "-1.0.0.tgz"

	_, err := pg.writePackage(context.Background(), &PackageWrite{
		RepoID: repo, Format: "npm", Name: name, NameKey: name, Version: "1.0.0", VersionKey: "1.0.0", CreatedAt: created,
		Files: []FileWrite{{
			Path: filename, Filename: filename,
			Blob: BlobWrite{SHA256: sha, Key: sha, MediaType: "application/octet-stream", Size: 1},
		}},
	})

	return err
}

// Uploads racing each other and the reconcile pass lose no mark: once the
// uploads end and one more pass runs, the count is exact.
func TestRepoStatsConcurrentUploadsLoseNothing(t *testing.T) {
	f := newCatalogFixture(t)
	reconcileRepoStats(t, f.pg)

	const uploads = 40

	var (
		wg       sync.WaitGroup
		stop     = make(chan struct{})
		passDone = make(chan struct{})
		errs     = make(chan error, uploads+1)
	)

	go func() {
		defer close(passDone)

		for {
			select {
			case <-stop:
				return
			default:
			}

			if _, err := f.pg.ReconcileRepoStats(context.Background(), 50, time.Hour, true); err != nil {
				errs <- err

				return
			}
		}
	}()

	now := time.Now().UTC()

	for i := range uploads {
		wg.Go(func() {
			if err := writeNPMPackage(f.pg, f.repo, fmt.Sprintf("pkg-%02d", i), now); err != nil {
				errs <- err
			}
		})
	}

	wg.Wait()
	close(stop)
	<-passDone
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}

	reconcileRepoStats(t, f.pg)

	if s := repoStatsOf(t, f.pg, f.repo); s.PackageCount != uploads {
		t.Fatalf("package count %d after %d concurrent uploads", s.PackageCount, uploads)
	}
}

// A statement that writes many rows of one repository leaves one mark.
func TestRepoStatsOneMarkPerTransactionAndRepository(t *testing.T) {
	f := newCatalogFixture(t)
	reconcileRepoStats(t, f.pg)

	mustExec(t, f.db, `
		INSERT INTO packages (repository_id, format, name, name_key)
		SELECT $1, 'npm', 'bulk-' || g, 'bulk-' || g FROM generate_series(1, 200) g`, f.repo)

	if n := dirtyMarks(t, f.pg); n != 1 {
		t.Fatalf("%d marks for one statement of 200 rows, want 1", n)
	}
}

// scan_jobs.is_latest points at the newest job of each (artifact, type) and
// follows inserts and deletes; demoting a job is not a change of the job.
func TestScanJobLatestFlag(t *testing.T) {
	f := newCatalogFixture(t)
	base := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)

	latest := func(job string) bool {
		t.Helper()

		return mustScan[bool](t, f.db, `SELECT is_latest FROM scan_jobs WHERE id = $1`, job)
	}

	older := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "grype", "completed", base)
	if !latest(older) {
		t.Fatal("the only job is the latest")
	}

	updatedBefore := mustScan[time.Time](t, f.db, `SELECT updated_at FROM scan_jobs WHERE id = $1`, older)

	newer := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "trivy", "completed", base.Add(time.Minute))
	if latest(older) || !latest(newer) {
		t.Fatalf("after a newer job: older=%v newer=%v", latest(older), latest(newer))
	}

	if got := mustScan[time.Time](t, f.db, `SELECT updated_at FROM scan_jobs WHERE id = $1`, older); !got.Equal(updatedBefore) {
		t.Fatalf("demoting a job changed its updated_at: %v -> %v", updatedBefore, got)
	}

	// A job inserted out of order does not take the flag from a newer one.
	oldest := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "osv", "completed", base.Add(-time.Minute))
	if latest(oldest) || !latest(newer) {
		t.Fatalf("after an older job: oldest=%v newer=%v", latest(oldest), latest(newer))
	}

	// Another type, and another artifact, are independent.
	secret := seedScanJob(t, f.db, f.repo, "a.tgz", "secret", "gitleaks", "completed", base.Add(-time.Hour))
	otherArtifact := seedScanJob(t, f.db, f.repo, "b.tgz", "vuln", "grype", "completed", base.Add(-time.Hour))

	if !latest(secret) || !latest(otherArtifact) || !latest(newer) {
		t.Fatal("jobs of another type or artifact must keep their flag")
	}

	// Deleting the latest job hands the flag to the next newest.
	mustExec(t, f.db, `DELETE FROM scan_jobs WHERE id = $1`, newer)

	if !latest(older) || latest(oldest) {
		t.Fatalf("after deleting the latest: older=%v oldest=%v", latest(older), latest(oldest))
	}

	// Deleting a superseded job changes nothing.
	mustExec(t, f.db, `DELETE FROM scan_jobs WHERE id = $1`, oldest)

	if !latest(older) {
		t.Fatal("the remaining job lost the flag")
	}
}

// A rescan reuses the row of its scanner, so the latest scan is the one that
// finished last, not the one whose row was created last: what the first scanner
// finds later shows everywhere, also after a second scanner found nothing.
func TestRescanByTheFirstScannerIsTheLatestScan(t *testing.T) {
	f, base := seedCatalog(t)
	ctx := context.Background()
	artifact := f.ids["beta@1.0.0"]

	scan := func(scanner, status string, critical int, at time.Time) {
		t.Helper()

		vulns := make([]models.Vulnerability, critical)
		for i := range vulns {
			vulns[i] = models.Vulnerability{ID: "CVE-1", Severity: "CRITICAL"}
		}

		if err := f.pg.CreateVulnScanResult(ctx, &models.VulnScanResult{
			RepositoryID: f.repo, ArtifactID: artifact, PackageName: "beta", PackageVersion: "1.0.0", Ecosystem: "npm",
			Scanner: scanner, ScanStatus: status, ScannedAt: &at, Vulnerabilities: vulns, VulnCount: critical, CriticalCount: critical,
		}); err != nil {
			t.Fatal(err)
		}
	}

	check := func(step string, want int) {
		t.Helper()

		if got := countRows(t, f.pg, `SELECT COALESCE(sum(critical), 0) FROM security_results
				WHERE artifact_id = $1 AND kind = 'vuln'`, artifact); got != want {
			t.Errorf("%s: %d critical in the security view, want %d", step, got, want)
		}

		sec, err := f.pg.ArtifactSecurity(ctx, f.repo, []string{artifact})
		if err != nil {
			t.Fatal(err)
		}

		if got := sec[artifact]; got.Critical != int64(want) {
			t.Errorf("%s: %d critical in the package list, want %d", step, got.Critical, want)
		}

		// alpha is flagged by seedCatalog.
		_, flagged, err := f.pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
			RepoID: f.repo, RepoFormat: "npm", Flagged: true, Page: 1, Limit: 10,
		})
		if err != nil || flagged != want+1 {
			t.Errorf("%s: %d flagged packages (%v), want %d", step, flagged, err, want+1)
		}
	}

	scan("osv", "completed", 0, base.Add(3*time.Hour))
	scan("trivy", "completed", 0, base.Add(4*time.Hour))
	check("both scans clean", 0)

	scan("osv", "completed", 1, base.Add(5*time.Hour))
	check("rescan by the first scanner", 1)

	scan("trivy", "failed", 0, base.Add(6*time.Hour))
	check("failed rescan by the second scanner", 1)

	scan("trivy", "completed", 0, base.Add(7*time.Hour))
	check("clean rescan by the second scanner", 0)
}

// The security view reads one job per artifact for vulnerabilities, the latest.
func TestSecurityViewListsTheLatestVulnerabilityJobOnly(t *testing.T) {
	f := newCatalogFixture(t)
	base := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)

	old := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "grype", "completed", base)
	seedVulnResult(t, f.db, old, `[{"id":"CVE-1","severity":"high"}]`, 0, 1, 0, 0, false)

	newer := seedScanJob(t, f.db, f.repo, "a.tgz", "vuln", "trivy", "completed", base.Add(time.Minute))
	seedVulnResult(t, f.db, newer, `[{"id":"CVE-2","severity":"high"},{"id":"CVE-3","severity":"low"}]`, 0, 1, 0, 1, false)

	got := countRows(t, f.pg, `SELECT count(*) FROM security_results WHERE repository_id = $1 AND kind = 'vuln'`, f.repo)
	if got != 1 {
		t.Fatalf("%d vulnerability rows for one artifact, want the latest job's one", got)
	}

	sum, err := f.pg.RepoSecuritySummary(context.Background(), f.repo, "", "", nil)
	if err != nil {
		t.Fatalf("RepoSecuritySummary: %v", err)
	}

	if sum.VulnHigh != 1 || sum.VulnLow != 1 {
		t.Fatalf("summary %+v, want the newer job's counts", sum)
	}
}

// Any quarantined vulnerability scan blocks the download, so a later scan with
// other scanners must not hide it from the pages: the artifact stays one finding,
// with the counts of the latest scan, until every scan is released. That holds
// also when the latest scan reports nothing.
func TestQuarantineOfASupersededScanIsShown(t *testing.T) {
	for _, tc := range []struct {
		name, vulns string
		medium      int
	}{
		{name: "the latest scan has findings", vulns: `[{"id":"CVE-2","severity":"medium"}]`, medium: 1},
		{name: "the latest scan is clean", vulns: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testQuarantineOfASupersededScan(t, tc.vulns, tc.medium)
		})
	}
}

func testQuarantineOfASupersededScan(t *testing.T, latest string, medium int) {
	t.Helper()

	f, base := seedCatalog(t)
	ctx := context.Background()
	artifact := f.ids["beta@1.0.0"]

	old := seedScanJob(t, f.db, f.repo, artifact, "vuln", "osv", "completed", base.Add(3*time.Hour))
	seedVulnResult(t, f.db, old, `[{"id":"CVE-1","severity":"low"}]`, 0, 0, 0, 1, true)

	newer := seedScanJob(t, f.db, f.repo, artifact, "vuln", "osv,trivy", "completed", base.Add(4*time.Hour))
	seedVulnResult(t, f.db, newer, latest, 0, 0, medium, 0, false)

	check := func(want bool) {
		t.Helper()

		blocked, err := f.pg.IsArtifactQuarantined(ctx, f.repo, []string{artifact})
		if err != nil || blocked != want {
			t.Fatalf("IsArtifactQuarantined = %v, %v, want %v", blocked, err, want)
		}

		rows := countRows(t, f.pg, `SELECT count(*) FROM security_results WHERE artifact_id = $1 AND kind = 'vuln' AND medium = $3
			AND low = 0 AND quarantined = $2::boolean AND (status = 'quarantined') = $2::boolean
			AND is_finding = ($2::boolean OR $3 > 0)`, artifact, want, medium)
		all := countRows(t, f.pg, `SELECT count(*) FROM security_results WHERE artifact_id = $1 AND kind = 'vuln'`, artifact)

		if rows != 1 || all != 1 {
			t.Errorf("view: %d of %d rows with quarantined=%v, want the latest scan's one", rows, all, want)
		}

		security, err := f.pg.ArtifactSecurity(ctx, f.repo, []string{artifact})
		if err != nil || security[artifact].Quarantined != want {
			t.Errorf("ArtifactSecurity = %+v, %v, want quarantined=%v", security[artifact], err, want)
		}

		reconcileRepoStats(t, f.pg)

		if got := repoStatsOf(t, f.pg, f.repo).Security.Quarantined; (got == 1) != want {
			t.Errorf("repository counts %d quarantined, want quarantined=%v", got, want)
		}

		list, _, err := f.pg.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
			RepoID: f.repo, RepoFormat: "npm", Flagged: true, Query: "beta", Page: 1, Limit: 10,
		})
		if err != nil || (len(list) == 1) != want {
			t.Errorf("flagged packages = %+v, %v, want quarantined=%v", list, err, want)
		}
	}

	check(true)
	mustExec(t, f.db, `UPDATE vuln_results SET quarantined = false WHERE scan_job_id = $1`, old)
	check(false)
}
