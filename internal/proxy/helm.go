// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/lazyre"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/presign"
	pkghelm "github.com/openartifact/openartifact/pkg/helm"
)

// Helm proxy repositories mirror a classic chart repository (upstream_url is
// the directory that holds index.yaml, for example https://charts.jetstack.io):
//
//   - index.yaml is cached verbatim under the key "index.yaml" with the
//     repository's cache TTL and serve-stale rules. Every response rewrites
//     each chart URL (absolute, or relative to the upstream) to the reference
//     charts/<file>, which helm resolves against the repository URL: no origin
//     is involved, so the cache stays upstream-shaped and the ETag does not
//     depend on the host the request came in on.
//     Versions that only list URLs that cannot be mirrored (oci://) are left
//     out: this server could not serve them. So are versions younger than the
//     minimum age (min_age_hours) by their "created" timestamp and versions the
//     repository's curation rules make unavailable (chart name and version), and
//     a file only such versions list is refused (403); a version without a
//     parsable "created" passes the minimum age.
//   - Charts (GET /charts/<file>) are cached under "charts/<file>", immutable
//     (or for the repository TTL when the index lists no digest for them).
//     The upstream URL and digest come from the cached index entry whose URL
//     ends in <file>; when two entries list different URLs that end in the
//     same file name, the later one is served as <name>-<hash of its URL>.<ext>
//     (see helmFileNamer); bytes that do not match its digest are refused and never
//     cached. GET /charts/<file>.prov (helm pull --verify) fetches the
//     provenance file next to the chart.
//
// Helm OCI registries are not classic repositories: use a docker proxy.

const (
	helmIndexKey = "index.yaml"

	// maxHelmIndexBytes bounds an index read into memory for rewriting; large
	// public repositories publish indexes of tens of megabytes.
	maxHelmIndexBytes = 256 << 20

	// helmIndexMaxAge is how long shared caches may reuse a public
	// repository's index.yaml before revalidating (as for hosted helm).
	helmIndexMaxAge = 60

	helmChartsDir = "charts/"
	helmProvExt   = ".prov"
)

var errNotHelmIndex = fmt.Errorf("%w: upstream answer is not a helm index", errUnusableDoc)

func (s *Service) serveHelm(w http.ResponseWriter, r *http.Request, repo *models.Repository, relPath string) {
	rel := strings.TrimPrefix(relPath, "/")

	if rel == helmIndexKey {
		s.serveHelmIndex(w, r, repo)
		return
	}

	file, ok := strings.CutPrefix(rel, helmChartsDir)
	if !ok || !pathseg.Name(file) {
		http.NotFound(w, r)
		return
	}

	if _, ok := CleanPath(rel); !ok {
		http.NotFound(w, r)
		return
	}

	s.serveHelmChart(w, r, repo, file)
}

// verifyHelmIndex refuses an upstream index.yaml that does not parse as one
// (an HTML error page served with 200, a truncated document).
func verifyHelmIndex(spool io.ReadSeeker) error {
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind spool: %w", err)
	}

	body, err := io.ReadAll(io.LimitReader(spool, maxHelmIndexBytes+1))
	if err != nil {
		return fmt.Errorf("read spool: %w", err)
	}

	if len(body) > maxHelmIndexBytes {
		return errNotHelmIndex
	}

	if _, err := pkghelm.ParseIndex(body); err != nil {
		return errNotHelmIndex
	}

	return nil
}

// helmIndexDoc is the upstream index.yaml: refused unless it parses as one (an
// HTML error page served with 200, a truncated document).
var helmIndexDoc = metaDoc{ //nolint:gochecknoglobals // read-only descriptor
	key:   helmIndexKey,
	opts:  staticOpts(fetchOpts{verify: verifyHelmIndex}),
	limit: maxHelmIndexBytes,
	what:  "helm index",
	bad:   badDocUpstream,
}

// helmIndexETag identifies one rendering of a cached index: the upstream body
// everything the rewritten URLs derive from and the version gate (stamp: which
// versions it lets through).
func (s *Service) helmIndexETag(repo *models.Repository, blobKey, stamp string) string {
	sum := sha256.Sum256([]byte(blobKey + "\x00" + repo.Name + "\x00" + repo.UpstreamURL + "\x00" + stamp))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *Service) serveHelmIndex(w http.ResponseWriter, r *http.Request, repo *models.Repository) {
	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	s.serveRendered(w, r, repo, renderedDoc{
		metaDoc: helmIndexDoc,
		maxAge:  helmIndexMaxAge,
		etag:    func(blobKey string) string { return s.helmIndexETag(repo, blobKey, g.Stamp()) },
		render: func(body []byte, _ *resolution) ([]byte, string, error) {
			out, err := s.renderHelmIndex(repo, body, g)
			return out, "application/yaml", err
		},
	})
}

// helmUpstreamBase is the upstream repository URL with a trailing slash:
// relative chart URLs resolve against it, as helm does.
func helmUpstreamBase(upstream string) (*url.URL, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("parse upstream url: %w", err)
	}

	u.Path = strings.TrimRight(u.Path, "/") + "/"
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""

	return u, nil
}

// resolveChartURL resolves a chart URL of the index against the upstream. Only
// http(s) charts can be mirrored.
func resolveChartURL(upstream *url.URL, raw string) (*url.URL, bool) {
	ref, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}

	target := upstream.ResolveReference(ref)
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, false
	}

	target.Fragment = ""

	return target, true
}

// renderHelmIndex points every chart URL of the cached upstream index at this
// repository. A version the gate holds back (minimum age, curation) is left out
// (after its files were named: the names of the later ones do not depend on the
// gate).
func (s *Service) renderHelmIndex(repo *models.Repository, body []byte, g versionGate) ([]byte, error) {
	ix, err := pkghelm.ParseIndex(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNotHelmIndex, err)
	}

	upstream, err := helmUpstreamBase(repo.UpstreamURL)
	if err != nil {
		return nil, err
	}

	var namer helmFileNamer

	ix.RewriteURLs(func(cv pkghelm.ChartVersion) []string {
		var out []string

		for _, raw := range cv.URLs {
			target, ok := resolveChartURL(upstream, raw)
			if !ok {
				continue
			}

			file, ok := namer.name(target)
			if !ok {
				continue
			}

			if u := helmChartsDir + url.PathEscape(file); !slices.Contains(out, u) {
				out = append(out, u)
			}
		}

		if hidden, _ := g.Hidden(cv.Name, cv.Version, cv.Published()); hidden {
			return nil
		}

		return out
	})

	out, err := ix.Marshal()
	if err != nil {
		return nil, fmt.Errorf("render helm index: %w", err)
	}

	return out, nil
}

func (s *Service) serveHelmChart(w http.ResponseWriter, r *http.Request, repo *models.Repository, file string) {
	key := helmChartsDir + file

	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	// A chart already in the cache is served without locate, and with it the
	// minimum age (a file that was served once stays served). Curation is
	// checked first anyway, from the cached index, so a version curated after
	// the chart was cached is refused too. Only the rules decide here: the
	// created time is not passed.
	if g.Set.CanHide() {
		if cerr := s.checkHelmCurated(r.Context(), repo, g, file, key); cerr != nil {
			s.writeResolveError(w, r, cerr)
			return
		}
	}

	s.serveDownload(w, r, repo, key, func(ctx context.Context) (download, error) {
		return s.locateHelmChart(ctx, repo, file, key, g)
	})
}

// helmNamerSuffix is what helmFileNamer appends to the version of a second chart
// of the same file name.
var helmNamerSuffix = lazyre.New(`-[0-9a-f]{8}$`)

// checkHelmCurated is the curation verdict on charts/<file> before the cache is
// read: by the versions of the cached index that list it, else (the upstream no
// longer has it) by the name and version its file name states.
func (s *Service) checkHelmCurated(
	ctx context.Context, repo *models.Repository, g versionGate, file, key string,
) error {
	_, err := s.findHelmFile(ctx, repo, file, func(cv pkghelm.ChartVersion) error {
		return checkGate(g, cv.Name, cv.Version, time.Time{})
	})
	if !errors.Is(err, errNotFound) {
		return err
	}

	name, version, ok := helmCoordinates(strings.TrimSuffix(key, helmProvExt))
	if !ok {
		return s.checkUnlisted(ctx, repo, g, key, file)
	}

	versions := []string{version}
	if plain := helmNamerSuffix().ReplaceAllString(version, ""); plain != version {
		versions = append(versions, plain)
	}

	return s.checkUnlisted(ctx, repo, g, key, name, versions...)
}

// findHelmFile finds file in the cached index. hold is the refusal of a version
// that lists it (nil when it is available); a file only held versions list
// answers the first of their refusals, one no version lists is errNotFound.
func (s *Service) findHelmFile(
	ctx context.Context, repo *models.Repository, file string, hold func(pkghelm.ChartVersion) error,
) (helmFile, error) {
	ix, _, err := parseDoc(ctx, s, repo, helmIndexDoc, func(body []byte, _ *resolution) (*pkghelm.Index, error) {
		return pkghelm.ParseIndex(body)
	})
	if err != nil {
		return helmFile{}, err
	}

	upstream, err := helmUpstreamBase(repo.UpstreamURL)
	if err != nil {
		s.log.Errorw("invalid proxy upstream url", "repo", repo.Name, "error", err)
		return helmFile{}, errInternal
	}

	f, found := locateHelmFile(ix, upstream, file, hold)
	if !found {
		return helmFile{}, errNotFound
	}

	if f.hold != nil {
		return helmFile{}, f.hold
	}

	return f, nil
}

// locateHelmChart finds file in the cached index: where it lives upstream and
// the digest it must have; bytes that do not match are refused and never
// cached. A file no version of the index lists is errNotFound; one that only
// versions the gate holds back list is refused with the gate's error.
func (s *Service) locateHelmChart(ctx context.Context, repo *models.Repository, file, key string, g versionGate) (download, error) {
	f, err := s.findHelmFile(ctx, repo, file, func(cv pkghelm.ChartVersion) error {
		return checkGate(g, cv.Name, cv.Version, cv.Published())
	})
	if err != nil {
		return download{}, err
	}

	want, ok := helmDigest(f.digest)
	if !ok {
		s.log.Warnw("upstream helm index lists an unusable digest, refusing", "repo", repo.Name, "path", key, "digest", f.digest)
		return download{}, errVerify
	}

	return download{url: f.target.String(), opts: fetchOpts{wantSHA256: want, unverified: want == ""}}, nil
}

// helmFile is a chart file located in an index.
type helmFile struct {
	target *url.URL
	digest string
	// hold is set when every version that lists the file is held back: the
	// refusal of the first of them.
	hold error
}

// locateHelmFile returns where the charts/<file> of the index lives upstream
// and the digest it must have. A <chart>.prov file is not listed in an index:
// it sits next to its chart and has no digest. hold says which versions are
// held back (nil: available).
func locateHelmFile(ix *pkghelm.Index, upstream *url.URL, file string, hold func(pkghelm.ChartVersion) error) (helmFile, bool) {
	if f, found := findHelmChart(ix, upstream, file, hold); found {
		return f, true
	}

	chart, isProv := strings.CutSuffix(file, helmProvExt)
	if !isProv {
		return helmFile{}, false
	}

	f, found := findHelmChart(ix, upstream, chart, hold)
	if !found {
		return helmFile{}, false
	}

	prov := *f.target
	prov.Path += helmProvExt
	prov.RawPath = ""

	return helmFile{target: &prov, hold: f.hold}, true
}

// findHelmChart returns the URL and digest of the first index entry that lists
// a chart URL ending in file and is not held back; when only held entries list
// it, the first of them, with its refusal.
func findHelmChart(ix *pkghelm.Index, upstream *url.URL, file string, hold func(pkghelm.ChartVersion) error) (helmFile, bool) {
	var (
		namer helmFileNamer
		first *helmFile
	)

	for cv := range ix.Versions() {
		for _, raw := range cv.URLs {
			target, ok := resolveChartURL(upstream, raw)
			if !ok {
				continue
			}

			if f, ok := namer.name(target); !ok || f != file {
				continue
			}

			herr := hold(cv)
			if herr == nil {
				return helmFile{target: target, digest: cv.Digest}, true
			}

			if first == nil {
				first = &helmFile{target: target, digest: cv.Digest, hold: herr}
			}
		}
	}

	if first == nil {
		return helmFile{}, false
	}

	return *first, true
}

// helmFileNamer assigns every chart URL of an index the file name it is served
// under (charts/<file>). That is the last segment of the URL path, so the first
// entry to claim a name keeps it; a later entry listing a different URL with
// the same last segment (stable/foo-1.0.0.tgz and incubator/foo-1.0.0.tgz)
// gets the name with a hash of its URL before the extension, instead of
// resolving to the first one's bytes. Rendering and lookup walk the index in
// the same document order, so they agree on every name.
type helmFileNamer struct {
	owner map[string]string // served file name -> URL that claimed it
}

// name returns the file name target is served under; false when the URL has no
// usable file name or both candidate names belong to other URLs.
func (n *helmFileNamer) name(target *url.URL) (string, bool) {
	file, ok := pkghelm.ChartFile(target)
	if !ok {
		return "", false
	}

	raw := target.String()

	if n.owner == nil {
		n.owner = make(map[string]string)
	}

	sum := sha256.Sum256([]byte(raw))
	ext := path.Ext(file)

	for _, candidate := range []string{file, strings.TrimSuffix(file, ext) + "-" + hex.EncodeToString(sum[:4]) + ext} {
		owner, taken := n.owner[candidate]
		if !taken {
			n.owner[candidate] = raw
			return candidate, true
		}

		if owner == raw {
			return candidate, true
		}
	}

	return "", false
}

// helmDigest normalizes an index digest to lowercase SHA-256 hex. An absent
// digest is accepted unverified (ok, ""); a present one that is not SHA-256
// hex is refused.
func helmDigest(digest string) (string, bool) {
	d := strings.ToLower(strings.TrimSpace(digest))
	d = strings.TrimPrefix(d, "sha256:")

	if d == "" {
		return "", true
	}

	if raw, err := hex.DecodeString(d); err != nil || len(raw) != sha256.Size {
		return "", false
	}

	return d, true
}

// HelmHooks is the proxy hooks of the helm format.
var HelmHooks = Hooks{ //nolint:gochecknoglobals // format hook table
	Serve: (*Service).serveHelm,
	// Chart archives (charts/<file>), not index.yaml or provenance files.
	Immutable: func(key string) bool {
		return strings.HasPrefix(key, helmChartsDir) && !strings.HasSuffix(keyName(key), helmProvExt)
	},
	IsMetadata: func(key string) bool { return keyName(key) == helmIndexKey },
	Published:  (*Service).helmPublished,
	Versions:   (*Service).helmVersions,
	BlobPath:   presign.HelmBlobPath,
}

// helmPublished dates version of the chart name from the cached index's
// "created" field, never fetching.
func (s *Service) helmPublished(ctx context.Context, repo *models.Repository, name, version string) (time.Time, bool) {
	body, ok := s.cachedDocBody(ctx, repo, helmIndexDoc)
	if !ok {
		return time.Time{}, false
	}

	ix, err := pkghelm.ParseIndex(body)
	if err != nil {
		return time.Time{}, false
	}

	for cv := range ix.Versions() {
		if cv.Name == name && cv.Version == version {
			published := cv.Published()
			return published, !published.IsZero()
		}
	}

	return time.Time{}, false
}
