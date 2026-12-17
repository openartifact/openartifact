// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pomdeps

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

type fakeStore struct {
	src  *models.PackageDependencySource
	deps []models.PackageDependency
	err  error
}

func (f *fakeStore) ReplacePackageDependencies(
	_ context.Context,
	src *models.PackageDependencySource,
	deps []models.PackageDependency,
) error {
	f.src, f.deps = src, deps

	return f.err
}

const samplePOM = `<project>
  <groupId>com.acme</groupId><artifactId>app</artifactId><version>2.0</version>
  <properties><lib.version>1.4</lib.version></properties>
  <dependencies>
    <dependency><groupId>org.example</groupId><artifactId>lib</artifactId><version>${lib.version}</version></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>4.13</version><scope>test</scope></dependency>
    <dependency><groupId>org.example</groupId><artifactId>range</artifactId><version>[1.0,2.0)</version></dependency>
    <dependency><groupId>org.example</groupId><artifactId>managed</artifactId></dependency>
  </dependencies>
</project>`

func TestRecordStoresDeclaredDependencies(t *testing.T) {
	db := &fakeStore{}
	src := &models.PackageDependencySource{RepositoryID: "r", FileID: "f"}

	if err := Record(context.Background(), db, src, strings.NewReader(samplePOM)); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if db.src != src {
		t.Fatal("the source is passed on as given")
	}

	want := []models.PackageDependency{
		{Name: "org.example:lib", DeclaredVersion: "1.4", Scope: "compile"},
		{Name: "junit:junit", DeclaredVersion: "4.13", Scope: "test"},
		{Name: "org.example:range", DeclaredVersion: "[1.0,2.0)", Scope: "compile"},
		{Name: "org.example:managed", DeclaredVersion: "", Scope: "compile"},
	}

	if len(db.deps) != len(want) {
		t.Fatalf("deps %+v", db.deps)
	}

	for i := range want {
		if db.deps[i] != want[i] {
			t.Errorf("dep %d = %+v, want %+v", i, db.deps[i], want[i])
		}
	}
}

// A pom that cannot be parsed is still recorded, without dependencies, so the
// backfill does not read it again; the caller learns it was unreadable.
func TestRecordUnreadablePOMIsRecordedEmpty(t *testing.T) {
	db := &fakeStore{}

	err := Record(context.Background(), db, &models.PackageDependencySource{}, strings.NewReader("<project><dependencies>"))
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v, want ErrUnreadable", err)
	}

	if db.src == nil || len(db.deps) != 0 {
		t.Fatalf("an unreadable pom is recorded with no dependencies: src %v deps %v", db.src, db.deps)
	}
}

func TestRecordReportsStoreFailure(t *testing.T) {
	boom := errors.New("boom")

	err := Record(context.Background(), &fakeStore{err: boom}, &models.PackageDependencySource{}, strings.NewReader(samplePOM))
	if !errors.Is(err, boom) || errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}
