// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package lockfile

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/safeyaml"
)

// jsDeps is what each JavaScript fixture installs from the registry: the same
// project locked by npm, pnpm 7, 8 and 9, Yarn 1 and Yarn 4 (acme-git, a GitHub
// dependency, and acme-local, a file: one, are left out; my-acme-pad is an
// alias of acme-pad). dev marks the development-only ones; Yarn records none.
// acme-react is a peer dependency of acme-store, which Yarn 1 does not record.
func jsDeps(dev, reactPeer bool) []Dep {
	by := func(names ...string) []string { return names }
	react := by("acme-store")
	if !reactPeer {
		react = nil
	}

	return []Dep{
		{Name: "@acme/is", Version: "4.6.0"},
		{Name: "acme-buffer", Version: "1.1.6", Dev: dev, RequiredBy: by("acme-kind")},
		{Name: "acme-envify", Version: "1.4.0", RequiredBy: by("acme-react")},
		{Name: "acme-even", Version: "1.0.0", Dev: dev},
		{Name: "acme-kind", Version: "3.2.2", Dev: dev, RequiredBy: by("acme-number")},
		{Name: "acme-number", Version: "3.0.0", Dev: dev, RequiredBy: by("acme-odd")},
		{Name: "acme-number", Version: "6.0.0", RequiredBy: by("acme-odd")},
		{Name: "acme-odd", Version: "0.1.2", Dev: dev, RequiredBy: by("acme-even")},
		{Name: "acme-odd", Version: "3.0.1", RequiredBy: by("acme-even")},
		{Name: "acme-pad", Version: "1.3.0"},
		{Name: "acme-react", Version: "18.2.0", RequiredBy: react},
		{Name: "acme-store", Version: "1.2.0"},
		{Name: "acme-tokens", Version: "4.0.0", RequiredBy: by("acme-envify")},
	}
}

// pyDeps is what each Python fixture installs from an index: the same project
// locked by uv, Poetry 2.2 and Poetry 1.8 (acme-six, a git dependency, and
// acme-local, a directory one, are left out; acme-json is an extra). dev marks
// the packages only the dev group needs; Poetry 1.8 records none.
func pyDeps(dev bool) []Dep {
	by := func(names ...string) []string { return names }

	return []Dep{
		{Name: "acme-certs", Version: "2026.10.23", RequiredBy: by("acme-http")},
		{Name: "acme-charset", Version: "3.5.2", RequiredBy: by("acme-http")},
		{Name: "acme-color", Version: "0.4.6", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-exc", Version: "1.3.1", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-http", Version: "2.32.3"},
		{Name: "acme-idna", Version: "3.20", RequiredBy: by("acme-http", "acme-local")},
		{Name: "acme-ini", Version: "2.3.1", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-json", Version: "5.10.0"},
		{Name: "acme-packaging", Version: "26.3", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-plug", Version: "1.7.0", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-test", Version: "8.3.3", Dev: dev},
		{Name: "acme-toml", Version: "2.5.0", Dev: dev, RequiredBy: by("acme-test")},
		{Name: "acme-typing", Version: "4.16.0", Dev: dev, RequiredBy: by("acme-exc")},
		{Name: "acme-url", Version: "2.8.0", RequiredBy: by("acme-http")},
	}
}

// noGraph is deps without the named packages and without requirers: what a
// lockfile that records no dependency graph gives.
func noGraph(deps []Dep, without ...string) []Dep {
	var out []Dep

	for _, d := range deps {
		if !slices.Contains(without, d.Name) {
			out = append(out, Dep{Name: d.Name, Version: d.Version, Dev: d.Dev})
		}
	}

	return out
}

func parseFile(t *testing.T, kind Kind, path string) []Dep {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	deps, err := Parse(kind, data)
	if err != nil {
		t.Fatalf("Parse %s: %v", path, err)
	}

	return deps
}

// TestParse: the registry packages of each lockfile, sorted and once each; local,
// linked, bundled and VCS or file dependencies are left out, an alias is named
// after the package it installs, and a version used outside development is not
// Dev.
func TestParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind Kind
		file string
		want []Dep
	}{
		{"composer.lock", Composer, "testdata/composer.lock", []Dep{
			{Name: "acme/console", Version: "v6.4.3", RequiredBy: []string{"acme/test-runner"}},
			{Name: "acme/http-client", Version: "7.8.1"},
			{Name: "acme/polyfill", Version: "v1.29.0", RequiredBy: []string{"acme/console", "acme/http-client"}},
			{Name: "acme/test-runner", Version: "10.5.10", Dev: true},
		}},
		{"package-lock.json v3", NPM, "testdata/package-lock.json", []Dep{
			{Name: "@acme/shared", Version: "3.4.21", RequiredBy: []string{"acme-bundler"}},
			{Name: "acme-bundler", Version: "5.1.4", Dev: true},
			{Name: "acme-minifier", Version: "0.19.12", RequiredBy: []string{"acme-bundler"}},
			{Name: "acme-pad", Version: "1.3.0"},
			{Name: "acme-width", Version: "4.2.3", RequiredBy: []string{"acme-pad"}},
		}},
		{"package-lock.json v1", NPM, "testdata/package-lock-v1.json", []Dep{
			{Name: "@acme/real", Version: "1.2.3"},
			{Name: "acme-log", Version: "2.6.9", RequiredBy: []string{"@acme/real", "acme-server"}},
			{Name: "acme-log", Version: "4.3.4", Dev: true, RequiredBy: []string{"@acme/real", "acme-server"}},
			{Name: "acme-server", Version: "4.18.2"},
		}},
		{"pnpm-lock.yaml v5.4", PNPM, "testdata/pnpm-lock-v5.yaml", jsDeps(true, true)},
		{"pnpm-lock.yaml v6.0", PNPM, "testdata/pnpm-lock-v6.yaml", jsDeps(true, true)},
		{"pnpm-lock.yaml v9.0", PNPM, "testdata/pnpm-lock.yaml", jsDeps(true, true)},
		// A boot document (config dependencies and pnpm itself, which every
		// install fetches) before the project's own.
		{"pnpm-lock.yaml with a boot document", PNPM, "testdata/pnpm-lock-boot.yaml", []Dep{
			{Name: "@pnpm/linux-x64", Version: "12.3.4", RequiredBy: []string{"pnpm"}},
			{Name: "acme-config", Version: "1.1.0"},
			{Name: "acme-even", Version: "1.0.0", Dev: true},
			{Name: "acme-pad", Version: "1.3.0"},
			{Name: "acme-width", Version: "4.2.3", RequiredBy: []string{"acme-pad"}},
			{Name: "pnpm", Version: "12.3.4"},
		}},
		{"yarn.lock v1", Yarn, "testdata/yarn-v1.lock", jsDeps(false, false)},
		{"yarn.lock berry", Yarn, "testdata/yarn.lock", jsDeps(false, true)},
		{"uv.lock", UV, "testdata/uv.lock", pyDeps(true)},
		{"poetry.lock 2.1", Poetry, "testdata/poetry.lock", pyDeps(true)},
		{"poetry.lock 2.0", Poetry, "testdata/poetry-1.8/poetry.lock", pyDeps(false)},
		// uv export and pip lock record no dependency graph and no groups: the
		// same project (uv exports no extra, so acme-json is not in it) and a
		// pip lock of acme-http and acme-test.
		{"pylock.toml uv", Pylock, "testdata/pylock.toml", noGraph(pyDeps(false), "acme-json")},
		{"pylock.toml pip", Pylock, "testdata/pylock-pip/pylock.toml",
			noGraph(pyDeps(false), "acme-json", "acme-color", "acme-exc", "acme-toml", "acme-typing")},
		// A workspace (acme-app, acme-helper) with a git crate (acme-cfg) and
		// a dev-dependency (acme-hex) Cargo.lock does not mark.
		{"Cargo.lock", Cargo, "testdata/Cargo.lock", []Dep{
			{Name: "acme-hex", Version: "0.4.3"},
			{Name: "acme-ident", Version: "1.0.27", RequiredBy: []string{"acme-macro", "acme-syn"}},
			{Name: "acme-itoa", Version: "1.0.11"},
			{Name: "acme-macro", Version: "1.0.107", RequiredBy: []string{"acme-quote", "acme-syn", "acme_serde_derive"}},
			{Name: "acme-memchr", Version: "2.7.4"},
			{Name: "acme-quote", Version: "1.0.47", RequiredBy: []string{"acme-syn", "acme_serde_derive"}},
			{Name: "acme-serde", Version: "1.0.210"},
			{Name: "acme-syn", Version: "2.0.119", RequiredBy: []string{"acme_serde_derive"}},
			{Name: "acme_serde_derive", Version: "1.0.210", RequiredBy: []string{"acme-serde"}},
		}},
		// A git gem (acme-color) and a path gem (acme-local, the project's own:
		// no requirer of acme-rack) are left out; the native builds of acme-xml
		// (added by hand in Bundler's format: Bundler 2.6 locks only the generic
		// one here) are one version with the generic one.
		{"Gemfile.lock", Bundler, "testdata/Gemfile.lock", []Dep{
			{Name: "acme-parse", Version: "1.8.1", RequiredBy: []string{"acme-xml"}},
			{Name: "acme-rack", Version: "3.1.8"},
			{Name: "acme-test", Version: "5.25.1"},
			{Name: "acme-xml", Version: "1.16.7"},
			{Name: "acme_build2", Version: "2.8.9", RequiredBy: []string{"acme-xml"}},
		}},
		// A project reference (shared) is left out and no requirer; acme.log
		// requires Acme.Log in another case.
		// A real go.sum (renamed): each module version once, the /go.mod-only
		// line of acme/mod included; two pseudo-versions.
		{"go.sum", GoSum, "testdata/go.sum", []Dep{
			{Name: "example.com/acme/exp", Version: "v0.0.0-20240613232115-7f521ea00fb8"},
			{Name: "example.com/acme/mod", Version: "v0.17.0"},
			{Name: "example.com/acme/quote", Version: "v1.5.2"},
			{Name: "example.com/acme/sampler", Version: "v1.3.0"},
			{Name: "example.com/acme/text", Version: "v0.0.0-20170915032832-14c0d48ead0c"},
			{Name: "example.com/acme/uuid", Version: "v1.6.0"},
		}},
		// Registry pins only: swift-collections is pinned from git.
		{"Package.resolved", Swift, "testdata/Package.resolved", []Dep{
			{Name: "acme.logging", Version: "1.9.0"},
			{Name: "acme.networking", Version: "2.4.1"},
		}},
		// Hosted packages only: flutter (sdk) and local_utils (path) are left
		// out; lints is a direct dev dependency.
		{"pubspec.lock", Pub, "testdata/pubspec.lock", []Dep{
			{Name: "http", Version: "1.2.1"},
			{Name: "http_parser", Version: "4.0.2"},
			{Name: "lints", Version: "4.0.0", Dev: true},
		}},
		// Repository packages only: acmeutils comes from GitHub. Requirers from
		// Requirements; R, methods and tools are not locked packages.
		{"renv.lock", CRAN, "testdata/renv.lock", []Dep{
			{Name: "R6", Version: "2.5.1", RequiredBy: []string{"httr"}},
			{Name: "askpass", Version: "1.2.0", RequiredBy: []string{"openssl"}},
			{Name: "curl", Version: "5.2.1", RequiredBy: []string{"httr"}},
			{Name: "httr", Version: "1.4.7"},
			{Name: "jsonlite", Version: "1.8.8", RequiredBy: []string{"httr"}},
			{Name: "mime", Version: "0.12", RequiredBy: []string{"httr"}},
			{Name: "openssl", Version: "2.1.1", RequiredBy: []string{"httr"}},
			{Name: "sys", Version: "3.4.2", RequiredBy: []string{"askpass"}},
		}},
		// By pod: Firebase/Analytics and Firebase/Core are Firebase, which does
		// not require itself; GoogleUtilities/Logger (quoted) is GoogleUtilities.
		// LocalKit (a path) is left out; SwiftyJSON comes from trunk and counts.
		{"Podfile.lock", CocoaPods, "testdata/Podfile.lock", []Dep{
			{Name: "Alamofire", Version: "5.9.1"},
			{Name: "Firebase", Version: "10.25.0"},
			{Name: "FirebaseAnalytics", Version: "10.25.0", RequiredBy: []string{"Firebase"}},
			{Name: "GoogleAppMeasurement", Version: "10.25.0", RequiredBy: []string{"FirebaseAnalytics"}},
			{Name: "GoogleUtilities", Version: "7.13.3", RequiredBy: []string{"FirebaseAnalytics"}},
			{Name: "SwiftyJSON", Version: "5.0.2"},
		}},
		{"packages.lock.json", NuGet, "testdata/packages.lock.json", []Dep{
			{Name: "Acme.Json", Version: "13.0.3"},
			{Name: "Acme.Log", Version: "4.0.0", RequiredBy: []string{"Acme.Log.Console"}},
			{Name: "Acme.Log.Console", Version: "6.0.0"},
			{Name: "acme.assert", Version: "2.9.2"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseFile(t, tc.kind, tc.file); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("deps =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestParseRejects(t *testing.T) {
	for name, data := range map[string]string{
		"empty":      "",
		"array":      "[]",
		"not JSON":   "{",
		"wrong type": `{"packages": "x"}`,
	} {
		for _, kind := range []Kind{Composer, NPM} {
			if _, err := Parse(kind, []byte(data)); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s %s: err = %v, want ErrInvalid", kind, name, err)
			}
		}
	}

	for _, tc := range []struct {
		name string
		kind Kind
		data string
	}{
		{"pnpm empty", PNPM, ""},
		{"pnpm sequence", PNPM, "- a\n- b\n"},
		{"pnpm without lockfileVersion", PNPM, "packages:\n  /a@1.0.0: {}\n"},
		{"pnpm not YAML", PNPM, "a: [\n"},
		{"pnpm wrong type", PNPM, "lockfileVersion: '9.0'\npackages: x\n"},
		{"pnpm second document without lockfileVersion", PNPM, "lockfileVersion: '9.0'\n---\npackages: {}\n"},
		{"pnpm second document not YAML", PNPM, "lockfileVersion: '9.0'\n---\na: [\n"},
		{"yarn berry wrong type", Yarn, "__metadata:\n  version: 8\na@npm:1: x\n"},
		{"yarn classic without a header", Yarn, "  version \"1.0.0\"\n"},
		{"yarn classic header without a colon", Yarn, "a@^1.0.0\n"},
		{"poetry empty", Poetry, ""},
		{"poetry not TOML", Poetry, "[[package]\n"},
		{"poetry wrong type", Poetry, "package = 1\n"},
		{"uv without version", UV, "[[package]]\nname = \"a\"\n"},
		{"uv wrong type", UV, "version = 1\npackage = \"a\"\n"},
		{"cargo empty", Cargo, ""},
		{"cargo wrong type", Cargo, "version = 4\npackage = [1]\n"},
		{"bundler empty", Bundler, ""},
		{"go.sum with two fields", GoSum, "example.com/a v1.0.0\n"},
		{"go.sum with a version that is not one", GoSum, "example.com/a 1.0.0 h1:x=\n"},
		{"go.sum with a dot-dot path", GoSum, "example.com/../a v1.0.0 h1:x=\n"},
		{"go.sum with a major version the path does not carry", GoSum, "example.com/a v2.0.0 h1:x=\n"},
		{"bundler indented only", Bundler, "    a (1.0.0)\n"},
		{"nuget without version", NuGet, `{"dependencies": {}}`},
		{"nuget wrong type", NuGet, `{"version": 1, "dependencies": {"net8.0": []}}`},
		{"nuget not JSON", NuGet, "{"},
		{"pylock without lock-version", Pylock, "[[packages]]\nname = \"a\"\nversion = \"1\"\n"},
		{"pylock wrong type", Pylock, "lock-version = \"1.0\"\npackages = \"a\"\n"},
		{"Package.resolved empty", Swift, ""},
		{"Package.resolved without version", Swift, `{"pins": []}`},
		{"Package.resolved wrong type", Swift, `{"version": 3, "pins": {}}`},
		{"pubspec.lock empty", Pub, ""},
		{"pubspec.lock without packages or sdks", Pub, "a: 1\n"},
		{"pubspec.lock wrong type", Pub, "packages: [a]\n"},
		{"renv.lock not JSON", CRAN, "{"},
		{"renv.lock without Packages", CRAN, `{"R": {"Version": "4.4.1"}}`},
		{"renv.lock wrong type", CRAN, `{"Packages": []}`},
		{"Podfile.lock empty", CocoaPods, ""},
		{"Podfile.lock without PODS", CocoaPods, "COCOAPODS: 1.15.2\n"},
		{"Podfile.lock wrong type", CocoaPods, "PODS: a\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.kind, []byte(tc.data)); !errors.Is(err, ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}

	if _, err := Parse("gradle", []byte("{}")); !errors.Is(err, ErrUnknownLockfile) {
		t.Errorf("unknown kind: err = %v", err)
	}
}

func TestKindOf(t *testing.T) {
	for path, want := range map[string]Kind{
		"composer.lock":              Composer,
		"app/composer.lock":          Composer,
		"package-lock.json":          NPM,
		"/src/npm-shrinkwrap.json":   NPM,
		"yarn.lock":                  Yarn,
		"web/pnpm-lock.yaml":         PNPM,
		"go.work.sum":                "",
		"Cargo.lock":                 Cargo,
		"py/poetry.lock":             Poetry,
		"uv.lock":                    UV,
		"cargo.lock":                 "",
		"Pipfile.lock":               "",
		"Gemfile.lock":               Bundler,
		"app/gems.locked":            Bundler,
		"src/App/packages.lock.json": NuGet,
		"go.sum":                     GoSum,
		"pylock.toml":                Pylock,
		"py/pylock.dev.toml":         Pylock,
		"pylock.a.b.toml":            "",
		"pylock..toml":               "",
		"pylock.toml.bak":            "",
		"composer.json":              "",
		"App/Package.resolved":       Swift,
		"package.resolved":           "",
		"app/pubspec.lock":           Pub,
		"renv.lock":                  CRAN,
		"ios/Podfile.lock":           CocoaPods,
		"podfile.lock":               "",
	} {
		got, err := KindOf(path)
		if got != want || (want == "") != errors.Is(err, ErrUnknownLockfile) {
			t.Errorf("KindOf(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
}

// TestParseEdges: a Package.resolved of SwiftPM before 5.6 has no registry pins,
// and an renv.lock before renv 1.0 has no requirers.
func TestParseEdges(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind Kind
		data string
		want []Dep
	}{
		{"Package.resolved version 1", Swift,
			`{"object": {"pins": [{"package": "a", "repositoryURL": "https://example.test/a.git", "state": {"version": "1.0.0"}}]}, "version": 1}`,
			nil},
		{"renv.lock without Requirements", CRAN,
			`{"Packages": {"b": {"Package": "b", "Version": "2.0", "Source": "Repository"}, "c": {"Version": "1.0", "Source": "Repository"}}}`,
			[]Dep{{Name: "b", Version: "2.0"}, {Name: "c", Version: "1.0"}}},
		{"pubspec.lock with a git and a hosted override", Pub,
			"packages:\n  a:\n    dependency: \"direct overridden\"\n    source: hosted\n    version: \"1.0.0\"\n" +
				"  b:\n    dependency: transitive\n    source: git\n    version: \"2.0.0\"\nsdks: {}\n",
			[]Dep{{Name: "a", Version: "1.0.0"}}},
		{"Podfile.lock with a pod from a podspec URL", CocoaPods,
			"PODS:\n  - A (1.0)\n  - B (2.0):\n    - A (~> 1.0)\nEXTERNAL SOURCES:\n  B:\n    :podspec: https://example.test/B.podspec\n",
			[]Dep{{Name: "A", Version: "1.0", RequiredBy: []string{"B"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.kind, []byte(tc.data))
			if err != nil {
				t.Fatal(err)
			}

			if len(got) == 0 && len(tc.want) == 0 {
				return
			}

			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("deps =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// TestParseSources: only index and registry sources count, whichever spelling
// of a dependency a lockfile uses.
func TestParseSources(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind Kind
		data string
		want []Dep
	}{
		{"npm devOptional is installed without dev", NPM, `{"lockfileVersion": 3, "packages": {
  "node_modules/a": {"version": "1.0.0", "devOptional": true},
  "node_modules/b": {"version": "1.0.0", "dev": true}
}}`, []Dep{{Name: "a", Version: "1.0.0"}, {Name: "b", Version: "1.0.0", Dev: true}}},
		{"pnpm package behind a local directory", PNPM, `
lockfileVersion: '9.0'
importers:
  .:
    dependencies:
      '@acme/lib':
        specifier: file:../@acme/lib
        version: file:../@acme/lib
    devDependencies:
      c:
        specifier: ^1.0.0
        version: 1.0.0
packages:
  '@acme/lib@file:../@acme/lib':
    resolution: {directory: ../@acme/lib, type: directory}
  b@1.0.0:
    resolution: {integrity: sha512-AA==}
  c@1.0.0:
    resolution: {integrity: sha512-AA==}
snapshots:
  '@acme/lib@file:../@acme/lib':
    dependencies:
      b: 1.0.0
  b@1.0.0: {}
  c@1.0.0: {}
`, []Dep{{Name: "b", Version: "1.0.0", RequiredBy: []string{"@acme/lib"}}, {Name: "c", Version: "1.0.0", Dev: true}}},
		{"yarn berry archive URL", Yarn, `
__metadata:
  version: 8

"a@npm:^1.0.0":
  version: 1.0.0
  resolution: "a@npm:1.0.0::__archiveUrl=https%3A%2F%2Fnpm.example.test%2Fa.tgz"
`, []Dep{{Name: "a", Version: "1.0.0"}}},
		{"cargo sparse registry, old dependency spelling", Cargo, `
[[package]]
name = "a"
version = "1.0.0"
source = "sparse+https://oa.example.test/repos/crates/index/"
dependencies = ["b 2.0.0 (registry+https://github.com/rust-lang/crates.io-index)"]

[[package]]
name = "b"
version = "2.0.0"
source = "registry+https://github.com/rust-lang/crates.io-index"

[[package]]
name = "c"
version = "0.1.0"
source = "git+https://example.test/c#0123"
dependencies = ["b"]
`, []Dep{
			{Name: "a", Version: "1.0.0"},
			{Name: "b", Version: "2.0.0", RequiredBy: []string{"a", "c"}},
		}},
		{"uv two versions of a name, url and path sources", UV, `
version = 1

[[package]]
name = "app"
version = "0.1.0"
source = { editable = "." }
dependencies = [{ name = "b", version = "2.0.0", source = { registry = "https://pypi.org/simple" } }]

[package.dev-dependencies]
test = [{ name = "b", version = "1.0.0", source = { registry = "https://pypi.org/simple" } }]

[[package]]
name = "B"
version = "1.0.0"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "b"
version = "2.0.0"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "c"
version = "1.0.0"
source = { url = "https://example.test/c-1.0.0.tar.gz" }

[[package]]
name = "d"
version = "1.0.0"
source = { path = "dist/d-1.0.0.whl" }
`, []Dep{
			{Name: "b", Version: "1.0.0", Dev: true},
			{Name: "b", Version: "2.0.0"},
		}},
		{"poetry before 1.5", Poetry, `
[[package]]
name = "Acme.Old"
version = "1.0"
category = "dev"

[[package]]
name = "acme-url"
version = "1.0"
category = "main"

[package.source]
type = "url"
url = "https://example.test/acme_url-1.0.tar.gz"

[metadata]
lock-version = "1.1"
`, []Dep{{Name: "acme-old", Version: "1.0", Dev: true}}},
		{"go.sum: blank lines, +incompatible, a /v2 module", GoSum,
			"\nexample.com/a v2.0.0+incompatible h1:x=\n\nexample.com/b/v2 v2.1.0/go.mod h1:y=\n", []Dep{
				{Name: "example.com/a", Version: "v2.0.0+incompatible"},
				{Name: "example.com/b/v2", Version: "v2.1.0"},
			}},
		{"go.sum of a module without dependencies", GoSum, "", []Dep{}},
		{"bundler with CRLF, a plugin source and two gem servers", Bundler, "PLUGIN SOURCE\r\n  remote: x\r\n  specs:\r\n    p (1.0)\r\n\r\n" +
			"GEM\r\n  remote: https://a.example/\r\n  specs:\r\n    a (1.0.0)\r\n      b\r\n\r\n" +
			"GEM\r\n  remote: https://b.example/\r\n  specs:\r\n    b (2.0.0.pre1)\r\n", []Dep{
			{Name: "a", Version: "1.0.0"},
			{Name: "b", Version: "2.0.0.pre1", RequiredBy: []string{"a"}},
		}},
		{"nuget central transitive, two frameworks", NuGet, `{"version": 2, "dependencies": {
			"net8.0": {"A": {"type": "Direct", "resolved": "1.0.0", "dependencies": {"B": "[2.0.0, )"}},
			           "B": {"type": "CentralTransitive", "requested": "[2.0.0, )", "resolved": "2.0.0"}},
			"net48": {"A": {"type": "Direct", "resolved": "1.0.0"}}}}`, []Dep{
			{Name: "A", Version: "1.0.0"},
			{Name: "B", Version: "2.0.0", RequiredBy: []string{"A"}},
		}},
		{"pylock with dependencies, archive and directory packages", Pylock, `
lock-version = "1.0"

[[packages]]
name = "A_Pkg"
version = "1.0"
dependencies = [{ name = "b" }, { name = "C.D" }]
wheels = [{ url = "https://example.test/a_pkg-1.0-py3-none-any.whl", hashes = { sha256 = "00" } }]

[[packages]]
name = "b"
version = "2.0"

[[packages]]
name = "c-d"
version = "3.0"
archive = { url = "https://example.test/c_d-3.0.tar.gz", hashes = { sha256 = "00" } }

[[packages]]
name = "e"
directory = { path = "e" }
dependencies = [{ name = "b" }]
`, []Dep{
			{Name: "a-pkg", Version: "1.0"},
			{Name: "b", Version: "2.0", RequiredBy: []string{"a-pkg", "e"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, err := Parse(tc.kind, []byte(tc.data))
			if err != nil || !reflect.DeepEqual(deps, tc.want) {
				t.Errorf("deps = %+v, %v\nwant %+v", deps, err, tc.want)
			}
		})
	}
}

func TestDevRecorded(t *testing.T) {
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	for _, tc := range []struct {
		kind Kind
		file string
		want bool
	}{
		{NPM, "testdata/package-lock.json", true},
		{PNPM, "testdata/pnpm-lock.yaml", true},
		{UV, "testdata/uv.lock", true},
		{Poetry, "testdata/poetry.lock", true},
		{Poetry, "testdata/poetry-1.8/poetry.lock", false},
		{Yarn, "testdata/yarn.lock", false},
		{Cargo, "testdata/Cargo.lock", false},
		{Bundler, "testdata/Gemfile.lock", false},
		{NuGet, "testdata/packages.lock.json", false},
		{GoSum, "testdata/go.sum", false},
		{Pylock, "testdata/pylock.toml", false},
		{Swift, "testdata/Package.resolved", false},
		{Pub, "testdata/pubspec.lock", true},
		{CRAN, "testdata/renv.lock", false},
		{CocoaPods, "testdata/Podfile.lock", false},
	} {
		if got := DevRecorded(tc.kind, read(tc.file)); got != tc.want {
			t.Errorf("DevRecorded(%s, %s) = %v, want %v", tc.kind, tc.file, got, tc.want)
		}
	}
}

func TestGraphRecorded(t *testing.T) {
	for _, tc := range []struct {
		kind Kind
		data string
		want bool
	}{
		{Composer, "{}", true},
		{Pylock, "lock-version = \"1.0\"\n[[packages]]\nname = \"a\"\nversion = \"1\"\n", false},
		{Pylock, "lock-version = \"1.0\"\n[[packages]]\nname = \"a\"\nversion = \"1\"\ndependencies = []\n", true},
		{Pylock, "not toml [", false},
		{GoSum, "", false},
		{Swift, `{"version": 3, "pins": []}`, false},
		{Pub, "packages: {}\n", false},
		{CRAN, `{"Packages": {"a": {"Package": "a", "Version": "1", "Source": "Repository", "Requirements": []}}}`, true},
		{CRAN, `{"Packages": {"a": {"Package": "a", "Version": "1", "Source": "Repository"}}}`, false},
		{CRAN, "{", false},
		{CocoaPods, "PODS: []\n", true},
	} {
		if got := GraphRecorded(tc.kind, []byte(tc.data)); got != tc.want {
			t.Errorf("GraphRecorded(%s, %q) = %v, want %v", tc.kind, tc.data, got, tc.want)
		}
	}
}

func TestParsePNPMSkipsAnEmptyLaterDocument(t *testing.T) {
	const boot = "lockfileVersion: '9.0'\npackages:\n  a@1.0.0: {}\n"

	for _, tc := range []struct{ name, data string }{
		{"nothing after the marker", boot + "---\n"},
		{"only a comment", boot + "---\n# nothing\n"},
		{"null", boot + "---\nnull\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, err := Parse(PNPM, []byte(tc.data))
			if err != nil || len(deps) != 1 || deps[0].Name != "a" {
				t.Fatalf("deps = %+v, err = %v, want the package of the first document", deps, err)
			}
		})
	}
}

func TestParsePNPMRefusesALaterDocumentThatIsNoMapping(t *testing.T) {
	const boot = "lockfileVersion: '9.0'\npackages:\n  a@1.0.0: {}\n"

	if _, err := Parse(PNPM, []byte(boot+"---\n!!null [b]\n")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

// The alias allowance is one for the file, not one for each document.
func TestParsePNPMSharesOneAliasBudget(t *testing.T) {
	doc := "lockfileVersion: '9.0'\nx: &a \"" + strings.Repeat("x", 100<<10) + "\"\ny: [" + strings.Repeat("*a,", 6) + "]\n"

	if _, err := Parse(PNPM, []byte(doc)); err != nil {
		t.Fatalf("one document: %v", err)
	}

	if _, err := Parse(PNPM, []byte(doc+"---\n"+doc)); !errors.Is(err, safeyaml.ErrExpansion) {
		t.Fatalf("two documents: err = %v, want ErrExpansion", err)
	}
}
