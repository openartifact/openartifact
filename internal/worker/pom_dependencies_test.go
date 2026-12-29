// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

// pomDepsFake lists the poms that were not recorded yet, in id order after the
// cursor, as the database does, and records what is stored for them.
type pomDepsFake struct {
	mu       sync.Mutex
	hosted   []models.PendingHostedPOM
	cached   []models.PendingCachedPOM
	done     map[string][]models.PackageDependency // by file or cache entry id
	sources  map[string]models.PackageDependencySource
	hostedQs int

	announce  int // newly read poms AnnouncePOMs reports once
	refChecks int
}

func newPomDepsFake() *pomDepsFake {
	return &pomDepsFake{done: map[string][]models.PackageDependency{}, sources: map[string]models.PackageDependencySource{}}
}

func (*pomDepsFake) GetDB() *sql.DB { return nil }

func (f *pomDepsFake) ReplacePackageDependencies(
	_ context.Context,
	src *models.PackageDependencySource,
	deps []models.PackageDependency,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	id := src.FileID + src.CacheEntryID
	f.done[id] = deps
	f.sources[id] = *src

	return nil
}

func (f *pomDepsFake) ListHostedPOMsWithoutDependencies(_ context.Context, after string, limit int) ([]models.PendingHostedPOM, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.hostedQs++

	var out []models.PendingHostedPOM

	for _, p := range f.hosted {
		if _, ok := f.done[p.FileID]; !ok && p.FileID > after && len(out) < limit {
			out = append(out, p)
		}
	}

	return out, nil
}

func (f *pomDepsFake) ListCachedPOMsWithoutDependencies(_ context.Context, after string, limit int) ([]models.PendingCachedPOM, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []models.PendingCachedPOM

	for _, p := range f.cached {
		if _, ok := f.done[p.CacheEntryID]; !ok && p.CacheEntryID > after && len(out) < limit {
			out = append(out, p)
		}
	}

	return out, nil
}

// The fake records no parents or BOMs, so there is nothing to resolve.
func (f *pomDepsFake) AnnouncePOMs(context.Context, int) (int, error) {
	n := f.announce
	f.announce = 0

	return n, nil
}

func (f *pomDepsFake) MarkChangedPOMReferences(context.Context) (int64, error) {
	f.refChecks++

	return 0, nil
}

func (*pomDepsFake) RebuildMavenPulledIn(context.Context) (bool, error) { return false, nil }

func (*pomDepsFake) ListStalePOMs(context.Context, string, int) ([]models.StalePOM, error) {
	return nil, nil
}

func (*pomDepsFake) GetMavenPOMModel(context.Context, string, string, string) ([]byte, string, string, error) {
	return nil, "", "", nil
}

func (*pomDepsFake) SaveResolvedPOM(
	context.Context, models.StalePOM, []string, map[string]string, bool, []models.PackageDependency,
) error {
	return nil
}

func pomWith(dep string) string {
	return `<project><groupId>g</groupId><artifactId>a</artifactId><version>1</version><dependencies><dependency>` +
		`<groupId>org.dep</groupId><artifactId>` + dep + `</artifactId><version>3</version></dependency></dependencies></project>`
}

func putBlob(b *formattest.BlobStore, content string) string {
	h := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(h[:])
	b.Blobs[sha] = []byte(content)

	return sha
}

func newPomDepsWorker(t *testing.T, db *pomDepsFake, blobs *formattest.BlobStore) *PomDependenciesWorker {
	t.Helper()

	w := NewPomDependenciesWorker(db, blobs, testLogger(t))
	w.lock = func(context.Context) (func(), bool, error) { return func() {}, true, nil }

	return w
}

func TestPomDependenciesPassReadsHostedAndCachedPOMs(t *testing.T) {
	db, blobs := newPomDepsFake(), formattest.NewBlobStore()

	// More than two batches, so the cursor has to advance.
	n := 2*pomDependenciesBatch + 5
	for i := range n {
		id := fmt.Sprintf("f%05d", i)
		db.hosted = append(db.hosted, models.PendingHostedPOM{
			FileID: id, RepositoryID: "r1", DependentName: "g:a", DependentVersion: id, SHA256: putBlob(blobs, pomWith("lib"+id)),
		})
	}

	db.cached = []models.PendingCachedPOM{{
		CacheEntryID: "c1", RepositoryID: "r2", CacheKey: "org/foo/foo/1.0/foo-1.0.pom", SHA256: putBlob(blobs, pomWith("cached")),
	}}

	pass, err := newPomDepsWorker(t, db, blobs).RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if pass.Recorded != n+1 || pass.Failed != 0 || pass.Busy {
		t.Fatalf("pass %+v", pass)
	}

	if got := db.done["f00000"]; len(got) != 1 || got[0].Name != "org.dep:libf00000" || got[0].DeclaredVersion != "3" {
		t.Fatalf("hosted deps %+v", got)
	}

	last := fmt.Sprintf("f%05d", n-1)
	if got := db.done[last]; len(got) != 1 || got[0].Name != "org.dep:lib"+last {
		t.Fatalf("last hosted pom was skipped: %+v", got)
	}

	src := db.sources["c1"]
	if src.DependentName != "org.foo:foo" || src.DependentVersion != "1.0" || src.RepositoryID != "r2" || src.CacheEntryID != "c1" {
		t.Fatalf("cached source %+v", src)
	}

	// Nothing is left: a second pass reads nothing.
	if pass, err = newPomDepsWorker(t, db, blobs).RunOnce(context.Background()); err != nil || pass.Recorded != 0 {
		t.Fatalf("second pass %+v, %v", pass, err)
	}
}

// A pom whose blob is gone fails alone: it is counted and left to the next
// pass, and the poms after it are still read. An unreadable pom is recorded
// (empty) so it is not read again.
func TestPomDependenciesPassSurvivesBadPOMs(t *testing.T) {
	db, blobs := newPomDepsFake(), formattest.NewBlobStore()
	db.hosted = []models.PendingHostedPOM{
		{FileID: "f1", RepositoryID: "r1", DependentName: "g:a", DependentVersion: "1", SHA256: strings.Repeat("0", 64)}, // no blob
		{FileID: "f2", RepositoryID: "r1", DependentName: "g:a", DependentVersion: "2", SHA256: putBlob(blobs, "<project><dependencies>")},
		{FileID: "f3", RepositoryID: "r1", DependentName: "g:a", DependentVersion: "3", SHA256: putBlob(blobs, pomWith("ok"))},
	}

	pass, err := newPomDepsWorker(t, db, blobs).RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if pass.Recorded != 2 || pass.Failed != 1 {
		t.Fatalf("pass %+v", pass)
	}

	if _, ok := db.done["f1"]; ok {
		t.Error("a pom that could not be read must stay pending")
	}

	if deps, ok := db.done["f2"]; !ok || len(deps) != 0 {
		t.Errorf("an unreadable pom is recorded empty: %v %v", ok, deps)
	}

	if len(db.done["f3"]) != 1 {
		t.Errorf("the pom after the failures was not read: %+v", db.done["f3"])
	}

	pending := []string{}

	for _, p := range db.hosted {
		if _, ok := db.done[p.FileID]; !ok {
			pending = append(pending, p.FileID)
		}
	}

	sort.Strings(pending)

	if len(pending) != 1 || pending[0] != "f1" {
		t.Fatalf("pending %v", pending)
	}
}

func TestPomDependenciesPassSkipsWhenAnotherReplicaHoldsTheLock(t *testing.T) {
	db, blobs := newPomDepsFake(), formattest.NewBlobStore()
	db.hosted = []models.PendingHostedPOM{{FileID: "f1", SHA256: putBlob(blobs, pomWith("x"))}}

	w := newPomDepsWorker(t, db, blobs)
	w.lock = func(context.Context) (func(), bool, error) { return func() {}, false, nil }

	pass, err := w.RunOnce(context.Background())
	if err != nil || !pass.Busy || pass.Recorded != 0 || db.hostedQs != 0 {
		t.Fatalf("pass %+v err %v queries %d", pass, err, db.hostedQs)
	}
}

// The scan for disappeared parents reads every pom, so newly read ones must not
// bring it forward.
func TestPomDependenciesChecksReferencesOncePerInterval(t *testing.T) {
	db := newPomDepsFake()
	w := newPomDepsWorker(t, db, formattest.NewBlobStore())

	pass := func(want int) {
		t.Helper()

		db.announce = 1

		if _, err := w.ResolveOnce(context.Background()); err != nil {
			t.Fatal(err)
		}

		if db.refChecks != want {
			t.Fatalf("checked %d times, want %d", db.refChecks, want)
		}
	}

	pass(1)
	pass(1)

	w.refsChecked = w.refsChecked.Add(-pomPulledInInterval)

	pass(2)
}
