// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

type recordedPOM struct {
	src  models.PackageDependencySource
	deps []models.PackageDependency
}

type pomRecorder struct {
	mu   sync.Mutex
	poms []recordedPOM
	err  error
}

func (r *pomRecorder) ReplacePackageDependencies(
	_ context.Context,
	src *models.PackageDependencySource,
	deps []models.PackageDependency,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.poms = append(r.poms, recordedPOM{*src, deps})

	return r.err
}

const cachedPOM = `<project><groupId>org.foo</groupId><artifactId>foo</artifactId><version>1.0</version>
<dependencies><dependency><groupId>org.bar</groupId><artifactId>bar</artifactId><version>2.1</version><scope>runtime</scope></dependency></dependencies>
</project>`

func TestServe_CachedPOMRecordsItsDependencies(t *testing.T) {
	f := newFixture(t, okBody(cachedPOM))
	rec := &pomRecorder{}
	f.svc.WithDependencyRecorder(rec)

	if w := f.do(http.MethodGet, "org/foo/foo/1.0/foo-1.0.pom"); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}

	if len(rec.poms) != 1 {
		t.Fatalf("recorded %d poms, want 1", len(rec.poms))
	}

	got := rec.poms[0]
	e := f.db.entry("repo-1", "org/foo/foo/1.0/foo-1.0.pom")

	if got.src.RepositoryID != "repo-1" || got.src.CacheEntryID != e.ID || got.src.FileID != "" ||
		got.src.DependentName != "org.foo:foo" || got.src.DependentVersion != "1.0" || got.src.SHA256 != sum(cachedPOM) {
		t.Fatalf("source %+v", got.src)
	}

	if len(got.deps) != 1 || got.deps[0].Name != "org.bar:bar" || got.deps[0].ResolvedVersion != "2.1" || got.deps[0].Scope != "runtime" {
		t.Fatalf("deps %+v", got.deps)
	}

	// A hit is not a fill: nothing is read again.
	f.do(http.MethodGet, "org/foo/foo/1.0/foo-1.0.pom")

	if len(rec.poms) != 1 {
		t.Fatalf("a cache hit recorded again: %d", len(rec.poms))
	}
}

func TestServe_OnlyMavenPOMsAreRecorded(t *testing.T) {
	f := newFixture(t, okBody(cachedPOM))
	rec := &pomRecorder{}
	f.svc.WithDependencyRecorder(rec)

	f.do(http.MethodGet, "org/foo/foo/1.0/foo-1.0.jar")
	f.do(http.MethodGet, "org/foo/foo/maven-metadata.xml")

	f.repo.Format = "npm"
	f.do(http.MethodGet, "org/foo/foo/1.0/foo-1.0.pom")

	if len(rec.poms) != 0 {
		t.Fatalf("recorded %+v", rec.poms)
	}
}

// A failure to record must not fail the request that filled the cache.
func TestServe_RecordingFailureDoesNotFailTheFill(t *testing.T) {
	f := newFixture(t, okBody(cachedPOM))
	f.svc.WithDependencyRecorder(&pomRecorder{err: errors.New("db down")})

	w := f.do(http.MethodGet, "org/foo/foo/1.0/foo-1.0.pom")
	if w.Code != http.StatusOK || w.Body.String() != cachedPOM {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
}

func TestCachedPOMSource(t *testing.T) {
	src, ok := CachedPOMSource("r", "e", "org/foo/foo/1.0/foo-1.0.pom", "abc")
	if !ok || src.DependentName != "org.foo:foo" || src.DependentVersion != "1.0" || src.CacheEntryID != "e" || src.SHA256 != "abc" {
		t.Fatalf("src %+v ok %v", src, ok)
	}

	for _, key := range []string{"org/foo/foo/1.0/foo-1.0.jar", "org/foo/foo/maven-metadata.xml", "foo.pom"} {
		if _, ok := CachedPOMSource("r", "e", key, "abc"); ok {
			t.Errorf("%s is not a package pom", key)
		}
	}
}
