// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDeclaredDependencies(t *testing.T) {
	t.Parallel()

	const pom = `<project>
  <modelVersion>4.0.0</modelVersion>
  <parent><groupId>org.demo</groupId><artifactId>parent</artifactId><version>7</version></parent>
  <artifactId>app</artifactId>
  <version>2.0</version>
  <properties>
    <guava.version>31.1-jre</guava.version>
    <log.version>${guava.version}-log</log.version>
  </properties>
  <dependencyManagement>
    <dependencies>
      <dependency><groupId>org.managed</groupId><artifactId>only-managed</artifactId><version>9.9</version></dependency>
      <dependency><groupId>org.demo</groupId><artifactId>versioned-by-bom</artifactId><version>4.4</version></dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>${guava.version}</version></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>app-api</artifactId><version>${project.version}</version></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>${project.artifactId}-core</artifactId><version>1</version></dependency>
    <dependency><groupId>${project.groupId}</groupId><artifactId>sibling</artifactId><version>${project.parent.version}</version></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>versioned-by-bom</artifactId></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>no-version</artifactId></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>unresolved</artifactId><version>${from.parent.pom}</version></dependency>
    <dependency><groupId>${unknown.group}</groupId><artifactId>nameless</artifactId><version>1</version></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>ranged</artifactId><version>[1.0,2.0)</version></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>4.13</version><scope>test</scope></dependency>
    <dependency><groupId>javax.servlet</groupId><artifactId>servlet-api</artifactId><version>3.0</version><scope> provided </scope></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>app-api</artifactId><version>${project.version}</version></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>app-api</artifactId><version>${project.version}</version><scope>runtime</scope></dependency>
    <dependency><groupId>org.demo</groupId><artifactId>log</artifactId><version>${log.version}</version></dependency>
  </dependencies>
  <profiles>
    <profile><id>p</id>
      <dependencies><dependency><groupId>org.profile</groupId><artifactId>x</artifactId><version>1</version></dependency></dependencies>
    </profile>
  </profiles>
</project>`

	got, err := DeclaredDependencies(strings.NewReader(pom))
	if err != nil {
		t.Fatal(err)
	}

	type edge struct{ name, version, rng, scope string }

	want := []edge{
		{"com.google.guava:guava", "31.1-jre", "", "compile"},
		{"org.demo:app-api", "2.0", "", "compile"},
		{"org.demo:app-core", "1", "", "compile"},
		{"org.demo:sibling", "7", "", "compile"},
		{"org.demo:versioned-by-bom", "4.4", "", "compile"},
		{"org.demo:no-version", "", "", "compile"},
		{"org.demo:unresolved", "", "", "compile"},
		{"org.demo:ranged", "", "[1.0,2.0)", "compile"},
		{"junit:junit", "4.13", "", "test"},
		{"javax.servlet:servlet-api", "3.0", "", "provided"},
		{"org.demo:app-api", "2.0", "", "runtime"},
		{"org.demo:log", "31.1-jre-log", "", "compile"},
	}

	have := make([]edge, 0, len(got))
	for _, d := range got {
		have = append(have, edge{d.Name, d.Version, d.Range, d.Scope})
	}

	if !slices.Equal(have, want) {
		t.Fatalf("dependencies:\n got  %v\n want %v", have, want)
	}
}

func TestDeclaredDependenciesRejectsNonPOM(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{
		"not xml":      "plain text",
		"wrong root":   `<ivy-module><dependencies/></ivy-module>`,
		"cut document": `<project><dependencies><dependency>`,
	} {
		if _, err := DeclaredDependencies(strings.NewReader(in)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestDeclaredDependenciesNoDependencies(t *testing.T) {
	t.Parallel()

	got, err := DeclaredDependencies(
		strings.NewReader(`<project><groupId>g</groupId><artifactId>a</artifactId><version>1</version></project>`),
	)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want no dependencies and no error", got, err)
	}
}

// A pom whose property references expand past the bounds fails as a whole, and
// builds nothing that large on the way: one property of 2 KiB used by many
// dependencies would otherwise be copied into every one of them.
func TestDeclaredDependenciesBoundsExpansion(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", maxExpandedValue)

	cases := map[string]string{
		"one value too long": `<project><properties><big>` + long + `</big></properties><dependencies>` +
			`<dependency><groupId>g</groupId><artifactId>a-${big}</artifactId><version>1</version></dependency></dependencies></project>`,
		"all values together": `<project><properties><mid>` + long[:maxExpandedValue-8] + `</mid></properties><dependencies>` +
			strings.Repeat(`<dependency><groupId>g</groupId><artifactId>${mid}</artifactId><version>1</version></dependency>`, 5000) +
			`</dependencies></project>`,
	}

	for name, pom := range cases {
		if _, err := DeclaredDependencies(strings.NewReader(pom)); !errors.Is(err, ErrExpansionLimit) {
			t.Errorf("%s: err = %v, want ErrExpansionLimit", name, err)
		}
	}

	// A long value that no dependency expands is no problem.
	unused := `<project><properties><big>` + long + long + `</big></properties><dependencies>` +
		`<dependency><groupId>g</groupId><artifactId>a</artifactId><version>1</version></dependency></dependencies></project>`
	if got, err := DeclaredDependencies(strings.NewReader(unused)); err != nil || len(got) != 1 {
		t.Fatalf("unused long property: %v, %v", got, err)
	}
}

// An oversized value in a dependency pomDeps does not keep (test scope) must not
// cost the dependencies it does keep.
func TestPOMDepsIgnoresOversizedValueOfExcludedScope(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", maxExpandedValue+1)
	pom := `<project><properties><big>` + long + `</big></properties><dependencies>` +
		`<dependency><groupId>g</groupId><artifactId>t</artifactId><version>${big}</version><scope>test</scope></dependency>` +
		`<dependency><groupId>g</groupId><artifactId>lib</artifactId><version>1</version></dependency>` +
		`</dependencies></project>`

	var doc pomDoc
	if err := xml.Unmarshal([]byte(pom), &doc); err != nil {
		t.Fatal(err)
	}

	res, err := pomDeps(&doc)
	if err != nil {
		t.Fatalf("pomDeps: %v", err)
	}

	if len(res.Deps) != 1 || res.Deps[0].Name != "g:lib" || res.Deps[0].Version != "1" {
		t.Fatalf("deps = %v, want only g:lib:1", res.Deps)
	}

	// All scopes are still listed, so the same pom fails there.
	if _, err := DeclaredDependencies(strings.NewReader(pom)); !errors.Is(err, ErrExpansionLimit) {
		t.Errorf("DeclaredDependencies err = %v, want ErrExpansionLimit", err)
	}
}

// DeclaredDependencies is the resolution of a pom alone.
func DeclaredDependencies(r io.Reader) ([]POMDependency, error) {
	m, err := ReadPOM(r)
	if err != nil {
		return nil, err
	}

	res, err := ResolvePOM(m, "", nil)
	if err != nil {
		return nil, err
	}

	return res.Deps, nil
}

// A parent may name its own parent by one of its properties.
func TestResolvePOMExpandsParentVersionsFromTheDeclaringPOM(t *testing.T) {
	poms := map[string]string{
		"g:parent:1": `<project><parent><groupId>g</groupId><artifactId>grand</artifactId><version>${grand.version}</version></parent>` +
			`<artifactId>parent</artifactId><properties><grand.version>5</grand.version></properties></project>`,
		"g:grand:5": `<project><groupId>g</groupId><artifactId>grand</artifactId><version>5</version>` +
			`<properties><lib.version>2.0</lib.version></properties></project>`,
	}
	parse := func(content string) *POMModel {
		m, err := ReadPOM(strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}

		return m
	}

	child := parse(`<project><parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>` +
		`<artifactId>app</artifactId><dependencies><dependency><groupId>g</groupId><artifactId>lib</artifactId>` +
		`<version>${lib.version}</version></dependency></dependencies></project>`)

	res, err := ResolvePOM(child, "r", func(group, artifact, version string) (*POMModel, string, error) {
		content, ok := poms[group+":"+artifact+":"+version]
		if !ok {
			return nil, "", nil
		}

		return parse(content), "r", nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Deps) != 1 || res.Deps[0].Version != "2.0" {
		t.Fatalf("deps %+v", res.Deps)
	}
}

func TestResolvePOMReportsACutParentChain(t *testing.T) {
	// parent(i) has parent(i+1) up to the top one.
	level := func(i, top int) *POMModel {
		m := &POMModel{GroupID: "g", ArtifactID: fmt.Sprintf("p%d", i), Version: "1"}
		if i < top {
			m.Parent = &POMCoordinates{GroupID: "g", ArtifactID: fmt.Sprintf("p%d", i+1), Version: "1"}
		}

		return m
	}

	for _, tc := range []struct {
		top  int
		want bool
	}{{maxParentDepth, false}, {maxParentDepth + 1, true}} {
		res, err := ResolvePOM(level(0, tc.top), "r", func(_, artifact, _ string) (*POMModel, string, error) {
			i, err := strconv.Atoi(strings.TrimPrefix(artifact, "p"))
			return level(i, tc.top), "r", err
		})
		if err != nil || res.Truncated != tc.want {
			t.Errorf("%d parents: truncated %v, want %v, %v", tc.top, res.Truncated, tc.want, err)
		}
	}
}
