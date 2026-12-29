// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// recordingDependencies is the store of the dependencies uploaded poms declare.
type recordingDependencies struct {
	mu   sync.Mutex
	srcs []models.PackageDependencySource
	deps [][]models.PackageDependency
	err  error
}

func (r *recordingDependencies) ReplacePackageDependencies(
	_ context.Context,
	src *models.PackageDependencySource,
	deps []models.PackageDependency,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.srcs = append(r.srcs, *src)
	r.deps = append(r.deps, deps)

	return r.err
}

const dependentsPOM = `<project><modelVersion>4.0.0</modelVersion>
<groupId>com.acme</groupId><artifactId>app</artifactId><version>1.0</version>
<dependencies><dependency><groupId>org.example</groupId><artifactId>lib</artifactId><version>${project.version}</version></dependency></dependencies>
</project>`

func TestMavenUploadRecordsPOMDependencies(t *testing.T) {
	e := newMavenParentEnv(t)
	rec := &recordingDependencies{}
	e.handler.SetDependencyRecorder(rec)

	if w := e.put("com.acme", "app", "1.0", dependentsPOM); w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}

	if len(rec.srcs) != 1 {
		t.Fatalf("recorded %d poms, want 1", len(rec.srcs))
	}

	src := rec.srcs[0]
	if src.RepositoryID != "repo-1" || src.FileID == "" || src.CacheEntryID != "" ||
		src.DependentName != "com.acme:app" || src.DependentVersion != "1.0" || len(src.SHA256) != 64 {
		t.Fatalf("source %+v", src)
	}

	// ${project.version} of the uploaded pom is substituted.
	if len(rec.deps[0]) != 1 ||
		rec.deps[0][0].Name != "org.example:lib" || rec.deps[0][0].ResolvedVersion != "1.0" || rec.deps[0][0].Scope != "compile" {
		t.Fatalf("deps %+v", rec.deps[0])
	}
}

// A store failure and an unreadable pom must not fail the upload: the pom is
// stored and the backfill reads it again.
func TestMavenUploadSurvivesDependencyRecordingFailure(t *testing.T) {
	e := newMavenParentEnv(t)
	e.handler.SetDependencyRecorder(&recordingDependencies{err: errors.New("db down")})

	if w := e.put("com.acme", "app", "1.0", dependentsPOM); w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestMavenUploadRecordsPOMsOnly(t *testing.T) {
	e := newMavenParentEnv(t)
	rec := &recordingDependencies{}
	e.handler.SetDependencyRecorder(rec)

	for _, name := range []string{"app-1.0.jar", "app-1.0-sources.jar"} {
		w := httptest.NewRecorder()
		e.router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPut,
			"/repos/maven/r/com/acme/app/1.0/"+name, strings.NewReader("bytes")))

		if w.Code != http.StatusCreated {
			t.Fatalf("%s: status %d: %s", name, w.Code, w.Body.String())
		}
	}

	if len(rec.srcs) != 0 {
		t.Fatalf("only poms are read, recorded %+v", rec.srcs)
	}
}
