// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestBundled(t *testing.T) {
	pom := func(artifact, version string) string {
		return "#Created by Maven\ngroupId=org.acme\nartifactId=" + artifact + "\nversion=" + version + "\n"
	}
	jar := func(files ...file) string { return string(zipBytes(t, files)) }
	nested := jar(file{"META-INF/maven/org.acme/lib/pom.properties", pom("lib", "1.2")})

	for _, tt := range []struct {
		name string
		data []byte
		want []string
	}{
		{"npm modules", tarGz(t, []file{
			{"package/package.json", `{"name":"app","version":"1.0.0"}`},
			{"package/node_modules/lodash/package.json", `{"name":"lodash","version":"4.17.20"}`},
			{"package/node_modules/a/node_modules/lodash/package.json", `{"name":"lodash","version":"4.17.20"}`},
			{"package/node_modules/@babel/core/package.json", `{"name":"@babel/core","version":"7.0.0"}`},
			{"package/node_modules/@babel/core/lib/package.json", `{"name":"no-module","version":"1"}`},
			{"package/node_modules/broken/package.json", `{`},
		}), []string{
			"npm lodash 4.17.20 [package/node_modules/lodash package/node_modules/a/node_modules/lodash]",
			"npm @babel/core 7.0.0 [package/node_modules/@babel/core]",
		}},
		{"a wheel with vendored distributions", zipBytes(t, []file{
			{"pip-24.dist-info/METADATA", "Name: pip\nVersion: 24\n"},
			{"pip/_vendor/urllib3-1.26.dist-info/METADATA", "Metadata-Version: 2.1\nName: urllib3\nVersion: 1.26\n\nName: body\n"},
		}), []string{"pypi urllib3 1.26 [pip/_vendor/urllib3-1.26.dist-info]"}},
		{"an sdist names only itself", tarGz(t, []file{{"x-1/x.egg-info/PKG-INFO", "Name: x\nVersion: 1\n"}}), nil},
		{"a war", zipBytes(t, []file{{"WEB-INF/lib/lib-1.2.jar", nested}, {"WEB-INF/lib/damaged.jar", "PK"}}), []string{"maven org.acme:lib 1.2 [WEB-INF/lib/lib-1.2.jar]", "truncated"}},
		{"a war in a war", zipBytes(t, []file{{"x.war", jar(file{"WEB-INF/lib/lib-1.2.jar", nested})}}), []string{"maven org.acme:lib 1.2 [x.war]"}},
		{"a shaded jar", zipBytes(t, []file{
			{"META-INF/maven/org.acme/shaded/pom.properties", pom("shaded", "3")},
			{"META-INF/maven/org.acme/unset/pom.properties", pom("unset", "${project.version}")},
		}), []string{"maven org.acme:shaded 3 [META-INF/maven/org.acme/shaded]"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Bundled(t.Context(), memSource("raw", "x", tt.data))
			if err != nil {
				t.Fatal(err)
			}

			var lines []string
			for _, d := range got.Deps {
				lines = append(lines, fmt.Sprintf("%s %s %s %v", d.Format, d.Name, d.Version, d.Paths))
			}

			if got.Truncated {
				lines = append(lines, "truncated")
			}

			if !slices.Equal(lines, tt.want) {
				t.Errorf("Bundled = %q, want %q", lines, tt.want)
			}
		})
	}
}

// A distribution fixes vulnerabilities without a new upstream version, so what
// its packages hold is not looked up by version.
func TestBundledSkipsDistributionPackages(t *testing.T) {
	module := file{"usr/lib/node_modules/lodash/package.json", `{"name":"lodash","version":"4.17.20"}`}

	for name, data := range map[string][]byte{
		"apk or pacman": tarGz(t, []file{{".PKGINFO", "pkgname = x\n"}, module}),
		"deb":           debBytes(t, "Package: x\nVersion: 1\nArchitecture: all\n"),
		"no archive":    []byte("text"),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := Bundled(t.Context(), memSource("raw", "x", data)); !errors.Is(err, ErrUnsupported) {
				t.Errorf("Bundled = %+v, %v; want ErrUnsupported", got, err)
			}
		})
	}
}

func TestBundledIsBounded(t *testing.T) {
	files := make([]file, MaxBundled+1)
	for i := range files {
		files[i] = file{fmt.Sprintf("node_modules/m%d/package.json", i), fmt.Sprintf(`{"name":"m%d","version":"1"}`, i)}
	}

	got, err := Bundled(t.Context(), memSource("npm", "x", tarGz(t, files)))
	if err != nil || !got.Truncated || len(got.Deps) != MaxBundled {
		t.Errorf("Bundled of too many = %+v, %v", got != nil && got.Truncated, err)
	}
}
