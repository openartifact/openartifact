// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the MD5sum PACKAGES field is the only digest CRAN publishes for a package
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/presign"
	pkgcran "github.com/openartifact/openartifact/pkg/cran"
)

// CRAN proxy repositories mirror a CRAN-style repository (upstream_url is its
// root, for example https://cloud.r-project.org):
//
//   - The index of a tree (src/contrib, bin/windows/contrib/<R>,
//     bin/macosx/.../contrib/<R>) is cached once, as the upstream's
//     <tree>/PACKAGES.gz under that key, with the repository's cache TTL and
//     serve-stale rules, and PACKAGES, PACKAGES.gz and PACKAGES.rds are all
//     rendered from it, whichever the client asks for. A tree the upstream does
//     not have is 404. Versions the repository's curation rules make
//     unavailable are left out of the index.
//   - The listing of a package's Archive/<pkg>/ directory (its older source
//     versions, what remotes::install_version reads) is cached as the
//     upstream's listing under that key, with the repository's cache TTL, and
//     rendered with the versions the curation rules hold back left out. A
//     package the upstream never archived is 404 (negative-cached).
//   - A package file is cached under its canonical key <tree>/<pkg>_<ver>.<ext>,
//     wherever it was found upstream: the current source version is in
//     src/contrib, an older one in src/contrib/Archive/<pkg>, and a client may
//     ask either path. A file the index lists is checked against the MD5sum it
//     lists (and cached as immutable when it is a source package); a file it
//     does not list (an archived version) is fetched without a digest to check
//     and cached for the repository TTL only.
//
// CRAN publishes no time per version, so the minimum age (min_age_hours) does
// not apply; curation does, by package name and version.
//
// The versions of a package (Hooks.Versions, for the availability check) are
// the one the cached source index lists and the ones the cached Archive listing
// names. Both must be cached, the listing no older than the index: when CRAN
// releases a version, the one it replaces moves from the index to the Archive,
// so a listing fetched before the index may lack it.

const (
	cranIndexKeyName = "PACKAGES.gz"

	// cranIndexMaxAge is how long shared caches may reuse the rendering of a
	// public repository's index before revalidating.
	cranIndexMaxAge = 60

	cranSourcePrefix = pkgcran.SourceTree + "/"
)

var (
	errNotCRANIndex   = fmt.Errorf("%w: upstream answer is not a PACKAGES index", errUnusableDoc)
	errNotCRANListing = fmt.Errorf("%w: upstream answer is not an Archive listing", errUnusableDoc)
)

func (s *Service) serveCRAN(w http.ResponseWriter, r *http.Request, repo *models.Repository, rel string) {
	p, ok := pkgcran.ParsePath(rel)
	if !ok {
		http.NotFound(w, r)
		return
	}

	switch p.Kind {
	case pkgcran.KindIndex:
		s.serveCRANIndex(w, r, repo, p)
	case pkgcran.KindPackage, pkgcran.KindArchivePackage:
		s.serveCRANPackage(w, r, repo, p)
	case pkgcran.KindArchiveDir:
		s.serveCRANArchive(w, r, repo, p.Package)
	case pkgcran.KindArchiveRoot, pkgcran.KindOther:
		// The upstream's list of every archived package is not mirrored.
		http.NotFound(w, r)
	}
}

// cranArchiveDoc is the upstream listing of Archive/<pkg>/, refused unless it
// names a source file of pkg (an HTML error page served with 200 names none,
// and a directory the upstream keeps holds at least one file). The cached copy
// starts with a line naming the blob of the source index that was cached when
// the fetch began (cranArchiveMark), which is what cranVersions compares.
func (s *Service) cranArchiveDoc(repo *models.Repository, pkg string) metaDoc {
	return metaDoc{
		key: cranArchiveKey(pkg),
		opts: func(fctx context.Context, _ string) fetchOpts {
			index := s.cranSourceIndexBlob(fctx, repo)

			return fetchOpts{
				transform: func(resp *http.Response) error { return markCRANArchive(resp, index) },
				verify:    func(spool io.ReadSeeker) error { return verifyCRANArchive(spool, pkg) },
			}
		},
		limit: pkgcran.MaxListingBytes + len(cranArchiveMark) + len(cranArchiveMarkEnd) + sha256.Size*2,
		what:  "cran archive listing",
		bad:   badDocDrop,
	}
}

func cranArchiveKey(pkg string) string {
	return pkgcran.SourceTree + "/" + pkgcran.ArchiveDir + "/" + pkg + "/"
}

// The first line of a cached Archive listing: an HTML comment naming the blob
// of the source index cached when the listing was fetched ("" when none was).
const (
	cranArchiveMark    = "<!-- openartifact source index: "
	cranArchiveMarkEnd = " -->\n"
)

// cranSourceIndexBlob is the blob of the cached source index, "" when none is
// cached (or it cannot be read).
func (s *Service) cranSourceIndexBlob(ctx context.Context, repo *models.Repository) string {
	idx, err := s.db.GetProxyCacheEntry(ctx, repo.ID, cranIndexDoc(pkgcran.Source).key)
	if err != nil || idx == nil || idx.StatusCode == http.StatusNotFound {
		return ""
	}

	return idx.BlobKey
}

// markCRANArchive prefixes the upstream listing with the line naming index. A
// body cut short is an upstream failure.
func markCRANArchive(resp *http.Response, index string) error {
	page, err := io.ReadAll(io.LimitReader(resp.Body, pkgcran.MaxListingBytes+1))
	if err != nil {
		return errUpstreamDown
	}

	if len(page) > pkgcran.MaxListingBytes {
		return errNotCRANListing
	}

	replaceBody(resp, append([]byte(cranArchiveMark+index+cranArchiveMarkEnd), page...))

	return nil
}

// cranArchiveIndex returns the source index blob a cached listing names.
func cranArchiveIndex(page []byte) (string, bool) {
	rest, ok := bytes.CutPrefix(page, []byte(cranArchiveMark))
	if !ok {
		return "", false
	}

	index, _, ok := bytes.Cut(rest, []byte(cranArchiveMarkEnd))

	return string(index), ok
}

func verifyCRANArchive(spool io.ReadSeeker, pkg string) error {
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind spool: %w", err)
	}

	page, err := io.ReadAll(io.LimitReader(spool, pkgcran.MaxListingBytes+int64(len(cranArchiveMark))+1024))
	if err != nil {
		return fmt.Errorf("read listing: %w", err)
	}

	if len(pkgcran.ArchiveVersions(page, pkg)) == 0 {
		return errNotCRANListing
	}

	return nil
}

// cranArchiveState is pkg's cached Archive entry judged against the cached
// source index.
type cranArchiveState struct {
	index, archive *models.ProxyCacheEntry
	// page is the cached listing; nil for a cached 404.
	page []byte
	// current says the entry can be combined with the index: a listing fetched
	// while this very index was cached (a release moves the version the index
	// listed into the Archive, so a listing fetched against another index may
	// lack it), or an unexpired 404 stored no earlier than the index.
	current bool
	// expired404 says the entry is a 404 past the negative-cache TTL: the
	// normal resolution of its key fetches it again.
	expired404 bool
}

// cranArchiveState reads the cached source index and Archive entry of pkg. ok
// is false when either is not cached or cannot be read.
func (s *Service) cranArchiveState(ctx context.Context, repo *models.Repository, pkg string) (cranArchiveState, bool) {
	idx, err := s.db.GetProxyCacheEntry(ctx, repo.ID, cranIndexDoc(pkgcran.Source).key)
	if err != nil || idx == nil || idx.StatusCode == http.StatusNotFound || idx.BlobKey == "" {
		return cranArchiveState{}, false
	}

	archive := s.cranArchiveDoc(repo, pkg)

	arch, err := s.db.GetProxyCacheEntry(ctx, repo.ID, archive.key)
	if err != nil || arch == nil {
		return cranArchiveState{}, false
	}

	st := cranArchiveState{index: idx, archive: arch}

	if arch.StatusCode == http.StatusNotFound || arch.BlobKey == "" {
		// Past the negative-cache TTL the HTTP side no longer trusts the 404,
		// so neither does the version check.
		st.expired404 = !time.Now().Before(arch.ExpiresAt)
		st.current = !arch.UpdatedAt.Before(idx.UpdatedAt) && !st.expired404

		return st, true
	}

	page, ok := s.cachedBlobBody(ctx, arch.BlobKey, archive)
	if !ok {
		return cranArchiveState{}, false
	}

	fetchedAgainst, marked := cranArchiveIndex(page)
	st.page, st.current = page, marked && fetchedAgainst == idx.BlobKey

	return st, true
}

// refreshCRANArchive fetches the Archive listing of pkg again in the flight of
// its cache key, so that concurrent requests (and a plain cache miss of the
// same key) share one upstream fetch and one write. Inside the flight the state
// is read again: a refresh that finished just before has already made the
// listing current, and then the cached entry is the flight's result. A failed
// refresh is logged and the caller serves the cached copy.
func (s *Service) refreshCRANArchive(ctx context.Context, repo *models.Repository, pkg string, doc metaDoc) {
	_, err := s.flights.do(ctx, flightKey(repo, doc.key), func() (*resolution, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()

		fresh, stale, lerr := s.lookup(fctx, repo, doc.key)

		// Waiters that joined from resolveEntry expect its result: the fresh
		// entry, errNotFound for a fresh 404, or the fetched one.
		if st, ok := s.cranArchiveState(fctx, repo, pkg); !ok || st.current {
			if lerr != nil {
				return nil, lerr
			}

			if fresh != nil {
				return &resolution{entry: fresh, fromCache: true}, nil
			}
		}

		entry, ferr := s.fetchDoc(repo, doc)(withStaleFallback(fctx, s.staleUsable(repo, stale)))
		if ferr == nil {
			return &resolution{entry: entry}, nil
		}

		if errors.Is(ferr, errUpstreamDown) && s.staleUsable(repo, stale) {
			return &resolution{entry: stale, fromCache: true, stale: true}, nil
		}

		return nil, ferr
	})
	if err != nil && !errors.Is(err, errNotFound) {
		s.log.Debugw("cran archive listing refresh failed, serving the cached one", "repo", repo.Name, "package", pkg, "error", err)
	}
}

// serveCRANArchive serves the listing of Archive/<pkg>/ from the cached
// upstream listing, with the versions the gate holds back left out. A cached
// listing (or 404) that does not go with the cached source index is fetched
// again first, so that requesting it (oa check --fetch, remotes) is what makes
// the availability check able to answer; when that fetch fails the cached copy
// is served.
func (s *Service) serveCRANArchive(w http.ResponseWriter, r *http.Request, repo *models.Repository, pkg string) {
	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	doc := s.cranArchiveDoc(repo, pkg)

	// An expired 404 is left to serveRendered, which fetches it once: refreshing
	// it here first would make a second upstream attempt when the upstream fails.
	if st, ok := s.cranArchiveState(r.Context(), repo, pkg); ok && !st.current && !st.expired404 {
		s.refreshCRANArchive(r.Context(), repo, pkg, doc)
	}

	s.serveRendered(w, r, repo, renderedDoc{
		metaDoc: doc,
		maxAge:  cranIndexMaxAge,
		etag: func(blobKey string) string {
			return cranIndexETag(blobKey, pkgcran.VariantText, "archive\x00"+g.Stamp())
		},
		render: func(body []byte, _ *resolution) ([]byte, string, error) {
			var files []string

			for _, v := range pkgcran.ArchiveVersions(body, pkg) {
				if hidden, _ := g.Hidden(pkg, v, time.Time{}); !hidden {
					files = append(files, pkg+"_"+v+pkgcran.Source.Ext)
				}
			}

			return pkgcran.RenderListing("/"+cranArchiveKey(pkg), files), "text/html; charset=utf-8", nil
		},
	})
}

// cranIndexDoc is the upstream PACKAGES.gz of a tree, refused unless it parses
// as an index (an HTML error page served with 200, a truncated download).
func cranIndexDoc(tree pkgcran.Tree) metaDoc {
	return metaDoc{
		key:   tree.Dir + "/" + cranIndexKeyName,
		opts:  staticOpts(fetchOpts{verify: verifyCRANIndex}),
		limit: pkgcran.MaxIndexBytes,
		what:  "cran index",
		bad:   badDocDrop,
	}
}

func verifyCRANIndex(spool io.ReadSeeker) error {
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind spool: %w", err)
	}

	if _, err := readCRANIndex(spool); err != nil {
		return errNotCRANIndex
	}

	return nil
}

// readCRANIndex decompresses and parses a PACKAGES.gz.
func readCRANIndex(r io.Reader) ([]pkgcran.Record, error) {
	text, err := pkgcran.Gunzip(r, pkgcran.MaxIndexBytes)
	if err != nil {
		return nil, fmt.Errorf("read index: %w", err)
	}

	recs, err := pkgcran.ParsePackages(bytes.NewReader(text), pkgcran.MaxIndexBytes)
	if err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}

	return recs, nil
}

// cranIndexETag identifies one rendering of a cached index: the upstream body
// it derives from, the variant, and the version gate (stamp: which versions it
// lets through).
func cranIndexETag(blobKey string, variant pkgcran.Variant, stamp string) string {
	sum := sha256.Sum256([]byte(blobKey + "\x00" + variant.File() + "\x00" + stamp))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *Service) serveCRANIndex(w http.ResponseWriter, r *http.Request, repo *models.Repository, p pkgcran.Path) {
	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	s.serveRendered(w, r, repo, renderedDoc{
		metaDoc: cranIndexDoc(p.Tree),
		maxAge:  cranIndexMaxAge,
		etag:    func(blobKey string) string { return cranIndexETag(blobKey, p.Variant, g.Stamp()) },
		render: func(body []byte, _ *resolution) ([]byte, string, error) {
			recs, err := readCRANIndex(bytes.NewReader(body))
			if err != nil {
				return nil, "", fmt.Errorf("%w: %w", errNotCRANIndex, err)
			}

			if g.Active() {
				recs = dropHeldCRAN(recs, g)
			}

			out, err := renderCRANVariant(recs, p)

			return out, p.Variant.ContentType(), err
		},
	})
}

// dropHeldCRAN removes the records of the versions the gate holds back.
func dropHeldCRAN(recs []pkgcran.Record, g versionGate) []pkgcran.Record {
	out := recs[:0:0]

	for _, rec := range recs {
		if hidden, _ := g.Hidden(rec.Get("Package"), rec.Get("Version"), time.Time{}); !hidden {
			out = append(out, rec)
		}
	}

	return out
}

func renderCRANVariant(recs []pkgcran.Record, p pkgcran.Path) ([]byte, error) {
	switch p.Variant {
	case pkgcran.VariantGzip:
		return pkgcran.Gzip(pkgcran.RenderText(recs)) //nolint:wrapcheck // caller logs
	case pkgcran.VariantRDS:
		return pkgcran.RenderRDS(recs, p.Tree.Binary) //nolint:wrapcheck // caller logs
	case pkgcran.VariantText:
	}

	return pkgcran.RenderText(recs), nil
}

func (s *Service) serveCRANPackage(w http.ResponseWriter, r *http.Request, repo *models.Repository, p pkgcran.Path) {
	s.serveCachedFetch(w, r, repo, p.Canonical(), func(fctx context.Context) (*models.ProxyCacheEntry, error) {
		return s.fetchCRANPackage(fctx, repo, p)
	})
}

// fetchCRANPackage fetches the package file p names from the upstream, where
// the upstream keeps it: the tree's own directory, and for a source package the
// Archive of the package too (the current version is in one, older ones in the
// other, and which is which changes as the package is updated).
func (s *Service) fetchCRANPackage(ctx context.Context, repo *models.Repository, p pkgcran.Path) (*models.ProxyCacheEntry, error) {
	key := p.Canonical()

	listed, err := s.cranListed(ctx, repo, p)
	if err != nil {
		return nil, err
	}

	paths := []string{key}
	if !p.Tree.Binary {
		paths = []string{key, pkgcran.SourceTree + "/" + pkgcran.ArchiveDir + "/" + p.Package + "/" + p.File}
		if p.Kind == pkgcran.KindArchivePackage && listed == "" {
			paths[0], paths[1] = paths[1], paths[0]
		}
	}

	opts := cranFileOpts(listed)

	for i, upstreamPath := range paths {
		target, uerr := upstreamURL(repo.UpstreamURL, upstreamPath)
		if uerr != nil {
			s.log.Errorw("invalid proxy upstream url", "repo", repo.Name, "error", uerr)
			return nil, errInternal
		}

		o := opts()
		// A miss of one location says nothing about the canonical package until the fallback is tried.
		o.keepCached = i < len(paths)-1

		entry, ferr := s.fetchDownload(ctx, repo, key, download{url: target, opts: o})
		if !errors.Is(ferr, errNotFound) {
			return entry, ferr
		}
	}

	return nil, errNotFound
}

// cranFileOpts returns the fetch options of a package file whose index record
// lists md5 ("" when it is not listed). A fresh value per fetch: vouched is
// written by verify.
func cranFileOpts(md5sum string) func() fetchOpts {
	return func() fetchOpts {
		vouched := false

		return fetchOpts{
			vouched: &vouched,
			verify:  func(spool io.ReadSeeker) error { return verifyCRANFile(spool, md5sum, &vouched) },
		}
	}
}

// verifyCRANFile checks a package against the MD5sum its index record lists
// (setting vouched). A file with no listed digest passes unchecked and is
// cached for the repository TTL only.
func verifyCRANFile(spool io.ReadSeeker, want string, vouched *bool) error {
	if want == "" {
		return nil
	}

	h := md5.New() //nolint:gosec // see the import
	if _, err := io.Copy(h, spool); err != nil {
		return fmt.Errorf("hash file: %w", err)
	}

	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want) {
		return fmt.Errorf("%w: md5 %s, the index lists %s", errVerify, got, want)
	}

	*vouched = true

	return nil
}

// cranListed returns the MD5sum the cached index of p's tree lists for exactly
// p's package and version, "" when it lists another version of the package, or
// none (an archived version), or no digest. An index the upstream does not have
// lists nothing. Only a failure to read an index that exists is an error.
func (s *Service) cranListed(ctx context.Context, repo *models.Repository, p pkgcran.Path) (string, error) {
	want, _, err := parseDoc(ctx, s, repo, cranIndexDoc(p.Tree), func(body []byte, _ *resolution) (string, error) {
		recs, err := readCRANIndex(bytes.NewReader(body))
		if err != nil {
			return "", err
		}

		for _, rec := range recs {
			if rec.Get("Package") == p.Package && rec.Get("Version") == p.Version {
				return rec.Get("MD5sum"), nil
			}
		}

		return "", nil
	})

	if errors.Is(err, errNotFound) {
		return "", nil
	}

	return want, err
}

// cranCoordinates parses a cache key or request path into the package and
// version of the package file it names.
func cranCoordinates(key string) (string, string, bool) {
	p, ok := pkgcran.ParsePath(key)
	if !ok || (p.Kind != pkgcran.KindPackage && p.Kind != pkgcran.KindArchivePackage) {
		return "", "", false
	}

	return p.Package, p.Version, true
}

// cranImmutable reports whether the cached file at key never changes: a source
// package whose index digest was checked. Binary packages are rebuilt in place
// by CRAN.
func cranImmutable(key string) bool {
	return strings.HasPrefix(key, cranSourcePrefix) && strings.HasSuffix(key, pkgcran.Source.Ext)
}

// cranVersions is Hooks.Versions: the version of pkg the cached source index
// lists and the versions its cached Archive listing names (none when the
// upstream answered 404 for it: the package was never archived). ok is false
// unless both are cached and go together (cranArchiveState.current). Both are
// read from the blobs that were judged, not looked up again.
func (s *Service) cranVersions(ctx context.Context, repo *models.Repository, pkg string) ([]DatedVersion, bool) {
	if !pkgcran.ValidPackageName(pkg) {
		return nil, false
	}

	st, ok := s.cranArchiveState(ctx, repo, pkg)
	if !ok || !st.current {
		return nil, false
	}

	var versions []string
	if st.page != nil {
		versions = pkgcran.ArchiveVersions(st.page, pkg)
	}

	index := cranIndexDoc(pkgcran.Source)

	current, ok := s.cranIndex.version(st.index.BlobKey, pkg, func() ([]byte, bool) {
		return s.cachedBlobBody(ctx, st.index.BlobKey, index)
	})
	if !ok {
		return nil, false
	}

	if current != "" && !slices.Contains(versions, current) {
		versions = append(versions, current)
	}

	out := make([]DatedVersion, len(versions))
	for i, v := range versions {
		out[i] = DatedVersion{Version: v}
	}

	return out, true
}

// cranCurrent keeps the package → version map of the last source index it
// read, by the blob it was read from: the availability check asks it once per
// package of a lockfile, and CRAN's index is several megabytes to decompress and
// parse. A refreshed index is another blob and is read again.
type cranCurrent struct {
	mu       sync.Mutex
	blobKey  string
	versions map[string]string
}

// version returns the version the index stored as blobKey lists for pkg, ""
// when it does not list the package; read supplies the index when it is not the
// one kept. ok is false when the index cannot be read.
func (c *cranCurrent) version(blobKey, pkg string, read func() ([]byte, bool)) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.versions == nil || c.blobKey != blobKey {
		body, ok := read()
		if !ok {
			return "", false
		}

		versions, err := cranIndexVersions(body)
		if err != nil {
			return "", false
		}

		c.blobKey, c.versions = blobKey, versions
	}

	return c.versions[pkg], true
}

// cranIndexVersions maps each package a PACKAGES.gz lists to its version (the
// first record of a package listed twice).
func cranIndexVersions(body []byte) (map[string]string, error) {
	text, err := pkgcran.Gunzip(bytes.NewReader(body), pkgcran.MaxIndexBytes)
	if err != nil {
		return nil, fmt.Errorf("read index: %w", err)
	}

	versions := map[string]string{}

	err = pkgcran.ReadRecords(bytes.NewReader(text), pkgcran.MaxIndexBytes, func(rec pkgcran.Record) error {
		if name := rec.Get("Package"); name != "" {
			if _, dup := versions[name]; !dup {
				versions[name] = rec.Get("Version")
			}
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}

	return versions, nil
}

// cranMetadata reports whether key is a cached index or Archive listing.
func cranMetadata(key string) bool {
	if keyName(key) == cranIndexKeyName {
		return true
	}

	p, ok := pkgcran.ParsePath(key)

	return ok && p.Kind == pkgcran.KindArchiveDir
}

// CRANHooks is the proxy hooks of the cran format.
var CRANHooks = Hooks{ //nolint:gochecknoglobals // format hook table
	Serve:       (*Service).serveCRAN,
	Immutable:   cranImmutable,
	IsMetadata:  cranMetadata,
	PackageExts: []string{".tar.gz", ".tgz", ".zip"},
	Coordinates: cranCoordinates,
	BlobPath:    presign.CRANBlobPath,
	Versions:    (*Service).cranVersions,
}
