// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package raw

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

// rawPathDB is a rawDB that keeps the files by path.
type rawPathDB struct {
	*rawDB

	files map[string]*models.RawArtifact
}

func (d *rawPathDB) UpsertRawArtifact(_ context.Context, a *models.RawArtifact) error {
	d.files[a.Path] = a
	return nil
}

func (d *rawPathDB) GetRawArtifact(_ context.Context, _, path string) (*models.RawArtifact, error) {
	return d.files[path], nil
}

func (d *rawPathDB) DeleteRawArtifact(_ context.Context, _, path string) error {
	delete(d.files, path)
	return nil
}

func (d *rawPathDB) paths() []string {
	out := make([]string, 0, len(d.files))
	for p := range d.files {
		out = append(out, p)
	}

	slices.Sort(out)

	return out
}

func newRawPathHandler(t *testing.T, stored ...string) (*rawPathDB, func(method, path string) int) {
	t.Helper()

	db := &rawPathDB{&rawDB{DB: formattest.NewDB("raw")}, map[string]*models.RawArtifact{}}
	for _, p := range stored {
		db.files[p] = &models.RawArtifact{ID: p, Path: p}
	}

	h := NewHTTPHandler(formattest.NewLogger(t), db, formattest.NewBlobStore(), "http://localhost")

	return db, func(method, path string) int {
		return formattest.Do(h.RegisterRepoRoutes, formattest.Request(method, "/repos/myrepo/"+path, strings.NewReader("x"))).Code
	}
}

// A file is stored under its decoded path, and every valid escaping of the path
// reaches it.
func TestEscapedPaths(t *testing.T) {
	db, do := newRawPathHandler(t)

	for _, p := range []string{"g++.txt", "my%20file%20(1).txt"} {
		if c := do(http.MethodPut, p); c != http.StatusCreated {
			t.Fatalf("PUT %s = %d", p, c)
		}
	}

	if got, want := db.paths(), []string{"g++.txt", "my file (1).txt"}; !slices.Equal(got, want) {
		t.Fatalf("stored %q, want %q", got, want)
	}

	for _, p := range []string{"g++.txt", "g%2B%2B.txt", "my%20file%20(1).txt", "my%20file%20%281%29.txt"} {
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			if c := do(m, p); c != http.StatusOK {
				t.Errorf("%s %s = %d", m, p, c)
			}
		}
	}

	for _, p := range []string{"a/%2E%2E/b+(1)", "a%2F%2E%2E%2Fb(1)", "a%5Cb(1)", "a%2F%2Fb(1)"} {
		if c := do(http.MethodPut, p); c != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", p, c)
		}
	}

	if c := do(http.MethodDelete, "g%2B%2B.txt"); c != http.StatusNoContent || len(db.files) != 1 {
		t.Errorf("DELETE = %d, left %q", c, db.paths())
	}
}

// A file an older release stored under the path as sent stays reachable, and an
// upload of the same URL replaces it instead of adding a second file.
func TestFilesStoredUnderAnEscapedPath(t *testing.T) {
	const old = "my%20file%20(1).txt"

	db, do := newRawPathHandler(t, old)

	if c := do(http.MethodHead, old); c != http.StatusOK {
		t.Errorf("HEAD = %d", c)
	}

	if c := do(http.MethodPut, old); c != http.StatusCreated || !slices.Equal(db.paths(), []string{old}) {
		t.Errorf("PUT = %d, stored %q", c, db.paths())
	}

	if c := do(http.MethodGet, old); c != http.StatusOK {
		t.Errorf("GET = %d", c)
	}

	if c := do(http.MethodDelete, old); c != http.StatusNoContent || len(db.files) != 0 {
		t.Errorf("DELETE = %d, left %q", c, db.paths())
	}
}
