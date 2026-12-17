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

	return dependentIDs(t, f.pg, models.PackageDependentsOptions{RepoID: f.hosted, Name: name, Version: version})
}

func depOf(name, version, scope string) models.PackageDependency {
	return models.PackageDependency{Name: name, DeclaredVersion: version, Scope: scope}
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

	if got := f.dependents(t, libName, "1.0"); !slices.Equal(got, want[:1]) {
		t.Fatalf("exact version filter: %v", got)
	}

	page := models.PackageDependentsOptions{RepoID: f.hosted, Name: libName, Limit: 1, Offset: 1}
	if got := dependentIDs(t, f.pg, page); !slices.Equal(got, want[1:]) {
		t.Fatalf("second page: %v", got)
	}

	// The id of a dependent is the row of its pom, which resolves like any row.
	rows, err := f.pg.ListPackageDependents(ctx, models.PackageDependentsOptions{RepoID: f.hosted, Name: "junit:junit", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].ID != f.app1 || rows[0].Scope != "test" {
		t.Fatalf("junit dependents %+v, %v", rows, err)
	}

	if d, err := f.pg.GetRepoComponentDetail(ctx, f.hosted, rows[0].ID); err != nil || d == nil || d.Version != "1.0" {
		t.Fatalf("the dependent's id must resolve to its row: %+v, %v", d, err)
	}
}

func TestPackageDependentsReplaceAndTrash(t *testing.T) {
	ctx := context.Background()
	f := newDepsFixture(t)

	f.record(t, f.hosted, f.app1, "1.0", f.shaA, depOf(libName, "1.0", "compile"), depOf("junit:junit", "4", "test"))
	f.record(t, f.hosted, f.app2, "2.0", f.shaB, depOf(libName, "[1.0,2.0)", "compile"))

	// The same pom again changes nothing, even if the caller's edges differ.
	f.record(t, f.hosted, f.app1, "1.0", f.shaA)

	if got := f.dependents(t, "junit:junit", ""); len(got) != 1 {
		t.Fatalf("an unchanged pom was read again: %v", got)
	}

	// A pom that changed replaces its edges.
	f.record(t, f.hosted, f.app1, "1.0", strings.Repeat("d", 64), depOf(libName, "1.1", "runtime"))

	if got := f.dependents(t, "junit:junit", ""); len(got) != 0 {
		t.Fatalf("stale edge survived: %v", got)
	}

	if got := f.dependents(t, libName, "1.1"); len(got) != 1 {
		t.Fatalf("new edge missing: %v", got)
	}

	// A pom without dependencies is read all the same: it is not pending again.
	if pending, err := f.pg.ListHostedPOMsWithoutDependencies(
		ctx,
		"",
		100,
	); err != nil || len(pending) != 1 ||
		pending[0].FileID != f.foreign {
		t.Fatalf("pending after reading: %+v, %v", pending, err)
	}

	// A pom in the trash is no dependent.
	if _, err := f.pg.GetDB().ExecContext(ctx, `UPDATE package_files SET deleted_at = now() WHERE id = $1`, f.app1); err != nil {
		t.Fatal(err)
	}

	if got := f.dependents(t, libName, ""); !slices.Equal(got, []string{"com.acme:app@2.0 [1.0,2.0) compile"}) {
		t.Fatalf("trashed pom still listed: %v", got)
	}
}

func TestPackageDependenciesOfProxyCache(t *testing.T) {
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

	sha := strings.Repeat("e", 64)
	if _, err := pg.EnsureBlob(ctx, sha, "application/xml", 3); err != nil {
		t.Fatal(err)
	}

	entry := &models.ProxyCacheEntry{
		RepositoryID: repo, CacheKey: "com/acme/app/1.0/app-1.0.pom", BlobKey: sha, StatusCode: 200, SizeBytes: 3,
		ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := pg.UpsertProxyCacheEntry(ctx, entry); err != nil {
		t.Fatal(err)
	}

	if entry.ID == "" {
		t.Fatal("the upsert must set the entry id")
	}

	pending, err := pg.ListCachedPOMsWithoutDependencies(ctx, "", 10)
	if err != nil || len(pending) != 1 || pending[0].CacheEntryID != entry.ID || pending[0].CacheKey != entry.CacheKey ||
		pending[0].SHA256 != sha {
		t.Fatalf("pending %+v, %v", pending, err)
	}

	err = pg.ReplacePackageDependencies(ctx, &models.PackageDependencySource{
		RepositoryID: repo, CacheEntryID: entry.ID, DependentName: "com.acme:app", DependentVersion: "1.0", SHA256: sha,
	}, []models.PackageDependency{{Name: "org.example:lib", DeclaredVersion: "1.0", Scope: "compile"}})
	if err != nil {
		t.Fatal(err)
	}

	rows, err := pg.ListPackageDependents(ctx, models.PackageDependentsOptions{RepoID: repo, Name: "org.example:lib", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].ID != entry.ID || rows[0].Name != "com.acme:app" {
		t.Fatalf("dependents %+v, %v", rows, err)
	}

	if pending, err := pg.ListCachedPOMsWithoutDependencies(ctx, "", 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after reading: %+v, %v", pending, err)
	}

	// Evicting the entry takes its edges with it.
	if err := pg.DeleteProxyCacheEntry(ctx, repo, entry.CacheKey); err != nil {
		t.Fatal(err)
	}

	if rows, err := pg.ListPackageDependents(
		ctx,
		models.PackageDependentsOptions{RepoID: repo, Name: "org.example:lib", Limit: 10},
	); err != nil ||
		len(rows) != 0 {
		t.Fatalf("dependents of an evicted entry: %+v, %v", rows, err)
	}
}
