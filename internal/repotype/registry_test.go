// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package repotype_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/repotype/repotypetest"
	"github.com/openartifact/openartifact/migrations"
)

// read returns the file at a path relative to this package.
func read(t *testing.T, path string) string {
	t.Helper()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// missing returns the names of want that are not in have.
func missing(want, have []string) []string {
	var out []string

	for _, n := range want {
		if !slices.Contains(have, n) {
			out = append(out, n)
		}
	}

	return out
}

func TestRegistryShape(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for _, s := range repotypetest.Specs() {
		if s.Name == "" || s.Name != strings.ToLower(s.Name) {
			t.Errorf("format %q: names are non-empty and lower case", s.Name)
		}

		if seen[s.Name] {
			t.Errorf("format %q is registered twice", s.Name)
		}

		seen[s.Name] = true

		if s.DefaultUpstream != "" && !s.Proxy {
			t.Errorf("%s: has a default upstream but cannot be proxied", s.Name)
		}

		if s.NoHosted && !s.Proxy {
			t.Errorf("%s: has no hosted repositories and cannot be proxied", s.Name)
		}

		if s.GeneratedGroupMetadata && !s.Group {
			t.Errorf("%s: generates group metadata but cannot be grouped", s.Name)
		}

		if s.GroupDeploy && (!s.Group || s.NoHosted || s.RestUploadEndpoint != "" || s.Mount == repotype.MountOCI) {
			t.Errorf("%s: a deploy target needs a hosted, native-path upload under a group", s.Name)
		}

		if s.GrypeScan && s.PURLType == "" {
			t.Errorf("%s: grype scans by Package URL, which needs a PURL type", s.Name)
		}
	}
}

// TestPolicy freezes who may be proxied, grouped and federated and the default
// upstreams: the registry replaced switch statements, and this is what they
// said.
func TestPolicy(t *testing.T) {
	t.Parallel()

	// gitlfs is hosted only. cocoapods, homebrew and p2 are proxy only: CDN shards
	// cannot be merged by a group, nor can the index Homebrew signs, and update sites are merged by a composite repository.
	proxies := "ansible, apk, cargo, cocoapods, composer, conan, conda, cran, deb, docker, go, helm, homebrew, huggingface, ivy, maven, nix, npm, " +
		"nuget, p2, pacman, pub, pypi, raw, rpm, rubygems, sbt, swift, terraform, xbps"
	groups := "ansible, apk, cargo, composer, conan, conda, cran, deb, docker, go, helm, huggingface, ivy, maven, nix, npm, nuget, " +
		"pacman, pub, pypi, raw, rpm, rubygems, sbt, swift, terraform"

	if got := repotype.ProxyFormats(); got != proxies {
		t.Errorf("ProxyFormats() = %q, want %q", got, proxies)
	}

	if got := repotype.GroupFormats(); got != groups {
		t.Errorf("GroupFormats() = %q, want %q", got, groups)
	}

	deploy := "ansible, cargo, composer, conan, conda, go, helm, ivy, maven, nix, npm, nuget, pypi, raw, rubygems, sbt, terraform"
	if got := repotype.GroupDeployFormats(); got != deploy {
		t.Errorf("GroupDeployFormats() = %q, want %q", got, deploy)
	}

	if got, want := repotype.FederationFormats(), "cargo, docker, go, helm, maven, npm, nuget, pypi, raw"; got != want {
		t.Errorf("FederationFormats() = %q, want %q", got, want)
	}

	upstreams := map[string]string{
		"docker":      "https://registry-1.docker.io",
		"pypi":        "https://pypi.org/simple",
		"cargo":       "https://index.crates.io",
		"go":          "https://proxy.golang.org",
		"nuget":       "https://api.nuget.org/v3/index.json",
		"conan":       "https://center2.conan.io",
		"rubygems":    "https://rubygems.org",
		"pacman":      "https://geo.mirror.pkgbuild.com",
		"nix":         "https://cache.nixos.org",
		"terraform":   "https://registry.terraform.io",
		"ansible":     "https://galaxy.ansible.com",
		"composer":    "https://repo.packagist.org",
		"huggingface": "https://huggingface.co",
		"pub":         "https://pub.dev",
		"cocoapods":   "https://cdn.cocoapods.org",
		"homebrew":    "https://formulae.brew.sh",
		"cran":        "https://cloud.r-project.org",
		"xbps":        "https://repo-default.voidlinux.org/current",
	}

	for _, name := range repotype.Names() {
		if got := repotype.DefaultUpstreamURL(name); got != upstreams[name] {
			t.Errorf("DefaultUpstreamURL(%q) = %q, want %q", name, got, upstreams[name])
		}
	}

	for _, unknown := range []string{"", "gomod", "unknown", "DEB"} {
		if repotype.ProxySupported(unknown) || repotype.GroupSupported(unknown) || repotype.FederationSupported(unknown) ||
			repotype.GeneratedGroupMetadata(unknown) || repotype.Valid(unknown) || repotype.DefaultUpstreamURL(unknown) != "" {
			t.Errorf("%q is not a format", unknown)
		}
	}
}

// checkFormats is the chk_repo_format constraint on one line, in the hand-written
// form (format IN ('a', 'b')) and in the pg_dump form of the baseline
// ((format)::text = ANY ((ARRAY['a'::character varying, ...])::text[])).
var (
	checkFormats = regexp.MustCompile(`chk_repo_format CHECK ([^\n]*)`)
	quotedName   = regexp.MustCompile(`'([a-z0-9-]+)'`)
)

// TestLatestMigrationAcceptsEveryFormat checks the chk_repo_format constraint
// the newest migration that defines it against the registry in both
// directions: a format missing from it cannot be created, one the registry
// lacks is dead.
func TestLatestMigrationAcceptsEveryFormat(t *testing.T) {
	t.Parallel()

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}

	for _, e := range slices.Backward(entries) {
		body, err := fs.ReadFile(migrations.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}

		m := checkFormats.FindSubmatch(body)
		if m == nil {
			continue
		}

		var have []string

		for _, q := range quotedName.FindAllSubmatch(m[1], -1) {
			have = append(have, string(q[1]))
		}

		if len(have) == 0 {
			t.Fatalf("chk_repo_format of %s lists no format: %s", e.Name(), m[1])
		}

		if names := missing(repotype.Names(), have); len(names) > 0 {
			t.Errorf("registered formats %v are not in chk_repo_format of %s: add a migration that extends the constraint "+
				"(and a *_validate.no_tx.sql validating it)", names, e.Name())
		}

		if names := missing(have, repotype.Names()); len(names) > 0 {
			t.Errorf("chk_repo_format of %s accepts %v, which are not registered formats", e.Name(), names)
		}

		return
	}

	t.Fatal("no migration defines chk_repo_format")
}

var sqlFormatList = regexp.MustCompile(`format IN \(([^)]*)\)`)

// formatsIn returns the formats of the `format IN (...)` lists of a file.
func formatsIn(t *testing.T, file string) [][]string {
	t.Helper()

	var out [][]string

	for _, m := range sqlFormatList.FindAllStringSubmatch(read(t, file), -1) {
		var names []string

		for f := range strings.SplitSeq(m[1], ",") {
			names = append(names, strings.Trim(strings.TrimSpace(f), "'"))
		}

		out = append(out, names)
	}

	return out
}

// TestSQLFormatLists checks the hard-coded format lists of SQL against the
// registry flags they stand for.
func TestSQLFormatLists(t *testing.T) {
	t.Parallel()

	var generated, gpgGenerated []string

	for _, s := range repotypetest.Specs() {
		if s.GeneratedGroupMetadata {
			generated = append(generated, s.Name)

			if s.Signing == repotype.SigningGPG {
				gpgGenerated = append(gpgGenerated, s.Name)
			}
		}
	}

	check := func(file string, want []string, n int) {
		lists := formatsIn(t, file)
		if len(lists) != n {
			t.Fatalf("%s: found %d format lists, want %d", file, len(lists), n)
		}

		for _, got := range lists {
			if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
				t.Errorf("%s lists %v, the registry says %v", file, got, want)
			}
		}
	}

	// Groups that serve generated metadata: the queries take the list from
	// repotype.GeneratedGroupMetadataFormats, no format is spelled out.
	check("../database/repo_groups.go", generated, 0)
	// Hosted repositories whose generated metadata is GPG-signed.
	check("../database/queries/gpg.sql", gpgGenerated, 1)
}

// TestOpenAPIFormatEnums checks the format enums of the OpenAPI document.
func TestOpenAPIFormatEnums(t *testing.T) {
	t.Parallel()

	var doc any
	if err := json.Unmarshal([]byte(read(t, "../api/openapi.json")), &doc); err != nil {
		t.Fatal(err)
	}

	found := 0

	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if enum, ok := x["enum"].([]any); ok && slices.Contains(enum, any("rubygems")) {
				found++

				var have []string
				for _, e := range enum {
					have = append(have, e.(string))
				}

				if names := missing(repotype.Names(), have); len(names) > 0 {
					t.Errorf("openapi.json %s lacks formats %v", path, names)
				}

				if names := missing(have, repotype.Names()); len(names) > 0 {
					t.Errorf("openapi.json %s lists %v, which are not registered formats", path, names)
				}
			}

			for k, c := range x {
				walk(path+"/"+k, c)
			}
		case []any:
			for _, c := range x {
				walk(path, c)
			}
		}
	}

	walk("", doc)

	if found < 3 {
		t.Errorf("found %d format enums in openapi.json, want at least 3 (Repository, list filter, create request)", found)
	}
}
