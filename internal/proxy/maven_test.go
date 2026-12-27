// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const mavenTestMetadata = `<?xml version="1.0"?>
<metadata><groupId>org.ex</groupId><artifactId>lib</artifactId>
<versioning><versions><version>1.0</version><version>2.0-SNAPSHOT</version></versions></versioning></metadata>`

func mavenFixture(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/maven2/"); {
		case p == "org/ex/lib/maven-metadata.xml":
			_, _ = io.WriteString(w, mavenTestMetadata)
		case p == "org/ex/many/maven-metadata.xml":
			_, _ = io.WriteString(w, "<metadata><versioning><versions><version>1.9</version><version>1.10-rc1</version>"+
				"<version>1.10</version><version>1.2</version></versions></versioning></metadata>")
		case p == "org/ex/broken/maven-metadata.xml":
			_, _ = io.WriteString(w, "<metadata><versioning><versions><version>1.0")
		case strings.HasSuffix(p, ".pom") || strings.HasSuffix(p, ".jar"):
			_, _ = io.WriteString(w, "file")
		default:
			http.NotFound(w, r)
		}
	})
	f.repo.Format = "maven"

	return f
}

// TestMavenCachedVersions: the versions of a maven proxy come from the cached
// artifact-level metadata, without publish times.
func TestMavenCachedVersions(t *testing.T) {
	ctx := context.Background()

	for _, tt := range []struct {
		name, pkg string
		fetch     bool
		want      []string
		missing   bool
	}{
		{name: "nothing cached", pkg: "org.ex:lib"},
		{name: "listed", pkg: "org.ex:lib", fetch: true, want: []string{"1.0", "2.0-SNAPSHOT"}},
		{name: "cached upstream 404", pkg: "org.ex:nope", fetch: true, missing: true},
		{name: "malformed document", pkg: "org.ex:broken", fetch: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := mavenFixture(t)
			if tt.fetch {
				dir := "org/ex/" + strings.TrimPrefix(tt.pkg, "org.ex:")
				f.do(http.MethodGet, dir+"/maven-metadata.xml")
			}

			list, ok := f.svc.CachedVersions(ctx, f.repo, tt.pkg)

			var got []string

			for _, v := range list {
				if !v.Published.IsZero() {
					t.Errorf("version %s claims publish time %v", v.Version, v.Published)
				}

				got = append(got, v.Version)
			}

			if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
				t.Errorf("CachedVersions = %v, %v; want %v", got, ok, tt.want)
			}

			if missing := f.svc.PackageMissing(ctx, f.repo, tt.pkg); missing != tt.missing {
				t.Errorf("PackageMissing = %v, want %v", missing, tt.missing)
			}
		})
	}
}

// TestMavenVersionOrder: the version list of a package is newest first by
// Maven's order, as the versions have no publish times.
func TestMavenVersionOrder(t *testing.T) {
	f := mavenFixture(t)
	f.do(http.MethodGet, "org/ex/many/maven-metadata.xml")

	list, err := f.svc.ListProxyVersions(context.Background(), f.repo, "org.ex:many")
	if err != nil {
		t.Fatal(err)
	}

	var got []string

	for _, v := range list.Versions {
		got = append(got, v.Version)
	}

	if want := []string{"1.10", "1.10-rc1", "1.9", "1.2"}; !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
}

// TestMavenCachedPOM: only a cached POM shows that a version exists.
func TestMavenCachedPOM(t *testing.T) {
	f := mavenFixture(t)

	for _, p := range []string{
		"org/ex/lib/3.0/lib-3.0.pom",
		"org/ex/lib/4.0/lib-4.0.jar",
		"org/ex/lib/5.0-SNAPSHOT/lib-5.0-20260101.000000-1.pom",
	} {
		f.do(http.MethodGet, p)
	}

	for _, tt := range []struct {
		name, pkg, version string
		want               bool
	}{
		{"release", "org.ex:lib", "3.0", true},
		{"timestamped snapshot", "org.ex:lib", "5.0-SNAPSHOT", true},
		{"jar only", "org.ex:lib", "4.0", false},
		{"not cached", "org.ex:lib", "9.0", false},
		{"other group", "org:lib", "3.0", false},
		{"not a coordinate", "org/ex/lib", "3.0", false},
		{"version with a path", "org.ex:lib", "3.0/lib-3.0.pom", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok, err := f.svc.CachedVersion(context.Background(), f.repo, tt.pkg, tt.version); err != nil || ok != tt.want {
				t.Errorf("CachedVersion(%q, %q) = %v, %v; want %v", tt.pkg, tt.version, ok, err, tt.want)
			}
		})
	}
}
