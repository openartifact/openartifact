// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// cacheEntry inserts a proxy cache entry that expired expiredAgo ago (a
// negative duration is the future); blobKey "" makes it a negative entry.
func (s *purgeSeed) cacheEntry(repoID, key, blobKey string, expiredAgo time.Duration) {
	s.t.Helper()

	var bk any
	if blobKey != "" {
		bk = blobKey
	}

	s.exec(`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, size_bytes, expires_at)
		VALUES ($1, $2, $3, 200, 1, now() - make_interval(secs => $4))`, repoID, key, bk, expiredAgo.Seconds())
}

func (s *purgeSeed) proxyRepo(name string, maxStale int) string {
	s.t.Helper()

	return s.createProxyRepo(&models.Repository{Name: name, Format: "npm", MaxStaleSeconds: maxStale})
}

func (s *purgeSeed) createProxyRepo(repo *models.Repository) string {
	s.t.Helper()

	org := trashTestOrgID
	repo.RepoType = "proxy"
	repo.ProjectID = &org
	repo.UpstreamURL = "https://example.com/"

	if err := s.pg.CreateRepository(context.Background(), repo); err != nil {
		s.t.Fatalf("CreateRepository(%s): %v", repo.Name, err)
	}

	return repo.ID
}

// Eviction honours the grace period and each repository's stale window, drops
// negative entries as soon as grace ends, keeps a blob another entry still
// points at and removes one nothing references, across several batches.
func TestProxyCacheEvictionBatches(t *testing.T) {
	s := newPurgeSeed(t)
	repo := s.proxyRepo("evict-npm", 3600)
	w := NewProxyCacheWorker(s.pg, s.blobs, testLogger(t))

	_, usedSHA := s.blob("still referenced", 48*time.Hour)
	_, goneSHA := s.blob("only expired entries", 48*time.Hour)

	// Within grace, within stale window (1h grace + 1h stale), fresh: all kept.
	s.cacheEntry(repo, "keep/grace", goneSHA, 30*time.Minute)
	s.cacheEntry(repo, "keep/stale", goneSHA, 90*time.Minute)
	s.cacheEntry(repo, "keep/fresh", usedSHA, -time.Hour)
	s.cacheEntry(repo, "keep/neg-grace", "", 30*time.Minute)

	// Past both windows: evicted. More than two batches worth.
	const expired = evictBatchSize*2 + 123

	for i := range expired {
		blob := goneSHA
		if i%2 == 1 {
			blob = usedSHA
		}

		s.cacheEntry(repo, fmt.Sprintf("old/%d", i), blob, 5*time.Hour)
	}

	// A negative entry is evicted as soon as grace ends, no stale window.
	s.cacheEntry(repo, "old/neg", "", 2*time.Hour)

	// goneSHA is still referenced by the kept "keep/grace" row: nothing is
	// deleted from storage yet.
	n, err := w.evict(context.Background())
	if err != nil {
		t.Fatalf("evict: %v", err)
	}

	if n != expired+1 {
		t.Fatalf("evicted %d entries, want %d", n, expired+1)
	}

	if left := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, repo); left != 4 {
		t.Fatalf("%d entries left, want the 4 kept ones", left)
	}

	if _, ok := s.blobs.Blobs[goneSHA]; !ok {
		t.Fatal("blob still referenced by kept entries was deleted from storage")
	}

	if _, ok := s.blobs.Blobs[usedSHA]; !ok {
		t.Fatal("blob referenced by a fresh entry was deleted from storage")
	}

	// Drop the kept references; a later run removes the now unreferenced blob.
	s.exec(`UPDATE proxy_cache_entries SET expires_at = now() - interval '5 hours' WHERE cache_key IN ('keep/grace', 'keep/stale')`)

	if _, err := w.evict(context.Background()); err != nil {
		t.Fatalf("second evict: %v", err)
	}

	s.sweep()

	if _, ok := s.blobs.Blobs[goneSHA]; ok {
		t.Fatal("blob with no remaining reference was not deleted from storage")
	}

	if _, ok := s.blobs.Blobs[usedSHA]; !ok {
		t.Fatal("blob referenced by a fresh entry was deleted from storage")
	}

	if left := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, repo); left != 2 {
		t.Fatalf("%d entries left after second run, want 2", left)
	}
}

// A cached file stays for the repository's max_stale_seconds past grace, a
// different repository with a shorter window loses the same age.
func TestProxyCacheEvictionPerRepoStaleWindow(t *testing.T) {
	s := newPurgeSeed(t)
	long := s.proxyRepo("evict-long", 7*24*3600)
	short := s.proxyRepo("evict-short", 60)
	w := NewProxyCacheWorker(s.pg, s.blobs, testLogger(t))

	_, sha := s.blob("stale content", 48*time.Hour)

	s.cacheEntry(long, "pkg", sha, 3*24*time.Hour)
	s.cacheEntry(short, "pkg", sha, 3*24*time.Hour)

	if _, err := w.evict(context.Background()); err != nil {
		t.Fatalf("evict: %v", err)
	}

	if s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, long) != 1 {
		t.Fatal("entry inside its repository's stale window was evicted")
	}

	if s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, short) != 0 {
		t.Fatal("entry past its repository's stale window was kept")
	}

	if _, ok := s.blobs.Blobs[sha]; !ok {
		t.Fatal("blob still referenced by the long-window entry was deleted")
	}
}

// A repository that retains its cached files never loses one to eviction, however
// long ago it expired, while its negative entries and the files of a repository
// without the setting still go. Both eviction paths (the worker's batched
// statement and the row-only fallback) keep the files.
func TestProxyCacheEvictionKeepsRetainedFiles(t *testing.T) {
	s := newPurgeSeed(t)
	retained := s.createProxyRepo(&models.Repository{Name: "evict-retained", Format: "raw", MaxStaleSeconds: 60, RetainCachedFiles: true})
	plain := s.createProxyRepo(&models.Repository{Name: "evict-plain", Format: "raw", MaxStaleSeconds: 60})
	w := NewProxyCacheWorker(s.pg, s.blobs, testLogger(t))

	_, sha := s.blob("distribution", 48*time.Hour)

	s.cacheEntry(retained, "dist/1.0.zip", sha, 5*365*24*time.Hour)
	s.cacheEntry(retained, "dist/missing.zip", "", 5*time.Hour)
	s.cacheEntry(plain, "dist/1.0.zip", sha, 5*365*24*time.Hour)

	if _, err := w.evict(context.Background()); err != nil {
		t.Fatalf("evict: %v", err)
	}

	if got := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1 AND blob_key IS NOT NULL`, retained); got != 1 {
		t.Fatalf("retained repository has %d cached files, want 1", got)
	}

	if got := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1 AND blob_key IS NULL`, retained); got != 0 {
		t.Fatalf("retained repository kept %d negative entries, want 0", got)
	}

	if got := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, plain); got != 0 {
		t.Fatalf("repository without the setting kept %d entries, want 0", got)
	}

	if _, ok := s.blobs.Blobs[sha]; !ok {
		t.Fatal("blob of a retained file was deleted from storage")
	}

	if n := w.deleteRowsOnly(context.Background()); n != 0 {
		t.Fatalf("row-only eviction deleted %d entries, want 0", n)
	}

	if got := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, retained); got != 1 {
		t.Fatalf("retained repository has %d entries after the row-only pass, want 1", got)
	}
}

// Retention deletes a cached file and its blob, but never a blob that another
// cache entry or a hosted package still references.
func TestProxyCacheRetentionKeepsSharedBlobs(t *testing.T) {
	s := newPurgeSeed(t)
	days := 30
	retained := s.createProxyRepo(&models.Repository{Name: "ret-npm", Format: "npm", CacheMaxIdleDays: &days})
	other := s.proxyRepo("ret-other", 3600)
	hosted := s.repo("ret-hosted")
	w := NewProxyCacheWorker(s.pg, s.blobs, testLogger(t))

	_, own := s.blob("only this proxy", 48*time.Hour)
	_, cached := s.blob("also in another proxy", 48*time.Hour)
	publishedID, published := s.blob("also published", 48*time.Hour)
	s.maven(hosted, publishedID)

	for key, sha := range map[string]string{"own": own, "cached": cached, "published": published} {
		s.cacheEntry(retained, key, sha, -time.Hour)
	}

	s.cacheEntry(other, "cached", cached, -time.Hour)
	s.exec(`UPDATE proxy_cache_entries SET created_at = now() - interval '40 days'`)

	w.evictSafely()
	s.sweep()

	if left := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, retained); left != 0 {
		t.Fatalf("%d files left in the repository with retention, want 0", left)
	}

	if left := s.count(`SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, other); left != 1 {
		t.Fatalf("a repository without retention has %d files, want 1", left)
	}

	if _, ok := s.blobs.Blobs[own]; ok {
		t.Fatal("blob nothing references was kept")
	}

	for name, sha := range map[string]string{"cache entry": cached, "hosted package": published} {
		if _, ok := s.blobs.Blobs[sha]; !ok {
			t.Errorf("blob referenced by a %s was deleted", name)
		}
	}
}
