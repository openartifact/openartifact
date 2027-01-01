// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/format/terraform"
	"github.com/openartifact/openartifact/internal/repotype"
)

// headCached is the HEAD the web download makes for a cached file.
func (f *fixture) headCached(key string) int {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/", nil)
	w := httptest.NewRecorder()
	f.svc.ServeCached(w, req, f.repo, key)

	return w.Code
}

func (f *fixture) cachedKeys() []string {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()

	var keys []string

	for _, e := range f.db.entries {
		if e.BlobKey != "" {
			keys = append(keys, e.CacheKey)
		}
	}

	slices.Sort(keys)

	return keys
}

// allowed checks that every cached file is served while no rule refuses it.
func allowedCached(t *testing.T, f *fixture) {
	t.Helper()
	f.useCuration(curation.ModeDenylist, blockRule("unrelated", "1.0.0"))

	for _, key := range f.cachedKeys() {
		if code := f.headCached(key); code != http.StatusOK && code != http.StatusNoContent {
			t.Errorf("cached %q = %d, want it served", key, code)
		}
	}
}

func refusedCached(t *testing.T, f *fixture, rule curation.Rule, keys ...string) {
	t.Helper()
	f.useCuration(curation.ModeDenylist, rule)

	for _, key := range keys {
		if code := f.headCached(key); code != http.StatusForbidden {
			t.Errorf("cached %q = %d, want 403", key, code)
		}
	}
}

func TestServeCached_Terraform(t *testing.T) {
	f := newTFFake(t)

	module := f.downloadGet(t)
	if w := f.redeem(tfModuleRedeem(module)); w.Code != http.StatusOK {
		t.Fatalf("module = %d", w.Code)
	}

	if w := f.get("random/3.5.1/download/linux/amd64"); w.Code != http.StatusOK {
		t.Fatalf("provider = %d %s", w.Code, w.Body)
	}

	kinds := map[string]terraform.DownloadKind{tfZipFile: terraform.DownloadProviderZip, tfSumsFile: terraform.DownloadProviderSums}

	for d := range kinds {
		if w := f.redeem(tfProviderDownload(kinds[d], d)); w.Code != http.StatusOK {
			t.Fatalf("%s = %d", d, w.Code)
		}
	}

	// The terraform protocol applies no curation rule, so none applies here.
	allowedCached(t, f.fixture)
}

func TestServeCached_HuggingFace(t *testing.T) {
	f := newHFFake(t)

	for _, p := range []string{"acme/m/resolve/main/nested/a.txt", "api/models/acme/m"} {
		if w := f.get(http.MethodGet, p); w.Code != http.StatusOK {
			t.Fatalf("%s = %d", p, w.Code)
		}
	}

	allowedCached(t, f.fixture)
	refusedCached(t, f.fixture, blockRule("acme/m", hfNew), hfFileDir+"models/acme/m/"+hfNew+"/nested/a.txt")
}

func TestServeCached_CocoaPodsShardedArchive(t *testing.T) {
	f := cocoapodsFixture(t, newFakeCDN(t))
	path := cocoapodsArchivePath(t, f, "Alamofire", "5.9.1")

	if w := f.do(http.MethodGet, path); w.Code != http.StatusOK {
		t.Fatalf("archive = %d", w.Code)
	}

	allowedCached(t, f)

	var archives []string

	for _, key := range f.cachedKeys() {
		if _, _, ok := cocoapodsKeyCoordinates(key); ok {
			archives = append(archives, key)
		}
	}

	if len(archives) != 1 {
		t.Fatalf("cached archives = %q", archives)
	}

	refusedCached(t, f, blockRule("Alamofire", "5.9.1"), archives...)
}

// Every proxy format names the request path that gates a cached package file;
// a format added without an entry here fails the test.
func TestRequestPath_EveryProxyFormat(t *testing.T) {
	same := func(key string) [2]string { return [2]string{key, key} }
	cases := map[string][2]string{
		"ansible":  same("api/v3/artifacts/collections/ns-name-1.0.0.tar.gz"),
		"apk":      same("v3.20/main/x86_64/curl-8.0-r0.apk"),
		"cargo":    same("api/v1/crates/serde/1.0.0/download"),
		"composer": same("dists/a/b/1.0.0/ref.zip"),
		"conan":    same("v2/conans/zlib/1.3.1/_/_/revisions/r/files/conanfile.py"),
		"conda":    same("linux-64/zlib-1.3-h0.conda"),
		"cran":     same("src/contrib/pkg_1.0.tar.gz"),
		"deb":      same("pool/main/a/a_1.0_amd64.deb"),
		"go":       same("example.com/m/@v/v1.0.0.zip"),
		"helm":     same("charts/app-1.0.0.tgz"),
		"ivy":      same("org/mod/1.0/jars/mod.jar"),
		"maven":    same("g/a/1.0/a-1.0.jar"),
		"nix":      same("nar/abc.nar.xz"),
		"npm":      {"-/install-v1/left-pad", "left-pad"},
		"nuget":    same("v3/package/a/1.0.0/a.1.0.0.nupkg"),
		"p2":       same("plugins/a_1.0.0.jar"),
		"pacman":   same("core/os/x86_64/a-1.0-1-x86_64.pkg.tar.zst"),
		"pub":      same("api/archives/http-1.0.0.tar.gz"),
		"pypi":     same("files/p/p-1.0-py3-none-any.whl"),
		"raw":      same("a/b.bin"),
		"rpm":      same("Packages/a-1.0-1.x86_64.rpm"),
		"rubygems": same("gems/a-1.0.0.gem"),
		"sbt":      same("org/mod/1.0/jars/mod.jar"),
		"swift":    same("apple/nio/1.0.0.zip"),
		"xbps":     same("a-1.0_1.x86_64.xbps"),
		"terraform": {
			tfZipKey("random", "3.5.1", "linux_amd64", "p.zip"), "random/3.5.1/download/linux/amd64",
		},
		"huggingface": {hfFileDir + "datasets/squad/" + hfNew + "/a/b", "datasets/squad/resolve/" + hfNew + "/a/b"},
		"homebrew":    same("v2/homebrew/core/jq/blobs/sha256:00"),
		// Sharded and checked end to end above.
		"cocoapods": {},
		// Served through ServeOCI.
		"docker": {},
	}

	for _, format := range repotype.Names() {
		if !repotype.ProxySupported(format) {
			continue
		}

		c, ok := cases[format]
		if !ok {
			t.Errorf("no cached-file case for proxy format %q", format)
			continue
		}

		if c[0] == "" {
			continue
		}

		f := newFixture(t, http.NotFound)
		f.repo.Format = format

		if got, found, err := f.svc.requestPath(t.Context(), f.repo, c[0]); got != c[1] || !found || err != nil {
			t.Errorf("%s: requestPath(%q) = %q, %v, %v; want %q", format, c[0], got, found, err, c[1])
		}
	}
}
