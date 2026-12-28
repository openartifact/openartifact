// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

// arrivedDaysAgo ages the arrival of every row, which the database stamps with
// now on insert. A tag's updated_at would move to now with that update, so its
// trigger is off meanwhile and the tag ages too.
func (s *cleanupSeed) arrivedDaysAgo(days int) {
	s.t.Helper()
	s.exec(`UPDATE package_files SET arrived_at = now() - make_interval(days => $1)`, days)
	s.exec(`ALTER TABLE docker_tags DISABLE TRIGGER update_docker_tags_updated_at`)
	s.exec(`UPDATE docker_tags SET arrived_at = now() - make_interval(days => $1),
	        updated_at = LEAST(updated_at, now() - make_interval(days => $1))`, days)
	s.exec(`ALTER TABLE docker_tags ENABLE TRIGGER update_docker_tags_updated_at`)
}

// trackedFor pretends downloads of every format have been recorded for days.
func (s *cleanupSeed) trackedFor(days int) {
	s.t.Helper()
	s.exec(`UPDATE download_tracking SET started_at = now() - make_interval(days => $1)`, days)
}

func (s *cleanupSeed) downloadedDaysAgo(fileID string, days int) {
	s.t.Helper()
	s.exec(`UPDATE package_files SET last_downloaded_at = now() - make_interval(days => $1) WHERE id = $2`, days, fileID)
}

func (s *cleanupSeed) downloadPolicy(p *models.CleanupPolicy) *models.CleanupPolicy {
	s.t.Helper()

	// The rows seeded so far have been here all along.
	s.arrivedDaysAgo(365)

	p.Name, p.Enabled = "downloads", true
	if err := s.pg.CreateCleanupPolicy(context.Background(), p); err != nil {
		s.t.Fatalf("CreateCleanupPolicy: %v", err)
	}

	return p
}

// runMatchesPreview runs p and checks that the preview before it named exactly
// the files wanted and that the run removed those and no other of all.
func (s *cleanupSeed) runMatchesPreview(p *models.CleanupPolicy, all map[string]string, want ...string) {
	s.t.Helper()

	ids := make([]string, 0, len(want))
	for _, name := range want {
		ids = append(ids, all[name])
	}

	slices.Sort(ids)

	if got := previewIDs(s.preview(p)); !slices.Equal(got, ids) {
		s.t.Fatalf("preview = %v, want %v (%v of %v)", got, ids, want, all)
	}

	if n, err := s.w.runPolicy(context.Background(), p); err != nil || n != len(ids) {
		s.t.Fatalf("runPolicy = %d, %v; want %d", n, err, len(ids))
	}

	for name, id := range all {
		if s.rowExists(id) == slices.Contains(want, name) {
			s.t.Errorf("%s: exists = %t after the run", name, s.rowExists(id))
		}
	}
}

// Every format that records downloads says since when; without that row a
// policy would select nothing for it.
func TestDownloadTrackingCoversRecordingFormats(t *testing.T) {
	s := newCleanupSeed(t)

	for _, format := range repotype.Names() {
		want := 1
		if repotype.Downloads(format) == repotype.DownloadsNotRecorded {
			want = 0
		}

		if got := s.count(`SELECT COUNT(*) FROM download_tracking WHERE format = $1`, format); got != want {
			t.Errorf("%s: download_tracking rows = %d, want %d", format, got, want)
		}
	}
}

func TestCleanupKeepsRecentlyDownloadedVersions(t *testing.T) {
	s := newCleanupSeed(t)
	repoID := s.repo("downloads")
	ids := map[string]string{}

	add := func(version, ext string, ageDays int) string {
		id, _ := s.mvn(repoID, mvnRow{artifact: "a", version: version, ext: ext, ageDays: ageDays})
		ids[version+"."+ext] = id

		return id
	}

	// One recent file keeps the whole version.
	add("1.0", "jar", 100)
	s.downloadedDaysAgo(add("1.0", "pom", 100), 2)
	// Downloaded, but before the window.
	s.downloadedDaysAgo(add("2.0", "jar", 90), 40)
	// Never downloaded.
	add("3.0", "jar", 80)
	// Never downloaded, but published inside the window.
	add("4.0", "jar", 5)

	p := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: repoID, KeepDownloadedSinceDays: new(30)})

	// Recording started 10 days ago: nothing is known to be unused for 30.
	s.trackedFor(10)

	if got := previewIDs(s.preview(p)); len(got) != 0 {
		t.Fatalf("selected %v before recording has covered the window", got)
	}

	s.trackedFor(365)
	s.runMatchesPreview(p, ids, "2.0.jar", "3.0.jar")
}

// A version is kept when any rule keeps it, and name_pattern narrows.
func TestCleanupDownloadRuleCombines(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	for name, tc := range map[string]struct {
		policy models.CleanupPolicy
		gone   []string
	}{
		"with keep_last_n": {models.CleanupPolicy{KeepLastN: new(2), KeepDownloadedSinceDays: new(30)}, []string{"a/2.0"}},
		"with keep_since":  {models.CleanupPolicy{KeepSinceDays: new(85), KeepDownloadedSinceDays: new(30)}, []string{"a/2.0"}},
		"with pattern":     {models.CleanupPolicy{KeepDownloadedSinceDays: new(30), NamePattern: "^g:b$"}, []string{"b/1.0"}},
	} {
		t.Run(name, func(t *testing.T) {
			s.t = t
			repoID := s.repo(fmt.Sprintf("comb-%d", time.Now().UnixNano()))
			ids := map[string]string{}

			for _, r := range []mvnRow{
				{artifact: "a", version: "1.0", ext: "jar", ageDays: 100},
				{artifact: "a", version: "2.0", ext: "jar", ageDays: 90},
				{artifact: "a", version: "3.0", ext: "jar", ageDays: 80},
				{artifact: "a", version: "4.0", ext: "jar", ageDays: 70},
				{artifact: "b", version: "1.0", ext: "jar", ageDays: 60},
			} {
				ids[r.artifact+"/"+r.version], _ = s.mvn(repoID, r)
			}

			s.downloadedDaysAgo(ids["a/1.0"], 1)

			// keep_last_n 2 leaves a/1.0 and a/2.0; keep_since 85 the same two.
			if tc.policy.NamePattern == "" {
				for _, kept := range []string{"a/3.0", "a/4.0", "b/1.0"} {
					s.downloadedDaysAgo(ids[kept], 1)
				}
			}

			p := tc.policy
			p.RepositoryID = repoID
			s.runMatchesPreview(s.downloadPolicy(&p), ids, tc.gone...)
		})
	}
}

// A docker tag is used when it, its digest or a platform manifest under it was
// pulled.
func TestCleanupKeepsPulledDockerTags(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	repo := s.formatRepo("docker-pulls", "docker")
	blobID, _ := s.blob("manifest", time.Hour)

	manifest := func(digest string) string {
		s.t.Helper()

		var id string
		if err := s.pg.GetDB().QueryRowContext(context.Background(),
			`INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
			 VALUES ($1, 'app', $2, 'application/vnd.oci.image.manifest.v1+json', $3) RETURNING id`,
			repo.ID, digest, blobID).Scan(&id); err != nil {
			s.t.Fatalf("insert manifest: %v", err)
		}

		return id
	}
	tag := func(name, digest string) string {
		s.t.Helper()

		var id string
		if err := s.pg.GetDB().QueryRowContext(context.Background(),
			`INSERT INTO docker_tags (repository_id, image, name, manifest_digest, created_at, updated_at)
			 VALUES ($1, 'app', $2, $3, now() - interval '100 days', now() - interval '100 days') RETURNING id`,
			repo.ID, name, digest).Scan(&id); err != nil {
			s.t.Fatalf("insert tag: %v", err)
		}

		return id
	}

	ids := map[string]string{}

	for _, name := range []string{"by-tag", "by-digest", "by-child", "stale", "unpulled"} {
		index := manifest("sha256:" + name)
		ids[name] = tag(name, "sha256:"+name)

		if name == "by-child" {
			manifest("sha256:platform")
			s.exec(
				`INSERT INTO docker_manifest_refs (repository_id, manifest_id, digest, kind) VALUES ($1, $2, 'sha256:platform', 'manifest')`,
				repo.ID,
				index,
			)
		}
	}

	s.pg.CountDockerDownload(repo.ID, "app", "by-tag")
	s.pg.CountDockerDownload(repo.ID, "app", "sha256:by-digest")
	s.pg.CountDockerDownload(repo.ID, "app", "sha256:platform")
	s.pg.CountDockerDownload(repo.ID, "other", "unpulled")

	if err := s.pg.FlushDownloadCounts(context.Background()); err != nil {
		t.Fatal(err)
	}

	s.exec(`INSERT INTO docker_downloads (repository_id, image, reference, last_downloaded_at)
	        VALUES ($1, 'app', 'stale', now() - interval '40 days')`, repo.ID)

	p := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: repo.ID, KeepDownloadedSinceDays: new(30)})

	want := []string{ids["stale"], ids["unpulled"]}
	slices.Sort(want)

	if got := previewIDs(s.preview(p)); !slices.Equal(got, want) {
		t.Fatalf("preview = %v, want stale and unpulled %v (all %v)", got, want, ids)
	}

	if n, err := s.w.runPolicy(context.Background(), p); err != nil || n != 2 {
		t.Fatalf("runPolicy = %d, %v; want 2", n, err)
	}

	if n := s.count(`SELECT COUNT(*) FROM docker_tags WHERE repository_id = $1 AND name IN ('stale', 'unpulled')`, repo.ID); n != 0 {
		t.Errorf("%d unused tags survived", n)
	}
}

// A project default with the download rule cleans the repositories that record
// downloads and leaves the others alone, saying so.
func TestProjectCleanupSkipsFormatsWithoutDownloads(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	mavenID := s.repo("counted")
	raw := s.formatRepo("uncounted", "raw")
	old, _ := s.mvn(mavenID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 100})

	blobID, _ := s.blob("raw content", time.Hour)

	var rawID string
	if err := s.pg.GetDB().QueryRowContext(context.Background(),
		`WITH p AS (INSERT INTO packages (repository_id, format, name, name_key) VALUES ($1, 'raw', 'f', 'f') RETURNING id),
		      v AS (INSERT INTO package_versions (package_id, repository_id, version, version_key, created_at)
		            SELECT id, $1, '', '', now() - interval '100 days' FROM p RETURNING id)
		 INSERT INTO package_files (version_id, repository_id, path, filename, blob_id, created_at)
		 SELECT id, $1, 'f', 'f', $2, now() - interval '100 days' FROM v RETURNING id`,
		raw.ID, blobID).Scan(&rawID); err != nil {
		t.Fatal(err)
	}

	// keep_last_n 1 alone would keep both; the download rule selects the old jar.
	p := s.downloadPolicy(&models.CleanupPolicy{ProjectID: trashTestOrgID, KeepDownloadedSinceDays: new(30)})

	previews, err := s.w.PreviewProjectPolicy(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, pr := range previews {
		got[pr.Repository] = fmt.Sprintf("%d %s", pr.Rows, pr.Skipped)
	}

	if got["counted"] != "1 " || got["uncounted"] != "0 "+SkippedDownloadsNotRecorded {
		t.Fatalf("previews = %v", got)
	}

	n, err := s.w.runPolicy(context.Background(), p)
	if n != 1 || !errors.Is(err, ErrDownloadsNotRecorded) || !strings.Contains(err.Error(), "uncounted (raw)") {
		t.Fatalf("runPolicy = %d, %v; want 1 removed and the raw repository reported", n, err)
	}

	if s.rowExists(old) || !s.rowExists(rawID) {
		t.Errorf("maven row exists %t (want false), raw row %t (want true)", s.rowExists(old), s.rowExists(rawID))
	}
}

// A download that lands between selecting a row and deleting it still keeps it.
func TestCleanupRechecksDownloadsBeforeDeleting(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	repoID := s.repo("recheck")
	pulled, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 100})
	sibling, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "pom", ageDays: 100})
	unused, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "2.0", ext: "jar", ageDays: 100})

	p := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: repoID, KeepDownloadedSinceDays: new(30)})
	ctx := context.Background()

	repo, err := s.pg.GetRepositoryByID(ctx, repoID)
	if err != nil {
		t.Fatal(err)
	}

	tbl, _ := cleanupTableFor(repo.Format)

	selected, err := s.w.selectCandidates(ctx, p, tbl)
	if err != nil || len(selected) != 3 {
		t.Fatalf("selected %d rows, %v; want 3", len(selected), err)
	}

	s.downloadedDaysAgo(sibling, 0)

	n, err := s.w.deleteInChunks(ctx, p, repo, tbl, selected, newCleanupRun())
	if err != nil || n != 1 {
		t.Fatalf("deleteInChunks = %d, %v; want only the unused version", n, err)
	}

	if !s.rowExists(pulled) || !s.rowExists(sibling) || s.rowExists(unused) {
		t.Errorf("exists: jar %t, pom %t, unused %t", s.rowExists(pulled), s.rowExists(sibling), s.rowExists(unused))
	}
}

// After a restore or rebuild the downloads made since its source are unknown.
func TestRestartDownloadTrackingProtectsEverything(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	repoID := s.repo("restart")
	s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 100})

	p := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: repoID, KeepDownloadedSinceDays: new(30)})

	ctx := context.Background()

	repo, err := s.pg.GetRepositoryByID(ctx, repoID)
	if err != nil {
		t.Fatal(err)
	}

	tbl, _ := cleanupTableFor(repo.Format)

	selected, err := s.w.selectCandidates(ctx, p, tbl)
	if err != nil || len(selected) != 1 {
		t.Fatalf("selected %d rows, %v; want 1", len(selected), err)
	}

	if err := s.pg.RestartDownloadTracking(ctx); err != nil {
		t.Fatal(err)
	}

	// A run that had already selected its rows leaves them too.
	if n, err := s.w.deleteInChunks(ctx, p, repo, tbl, selected, newCleanupRun()); err != nil || n != 0 {
		t.Fatalf("deleteInChunks = %d, %v; want nothing removed", n, err)
	}

	if got := previewIDs(s.preview(p)); len(got) != 0 {
		t.Errorf("selected %v right after recording restarted", got)
	}
}

// Imports and replication keep the origin's creation time, so the window counts
// from the arrival here, which no writer can backdate.
func TestCleanupCountsFromArrivalNotCreation(t *testing.T) {
	s := newCleanupSeed(t)
	s.trackedFor(365)

	ctx := context.Background()
	mavenID := s.repo("imported")
	docker := s.formatRepo("imported-docker", "docker")

	files := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: mavenID, KeepDownloadedSinceDays: new(30)})
	tags := s.downloadPolicy(&models.CleanupPolicy{RepositoryID: docker.ID, KeepDownloadedSinceDays: new(30)})

	// Inserted today with a creation time of 400 days ago.
	jar, _ := s.mvn(mavenID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 400})

	var tagID string
	if err := s.pg.GetDB().QueryRowContext(ctx,
		`INSERT INTO docker_tags (repository_id, image, name, manifest_digest, created_at, updated_at, arrived_at)
		 VALUES ($1, 'app', 'old', 'sha256:one', now() - interval '400 days', now() - interval '400 days',
		         now() - interval '400 days') RETURNING id`, docker.ID).Scan(&tagID); err != nil {
		t.Fatal(err)
	}

	selects := func(p *models.CleanupPolicy, want ...string) {
		t.Helper()

		if got := previewIDs(s.preview(p)); !slices.Equal(got, want) {
			t.Errorf("preview = %v, want %v", got, want)
		}
	}
	nothingRemoved := func() {
		t.Helper()

		for _, p := range []*models.CleanupPolicy{files, tags} {
			selects(p)

			if n, err := s.w.runPolicy(ctx, p); err != nil || n != 0 {
				t.Errorf("runPolicy = %d, %v; want nothing removed", n, err)
			}
		}
	}

	nothingRemoved()
	s.arrivedDaysAgo(29)
	nothingRemoved()

	s.arrivedDaysAgo(31)
	selects(files, jar)
	selects(tags, tagID)

	// New content in an old row, as replication writes it, is a new arrival.
	blobID, _ := s.blob("replaced", time.Hour)
	s.exec(`UPDATE package_files SET blob_id = $2 WHERE id = $1`, jar, blobID)
	s.exec(`UPDATE docker_tags SET manifest_digest = 'sha256:two', created_at = now() - interval '400 days' WHERE id = $1`, tagID)
	nothingRemoved()

	s.arrivedDaysAgo(31)
	s.runMatchesPreview(files, map[string]string{"a/1.0": jar}, "a/1.0")

	if n, err := s.w.runPolicy(ctx, tags); err != nil || n != 1 {
		t.Errorf("runPolicy = %d, %v; want the tag removed", n, err)
	}
}
