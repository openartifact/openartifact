// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pomdeps"
)

const ccName = "commons-collections:commons-collections"

// chainsFixture is a hosted repository "apps", a maven proxy "central" and a
// second hosted repository "secret".
type chainsFixture struct {
	pg                    *PostgresDB
	apps, central, secret string
}

func newChainsFixture(t *testing.T) *chainsFixture {
	t.Helper()
	registerFixtures(t)

	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	f := &chainsFixture{
		pg: pg, apps: seedRepo(t, db, "apps", "maven"), central: seedRepo(t, db, "central", "maven"),
		secret: seedRepo(t, db, "secret", "maven"),
	}
	mustExec(t, db, `UPDATE repositories SET repo_type = 'proxy', upstream_url = 'https://repo.example/' WHERE id = $1`, f.central)

	return f
}

// pom writes a pom; coords is "group:artifact:version", parent "" or the same,
// body the rest of the project element.
func pom(coords, parent, body string) string {
	c := strings.Split(coords, ":")
	out := "<project>"

	if parent != "" {
		p := strings.Split(parent, ":")
		out += "<parent><groupId>" + p[0] + "</groupId><artifactId>" + p[1] + "</artifactId><version>" + p[2] + "</version></parent>"
	}

	return out + "<groupId>" + c[0] + "</groupId><artifactId>" + c[1] + "</artifactId><version>" + c[2] + "</version>" + body + "</project>"
}

// dep is one dependency element; version and scope may be "".
func dep(name, version, scope string) string {
	group, artifact, _ := strings.Cut(name, ":")
	out := "<dependency><groupId>" + group + "</groupId><artifactId>" + artifact + "</artifactId>"

	if version != "" {
		out += "<version>" + version + "</version>"
	}

	if scope != "" {
		out += "<scope>" + scope + "</scope>"
	}

	return out + "</dependency>"
}

func deps(d ...string) string { return "<dependencies>" + strings.Join(d, "") + "</dependencies>" }

func pomPath(coords string) string {
	c := strings.Split(coords, ":")

	return fmt.Sprintf("%s/%s/%s/%s-%s.pom", strings.ReplaceAll(c[0], ".", "/"), c[1], c[2], c[1], c[2])
}

// store puts a pom into a repository (cached when it is the proxy) and returns
// its source, not yet recorded.
func (f *chainsFixture) store(t *testing.T, repo, coords, content string) *models.PackageDependencySource {
	t.Helper()

	ctx := context.Background()
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	c := strings.Split(coords, ":")
	src := &models.PackageDependencySource{RepositoryID: repo, DependentName: c[0] + ":" + c[1], DependentVersion: c[2], SHA256: sha}

	blob, err := f.pg.EnsureBlob(ctx, sha, "application/xml", int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}

	if repo == f.central {
		entry := &models.ProxyCacheEntry{
			RepositoryID: repo, CacheKey: pomPath(coords), BlobKey: sha, StatusCode: 200, SizeBytes: int64(len(content)),
			ExpiresAt: time.Now().Add(time.Hour), Upstream: models.ProxyUpstream{URL: "https://repo.example/"},
		}
		if err := f.pg.UpsertProxyCacheEntry(ctx, entry); err != nil {
			t.Fatal(err)
		}

		src.CacheEntryID = entry.ID

		return src
	}

	artifact := &models.MavenArtifact{
		RepositoryID: repo, BlobID: blob, GroupID: c[0], ArtifactCoord: c[1], Version: c[2], Extension: "pom",
		RepoPath: pomPath(coords), SHA256: sha,
	}
	if err := f.pg.CreateMavenArtifact(ctx, artifact); err != nil {
		t.Fatal(err)
	}

	src.FileID = artifact.ID

	return src
}

// add stores a pom and records it, as an upload or a cache fill does.
func (f *chainsFixture) add(t *testing.T, repo, coords, parent, body string) {
	t.Helper()

	content := pom(coords, parent, body)
	if err := pomdeps.Record(context.Background(), f.pg, f.store(t, repo, coords, content), strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
}

// settle does what the worker does between uploads.
func (f *chainsFixture) settle(t *testing.T) {
	t.Helper()

	ctx := context.Background()

	for {
		n, err := f.pg.AnnouncePOMs(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}

		if n == 0 {
			break
		}
	}

	stale, err := f.pg.ListStalePOMs(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range stale {
		if err := pomdeps.Resolve(ctx, f.pg, p); err != nil {
			t.Fatal(err)
		}
	}

	if truncated, err := f.pg.RebuildMavenPulledIn(ctx); err != nil || truncated {
		t.Fatalf("rebuild: truncated %v, %v", truncated, err)
	}
}

func (f *chainsFixture) all() []string { return []string{f.apps, f.central, f.secret} }

// chains renders each chain as "repo:name@version(scope) > ...".
func (f *chainsFixture) chains(t *testing.T, readable []string, name, version string) []string {
	t.Helper()

	paths, truncated, err := pomdeps.Paths(context.Background(), f.pg, readable, name, version)
	if err != nil || truncated {
		t.Fatalf("paths: truncated %v, %v", truncated, err)
	}

	out := make([]string, 0, len(paths))

	for _, chain := range paths {
		steps := make([]string, len(chain))
		for i, s := range chain {
			steps[i] = s.Repository + ":" + s.Name + "@" + s.Version + "(" + s.Scope + ")"
		}

		out = append(out, strings.Join(steps, " > "))
	}

	slices.Sort(out)

	return out
}

func (f *chainsFixture) direct(t *testing.T, readable []string, name, version string) []string {
	t.Helper()

	rows, err := f.pg.ListPackageDependents(context.Background(), models.PackageDependentsOptions{
		Readable: readable, Name: name, Version: version, Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Repository + ":" + r.Name + "@" + r.Version + " " + r.ResolvedVersion
	}

	slices.Sort(out)

	return out
}

// The acceptance chain: a hosted app uses a cached library that uses the
// vulnerable version, the app's version coming from its parent and the
// library's from a cached BOM.
func TestMavenChainsThroughParentsAndBOMs(t *testing.T) {
	f := newChainsFixture(t)

	// The poms arrive before the parent and the BOM they name.
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", deps(dep("org.lib:bar", "", "")))
	f.add(t, f.central, "org.lib:bar:2.0", "", "<dependencyManagement>"+deps(
		"<dependency><groupId>org.lib</groupId><artifactId>bom</artifactId><version>7</version><type>pom</type><scope>import</scope></dependency>",
	)+"</dependencyManagement>"+deps(dep(ccName, "", "")))
	f.settle(t)

	if got := f.direct(t, f.all(), ccName, "2.0"); !slices.Equal(got, []string{"central:org.lib:bar@2.0 "}) {
		t.Fatalf("without the BOM the version is unresolved, not dropped: %v", got)
	}

	f.add(t, f.apps, "com.acme:parent:1", "", "<properties><bar.version>2.0</bar.version></properties><dependencyManagement>"+
		deps(dep("org.lib:bar", "${bar.version}", ""))+"</dependencyManagement>")
	f.add(t, f.central, "org.lib:bom:7", "", "<dependencyManagement>"+deps(dep(ccName, "2.0", ""))+"</dependencyManagement>")
	f.settle(t)

	chain := []string{"apps:com.acme:app@1.0(compile) > central:org.lib:bar@2.0(compile)"}
	if got := f.chains(t, f.all(), ccName, "2.0"); !slices.Equal(got, chain) {
		t.Fatalf("chains %v, want %v", got, chain)
	}

	if got := f.direct(t, f.all(), ccName, "2.0"); !slices.Equal(got, []string{"central:org.lib:bar@2.0 2.0"}) {
		t.Fatalf("direct %v", got)
	}

	if got := f.chains(t, f.all(), ccName, "3.0"); len(got) != 0 {
		t.Fatalf("another version: %v", got)
	}

	// Without the hosted repository neither the chain nor a count of it shows.
	noApps := []string{f.central, f.secret}
	if got := f.chains(t, noApps, ccName, "2.0"); len(got) != 0 {
		t.Fatalf("a hidden hosted package leaked: %v", got)
	}

	// The findings inbox agrees: walking down from the hosted package and the
	// precomputed table, each only through readable repositories.
	ctx := context.Background()

	keys, names, truncated, err := pomdeps.PulledBy(ctx, f.pg, f.all(), "com.acme:app")
	if err != nil || truncated || len(names) != 0 || !slices.Contains(keys, ccName+"@2.0") {
		t.Fatalf("pulled by %v %v %v %v", keys, names, truncated, err)
	}

	if keys, _, _, err := pomdeps.PulledBy(ctx, f.pg, noApps, "com.acme:app"); err != nil || len(keys) != 0 {
		t.Fatalf("a hidden package's dependencies leaked: %v %v", keys, err)
	}

	finding := []models.FindingCoordinates{{
		RepositoryID: f.central, ArtifactID: "commons-collections/commons-collections/2.0/commons-collections-2.0.jar",
		PackageName: "commons-collections/commons-collections/2.0/commons-collections-2.0.jar",
	}}

	got, err := f.pg.ListFindingPulledIn(ctx, f.all(), finding)
	if err != nil || got[0].Name != "com.acme:app" || got[0].Repository != "apps" || !got[0].Resolved {
		t.Fatalf("pulled in %+v %v", got, err)
	}

	if got, err := f.pg.ListFindingPulledIn(ctx, noApps, finding); err != nil || len(got) != 0 {
		t.Fatalf("a hidden hosted package leaked: %+v %v", got, err)
	}
}

// A parent kept in a repository the caller cannot read tells them nothing: the
// version it supplies stays unresolved and no chain is made through it.
func TestMavenChainsHideWhatHiddenParentsSupply(t *testing.T) {
	f := newChainsFixture(t)

	f.add(t, f.secret, "com.acme:parent:1", "", "<properties><cc.version>2.0</cc.version></properties>")
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", deps(dep(ccName, "${cc.version}", "")))
	f.settle(t)

	if got := f.direct(t, f.all(), ccName, "2.0"); !slices.Equal(got, []string{"apps:com.acme:app@1.0 2.0"}) {
		t.Fatalf("resolved %v", got)
	}

	if got := f.direct(t, []string{f.apps}, ccName, ""); !slices.Equal(got, []string{"apps:com.acme:app@1.0 "}) {
		t.Fatalf("the hidden parent's property leaked: %v", got)
	}
}

// Test, provided and optional dependencies count as the hosted package's own
// declaration only, and a cycle ends the walk.
func TestMavenChainsScopesAndCycles(t *testing.T) {
	f := newChainsFixture(t)

	f.add(t, f.apps, "com.acme:app:1.0", "", deps(dep("org.lib:tool", "1", "test"), dep("org.lib:a", "1", "")))
	f.add(t, f.central, "org.lib:tool:1", "", deps(dep(ccName, "2.0", "")))
	// a -> b -> a, and b reaches the library only for tests.
	f.add(t, f.central, "org.lib:a:1", "", deps(dep("org.lib:b", "1", "runtime")))
	f.add(t, f.central, "org.lib:b:1", "", deps(dep("org.lib:a", "1", ""), dep("org.lib:c", "1", "provided")))
	f.add(t, f.central, "org.lib:c:1", "", deps(dep(ccName, "2.0", "")))
	f.settle(t)

	want := []string{"apps:com.acme:app@1.0(test) > central:org.lib:tool@1(compile)"}
	if got := f.chains(t, f.all(), ccName, "2.0"); !slices.Equal(got, want) {
		t.Fatalf("chains %v, want %v", got, want)
	}

	if got := f.direct(t, f.all(), ccName, "2.0"); len(got) != 2 {
		t.Fatalf("both libraries declare it: %v", got)
	}

	if got := f.chains(t, f.all(), "org.lib:b", "1"); !slices.Equal(got,
		[]string{"apps:com.acme:app@1.0(compile) > central:org.lib:a@1(runtime)"}) {
		t.Fatalf("cycle %v", got)
	}

	keys, _, _, err := pomdeps.PulledBy(context.Background(), f.pg, f.all(), "com.acme:app")
	if err != nil || slices.Contains(keys, "org.lib:c@1") || !slices.Contains(keys, ccName+"@2.0") {
		t.Fatalf("pulled by %v %v", keys, err)
	}
}

// Poms read before chains existed are listed for another read, stored and
// cached alike, and reading them again makes the chain.
func TestMavenChainsBackfillOldPOMs(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)
	contents := map[string]string{
		"com.acme:app:1.0": pom("com.acme:app:1.0", "", deps(dep("org.lib:bar", "2.0", ""))),
		"org.lib:bar:2.0":  pom("org.lib:bar:2.0", "", deps(dep(ccName, "2.0", ""))),
	}

	for coords, repo := range map[string]string{"com.acme:app:1.0": f.apps, "org.lib:bar:2.0": f.central} {
		if err := pomdeps.Record(ctx, f.pg, f.store(t, repo, coords, contents[coords]), strings.NewReader(contents[coords])); err != nil {
			t.Fatal(err)
		}
	}

	// What migration 058 makes of the rows an older version wrote.
	mustExec(t, f.pg.GetDB(), `UPDATE package_dependency_sources SET parser = 1, model = NULL`)
	mustExec(t, f.pg.GetDB(), `UPDATE package_dependencies SET resolved_version = '', own_declared = ''`)

	hosted, err := f.pg.ListHostedPOMsWithoutDependencies(ctx, "", 10)
	if err != nil || len(hosted) != 1 {
		t.Fatalf("hosted pending %+v %v", hosted, err)
	}

	cached, err := f.pg.ListCachedPOMsWithoutDependencies(ctx, "", 10)
	if err != nil || len(cached) != 1 {
		t.Fatalf("cached pending %+v %v", cached, err)
	}

	for coords, src := range map[string]*models.PackageDependencySource{
		"com.acme:app:1.0": {
			RepositoryID: f.apps, FileID: hosted[0].FileID, DependentName: "com.acme:app", DependentVersion: "1.0", SHA256: hosted[0].SHA256,
		},
		"org.lib:bar:2.0": {
			RepositoryID: f.central, CacheEntryID: cached[0].CacheEntryID, DependentName: "org.lib:bar", DependentVersion: "2.0",
			SHA256: cached[0].SHA256,
		},
	} {
		if err := pomdeps.Record(ctx, f.pg, src, strings.NewReader(contents[coords])); err != nil {
			t.Fatal(err)
		}
	}

	f.settle(t)

	want := []string{"apps:com.acme:app@1.0(compile) > central:org.lib:bar@2.0(compile)"}
	if got := f.chains(t, f.all(), ccName, "2.0"); !slices.Equal(got, want) {
		t.Fatalf("chains %v", got)
	}
}

// The inbox filter keeps the findings a hosted package pulls in, and leaves the
// list unchanged without it.
func TestSecurityFindingsPulledIn(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)
	f.add(t, f.apps, "com.acme:app:1.0", "", deps(dep(ccName, "2.0", "")))

	for _, v := range []string{"2.0", "3.0"} {
		f.add(t, f.central, "commons-collections:commons-collections:"+v, "", "")
		path := pomPath("commons-collections:commons-collections:" + v)
		job := seedScanJob(t, f.pg.GetDB(), f.central, path, "vuln", "osv", "completed", time.Now())
		seedVulnResult(t, f.pg.GetDB(), job, `[{"id":"CVE-1","severity":"high"}]`, 0, 1, 0, 0, false)
	}

	f.settle(t)

	list := func(filter models.FindingFilter) []string {
		filter.Scope.All = true

		page, err := f.pg.ListSecurityFindings(
			ctx,
			models.FindingListParams{FindingFilter: filter, Types: models.FindingTypes(), Limit: 50},
		)
		if err != nil {
			t.Fatal(err)
		}

		out := []string{}

		for _, finding := range page.Findings {
			by := ""
			if finding.PulledInBy != nil {
				by = " by " + finding.PulledInBy.Name
			}

			out = append(out, finding.ArtifactID[strings.LastIndexByte(finding.ArtifactID, '/')+1:]+by)
		}

		slices.Sort(out)

		return out
	}

	yes, no := true, false
	pulled := "commons-collections-2.0.pom"
	other := "commons-collections-3.0.pom"

	for name, tc := range map[string]struct {
		filter models.FindingFilter
		want   []string
	}{
		"no filter":   {models.FindingFilter{}, []string{pulled, other}},
		"column":      {models.FindingFilter{Readable: f.all()}, []string{pulled + " by com.acme:app", other}},
		"pulled in":   {models.FindingFilter{Readable: f.all(), PulledIn: &yes}, []string{pulled + " by com.acme:app"}},
		"not pulled":  {models.FindingFilter{Readable: f.all(), PulledIn: &no}, []string{other}},
		"apps hidden": {models.FindingFilter{Readable: []string{f.central}, PulledIn: &yes}, []string{}},
		"by package": {
			models.FindingFilter{Readable: f.all(), PulledInKeys: []string{ccName + "@3.0"}, PulledInNames: []string{}}, []string{other},
		},
		"by a package that pulls nothing": {
			models.FindingFilter{Readable: f.all(), PulledInKeys: []string{}, PulledInNames: []string{}}, []string{},
		},
	} {
		if got := list(tc.filter); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A hidden parent decides nothing a caller sees, the optional flag included.
func TestMavenDependentsHideHiddenOptional(t *testing.T) {
	f := newChainsFixture(t)
	f.add(t, f.secret, "com.acme:parent:1", "", "<dependencyManagement>"+deps(
		"<dependency><groupId>commons-collections</groupId><artifactId>commons-collections</artifactId>"+
			"<version>2.0</version></dependency>")+"</dependencyManagement><properties><opt>true</opt></properties>")
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", deps(
		"<dependency><groupId>commons-collections</groupId><artifactId>commons-collections</artifactId>"+
			"<version>2.0</version><optional>${opt}</optional></dependency>"))
	f.settle(t)

	for _, tc := range []struct {
		readable []string
		optional bool
	}{{f.all(), true}, {[]string{f.apps}, false}} {
		rows, err := f.pg.ListPackageDependents(context.Background(), models.PackageDependentsOptions{
			Readable: tc.readable, Name: ccName, Limit: 10,
		})
		if err != nil || len(rows) != 1 || rows[0].Optional != tc.optional {
			t.Fatalf("readable %d: %+v %v", len(tc.readable), rows, err)
		}
	}
}

// Deleting a parent takes back what it supplied, and storing it again returns it.
func TestMavenChainsFollowDeletedParents(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)
	f.add(t, f.apps, "com.acme:parent:1", "", "<properties><cc.version>2.0</cc.version></properties>")
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", deps(dep(ccName, "${cc.version}", "")))
	f.settle(t)

	want := []string{"apps:com.acme:app@1.0 2.0"}
	if got := f.direct(t, f.all(), ccName, ""); !slices.Equal(got, want) {
		t.Fatalf("resolved %v", got)
	}

	if n, err := f.pg.MarkChangedPOMReferences(ctx); err != nil || n != 0 {
		t.Fatalf("nothing changed: %d, %v", n, err)
	}

	for _, step := range []struct {
		deleted string
		want    []string
	}{{"now()", []string{"apps:com.acme:app@1.0 "}}, {"NULL", want}} {
		mustExec(t, f.pg.GetDB(), `UPDATE package_files SET deleted_at = `+step.deleted+` WHERE path LIKE 'com/acme/parent/%'`)

		if n, err := f.pg.MarkChangedPOMReferences(ctx); err != nil || n != 1 {
			t.Fatalf("marked %d, %v", n, err)
		}

		f.settle(t)

		if got := f.direct(t, f.all(), ccName, ""); !slices.Equal(got, step.want) {
			t.Fatalf("deleted_at %s: %v, want %v", step.deleted, got, step.want)
		}
	}
}

// lateDelete deletes the parent between its lookup and the save.
type lateDelete struct {
	*PostgresDB

	before func()
}

func (s lateDelete) SaveResolvedPOM(
	ctx context.Context, p models.StalePOM, refs []string, seen map[string]string,
	incomplete bool, deps []models.PackageDependency,
) error {
	s.before()

	return s.PostgresDB.SaveResolvedPOM(ctx, p, refs, seen, incomplete, deps)
}

func TestMavenChainsNoticeAParentDeletedWhileResolving(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)
	f.add(t, f.apps, "com.acme:parent:1", "", "<properties><cc.version>2.0</cc.version></properties>")
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", deps(dep(ccName, "${cc.version}", "")))

	if _, err := f.pg.AnnouncePOMs(ctx, 100); err != nil {
		t.Fatal(err)
	}

	stale, err := f.pg.ListStalePOMs(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}

	store := lateDelete{f.pg, func() {
		mustExec(t, f.pg.GetDB(), `UPDATE package_files SET deleted_at = now() WHERE path LIKE 'com/acme/parent/%'`)
	}}

	for _, p := range stale {
		if err := pomdeps.Resolve(ctx, store, p); err != nil {
			t.Fatal(err)
		}
	}

	if n, err := f.pg.MarkChangedPOMReferences(ctx); err != nil || n != 1 {
		t.Fatalf("marked %d, %v", n, err)
	}

	f.settle(t)

	want := []string{"apps:com.acme:app@1.0 "}
	if got := f.direct(t, f.all(), ccName, ""); !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
}

// A later, complete resolution takes back what a cut one reported.
func TestMavenDependentsIncompleteClearsOnResolution(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)
	f.add(t, f.apps, "com.acme:parent:1", "", "")
	f.add(t, f.apps, "com.acme:app:1.0", "com.acme:parent:1", "")

	stale, err := f.pg.ListStalePOMs(ctx, "", 100)
	if err != nil || len(stale) != 1 {
		t.Fatalf("stale %d, %v", len(stale), err)
	}

	for _, cut := range []bool{true, false} {
		if err := f.pg.SaveResolvedPOM(ctx, stale[0], nil, nil, cut, nil); err != nil {
			t.Fatal(err)
		}

		want := 0
		if cut {
			want = 1
		}

		if n, err := f.pg.CountIncompletePackageDependencySources(ctx, f.all()); err != nil || n != want {
			t.Fatalf("cut %v: %d incomplete, %v", cut, n, err)
		}
	}
}

// Of the builds of a snapshot, the newest is the parent.
func TestMavenPOMModelOfASnapshotIsTheNewestBuild(t *testing.T) {
	ctx := context.Background()
	f := newChainsFixture(t)

	// Stored newest first, so neither upload order nor row ids decide.
	for _, b := range []struct {
		stamp string
		build int
	}{{"20260102.000000", 2}, {"20260101.000000", 1}, {"20251231.000000", 3}} {
		content := pom("g:parent:1-SNAPSHOT", "", "<properties><build>"+b.stamp+"</build></properties>")
		sum := sha256.Sum256([]byte(content))
		sha := hex.EncodeToString(sum[:])

		blob, err := f.pg.EnsureBlob(ctx, sha, "application/xml", int64(len(content)))
		if err != nil {
			t.Fatal(err)
		}

		artifact := &models.MavenArtifact{
			RepositoryID: f.apps, BlobID: blob, GroupID: "g", ArtifactCoord: "parent", Version: "1-SNAPSHOT", Extension: "pom",
			RepoPath: "g/parent/1-SNAPSHOT/parent-1-" + b.stamp + ".pom", SHA256: sha, IsSnapshot: true,
			SnapshotTimestamp: b.stamp, SnapshotBuildNumber: b.build,
		}
		if err := f.pg.CreateMavenArtifact(ctx, artifact); err != nil {
			t.Fatal(err)
		}

		src := &models.PackageDependencySource{
			RepositoryID: f.apps, FileID: artifact.ID, DependentName: "g:parent", DependentVersion: "1-SNAPSHOT", SHA256: sha,
		}
		if err := pomdeps.Record(ctx, f.pg, src, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}

	f.add(t, f.apps, "g:app:1", "g:parent:1-SNAPSHOT", deps(dep(ccName, "${build}", "")))
	f.settle(t)

	// Deleting the newest build leaves the one before it as the parent.
	for _, want := range []string{"20260102.000000", "20260101.000000"} {
		model, _, _, err := f.pg.GetMavenPOMModel(ctx, "g:parent", "1-SNAPSHOT", f.apps)
		if err != nil || !strings.Contains(string(model), want) {
			t.Fatalf("model %s %v, want %s", model, err, want)
		}

		if got := f.direct(t, f.all(), ccName, ""); !slices.Equal(got, []string{"apps:g:app@1 " + want}) {
			t.Fatalf("resolved %v, want %s", got, want)
		}

		mustExec(t, f.pg.GetDB(), `UPDATE package_files SET deleted_at = now() WHERE path LIKE '%' || $1 || '.pom'`, want)

		if _, err := f.pg.MarkChangedPOMReferences(ctx); err != nil {
			t.Fatal(err)
		}

		f.settle(t)
	}
}

// The inbox follows what a pom states alone only for readers who cannot read
// what resolving it used.
func TestMavenPulledInFollowsWhatTheReaderSees(t *testing.T) {
	const cc = "<dependency><groupId>commons-collections</groupId><artifactId>commons-collections</artifactId>"

	for name, tc := range map[string]struct {
		hidden, lib   string
		full, partial int
	}{
		// The hidden parent makes it optional, so only the pom alone passes it on.
		"optional from a parent": {
			"<properties><opt>true</opt></properties>",
			deps(cc + "<version>2.0</version><optional>${opt}</optional></dependency>"), 0, 1,
		},
		"test scope from a parent": {
			"<dependencyManagement>" + deps(cc+"<scope>test</scope></dependency>") + "</dependencyManagement>",
			deps(cc + "<version>2.0</version></dependency>"), 0, 1,
		},
		// Without the parent the version is unknown, which may be this one.
		"version from a parent": {
			"<dependencyManagement>" + deps(dep(ccName, "2.0", "")) + "</dependencyManagement>",
			deps(dep(ccName, "", "")), 1, 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChainsFixture(t)
			finding := []models.FindingCoordinates{{RepositoryID: f.central, PackageName: ccName, ArtifactID: "x", PackageVersion: "2.0"}}
			f.add(t, f.secret, "g:parent:1", "", tc.hidden)
			f.add(t, f.central, "g:b:1", "g:parent:1", tc.lib)
			f.add(t, f.apps, "com.acme:app:1.0", "", deps(dep("g:b", "1", "")))
			f.settle(t)

			for _, reader := range []struct {
				readable []string
				want     int
			}{{f.all(), tc.full}, {[]string{f.apps, f.central}, tc.partial}} {
				got, err := f.pg.ListFindingPulledIn(context.Background(), reader.readable, finding)
				if err != nil || len(got) != reader.want {
					t.Errorf("readable %d: %+v %v, want %d", len(reader.readable), got, err, reader.want)
				}
			}
		})
	}
}
