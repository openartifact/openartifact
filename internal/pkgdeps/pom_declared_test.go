// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"slices"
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
