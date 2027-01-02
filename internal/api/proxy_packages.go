// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/vuln"
)

// maxProxyPackageFiles is how many cached files one listing reads. Only a cache
// key names a package, so the listing groups and filters them here and not in SQL.
const maxProxyPackageFiles = 100_000

// proxyPackage is one entry of the listing.
type proxyPackage struct {
	proxy.CachedPackage

	distro         string
	path           string
	largest        int64
	size           int64
	ids            []string
	cachedAt       time.Time
	lastDownloaded *time.Time
}

// handleProxyPackages lists the packages in the cache of a proxy repository.
//
//	GET /api/v1/repositories/{name}/proxy-packages?q=&arch=&distro=&flagged=
func (h *RepositoriesHandler) handleProxyPackages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	flagged, ok := parseBoolParam(q.Get("flagged"))

	if !ok || len(search) > maxPackageQueryLen {
		writeError(w, http.StatusBadRequest, "bad_request", "flagged must be true or false, and q at most 200 characters")
		return
	}

	repo := h.readableRepository(w, r, urlparams.Vars(r)["name"])
	if repo == nil {
		return
	}

	if repo.RepoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", "only proxy repositories have a cache")
		return
	}

	resp := responses.ProxyPackageListResponse{
		Supported: proxy.KeysNamePackages(repo.Format),
		Page:      min(parseIntMin(q.Get("page"), 1, 1), maxListPage),
		Limit:     parseIntClamp(q.Get("limit"), 25, 1, 100),
		Archs:     []string{}, Distros: []string{}, Packages: []responses.ProxyPackageResponse{},
	}

	if !resp.Supported {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	packages, truncated, err := h.cachedPackages(r.Context(), repo)
	if err != nil {
		h.dbFailure(w, err)
		return
	}

	resp.Truncated = truncated
	resp.Archs = distinct(packages, func(p *proxyPackage) string { return p.Arch })
	resp.Distros = distinct(packages, func(p *proxyPackage) string { return p.distro })

	arch, distro := q.Get("arch"), q.Get("distro")
	packages = slices.DeleteFunc(packages, func(p *proxyPackage) bool {
		return arch != "" && p.Arch != arch || distro != "" && p.distro != distro ||
			!strings.Contains(strings.ToLower(p.Name), search) && !strings.Contains(strings.ToLower(p.Version), search)
	})

	if err := h.pageProxyPackages(r.Context(), repo.ID, packages, flagged, &resp); err != nil {
		h.dbFailure(w, err)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *RepositoriesHandler) dbFailure(w http.ResponseWriter, err error) {
	h.log.Errorw("proxy packages: db error", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "database error")
}

// pageProxyPackages puts the requested page of packages into resp, with their
// scan state. Only the flagged filter needs the state of every package.
func (h *RepositoriesHandler) pageProxyPackages(
	ctx context.Context, repoID string, packages []*proxyPackage, flagged bool, resp *responses.ProxyPackageListResponse,
) error {
	page := func(all []*proxyPackage) []*proxyPackage {
		from := min((resp.Page-1)*resp.Limit, len(all))
		return all[from:min(from+resp.Limit, len(all))]
	}

	read := packages
	if !flagged {
		read = page(packages)
	}

	var ids []string
	for _, p := range read {
		ids = append(ids, p.ids...)
	}

	security, err := h.db.ArtifactSecurity(ctx, repoID, ids)
	if err != nil {
		return err //nolint:wrapcheck // the caller logs it with its operation
	}

	if flagged {
		packages = slices.DeleteFunc(packages, func(p *proxyPackage) bool { return !artifactFlagged(sumArtifactSecurity(p.ids, security)) })
	}

	resp.Total = len(packages)

	for _, p := range page(packages) {
		sec := sumArtifactSecurity(p.ids, security)
		resp.Packages = append(resp.Packages, responses.ProxyPackageResponse{
			Name: p.Name, Version: p.Version, Arch: p.Arch, Distro: p.distro,
			Path: p.path, FileCount: len(p.ids), SizeBytes: p.size,
			CachedAt: formatTime(p.cachedAt), LastDownloadedAt: formatTimePtr(p.lastDownloaded),
			Security: packageSecurityResponse(sec.SecurityCounts), Secrets: sec.Secrets, Quarantined: sec.Quarantined,
			Flagged: artifactFlagged(sec), ScannedAt: formatTimePtr(sec.ScannedAt),
		})
	}

	return nil
}

// cachedPackages reads the cached files of the repository and groups them by
// package, sorted by name. The second result says that files were left out.
func (h *RepositoriesHandler) cachedPackages(ctx context.Context, repo *models.Repository) ([]*proxyPackage, bool, error) {
	type key struct {
		pkg    proxy.CachedPackage
		distro string
	}

	found := map[key]*proxyPackage{}
	suites := map[string]bool{}
	after, truncated := "", false

	upstream := ""
	if repo.Format == "deb" {
		upstream = urlDistro(repo.UpstreamURL)
	}

	for read := 0; ; {
		files, err := h.db.ListCachedProxyFiles(ctx, repo.ID, after, proxyCachePage)
		if err != nil {
			return nil, false, err //nolint:wrapcheck // the caller logs it with its operation
		}

		for _, f := range files {
			if repo.Format == "deb" {
				noteSuite(suites, f.CacheKey)
			}

			pkg, ok := proxy.CachedPackageOf(repo.Format, f.CacheKey)
			if !ok {
				continue
			}

			k := key{pkg, cmp.Or(cachedDistro(repo.Format, f.CacheKey, pkg.Version), upstream)}
			if found[k] == nil {
				found[k] = &proxyPackage{CachedPackage: pkg, distro: k.distro}
			}

			found[k].add(f)
		}

		if len(files) < proxyCachePage {
			break
		}

		if read += len(files); read >= maxProxyPackageFiles {
			truncated = true
			break
		}

		after = files[len(files)-1].CacheKey
	}

	packages := slices.Collect(maps.Values(found))

	// The path of a deb does not name its release. When the cache holds the
	// indexes of one release only, apt found the package there.
	if only := onlyKey(suites); only != "" {
		for _, p := range packages {
			p.distro = cmp.Or(p.distro, only)
		}
	}

	slices.SortFunc(packages, func(a, b *proxyPackage) int {
		return cmp.Or(
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version), cmp.Compare(a.Arch, b.Arch), cmp.Compare(a.distro, b.distro),
		)
	})

	return packages, truncated, nil
}

func (p *proxyPackage) add(f models.CachedProxyFile) {
	p.ids = append(p.ids, f.ID)
	p.size += f.SizeBytes

	if p.path == "" || f.SizeBytes > p.largest {
		p.path, p.largest = f.CacheKey, f.SizeBytes
	}

	if f.CachedAt.After(p.cachedAt) {
		p.cachedAt = f.CachedAt
	}

	if f.LastDownloadedAt != nil && (p.lastDownloaded == nil || f.LastDownloadedAt.After(*p.lastDownloaded)) {
		p.lastDownloaded = f.LastDownloadedAt
	}
}

// cachedDistro is the distribution release a cached package was built for, as
// its version (deb, rpm) or its path (deb below dists/, apk) tells; empty when
// neither does.
func cachedDistro(format, key, version string) string {
	switch format {
	case "deb":
		suite, _ := keySuite(key)
		return vuln.DebDistro(version, suite)
	case "rpm":
		return vuln.RPMDistro(version, "")
	case "apk":
		for dir := range strings.SplitSeq(key, "/") {
			if dir == "edge" {
				return "alpine-edge"
			}

			if d := vuln.AlpineDistro(dir); d != "" {
				return d
			}
		}
	}

	return ""
}

// noteSuite records the release of a cached deb index ("dists/SUITE/..."), ""
// for one of an unknown release.
func noteSuite(suites map[string]bool, key string) {
	if suite, ok := keySuite(key); ok {
		suites[vuln.DebDistro("", suite)] = true
	}
}

// keySuite is SUITE of a deb path "dists/SUITE/...".
func keySuite(key string) (string, bool) {
	_, rest, found := strings.Cut("/"+key, "/dists/")
	suite, _, inSuite := strings.Cut(rest, "/")

	return suite, found && inSuite
}

// urlRelease is a release in the address of a repository made for one:
// "/debian/12/", "/ubuntu/24.04/", "/Debian_12/", "/xUbuntu_24.04/".
var urlRelease = regexp.MustCompile(`(?i)/x?(debian|ubuntu)[/_-](\d{1,2}(?:\.\d{2})?)(?:/|$)`)

// urlDistro is the release the upstream address of a deb repository names, by
// number or as a directory with its codename ("/bookworm/"); empty for the
// address of an archive of several releases.
func urlDistro(upstream string) string {
	u, err := url.Parse(upstream)
	if err != nil {
		return ""
	}

	if m := urlRelease.FindStringSubmatch(u.Path); m != nil {
		return strings.ToLower(m[1]) + "-" + m[2]
	}

	for dir := range strings.SplitSeq(u.Path, "/") {
		if d := vuln.DebDistro("", dir); d != "" {
			return d
		}
	}

	return ""
}

// onlyKey is the key of a set of one; empty for any other.
func onlyKey(set map[string]bool) string {
	if len(set) != 1 {
		return ""
	}

	for k := range set {
		return k
	}

	return ""
}

// distinct lists the values of the packages, sorted and without the empty one.
func distinct(packages []*proxyPackage, value func(*proxyPackage) string) []string {
	set := map[string]bool{}
	for _, p := range packages {
		set[value(p)] = true
	}

	delete(set, "")

	return append([]string{}, slices.Sorted(maps.Keys(set))...)
}
