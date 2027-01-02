// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// storedEntry writes a cache entry and reads it back, for its id.
func storedEntry(t *testing.T, pg *PostgresDB, repo *models.Repository, key string) *models.ProxyCacheEntry {
	t.Helper()

	e := cachedFrom(repo.ID, key, "blobs/"+key, models.ProxyUpstream{
		URL: repo.UpstreamURL, Username: repo.UpstreamUsername, PasswordEnc: repo.UpstreamPasswordEnc,
	})
	e.SizeBytes = 3

	if err := pg.UpsertProxyCacheEntry(context.Background(), e); err != nil {
		t.Fatalf("UpsertProxyCacheEntry(%s): %v", key, err)
	}

	return getProxyEntry(t, pg, repo.ID, key)
}

// ageEntry back-dates the timestamps of a cache entry; a negative number of days
// leaves the column NULL (created_at cannot be NULL).
func ageEntry(t *testing.T, pg *PostgresDB, id string, created, filled, downloaded int) {
	t.Helper()

	mustExec(t, pg.GetDB(), `UPDATE proxy_cache_entries SET
		created_at = now() - make_interval(days => $2),
		filled_at = CASE WHEN $3 < 0 THEN NULL ELSE now() - make_interval(days => $3) END,
		last_downloaded_at = CASE WHEN $4 < 0 THEN NULL ELSE now() - make_interval(days => $4) END
		WHERE id = $1`, id, created, filled, downloaded)
}

func cacheKeys(t *testing.T, pg *PostgresDB, repoID string) []string {
	t.Helper()

	rows, err := pg.GetDB().QueryContext(context.Background(),
		`SELECT cache_key FROM proxy_cache_entries WHERE repository_id = $1 ORDER BY cache_key COLLATE "C"`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	var keys []string

	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}

		keys = append(keys, k)
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return keys
}

func retentionRepo(t *testing.T, pg *PostgresDB, name string, maxAge, maxIdle *int) *models.Repository {
	t.Helper()

	repo, _ := upstreamRepo(t, pg, name)
	repo.CacheMaxAgeDays, repo.CacheMaxIdleDays = maxAge, maxIdle

	if err := pg.UpdateRepository(context.Background(), repo); err != nil {
		t.Fatalf("UpdateRepository: %v", err)
	}

	return repo
}

func TestProxyRetentionDeletesByAgeAndIdle(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	days := func(n int) *int { return &n }

	off := retentionRepo(t, pg, "off", nil, nil)
	age := retentionRepo(t, pg, "age", days(30), nil)
	idle := retentionRepo(t, pg, "idle", nil, days(30))
	both := retentionRepo(t, pg, "both", days(100), days(30))

	// Every repository holds the same files; the name says what is old.
	for _, repo := range []*models.Repository{off, age, idle, both} {
		for _, f := range []struct {
			key                         string
			created, filled, downloaded int
		}{
			{"active-old-fill", 200, 200, 1},
			{"recent", 1, 1, -1},
			{"idle", 50, 50, 40},
			// Entries from before the fill and download times were recorded.
			{"legacy-old", 40, -1, -1},
			{"legacy-recent", 5, -1, -1},
			{"no-download-old-fill", 200, 40, -1},
			{"no-download-recent-fill", 200, 5, -1},
		} {
			e := storedEntry(t, pg, repo, f.key)
			ageEntry(t, pg, e.ID, f.created, f.filled, f.downloaded)
		}
	}

	want := map[string][]string{
		off.ID:  {"active-old-fill", "idle", "legacy-old", "legacy-recent", "no-download-old-fill", "no-download-recent-fill", "recent"},
		age.ID:  {"legacy-recent", "no-download-recent-fill", "recent"},
		idle.ID: {"active-old-fill", "legacy-recent", "no-download-recent-fill", "recent"},
		both.ID: {"legacy-recent", "no-download-recent-fill", "recent"},
	}

	for _, repo := range []*models.Repository{off, age, idle, both} {
		files, bytes, err := pg.ProxyRetentionUsage(ctx, repo.ID, repo.CacheMaxAgeDays, repo.CacheMaxIdleDays)
		if wantFiles := int64(7 - len(want[repo.ID])); err != nil || files != wantFiles || bytes != 3*wantFiles {
			t.Fatalf("usage of %s = %d files, %d bytes, %v; want %d, %d", repo.Name, files, bytes, err, wantFiles, 3*wantFiles)
		}
	}

	if got := cacheKeys(t, pg, age.ID); len(got) != 7 {
		t.Fatalf("the dry run deleted files: %v", got)
	}

	// Batches are bounded and repeated until nothing is due.
	for {
		keys, err := pg.DeleteRetainedProxyCacheEntries(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}

		if len(keys) > 2 {
			t.Fatalf("batch of %d, want at most 2", len(keys))
		}

		if len(keys) == 0 {
			break
		}
	}

	for _, repo := range []*models.Repository{off, age, idle, both} {
		if got := cacheKeys(t, pg, repo.ID); !slices.Equal(got, want[repo.ID]) {
			t.Errorf("%s keeps %v, want %v", repo.Name, got, want[repo.ID])
		}
	}
}

func TestProxyRetentionSparesProtectedFiles(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	one := 1

	repo := retentionRepo(t, pg, "spare", &one, nil)
	trashed := retentionRepo(t, pg, "trashed", &one, nil)

	quarantined := storedEntry(t, pg, repo, "held")
	sidecar := storedEntry(t, pg, repo, models.ProxySidecarPrefix+"abc.narinfo")
	plain := storedEntry(t, pg, repo, "plain")
	gone := storedEntry(t, pg, trashed, "file")

	for _, e := range []*models.ProxyCacheEntry{quarantined, sidecar, plain, gone} {
		ageEntry(t, pg, e.ID, 10, 10, -1)
	}

	db := pg.GetDB()
	ref := mustScan[string](t, db, `INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, $2, 'maven') RETURNING id`,
		repo.ID, quarantined.ID)
	job := mustScan[string](
		t,
		db,
		`INSERT INTO scan_jobs (artifact_ref_id, scan_type, status) VALUES ($1, 'secret', 'completed') RETURNING id`,
		ref,
	)
	mustExec(t, db, `INSERT INTO secret_results (scan_job_id, quarantined) VALUES ($1, true)`, job)
	mustExec(t, db, `UPDATE repositories SET deleted_at = now() WHERE id = $1`, trashed.ID)

	if _, err := pg.DeleteRetainedProxyCacheEntries(ctx, 100); err != nil {
		t.Fatal(err)
	}

	if got, want := cacheKeys(t, pg, repo.ID), []string{"held", models.ProxySidecarPrefix + "abc.narinfo"}; !slices.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}

	if got := cacheKeys(t, pg, trashed.ID); len(got) != 1 {
		t.Errorf("a repository in the trash lost its files: %v", got)
	}

	// Manual removal holds to the same rules.
	removed, err := pg.DeleteProxyCacheFiles(ctx, repo.ID, []string{quarantined.ID, sidecar.ID})
	if err != nil || len(removed) != 0 {
		t.Fatalf("removed %v of protected files, %v", removed, err)
	}
}

// A download that lands while retention is deleting keeps the file: the row is
// locked by the download, and the condition is checked again.
func TestProxyRetentionKeepsAFileBeingDownloaded(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	one := 1
	repo := retentionRepo(t, pg, "busy", nil, &one)
	e := storedEntry(t, pg, repo, "file")
	ageEntry(t, pg, e.ID, 10, 10, 10)

	tx, err := pg.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE proxy_cache_entries SET last_downloaded_at = now() WHERE id = $1`, e.ID); err != nil {
		t.Fatal(err)
	}

	keys, err := pg.DeleteRetainedProxyCacheEntries(ctx, 10)
	if err != nil || len(keys) != 0 {
		t.Fatalf("deleted %v while the file was being downloaded, %v", keys, err)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if keys, err = pg.DeleteRetainedProxyCacheEntries(ctx, 10); err != nil || len(keys) != 0 {
		t.Fatalf("deleted %v after the download, %v", keys, err)
	}
}

// Removing a file is scoped to the repository it is asked of.
func TestProxyCacheFilesAreScopedToTheirRepository(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	mine := retentionRepo(t, pg, "mine", nil, nil)
	other := retentionRepo(t, pg, "other", nil, nil)
	e := storedEntry(t, pg, other, "file")

	if got, err := pg.GetProxyCacheFile(ctx, mine.ID, e.ID); err != nil || got != nil {
		t.Fatalf("GetProxyCacheFile across repositories = %+v, %v", got, err)
	}

	if removed, err := pg.DeleteProxyCacheFiles(ctx, mine.ID, []string{e.ID}); err != nil || len(removed) != 0 {
		t.Fatalf("DeleteProxyCacheFiles across repositories = %v, %v", removed, err)
	}

	if got := cacheKeys(t, pg, other.ID); len(got) != 1 {
		t.Fatalf("the other repository lost its file: %v", got)
	}
}

// The package list of a proxy reads its cache page by page: files only, neither
// remembered 404s nor the files of another repository.
func TestListCachedProxyFilesPagesTheFiles(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repo, other := seedRepo(t, pg.GetDB(), "deb-list", "deb"), seedRepo(t, pg.GetDB(), "deb-other", "deb")

	for _, key := range []string{"b", "a", "c"} {
		putProxyEntry(t, pg, repo, key, nil)
	}

	putProxyEntry(t, pg, repo, models.ProxySidecarPrefix+"x", nil)
	putProxyEntry(t, pg, other, "other", nil)

	if err := pg.UpsertProxyCacheEntry(ctx, &models.ProxyCacheEntry{
		RepositoryID: repo, CacheKey: "missing", StatusCode: http.StatusNotFound, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	var got []string

	for after := ""; ; {
		files, err := pg.ListCachedProxyFiles(ctx, repo, after, 2)
		if err != nil {
			t.Fatal(err)
		}

		for _, f := range files {
			if f.ID == "" || f.SizeBytes != 3 || f.CachedAt.IsZero() {
				t.Errorf("file = %+v", f)
			}

			got = append(got, f.CacheKey)
		}

		if len(files) < 2 {
			break
		}

		after = files[len(files)-1].CacheKey
	}

	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("files = %q", got)
	}
}
