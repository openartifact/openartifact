// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func seedPOM(t *testing.T, pg *PostgresDB, repo, name, version, sha string) string {
	t.Helper()

	artifact := name[strings.IndexByte(name, ':')+1:]

	res, err := pg.writePackage(context.Background(), &PackageWrite{
		RepoID: repo, Format: "maven", Name: name, NameKey: name,
		PkgAttrs: map[string]any{"group_id": "com.acme", "artifact_id": artifact},
		Version:  version, VersionKey: version,
		Files: []FileWrite{
			{
				Path:     "com/acme/" + artifact + "/" + version + "/" + artifact + "-" + version + ".pom",
				Filename: artifact + "-" + version + ".pom",
				Blob:     BlobWrite{SHA256: sha, Key: "k-" + sha[:8], Size: 3},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pg.GetDB().ExecContext(context.Background(),
		`INSERT INTO maven_files (id, classifier, extension, is_snapshot) VALUES ($1, '', 'pom', false)`, res.Files[0].ID); err != nil {
		t.Fatal(err)
	}

	return res.Files[0].ID
}

func dependentIDs(t *testing.T, pg *PostgresDB, opts models.PackageDependentsOptions) []string {
	t.Helper()

	if opts.Limit == 0 {
		opts.Limit = 100
	}

	rows, err := pg.ListPackageDependents(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}

	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Name + "@" + r.Version + " " + r.DeclaredVersion + " " + r.Scope
	}

	return out
}

// depsFixture is two hosted maven repositories with poms: com.acme:app 1.0 and
// 2.0 in one, 1.0 in the other.
type depsFixture struct {
	pg                  *PostgresDB
	hosted, other       string
	app1, app2, foreign string
	shaA, shaB, shaC    string
}

func newDepsFixture(t *testing.T) *depsFixture {
	t.Helper()
	registerFixtures(t)

	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	f := &depsFixture{
		pg: pg, hosted: seedRepo(t, db, "deps-hosted", "maven"), other: seedRepo(t, db, "deps-other", "maven"),
		shaA: strings.Repeat("a", 64), shaB: strings.Repeat("b", 64), shaC: strings.Repeat("c", 64),
	}
	f.app1 = seedPOM(t, pg, f.hosted, "com.acme:app", "1.0", f.shaA)
	f.app2 = seedPOM(t, pg, f.hosted, "com.acme:app", "2.0", f.shaB)
	f.foreign = seedPOM(t, pg, f.other, "com.acme:app", "1.0", f.shaC)

	return f
}

func (f *depsFixture) record(t *testing.T, repo, file, version, sha string, deps ...models.PackageDependency) {
	t.Helper()

	err := f.pg.ReplacePackageDependencies(context.Background(), &models.PackageDependencySource{
		RepositoryID: repo, FileID: file, DependentName: "com.acme:app", DependentVersion: version, SHA256: sha,
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *depsFixture) dependents(t *testing.T, name, version string) []string {
	t.Helper()

	return dependentIDs(t, f.pg, models.PackageDependentsOptions{Readable: []string{f.hosted}, Name: name, Version: version})
}

// depOf is a dependency as the pom alone states it; a range stays unresolved.
func depOf(name, version, scope string) models.PackageDependency {
	d := models.PackageDependency{Name: name, DeclaredVersion: version, Scope: scope}
	if !strings.ContainsAny(version, "[](),") {
		d.ResolvedVersion = version
	}

	return d
}

const libName = "org.example:lib"

func TestPackageDependentsListing(t *testing.T) {
	ctx := context.Background()
	f := newDepsFixture(t)

	// The backfill sees every pom that was not read, in id order.
	pending, err := f.pg.ListHostedPOMsWithoutDependencies(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}

	if len(pending) != 3 || pending[0].DependentName != "com.acme:app" || pending[0].SHA256 == "" {
		t.Fatalf("pending %+v", pending)
	}

	if !slices.IsSortedFunc(pending, func(a, b models.PendingHostedPOM) int { return strings.Compare(a.FileID, b.FileID) }) {
		t.Fatalf("not in id order: %+v", pending)
	}

	if rest, err := f.pg.ListHostedPOMsWithoutDependencies(ctx, pending[0].FileID, 100); err != nil || len(rest) != 2 {
		t.Fatalf("after the first: %+v, %v", rest, err)
	}

	f.record(t, f.hosted, f.app1, "1.0", f.shaA, depOf(libName, "1.0", "compile"), depOf("junit:junit", "4", "test"))
	f.record(t, f.hosted, f.app2, "2.0", f.shaB, depOf(libName, "[1.0,2.0)", "compile"))
	f.record(t, f.other, f.foreign, "1.0", f.shaC, depOf(libName, "1.0", "compile"))

	want := []string{"com.acme:app@1.0 1.0 compile", "com.acme:app@2.0 [1.0,2.0) compile"}
	if got := f.dependents(t, libName, ""); !slices.Equal(got, want) {
		t.Fatalf("dependents %v, want %v (another repository's poms must not show)", got, want)
	}

	// A version filter keeps the unresolved ones: a range may include it.
	if got := f.dependents(t, libName, "1.0"); !slices.Equal(got, want) {
		t.Fatalf("version filter: %v", got)
	}

	if got := f.dependents(t, libName, "9"); !slices.Equal(got, want[1:]) {
		t.Fatalf("another version: %v", got)
	}

	page := models.PackageDependentsOptions{Readable: []string{f.hosted}, Name: libName, Limit: 1, Offset: 1}
	if got := dependentIDs(t, f.pg, page); !slices.Equal(got, want[1:]) {
		t.Fatalf("second page: %v", got)
	}

	// The id of a dependent is the row of its pom, which resolves like any row.
	rows, err := f.pg.ListPackageDependents(
		ctx,
		models.PackageDependentsOptions{Readable: []string{f.hosted}, Name: "junit:junit", Limit: 10},
	)
	if err != nil || len(rows) != 1 || rows[0].ID != f.app1 || rows[0].Scope != "test" {
		t.Fatalf("junit dependents %+v, %v", rows, err)
	}

	if d, err := f.pg.GetRepoComponentDetail(ctx, f.hosted, rows[0].ID); err != nil || d == nil || d.Version != "1.0" {
		t.Fatalf("the dependent's id must resolve to its row: %+v, %v", d, err)
	}
}

// overwrite makes the file hold the blob with the given digest, as an upload of
// the same coordinates does.
func (f *depsFixture) overwrite(t *testing.T, file, sha string) {
	t.Helper()

	ctx := context.Background()

	blob, err := f.pg.EnsureBlob(ctx, sha, "application/xml", 3)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.pg.GetDB().ExecContext(ctx, `UPDATE package_files SET blob_id = $1 WHERE id = $2`, blob, file); err != nil {
		t.Fatal(err)
	}
}

func (f *depsFixture) pending(t *testing.T) []string {
	t.Helper()

	rows, err := f.pg.ListHostedPOMsWithoutDependencies(context.Background(), "", 100)
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.FileID
	}

	slices.Sort(ids)

	return ids
}

func TestPackageDependentsReplace(t *testing.T) {
	f := newDepsFixture(t)

	f.record(t, f.hosted, f.app1, "1.0", f.shaA, depOf(libName, "1.0", "compile"), depOf("junit:junit", "4", "test"))
	f.record(t, f.hosted, f.app2, "2.0", f.shaB, depOf(libName, "[1.0,2.0)", "compile"))

	// The same pom again changes nothing, even if the caller's edges differ.
	f.record(t, f.hosted, f.app1, "1.0", f.shaA)

	if got := f.dependents(t, "junit:junit", ""); len(got) != 1 {
		t.Fatalf("an unchanged pom was read again: %v", got)
	}

	// A reader that finished late, with the digest the file held before, must
	// not replace the edges of the pom the file holds now.
	other := strings.Repeat("d", 64)
	f.overwrite(t, f.app1, other)
	f.record(t, f.hosted, f.app1, "1.0", f.shaA, depOf("stale:edge", "1", "compile"))

	if got := f.dependents(t, "stale:edge", ""); len(got) != 0 {
		t.Fatalf("an obsolete digest was recorded: %v", got)
	}

	// The upload of the new pom failed to record: the source still holds the old
	// digest, so the backfill lists the file again.
	if got := f.pending(t); !slices.Contains(got, f.app1) || slices.Contains(got, f.app2) {
		t.Fatalf("pending %v, want the overwritten pom and not the unchanged one", got)
	}

	// Reading the new pom replaces the edges of the old one.
	f.record(t, f.hosted, f.app1, "1.0", other, depOf(libName, "1.1", "runtime"))

	if got := f.dependents(t, "junit:junit", ""); len(got) != 0 {
		t.Fatalf("stale edge survived: %v", got)
	}

	if got := f.dependents(t, libName, "1.1"); len(got) != 2 {
		t.Fatalf("new edge missing: %v", got)
	}

	// A pom without dependencies is read all the same: it is not pending again.
	if got := f.pending(t); !slices.Equal(got, []string{f.foreign}) {
		t.Fatalf("pending after reading: %v", got)
	}
}

func TestPackageDependentsIncompleteAndTrash(t *testing.T) {
	ctx := context.Background()
	f := newDepsFixture(t)

	f.record(t, f.hosted, f.app1, "1.0", f.shaA, depOf(libName, "1.0", "compile"))

	err := f.pg.ReplacePackageDependencies(ctx, &models.PackageDependencySource{
		RepositoryID: f.hosted, FileID: f.app2, DependentName: "com.acme:app", DependentVersion: "2.0", SHA256: f.shaB, Incomplete: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	count := func(repo string) int {
		n, err := f.pg.CountIncompletePackageDependencySources(ctx, []string{repo})
		if err != nil {
			t.Fatal(err)
		}

		return n
	}

	if count(f.hosted) != 1 || count(f.other) != 0 {
		t.Fatalf("incomplete: %d in the repository, %d in the other", count(f.hosted), count(f.other))
	}

	// A pom in the trash is no dependent, nor does it make a list incomplete.
	if _, err := f.pg.GetDB().
		ExecContext(ctx, `UPDATE package_files SET deleted_at = now() WHERE id IN ($1, $2)`, f.app1, f.app2); err != nil {
		t.Fatal(err)
	}

	if got := f.dependents(t, libName, ""); len(got) != 0 || count(f.hosted) != 0 {
		t.Fatalf("trashed poms still count: %v, %d incomplete", got, count(f.hosted))
	}
}

// proxyDepsFixture is a maven proxy repository with the cached pom of
// com.acme:app 1.0.
type proxyDepsFixture struct {
	pg    *PostgresDB
	repo  string
	entry *models.ProxyCacheEntry
	sha   string
}

func newProxyDepsFixture(t *testing.T) *proxyDepsFixture {
	t.Helper()
	registerFixtures(t)

	ctx := context.Background()
	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	repo := seedRepo(t, db, "deps-proxy", "maven")

	if _, err := db.ExecContext(
		ctx,
		`UPDATE repositories SET repo_type = 'proxy', upstream_url = 'https://repo.example/' WHERE id = $1`,
		repo,
	); err != nil {
		t.Fatal(err)
	}

	f := &proxyDepsFixture{pg: pg, repo: repo, sha: strings.Repeat("e", 64)}
	f.fill(t, f.sha)

	return f
}

// fill caches the pom at the given digest, as a proxy fill does.
func (f *proxyDepsFixture) fill(t *testing.T, sha string) {
	t.Helper()

	ctx := context.Background()

	if _, err := f.pg.EnsureBlob(ctx, sha, "application/xml", 3); err != nil {
		t.Fatal(err)
	}

	f.entry = &models.ProxyCacheEntry{
		RepositoryID: f.repo, CacheKey: "com/acme/app/1.0/app-1.0.pom", BlobKey: sha, StatusCode: 200, SizeBytes: 3,
		ExpiresAt: time.Now().Add(time.Hour), Upstream: models.ProxyUpstream{URL: "https://repo.example/"},
	}
	if err := f.pg.UpsertProxyCacheEntry(ctx, f.entry); err != nil {
		t.Fatal(err)
	}

	if f.entry.ID == "" {
		t.Fatal("the upsert must set the entry id")
	}
}

func (f *proxyDepsFixture) record(t *testing.T, sha, lib string) {
	t.Helper()

	err := f.pg.ReplacePackageDependencies(context.Background(), &models.PackageDependencySource{
		RepositoryID: f.repo, CacheEntryID: f.entry.ID, DependentName: "com.acme:app", DependentVersion: "1.0", SHA256: sha,
	}, []models.PackageDependency{{Name: lib, DeclaredVersion: "1.0", Scope: "compile"}})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *proxyDepsFixture) pending(t *testing.T) []models.PendingCachedPOM {
	t.Helper()

	pending, err := f.pg.ListCachedPOMsWithoutDependencies(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}

	return pending
}

func (f *proxyDepsFixture) dependents(t *testing.T, lib string) []models.PackageDependent {
	t.Helper()

	rows, err := f.pg.ListPackageDependents(
		context.Background(),
		models.PackageDependentsOptions{Readable: []string{f.repo}, Name: lib, Limit: 10},
	)
	if err != nil {
		t.Fatal(err)
	}

	return rows
}

func TestPackageDependenciesOfProxyCache(t *testing.T) {
	f := newProxyDepsFixture(t)

	if pending := f.pending(t); len(pending) != 1 || pending[0].CacheEntryID != f.entry.ID || pending[0].CacheKey != f.entry.CacheKey ||
		pending[0].SHA256 != f.sha {
		t.Fatalf("pending %+v", pending)
	}

	// A digest the entry does not hold is not recorded.
	f.record(t, strings.Repeat("f", 64), "stale:edge")

	if pending := f.pending(t); len(pending) != 1 {
		t.Fatalf("a stale digest was recorded: %+v", pending)
	}

	f.record(t, f.sha, "org.example:lib")

	rows := f.dependents(t, "org.example:lib")
	if len(rows) != 1 || rows[0].ID != f.entry.ID || rows[0].Name != "com.acme:app" || rows[0].CachePath != f.entry.CacheKey {
		t.Fatalf("dependents %+v", rows)
	}

	if pending := f.pending(t); len(pending) != 0 {
		t.Fatalf("pending after reading: %+v", pending)
	}
}

// The upstream pom changed and the cache was filled again: the entry is listed
// for another read until its edges are replaced, and eviction takes them away.
func TestPackageDependenciesOfProxyRefillAndEviction(t *testing.T) {
	f := newProxyDepsFixture(t)
	f.record(t, f.sha, "org.example:lib")

	sha2 := strings.Repeat("9", 64)
	f.fill(t, sha2)

	if pending := f.pending(t); len(pending) != 1 || pending[0].SHA256 != sha2 {
		t.Fatalf("pending after a refill: %+v", pending)
	}

	f.record(t, sha2, "org.example:other")

	if pending := f.pending(t); len(pending) != 0 {
		t.Fatalf("pending after the second read: %+v", pending)
	}

	if rows := f.dependents(t, "org.example:lib"); len(rows) != 0 {
		t.Fatalf("an edge of the old pom survived: %+v", rows)
	}

	if err := f.pg.DeleteProxyCacheEntry(context.Background(), f.repo, f.entry.CacheKey); err != nil {
		t.Fatal(err)
	}

	if rows := f.dependents(t, "org.example:other"); len(rows) != 0 {
		t.Fatalf("dependents of an evicted entry: %+v", rows)
	}
}
