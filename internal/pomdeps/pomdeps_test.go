// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pomdeps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pkgdeps"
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

	if db.src.FileID != "f" || db.src.RepositoryID != "r" || db.src.Incomplete || src.Incomplete {
		t.Fatalf("source %+v", db.src)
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
		if got := db.deps[i]; got.Name != want[i].Name || got.DeclaredVersion != want[i].DeclaredVersion || got.Scope != want[i].Scope {
			t.Errorf("dep %d = %+v, want %+v", i, got, want[i])
		}
	}
}

// Only an exact version is a resolved one: a range and a version left to a parent
// stay unresolved.
func TestRecordResolvesExactVersionsOnly(t *testing.T) {
	db := &fakeStore{}

	if err := Record(context.Background(), db, &models.PackageDependencySource{}, strings.NewReader(samplePOM)); err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, d := range db.deps {
		got = append(got, d.ResolvedVersion)
	}

	if !slices.Equal(got, []string{"1.4", "4.13", "", ""}) {
		t.Fatalf("resolved %q", got)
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

	if db.src == nil || len(db.deps) != 0 || !db.src.Incomplete {
		t.Fatalf("an unreadable pom is recorded incomplete with no dependencies: src %v deps %v", db.src, db.deps)
	}
}

// A reader that fails is no malformed pom: nothing is recorded, so the pom is
// read again instead of staying empty for good.
func TestRecordReaderFailureRecordsNothing(t *testing.T) {
	db := &fakeStore{}
	boom := errors.New("connection reset")
	r := io.MultiReader(strings.NewReader("<project><dependencies><dependency><groupId>g</gr"), iotest.ErrReader(boom))

	err := Record(context.Background(), db, &models.PackageDependencySource{}, r)
	if !errors.Is(err, boom) || errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v, want the reader's error", err)
	}

	if db.src != nil {
		t.Fatalf("recorded %+v", db.src)
	}
}

// More dependencies than the cap are cut, and the pom is marked incomplete.
func TestRecordCutsAndFlagsTooManyDependencies(t *testing.T) {
	db := &fakeStore{}

	var b strings.Builder

	b.WriteString("<project><dependencies>")

	for i := range pkgdeps.MaxDeps + 5 {
		fmt.Fprintf(&b, "<dependency><groupId>g</groupId><artifactId>a%d</artifactId><version>1</version></dependency>", i)
	}

	b.WriteString("</dependencies></project>")

	if err := Record(context.Background(), db, &models.PackageDependencySource{}, strings.NewReader(b.String())); err != nil {
		t.Fatal(err)
	}

	if len(db.deps) != pkgdeps.MaxDeps || !db.src.Incomplete {
		t.Fatalf("%d deps, incomplete %v", len(db.deps), db.src.Incomplete)
	}
}

// A pom whose property references expand past the limits is unreadable and
// incomplete, not a failure of the store.
func TestRecordExpansionLimitIsUnreadable(t *testing.T) {
	db := &fakeStore{}
	pom := "<project><properties><big>" + strings.Repeat("x", 2048) + "</big></properties><dependencies>" +
		"<dependency><groupId>g</groupId><artifactId>${big}</artifactId><version>1</version></dependency></dependencies></project>"

	err := Record(context.Background(), db, &models.PackageDependencySource{}, strings.NewReader(pom))
	if !errors.Is(err, ErrUnreadable) || !errors.Is(err, pkgdeps.ErrExpansionLimit) || !db.src.Incomplete {
		t.Fatalf("err = %v, source %+v", err, db.src)
	}
}

func TestRecordReportsStoreFailure(t *testing.T) {
	boom := errors.New("boom")

	err := Record(context.Background(), &fakeStore{err: boom}, &models.PackageDependencySource{}, strings.NewReader(samplePOM))
	if !errors.Is(err, boom) || errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}
