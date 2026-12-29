// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func putProxyEntry(t *testing.T, pg *PostgresDB, repo, key string, origin *models.ProxyCacheOrigin) *models.ProxyCacheEntry {
	t.Helper()

	e := &models.ProxyCacheEntry{
		RepositoryID: repo, CacheKey: key, BlobKey: "blobs/" + key, ContentType: "application/octet-stream",
		StatusCode: http.StatusOK, SizeBytes: 3, ExpiresAt: time.Now().Add(time.Hour), Origin: origin,
	}
	if err := pg.UpsertProxyCacheEntry(context.Background(), e); err != nil {
		t.Fatalf("UpsertProxyCacheEntry(%s): %v", key, err)
	}

	return e
}

func getProxyEntry(t *testing.T, pg *PostgresDB, repo, key string) *models.ProxyCacheEntry {
	t.Helper()

	e, err := pg.GetProxyCacheEntry(context.Background(), repo, key)
	if err != nil || e == nil {
		t.Fatalf("GetProxyCacheEntry(%s) = %v, %v", key, e, err)
	}

	return e
}

func TestUpsertProxyCacheEntryKeepsTheFirstFill(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "maven-origin", "maven")
	ctx := context.Background()
	first := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Microsecond)

	// A fill with an origin records it.
	putProxyEntry(t, pg, repo, "a/1/a-1.jar", &models.ProxyCacheOrigin{
		FilledAt: first, ActorType: models.ProxyActorUser, Username: "alice", IP: "203.0.113.7", UserAgent: "mvn/3.9",
	})

	got := getProxyEntry(t, pg, repo, "a/1/a-1.jar")
	if got.Origin == nil || got.Origin.ActorType != models.ProxyActorUser || got.Origin.Username != "alice" ||
		got.Origin.IP != "203.0.113.7" || got.Origin.UserAgent != "mvn/3.9" || !got.Origin.FilledAt.Equal(first) {
		t.Fatalf("origin = %+v, want alice's first fill", got.Origin)
	}

	// A refetch after expiry by someone else, and a write without an origin,
	// both keep the first fill.
	putProxyEntry(t, pg, repo, "a/1/a-1.jar", &models.ProxyCacheOrigin{
		FilledAt: time.Now().UTC(), ActorType: models.ProxyActorToken, TokenID: "tok-1", IP: "198.51.100.9", UserAgent: "curl/8",
	})
	putProxyEntry(t, pg, repo, "a/1/a-1.jar", nil)

	got = getProxyEntry(t, pg, repo, "a/1/a-1.jar")
	if got.Origin == nil || got.Origin.Username != "alice" || got.Origin.TokenID != "" || got.Origin.IP != "203.0.113.7" ||
		!got.Origin.FilledAt.Equal(first) {
		t.Fatalf("origin after refetch = %+v, want it unchanged", got.Origin)
	}

	// An anonymous fill stores the type with no user and no token.
	putProxyEntry(t, pg, repo, "b/1/b-1.jar", &models.ProxyCacheOrigin{
		FilledAt: first, ActorType: models.ProxyActorAnonymous, IP: "192.0.2.1",
	})

	anon := getProxyEntry(t, pg, repo, "b/1/b-1.jar")
	if anon.Origin == nil || anon.Origin.ActorType != models.ProxyActorAnonymous || anon.Origin.Username != "" ||
		anon.Origin.TokenID != "" {
		t.Fatalf("anonymous origin = %+v", anon.Origin)
	}

	// A row written without an origin stays unknown (nil), not an empty fill.
	putProxyEntry(t, pg, repo, "c/1/c-1.jar", nil)

	if legacy := getProxyEntry(t, pg, repo, "c/1/c-1.jar"); legacy.Origin != nil {
		t.Fatalf("origin of an entry stored without one = %+v, want nil", legacy.Origin)
	}

	// A 404 entry followed by a real fill takes the real fill's origin.
	if err := pg.UpsertProxyCacheEntry(ctx, &models.ProxyCacheEntry{
		RepositoryID: repo, CacheKey: "d/1/d-1.jar", StatusCode: http.StatusNotFound, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	putProxyEntry(t, pg, repo, "d/1/d-1.jar", &models.ProxyCacheOrigin{
		FilledAt: first, ActorType: models.ProxyActorUser, Username: "bob",
	})

	if d := getProxyEntry(t, pg, repo, "d/1/d-1.jar"); d.Origin == nil || d.Origin.Username != "bob" {
		t.Fatalf("origin after a negative entry = %+v, want bob", d.Origin)
	}
}

func TestTouchProxyCacheDownloadIsThrottled(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "maven-touch", "maven")
	ctx := context.Background()
	e := putProxyEntry(t, pg, repo, "a/1/a-1.jar", nil)

	if err := pg.TouchProxyCacheDownload(ctx, e.ID, time.Hour); err != nil {
		t.Fatal(err)
	}

	first := getProxyEntry(t, pg, repo, "a/1/a-1.jar").LastDownloadedAt
	if first == nil {
		t.Fatal("last_downloaded_at not recorded by the first touch")
	}

	// Within the window the stamp is not rewritten.
	if err := pg.TouchProxyCacheDownload(ctx, e.ID, time.Hour); err != nil {
		t.Fatal(err)
	}

	if again := getProxyEntry(t, pg, repo, "a/1/a-1.jar").LastDownloadedAt; again == nil || !again.Equal(*first) {
		t.Fatalf("last_downloaded_at = %v after a touch inside the window, want %v", again, first)
	}

	// Past the window it is refreshed.
	mustExec(t, pg.GetDB(), `UPDATE proxy_cache_entries SET last_downloaded_at = now() - interval '2 hours' WHERE id = $1`, e.ID)

	if err := pg.TouchProxyCacheDownload(ctx, e.ID, time.Hour); err != nil {
		t.Fatal(err)
	}

	if after := getProxyEntry(t, pg, repo, "a/1/a-1.jar").LastDownloadedAt; after == nil || time.Since(*after) > time.Minute {
		t.Fatalf("last_downloaded_at = %v, want it refreshed", after)
	}
}

func TestListProxyVersionFiles(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "maven-files", "maven")
	other := seedRepo(t, pg.GetDB(), "maven-other", "maven")
	ctx := context.Background()

	for _, k := range []string{"g/a/1.0/a-1.0.pom", "g/a/1.0/a-1.0.jar", "g/a/1.0.1/a-1.0.1.pom", "g/a/maven-metadata.xml"} {
		putProxyEntry(t, pg, repo, k, nil)
	}

	putProxyEntry(t, pg, other, "g/a/1.0/a-1.0.jar", nil)

	// A negative entry and a bodyless row are not cached files.
	if err := pg.UpsertProxyCacheEntry(ctx, &models.ProxyCacheEntry{
		RepositoryID: repo, CacheKey: "g/a/1.0/a-1.0-sources.jar", StatusCode: http.StatusNotFound, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	files, err := pg.ListProxyVersionFiles(ctx, repo, "g/a/1.0/", 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(files) != 2 || files[0].CacheKey == files[1].CacheKey {
		t.Fatalf("files under g/a/1.0/ = %+v, want the pom and the jar of this repository only", files)
	}

	for _, f := range files {
		if f.CacheKey != "g/a/1.0/a-1.0.pom" && f.CacheKey != "g/a/1.0/a-1.0.jar" || f.ID == "" || f.RepositoryID != repo {
			t.Fatalf("unexpected file %+v", f)
		}
	}

	// The limit bounds the result and the order is stable (by id).
	limited, err := pg.ListProxyVersionFiles(ctx, repo, "g/a/1.0/", 1)
	if err != nil || len(limited) != 1 || limited[0].ID != files[0].ID {
		t.Fatalf("limited = %+v, %v; want the first file %s", limited, err, files[0].ID)
	}

	// A prefix with LIKE metacharacters matches literally.
	if odd, err := pg.ListProxyVersionFiles(ctx, repo, "g/a/1_0/", 10); err != nil || len(odd) != 0 {
		t.Fatalf("prefix g/a/1_0/ = %+v, %v; want none", odd, err)
	}
}

func TestSecurityFindings_MetadataOnlyFilter(t *testing.T) {
	f := newSecurityFixture(t)

	job := seedScanJob(t, f.db, f.repoA, "com.acme:parent@1.0", "vuln", "osv", "completed", f.now.Add(-time.Minute))
	pomOnly := seedVulnResult(t, f.db, job, `[{"id":"CVE-1","severity":"HIGH","cvss":7.5}]`, 0, 1, 0, 0, false)
	mustExec(t, f.db, `UPDATE vuln_results SET metadata_only = true WHERE id = $1`, pomOnly)

	has := func(page *models.FindingPage, id string) bool {
		for _, fd := range page.Findings {
			if fd.ID == id {
				return true
			}
		}

		return false
	}

	yes, no := true, false

	all := listAll(t, f, models.FindingListParams{})
	onlyMeta := listAll(t, f, models.FindingListParams{MetadataOnly: &yes})
	withoutMeta := listAll(t, f, models.FindingListParams{MetadataOnly: &no})

	if !has(all, pomOnly) || !has(withoutMeta, f.ids["lodash"]) {
		t.Fatal("unfiltered list or metadata_only=false lost a finding")
	}

	if len(onlyMeta.Findings) != 1 || !has(onlyMeta, pomOnly) || !onlyMeta.Findings[0].MetadataOnly {
		t.Fatalf("metadata_only=true = %+v, want just the POM-only finding, flagged", onlyMeta.Findings)
	}

	if has(withoutMeta, pomOnly) || len(withoutMeta.Findings) != len(all.Findings)-1 {
		t.Fatalf("metadata_only=false kept the POM-only finding or dropped others: %d of %d", len(withoutMeta.Findings), len(all.Findings))
	}
}

// A file its upstream removed stays listed until it expires, and a fill since
// the row was read, even of the same bytes, is not marked.
func TestMarkProxyCacheEntryGone(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "npm-gone", "npm")
	ctx := context.Background()

	putProxyEntry(t, pg, repo, "lib", nil)
	seen := getProxyEntry(t, pg, repo, "lib")
	time.Sleep(time.Millisecond)
	putProxyEntry(t, pg, repo, "lib", nil) // refilled with the same bytes

	mark := func(e *models.ProxyCacheEntry) *models.ProxyCacheEntry {
		t.Helper()

		if err := pg.MarkProxyCacheEntryGone(ctx, repo, "lib", e.BlobKey, e.ExpiresAt); err != nil {
			t.Fatal(err)
		}

		return getProxyEntry(t, pg, repo, "lib")
	}

	current := mark(seen)
	if current.UpstreamGone {
		t.Fatal("a newer fill was marked")
	}

	if got := mark(current); !got.UpstreamGone || got.StatusCode != http.StatusOK {
		t.Fatalf("marked entry = gone %t, status %d; want gone and still 200", got.UpstreamGone, got.StatusCode)
	}

	keys, err := pg.ListCachedProxyKeys(ctx, repo, "lib", 10)
	if err != nil || len(keys) != 1 {
		t.Fatalf("cached keys = %v, %v; want the marked file", keys, err)
	}

	// An older server, during a rolling upgrade, fills the row again with a
	// statement that does not know the mark.
	if _, err := pg.GetDB().ExecContext(ctx,
		`UPDATE proxy_cache_entries SET expires_at = expires_at + interval '1 minute' WHERE repository_id = $1`, repo); err != nil {
		t.Fatal(err)
	}

	if getProxyEntry(t, pg, repo, "lib").UpstreamGone {
		t.Error("the mark applies to a later fill")
	}
}
