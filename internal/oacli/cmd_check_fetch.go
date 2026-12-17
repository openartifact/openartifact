// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/mod/module"

	pkgcargo "github.com/openartifact/openartifact/pkg/cargo"
	pkgcocoapods "github.com/openartifact/openartifact/pkg/cocoapods"
	pkgcomposer "github.com/openartifact/openartifact/pkg/composer"
	pkgcran "github.com/openartifact/openartifact/pkg/cran"
	"github.com/openartifact/openartifact/pkg/lockfile"
	pkgpub "github.com/openartifact/openartifact/pkg/pub"
	pkgswift "github.com/openartifact/openartifact/pkg/swift"
)

// fetchConcurrency bounds the metadata requests --fetch runs at once.
const fetchConcurrency = 8

// warmMetadata requests the metadata document of every package of deps through
// repo (once per document), the way the package manager does before it downloads: a
// proxy behind repo (repo itself, or a member of a group) fetches the document
// from its upstream and caches it, which is what the availability check reads.
// Nothing is downloaded but metadata. A request that does not answer 200 (a
// package the upstream does not have, an error) is counted, not fatal: the
// check then reports that package as it finds it. So is a name that is not a
// package name (metadataPath): a lockfile never chooses the path of a request.
//
// cran: the source index first, as R reads it, then the Archive listing of each
// package, which a CRAN proxy needs to know the older versions. A package that
// was never archived has no listing, so its 404 is an answer, not a failure;
// without the index, no package counts as fetched.
func warmMetadata(ctx context.Context, api *ciAPI, repo string, kind lockfile.Kind, deps []lockfile.Dep) *fetchSummary {
	seen := map[string]bool{}

	var (
		paths, extra []string
		refused      = map[string]bool{}
		shards       = pkgcocoapods.DefaultPrefixLengths
	)

	// cocoapods: the client reads how the pod list is sharded first, which also
	// caches it in the proxy, then the shard of each pod.
	if kind == lockfile.CocoaPods {
		shards = cocoapodsShards(ctx, api, repo)
	}

	answered := func(status int) bool { return status == http.StatusOK }
	if kind == lockfile.CRAN {
		answered = func(status int) bool { return status == http.StatusOK || status == http.StatusNotFound }

		if fetchStatus(ctx, api, repoBase(repo, kind)+pkgcran.SourceTree+"/PACKAGES.gz") != http.StatusOK {
			answered = func(int) bool { return false }
		}
	}

	for _, d := range deps {
		p, ok := metadataPathWith(repo, kind, d, shards)
		if !ok {
			refused[d.Name] = true
			continue
		}

		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}

		// go: a build fetches the .info of each version and never the version
		// list; with it cached, a release the module does not have is
		// not_found instead of unknown. Requested once per module, and not
		// counted: it is no package of the lockfile.
		if lp, ok := goListPath(repo, kind, d); ok && !seen[lp] {
			seen[lp] = true
			extra = append(extra, lp)
		}
	}

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed = len(refused)
		sem    = make(chan struct{}, fetchConcurrency)
	)

	for _, p := range paths {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			if !answered(fetchStatus(ctx, api, p)) {
				mu.Lock()
				failed++
				mu.Unlock()
			}
		})
	}

	for _, p := range extra {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			fetchStatus(ctx, api, p)
		})
	}

	wg.Wait()

	return &fetchSummary{Packages: len(paths) + len(refused), Failed: failed}
}

// metadataPathWith is the native path of the metadata document in repo that lists
// d's version: composer's p2 document (p2/<name>~dev.json for a branch such as
// dev-main or 1.x-dev, as Composer requests it), npm's packument (a scoped name
// with its slash escaped, as npm requests it), the project page of the simple
// API (Python, the name normalized by the lockfile), the sparse index file of a
// crate, the compact index info file of a gem (as Bundler requests it), the
// flat container version list of a NuGet package (as dotnet restore does), the
// ".info" of a go module version (as a build does; the version list never
// names a pseudo-version), the release list of a Swift package, the package
// document of a pub package and the shard of a pod (in the default sharding of
// the CocoaPods CDN; --fetch reads the repository's own) and the Archive listing
// of an R package (warmMetadata requests the source index first).
//
// The name comes from the lockfile, which may be someone else's (a pull
// request): it only ever fills the package part of the path, percent-escaped.
// ok is false for a name that is not a package name of the format (an empty,
// "." or ".." segment, a control character, a "/" where the format has none),
// which is not requested.
//
// shards is the prefix lengths of the repository's CocoaPods sharding.
func metadataPathWith(repo string, kind lockfile.Kind, d lockfile.Dep, shards []int) (string, bool) {
	base := repoBase(repo, kind)
	name := d.Name

	switch kind {
	case lockfile.Swift:
		scope, pkg, ok := pkgswift.SplitID(name)
		if !ok {
			return "", false
		}

		return base + escape(scope) + "/" + escape(pkg), true
	case lockfile.Pub:
		if !pkgpub.ValidName(name) {
			return "", false
		}

		return base + "api/packages/" + escape(name), true
	case lockfile.CocoaPods:
		if !pkgcocoapods.ValidName(name) {
			return "", false
		}

		return base + escape(pkgcocoapods.ShardFile(name, shards)), true
	case lockfile.CRAN:
		if !pkgcran.ValidPackageName(name) {
			return "", false
		}

		return base + pkgcran.SourceTree + "/" + pkgcran.ArchiveDir + "/" + escape(name) + "/", true
	}

	// A go module path has as many "/" as it likes: the go module rules decide
	// what is one, and escape it as the go command does.
	if kind == lockfile.GoSum {
		return goInfoPath(base, d)
	}

	// Composer names are vendor/package and npm ones may be @scope/package;
	// every other format names a package in one segment.
	slashes := 0
	if kind == lockfile.Composer || kind == lockfile.NPM || kind == lockfile.PNPM || kind == lockfile.Yarn {
		slashes = 1
	}

	if !packageName(name, slashes) {
		return "", false
	}

	switch kind {
	case lockfile.Composer:
		if composerDev(d.Version) {
			return base + "p2/" + escapePath(name) + "~dev.json", true
		}

		return base + "p2/" + escapePath(name) + ".json", true
	case lockfile.Poetry, lockfile.UV, lockfile.Pylock:
		return base + "simple/" + escape(name) + "/", true
	case lockfile.Cargo:
		if !crateName(name) {
			return "", false
		}

		return base + "index/" + escapePath(pkgcargo.IndexPathFor(strings.ToLower(name))), true
	case lockfile.Bundler:
		return base + "info/" + escape(name), true
	case lockfile.NuGet:
		return base + "v3/package/" + escape(strings.ToLower(name)) + "/index.json", true
	}

	if scope, pkg, ok := strings.Cut(name, "/"); ok {
		if !strings.HasPrefix(scope, "@") {
			return "", false
		}

		return base + escape(scope) + "%2f" + escape(pkg), true
	}

	return base + escape(name), true
}

// repoBase is the native path of repo for a lockfile of kind: Swift and pub
// repositories are served under a prefix of their format.
func repoBase(repo string, kind lockfile.Kind) string {
	switch kind {
	case lockfile.Swift:
		return "/repos/swift/" + escape(repo) + "/"
	case lockfile.Pub:
		return "/repos/pub/" + escape(repo) + "/"
	case lockfile.CRAN:
		return "/repos/cran/" + escape(repo) + "/"
	}

	return "/repos/" + escape(repo) + "/"
}

// cocoapodsShards requests CocoaPods-version.yml through repo, as the client
// does first, and returns its prefix lengths; the CDN's default ones when it
// does not answer or is not one.
func cocoapodsShards(ctx context.Context, api *ciAPI, repo string) []int {
	resp, err := api.t.request(ctx, http.MethodGet, "/repos/"+escape(repo)+"/CocoaPods-version.yml", nil, -1, nil)
	if err != nil {
		return pkgcocoapods.DefaultPrefixLengths
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, pkgcocoapods.MaxVersionFile+1))
	if err != nil || resp.StatusCode != http.StatusOK {
		return pkgcocoapods.DefaultPrefixLengths
	}

	doc, err := pkgcocoapods.ParseVersionDoc(body)
	if err != nil {
		return pkgcocoapods.DefaultPrefixLengths
	}

	return doc.PrefixLengths
}

// goInfoPath is the ".info" of a go module version, which a build requests for
// every version it uses (the version list never names a pseudo-version). ok is
// false for a module path or version the go command would refuse.
func goInfoPath(base string, d lockfile.Dep) (string, bool) {
	if module.Check(d.Name, d.Version) != nil {
		return "", false
	}

	escPath, err := module.EscapePath(d.Name)
	if err != nil {
		return "", false
	}

	escVersion, err := module.EscapeVersion(d.Version)
	if err != nil {
		return "", false
	}

	return base + escapePath(escPath) + "/@v/" + escape(escVersion) + ".info", true
}

// goListPath is the version list of d's module in repo, for a go.sum; ok is
// false for another lockfile or a module path the go command would refuse.
func goListPath(repo string, kind lockfile.Kind, d lockfile.Dep) (string, bool) {
	if kind != lockfile.GoSum || module.CheckPath(d.Name) != nil {
		return "", false
	}

	escPath, err := module.EscapePath(d.Name)
	if err != nil {
		return "", false
	}

	return "/repos/" + escape(repo) + "/" + escapePath(escPath) + "/@v/list", true
}

// packageName reports whether name can be a package name with at most slashes
// "/" in it: no empty, "." or ".." segment and no control character.
func packageName(name string, slashes int) bool {
	if name == "" || strings.Count(name, "/") > slashes || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}

	for seg := range strings.SplitSeq(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}

	return true
}

// crateName reports whether name is a crate name (an ASCII letter, then letters,
// digits, "-" and "_"). The sparse index path is cut from the name's bytes, so
// a name such as "..ab" would put a dot segment into it.
func crateName(name string) bool {
	for i, c := range name {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || (c < '0' || c > '9') && c != '-' && c != '_') {
			return false
		}
	}

	return name != ""
}

// composerDev reports whether a locked Composer version is a branch, which
// Composer repositories list in the "~dev" document.
func composerDev(version string) bool {
	if n, err := pkgcomposer.Normalize(version); err == nil {
		return pkgcomposer.IsDev(n)
	}

	return pkgcomposer.IsDev(version)
}

// fetchStatus GETs apiPath and reads the body through (a proxy caches the
// document as it streams it), returning the status, 0 when the request failed.
func fetchStatus(ctx context.Context, api *ciAPI, apiPath string) int {
	resp, err := api.t.request(ctx, http.MethodGet, apiPath, nil, -1, nil)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)

	return resp.StatusCode
}
