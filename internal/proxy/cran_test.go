// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/curation"
	pkgcran "github.com/openartifact/openartifact/pkg/cran"
)

// fakeCRAN is an upstream CRAN: a map of paths below the root to bodies, with
// the request count of every path. A request for the path in hold waits until
// release is closed. A request for the path in down fails with 503.
type fakeCRAN struct {
	mu      sync.Mutex
	files   map[string][]byte
	hits    map[string]int
	hold    string
	down    string
	release chan struct{}
}

func newFakeCRAN() *fakeCRAN { return &fakeCRAN{files: map[string][]byte{}, hits: map[string]int{}} }

func (c *fakeCRAN) handler(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/cran/")

	c.mu.Lock()
	body, ok := c.files[path]
	c.hits[path]++
	wait := c.release
	if path != c.hold {
		wait = nil
	}
	down := path == c.down
	c.mu.Unlock()

	if wait != nil {
		<-wait
	}

	if down {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}

	if !ok {
		http.NotFound(w, r)
		return
	}

	_, _ = w.Write(body)
}

func (c *fakeCRAN) hitsOf(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.hits[path]
}

func (c *fakeCRAN) set(path string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.files[path] = body
}

// cranIndex builds a PACKAGES.gz listing the packages as name, version, md5.
func cranIndex(t *testing.T, pkgs ...[3]string) []byte {
	t.Helper()

	recs := make([]pkgcran.Record, 0, len(pkgs))
	for _, p := range pkgs {
		recs = append(recs, pkgcran.IndexRecord(p[0], p[1], p[2], map[string]string{"License": "MIT", "Depends": "R (>= 3.5)"}, false))
	}

	gz, err := pkgcran.Gzip(pkgcran.RenderText(recs))
	if err != nil {
		t.Fatal(err)
	}

	return gz
}

var (
	cranGlueBody    = []byte("glue 1.8.0 source tarball")  //nolint:gochecknoglobals // read-only fixture
	cranOldBody     = []byte("glue 1.6.0 source tarball")  //nolint:gochecknoglobals // read-only fixture
	cranWinBody     = []byte("glue 1.8.0 windows binary")  //nolint:gochecknoglobals // read-only fixture
	cranUnlistedPkg = []byte("ghost source, not in index") //nolint:gochecknoglobals // read-only fixture
)

// cranApacheListing is an Archive/<pkg>/ listing as CRAN's Apache serves it:
// sort links, a parent link and one row per file.
func cranApacheListing(pkg string, files ...string) []byte {
	var b strings.Builder

	b.WriteString("<!DOCTYPE HTML PUBLIC \"-//W3C//DTD HTML 3.2 Final//EN\">\n<html><head><title>Index of /src/contrib/Archive/" +
		pkg + "</title></head><body><h1>Index of /src/contrib/Archive/" + pkg + "</h1><table>" +
		"<tr><th><a href=\"?C=N;O=D\">Name</a></th><th><a href=\"?C=M;O=A\">Last modified</a></th></tr>" +
		"<tr><td><a href=\"/src/contrib/Archive/\">Parent Directory</a></td></tr>\n")

	for _, f := range files {
		b.WriteString("<tr><td><a href=\"" + f + "\">" + f + "</a></td><td align=\"right\">2024-01-15 10:00  </td></tr>\n")
	}

	b.WriteString("</table></body></html>\n")

	return []byte(b.String())
}

// cranFixture is a cran proxy repository over a fake CRAN whose source tree
// lists glue 1.8.0 (current, in src/contrib) while 1.6.0 is only in the Archive.
func cranFixture(t *testing.T) (*fixture, *fakeCRAN) {
	t.Helper()

	up := newFakeCRAN()
	f := newFixture(t, up.handler)
	f.repo.Format = "cran"
	f.repo.UpstreamURL = f.upstream.URL + "/cran"

	up.set(
		"src/contrib/PACKAGES.gz",
		cranIndex(t, [3]string{"glue", "1.8.0", condaMD5Hex(cranGlueBody)}, [3]string{"zeta", "0.1", condaMD5Hex([]byte("z"))}),
	)
	up.set("src/contrib/glue_1.8.0.tar.gz", cranGlueBody)
	up.set("src/contrib/Archive/glue/glue_1.6.0.tar.gz", cranOldBody)
	up.set("src/contrib/Archive/ghost/ghost_1.0.tar.gz", cranUnlistedPkg)
	up.set("src/contrib/Archive/glue/", cranApacheListing("glue", "glue_1.6.0.tar.gz", "glue_1.7.0.tar.gz"))
	up.set("src/contrib/Archive/ghost/", cranApacheListing("ghost", "ghost_1.0.tar.gz"))
	up.set("bin/windows/contrib/4.5/PACKAGES.gz", cranIndex(t, [3]string{"glue", "1.8.0", condaMD5Hex(cranWinBody)}))
	up.set("bin/windows/contrib/4.5/glue_1.8.0.zip", cranWinBody)

	return f, up
}

func TestCRAN_IndexVariantsAreRenderedFromOneUpstreamFetch(t *testing.T) {
	f, up := cranFixture(t)

	text := f.do(http.MethodGet, "src/contrib/PACKAGES")
	if text.Code != http.StatusOK {
		t.Fatalf("PACKAGES: %d %q", text.Code, text.Body)
	}

	recs, err := pkgcran.ParsePackages(bytes.NewReader(text.Body.Bytes()), pkgcran.MaxIndexBytes)
	if err != nil || len(recs) != 2 || recs[0].Get("Package") != "glue" || recs[0].Get("MD5sum") != condaMD5Hex(cranGlueBody) {
		t.Fatalf("PACKAGES records = %v, %v", recs, err)
	}

	gz := f.do(http.MethodGet, "src/contrib/PACKAGES.gz")
	if gz.Code != http.StatusOK {
		t.Fatalf("PACKAGES.gz: %d", gz.Code)
	}

	if plain, err := pkgcran.Gunzip(
		bytes.NewReader(gz.Body.Bytes()),
		pkgcran.MaxIndexBytes,
	); err != nil ||
		!bytes.Equal(plain, text.Body.Bytes()) {
		t.Errorf("PACKAGES.gz does not hold PACKAGES: %v", err)
	}

	if rds := f.do(http.MethodGet, "src/contrib/PACKAGES.rds"); rds.Code != http.StatusOK || rds.Body.Len() == 0 {
		t.Errorf("PACKAGES.rds: %d with %d bytes", rds.Code, rds.Body.Len())
	}

	if up.hitsOf("src/contrib/PACKAGES.gz") != 1 || up.hitsOf("src/contrib/PACKAGES") != 0 || up.hitsOf("src/contrib/PACKAGES.rds") != 0 {
		t.Errorf("upstream hits: gz %d, plain %d, rds %d; want 1/0/0",
			up.hitsOf("src/contrib/PACKAGES.gz"), up.hitsOf("src/contrib/PACKAGES"), up.hitsOf("src/contrib/PACKAGES.rds"))
	}
}

func TestCRAN_IndexConditionalRequestsAndHead(t *testing.T) {
	f, _ := cranFixture(t)

	etag := f.do(http.MethodGet, "src/contrib/PACKAGES").Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", etag)

	w := httptest.NewRecorder()
	f.svc.Serve(w, req, f.repo, "src/contrib/PACKAGES")

	if w.Code != http.StatusNotModified {
		t.Errorf("revalidation = %d, want 304", w.Code)
	}

	// Another variant is another representation.
	if other := f.do(http.MethodGet, "src/contrib/PACKAGES.gz").Header().Get("ETag"); other == etag {
		t.Error("PACKAGES and PACKAGES.gz share an ETag")
	}

	if h := f.do(http.MethodHead, "src/contrib/PACKAGES"); h.Code != http.StatusOK || h.Body.Len() != 0 {
		t.Errorf("HEAD = %d with %d bytes", h.Code, h.Body.Len())
	}
}

func TestCRAN_SourcePackageIsVerifiedPinnedAndCached(t *testing.T) {
	f, up := cranFixture(t)

	w := f.do(http.MethodGet, "src/contrib/glue_1.8.0.tar.gz")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cranGlueBody) {
		t.Fatalf("download: %d %q", w.Code, w.Body)
	}

	f.do(http.MethodGet, "src/contrib/glue_1.8.0.tar.gz")

	if n := up.hitsOf("src/contrib/glue_1.8.0.tar.gz"); n != 1 {
		t.Errorf("package fetched %d times, want 1", n)
	}

	if e := f.db.entry(f.repo.ID, "src/contrib/glue_1.8.0.tar.gz"); e == nil || time.Until(e.ExpiresAt) < 24*time.Hour {
		t.Errorf("verified source package is not pinned: %+v", e)
	}

	// The Archive path of the current version is the same cached file.
	if a := f.do(
		http.MethodGet,
		"src/contrib/Archive/glue/glue_1.8.0.tar.gz",
	); a.Code != http.StatusOK ||
		!bytes.Equal(a.Body.Bytes(), cranGlueBody) {
		t.Errorf("archive path of the current version: %d", a.Code)
	}
}

func TestCRAN_RefusesAPackageThatMismatchesItsIndexDigest(t *testing.T) {
	f, up := cranFixture(t)
	up.set("src/contrib/glue_1.8.0.tar.gz", []byte("tampered"))

	if w := f.do(http.MethodGet, "src/contrib/glue_1.8.0.tar.gz"); w.Code != http.StatusBadGateway {
		t.Errorf("tampered package: %d, want 502", w.Code)
	}

	if f.db.entry(f.repo.ID, "src/contrib/glue_1.8.0.tar.gz") != nil {
		t.Error("a tampered package was cached")
	}
}

func TestCRAN_ArchivedVersionComesFromTheArchiveAndIsNotPinned(t *testing.T) {
	f, up := cranFixture(t)

	for _, path := range []string{"src/contrib/glue_1.6.0.tar.gz", "src/contrib/Archive/glue/glue_1.6.0.tar.gz"} {
		w := f.do(http.MethodGet, path)
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cranOldBody) {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body)
		}
	}

	// Both request paths share one cache entry, fetched once.
	if n := up.hitsOf("src/contrib/Archive/glue/glue_1.6.0.tar.gz"); n != 1 {
		t.Errorf("archived file fetched %d times, want 1", n)
	}

	// No index record lists it, so there is no digest to pin it with.
	if e := f.db.entry(f.repo.ID, "src/contrib/glue_1.6.0.tar.gz"); e == nil || time.Until(e.ExpiresAt) > 24*time.Hour {
		t.Errorf("an unverified archived file is pinned: %+v", e)
	}

	// A package the upstream indexes nowhere.
	if w := f.do(
		http.MethodGet,
		"src/contrib/Archive/ghost/ghost_1.0.tar.gz",
	); w.Code != http.StatusOK ||
		!bytes.Equal(w.Body.Bytes(), cranUnlistedPkg) {
		t.Errorf("unlisted archived package: %d", w.Code)
	}
}

func TestCRAN_ConcurrentArchiveDownloadsShareTheFallback(t *testing.T) {
	f, up := cranFixture(t)
	const key = "src/contrib/glue_1.6.0.tar.gz"
	const archive = "src/contrib/Archive/glue/glue_1.6.0.tar.gz"
	release := make(chan struct{})
	up.mu.Lock()
	up.hold, up.release = archive, release
	up.mu.Unlock()

	var once sync.Once

	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)
	responses := make(chan *httptest.ResponseRecorder, 2)
	start := func(path string) {
		go func() {
			w := httptest.NewRecorder()
			f.svc.Serve(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil), f.repo, path)
			responses <- w
		}()
	}
	waitUntil := func(check func() bool, what string) {
		t.Helper()

		for deadline := time.Now().Add(5 * time.Second); !check(); {
			if time.Now().After(deadline) {
				open()
				t.Fatalf("timed out waiting for %s", what)
			}

			runtime.Gosched()
		}
	}
	start(key)
	waitUntil(func() bool { return up.hitsOf(archive) == 1 }, "Archive fetch")

	if e := f.db.entry(f.repo.ID, key); e != nil {
		open()
		t.Fatalf("canonical entry written before the fallback completed: %+v", e)
	}

	start(archive)
	waitUntil(func() bool {
		f.svc.flights.mu.Lock()
		defer f.svc.flights.mu.Unlock()

		fl := f.svc.flights.calls[flightKey(f.repo, key)]

		return fl != nil && fl.waiters == 1
	}, "shared flight")
	open()

	for range 2 {
		w := <-responses
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cranOldBody) {
			t.Errorf("download: %d %q", w.Code, w.Body)
		}
	}

	if up.hitsOf(key) != 1 || up.hitsOf(archive) != 1 {
		t.Errorf("upstream hits: current %d, archive %d, want one each", up.hitsOf(key), up.hitsOf(archive))
	}
}

func TestCRAN_ArchiveFailurePreservesStalePackage(t *testing.T) {
	f, up := cranFixture(t)
	const key = "src/contrib/glue_1.6.0.tar.gz"
	const archive = "src/contrib/Archive/glue/glue_1.6.0.tar.gz"

	if w := f.do(http.MethodGet, key); w.Code != http.StatusOK {
		t.Fatalf("initial download: %d", w.Code)
	}

	expireCRAN(t, f, key)
	before := f.db.entry(f.repo.ID, key)
	up.mu.Lock()
	up.down = archive
	up.mu.Unlock()

	for range 2 {
		w := f.do(http.MethodGet, key)
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cranOldBody) {
			t.Fatalf("stale package: %d %q", w.Code, w.Body)
		}

		if e := f.db.entry(f.repo.ID, key); e == nil || e.BlobKey != before.BlobKey || e.StatusCode == http.StatusNotFound {
			t.Fatalf("stale cache entry lost: %+v", e)
		}
	}
}

func TestCRAN_UnknownFilesAreNotFound(t *testing.T) {
	f, up := cranFixture(t)

	for _, path := range []string{
		"src/contrib/nothere_1.0.tar.gz", "src/contrib/Archive/nothere/nothere_1.0.tar.gz", "bin/windows/contrib/4.5/nothere_1.0.zip",
		"src/contrib/Archive/", "src/contrib/Archive/nothere/", "elsewhere/glue_1.8.0.tar.gz", "src/contrib/../glue_1.8.0.tar.gz", "src/contrib/glue.tar.gz",
	} {
		if w := f.do(http.MethodGet, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, w.Code)
		}
	}

	// Only the final miss is cached; both canonical URL forms share one negative entry.
	if e := f.db.entry(f.repo.ID, "src/contrib/nothere_1.0.tar.gz"); e == nil || e.StatusCode != http.StatusNotFound {
		t.Errorf("canonical negative entry = %+v", e)
	}

	current := up.hitsOf("src/contrib/nothere_1.0.tar.gz")
	archiveHits := up.hitsOf("src/contrib/Archive/nothere/nothere_1.0.tar.gz")

	if current != 1 || archiveHits != 1 {
		t.Errorf("missing file upstream hits = %d, %d; want one each", current, archiveHits)
	}

	// A tree the upstream has no index for.
	if w := f.do(http.MethodGet, "bin/windows/contrib/3.0/PACKAGES"); w.Code != http.StatusNotFound {
		t.Errorf("tree without an index: %d, want 404", w.Code)
	}

	// The list of every archived package is not mirrored.
	if up.hitsOf("src/contrib/Archive/") != 0 {
		t.Error("the Archive root was requested from the upstream")
	}
}

func TestCRAN_BinaryTreeHasItsOwnIndexAndFilesAreNotPinned(t *testing.T) {
	f, _ := cranFixture(t)

	idx := f.do(http.MethodGet, "bin/windows/contrib/4.5/PACKAGES")
	if idx.Code != http.StatusOK || !strings.Contains(idx.Body.String(), condaMD5Hex(cranWinBody)) {
		t.Fatalf("binary index: %d %q", idx.Code, idx.Body)
	}

	w := f.do(http.MethodGet, "bin/windows/contrib/4.5/glue_1.8.0.zip")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), cranWinBody) {
		t.Fatalf("binary download: %d", w.Code)
	}

	// CRAN rebuilds binaries in place: they are cached for the TTL only.
	if e := f.db.entry(f.repo.ID, "bin/windows/contrib/4.5/glue_1.8.0.zip"); e == nil || time.Until(e.ExpiresAt) > 24*time.Hour {
		t.Errorf("a binary package is pinned: %+v", e)
	}
}

func TestCRAN_RefusesAnIndexThatIsNotAnIndex(t *testing.T) {
	f, up := cranFixture(t)
	up.set("src/contrib/PACKAGES.gz", []byte("<html>maintenance</html>"))

	if w := f.do(http.MethodGet, "src/contrib/PACKAGES"); w.Code != http.StatusBadGateway {
		t.Errorf("HTML index: %d, want 502", w.Code)
	}

	if f.db.entry(f.repo.ID, "src/contrib/PACKAGES.gz") != nil {
		t.Error("an unusable index was cached")
	}
}

func TestCRAN_CurationHidesVersionsFromIndexAndDownloads(t *testing.T) {
	f, _ := cranFixture(t)
	f.useCuration(curation.ModeDenylist, blockRule("glue", "1.8.0"))

	idx := f.do(http.MethodGet, "src/contrib/PACKAGES")
	if idx.Code != http.StatusOK || strings.Contains(idx.Body.String(), "Package: glue") ||
		!strings.Contains(idx.Body.String(), "Package: zeta") {
		t.Errorf("index with glue 1.8.0 blocked:\n%s", idx.Body)
	}

	for _, path := range []string{"src/contrib/glue_1.8.0.tar.gz", "src/contrib/Archive/glue/glue_1.8.0.tar.gz"} {
		if w := f.do(http.MethodGet, path); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", path, w.Code)
		}
	}

	// The archived version is another version.
	if w := f.do(http.MethodGet, "src/contrib/Archive/glue/glue_1.6.0.tar.gz"); w.Code != http.StatusOK {
		t.Errorf("unblocked archived version: %d, want 200", w.Code)
	}
}

func TestCRAN_ArchiveListingIsMirroredWithoutHeldVersions(t *testing.T) {
	f, up := cranFixture(t)

	for range 2 {
		w := f.do(http.MethodGet, "src/contrib/Archive/glue/")
		if w.Code != http.StatusOK {
			t.Fatalf("Archive/glue/: %d %q", w.Code, w.Body)
		}

		if got := pkgcran.Listing(w.Body.Bytes()); strings.Join(got, " ") != "glue_1.6.0.tar.gz glue_1.7.0.tar.gz" {
			t.Fatalf("Archive/glue/ lists %q", got)
		}

		if strings.Contains(w.Body.String(), "openartifact") {
			t.Fatalf("the cache's own mark reached the client:\n%s", w.Body)
		}
	}

	if n := up.hitsOf("src/contrib/Archive/glue/"); n != 1 {
		t.Errorf("upstream listing fetched %d times, want 1 (cached)", n)
	}

	// A package the upstream never archived.
	if w := f.do(http.MethodGet, "src/contrib/Archive/zeta/"); w.Code != http.StatusNotFound {
		t.Errorf("Archive/zeta/: %d, want 404", w.Code)
	}

	f.useCuration(curation.ModeDenylist, blockRule("glue", "1.6.0"))

	w := f.do(http.MethodGet, "src/contrib/Archive/glue/")
	if got := pkgcran.Listing(w.Body.Bytes()); w.Code != http.StatusOK || strings.Join(got, " ") != "glue_1.7.0.tar.gz" {
		t.Errorf("Archive/glue/ with glue 1.6.0 blocked: %d %q", w.Code, got)
	}
}

func TestCRAN_RefusesAnArchiveListingThatNamesNoFile(t *testing.T) {
	f, up := cranFixture(t)
	up.set("src/contrib/Archive/glue/", []byte("<html>maintenance</html>"))

	if w := f.do(http.MethodGet, "src/contrib/Archive/glue/"); w.Code != http.StatusBadGateway {
		t.Errorf("HTML error page as a listing: %d, want 502", w.Code)
	}

	if f.db.entry(f.repo.ID, "src/contrib/Archive/glue/") != nil {
		t.Error("an unusable listing was cached")
	}
}

// backdateCRAN moves the cache entry of key back by d, as if it had been
// fetched that much earlier.
func backdateCRAN(t *testing.T, f *fixture, key string, d time.Duration) {
	t.Helper()

	e := f.db.entry(f.repo.ID, key)
	if e == nil {
		t.Fatalf("%s is not cached", key)
	}

	e.UpdatedAt = e.UpdatedAt.Add(-d)
	e.Upstream = upstreamOf(f.repo)

	if err := f.db.UpsertProxyCacheEntry(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func cranVersionList(list []DatedVersion) string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = v.Version
	}

	return strings.Join(out, " ")
}

func TestCRAN_VersionsAreTheIndexAndTheArchiveListing(t *testing.T) {
	f, _ := cranFixture(t)
	ctx := context.Background()

	if _, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); ok {
		t.Fatal("versions listed with nothing cached")
	}

	f.do(http.MethodGet, "src/contrib/PACKAGES")

	if _, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); ok {
		t.Fatal("versions listed without the Archive listing: the older ones are not known")
	}

	for _, pkg := range []string{"glue", "zeta", "ghost", "nothere"} {
		f.do(http.MethodGet, "src/contrib/Archive/"+pkg+"/")
	}

	for _, tc := range []struct{ pkg, want string }{
		{"glue", "1.6.0 1.7.0 1.8.0"}, // archived ones and the current one
		{"zeta", "0.1"},               // never archived: the upstream's 404 is remembered
		{"ghost", "1.0"},              // archived only, no longer in the index
		{"nothere", ""},               // neither: the upstream has no such package
	} {
		list, ok := f.svc.CachedVersions(ctx, f.repo, tc.pkg)
		if !ok || cranVersionList(list) != tc.want {
			t.Errorf("%s: versions %q, %v; want %q", tc.pkg, cranVersionList(list), ok, tc.want)
		}
	}

	if _, ok := f.svc.CachedVersions(ctx, f.repo, "../glue"); ok {
		t.Error("versions listed for a name that is not a package name")
	}
}

func TestCRAN_VersionsNeedAListingThatGoesWithTheCachedIndex(t *testing.T) {
	f, up := cranFixture(t)
	ctx := context.Background()

	// The listing is fetched before any index is cached, the 404 is stored
	// before the index is: neither can be combined with it.
	f.do(http.MethodGet, "src/contrib/Archive/glue/")
	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, "src/contrib/Archive/zeta/")
	backdateCRAN(t, f, "src/contrib/Archive/zeta/", time.Hour)

	for _, pkg := range []string{"glue", "zeta"} {
		if list, ok := f.svc.CachedVersions(ctx, f.repo, pkg); ok {
			t.Errorf("%s: versions %q from a listing that does not go with the index", pkg, cranVersionList(list))
		}
	}

	// Requesting them again fetches them again, and then they answer.
	f.do(http.MethodGet, "src/contrib/Archive/glue/")
	f.do(http.MethodGet, "src/contrib/Archive/zeta/")

	if up.hitsOf("src/contrib/Archive/glue/") != 2 || up.hitsOf("src/contrib/Archive/zeta/") != 2 {
		t.Errorf(
			"upstream hits glue %d, zeta %d; want 2 each",
			up.hitsOf("src/contrib/Archive/glue/"),
			up.hitsOf("src/contrib/Archive/zeta/"),
		)
	}

	for _, tc := range []struct{ pkg, want string }{{"glue", "1.6.0 1.7.0 1.8.0"}, {"zeta", "0.1"}} {
		if list, ok := f.svc.CachedVersions(ctx, f.repo, tc.pkg); !ok || cranVersionList(list) != tc.want {
			t.Errorf("%s after the refresh: %q, %v; want %q", tc.pkg, cranVersionList(list), ok, tc.want)
		}
	}
}

func TestCRAN_AnUnchangedIndexKeepsTheListing(t *testing.T) {
	f, up := cranFixture(t)
	ctx := context.Background()

	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, "src/contrib/Archive/glue/")

	// The index is fetched again and has not changed: the listing still goes with it.
	expireCRAN(t, f, "src/contrib/PACKAGES.gz")
	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, "src/contrib/Archive/glue/")

	if n := up.hitsOf("src/contrib/PACKAGES.gz"); n != 2 {
		t.Fatalf("index fetched %d times, want 2", n)
	}

	if n := up.hitsOf("src/contrib/Archive/glue/"); n != 1 {
		t.Errorf("listing fetched %d times, want 1", n)
	}

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); !ok || cranVersionList(list) != "1.6.0 1.7.0 1.8.0" {
		t.Errorf("versions %q, %v", cranVersionList(list), ok)
	}
}

// expireCRAN makes the cache entry of key due for a refresh.
func expireCRAN(t *testing.T, f *fixture, key string) {
	t.Helper()

	e := f.db.entry(f.repo.ID, key)
	if e == nil {
		t.Fatalf("%s is not cached", key)
	}

	e.ExpiresAt = time.Now().Add(-time.Second)
	e.Upstream = upstreamOf(f.repo)

	if err := f.db.UpsertProxyCacheEntry(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func TestCRAN_VersionsFollowANewRelease(t *testing.T) {
	f, up := cranFixture(t)
	ctx := context.Background()

	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, "src/contrib/Archive/glue/")

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); !ok || cranVersionList(list) != "1.6.0 1.7.0 1.8.0" {
		t.Fatalf("before: %q, %v", cranVersionList(list), ok)
	}

	// CRAN releases glue 1.9.0: 1.8.0 moves from the index to the Archive.
	up.set("src/contrib/PACKAGES.gz", cranIndex(t, [3]string{"glue", "1.9.0", "0"}, [3]string{"zeta", "0.1", "0"}))
	up.set("src/contrib/Archive/glue/", cranApacheListing("glue", "glue_1.6.0.tar.gz", "glue_1.7.0.tar.gz", "glue_1.8.0.tar.gz"))

	expireCRAN(t, f, "src/contrib/PACKAGES.gz")
	f.do(http.MethodGet, "src/contrib/PACKAGES")

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); ok {
		t.Fatalf("listing fetched against the previous index used: %q", cranVersionList(list))
	}

	// Still within its TTL, the listing is fetched again because the index changed.
	f.do(http.MethodGet, "src/contrib/Archive/glue/")

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "glue"); !ok || cranVersionList(list) != "1.6.0 1.7.0 1.8.0 1.9.0" {
		t.Errorf("after: %q, %v; want the refreshed index read again", cranVersionList(list), ok)
	}
}

func TestCRAN_AnExpiredArchive404IsNotAnAnswer(t *testing.T) {
	f, _ := cranFixture(t)
	ctx := context.Background()

	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, "src/contrib/Archive/zeta/")

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "zeta"); !ok || cranVersionList(list) != "0.1" {
		t.Fatalf("before: %q, %v", cranVersionList(list), ok)
	}

	// Past the negative-cache TTL the 404 says nothing about the Archive any more.
	expireCRAN(t, f, "src/contrib/Archive/zeta/")

	if list, ok := f.svc.CachedVersions(ctx, f.repo, "zeta"); ok {
		t.Errorf("versions %q from an expired 404", cranVersionList(list))
	}
}

func TestCRAN_AnExpiredArchive404IsFetchedOnceWhenUpstreamFails(t *testing.T) {
	f, up := cranFixture(t)
	listing := "src/contrib/Archive/zeta/"

	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, listing)
	expireCRAN(t, f, listing)

	up.mu.Lock()
	up.down = listing
	up.mu.Unlock()

	f.do(http.MethodGet, listing)

	if hits := up.hitsOf(listing); hits != 2 {
		t.Errorf("listing fetched %d times, want 2 (the first fetch and one attempt after expiry)", hits)
	}
}

func TestCRAN_ConcurrentArchiveRefreshesShareOneFetch(t *testing.T) {
	f, up := cranFixture(t)
	listing := "src/contrib/Archive/glue/"

	f.do(http.MethodGet, "src/contrib/PACKAGES")
	f.do(http.MethodGet, listing)

	// A new index: the cached listing no longer goes with it.
	up.set("src/contrib/PACKAGES.gz", cranIndex(t, [3]string{"glue", "1.9.0", "0"}, [3]string{"zeta", "0.1", "0"}))
	expireCRAN(t, f, "src/contrib/PACKAGES.gz")
	f.do(http.MethodGet, "src/contrib/PACKAGES")

	release := make(chan struct{})
	up.mu.Lock()
	up.hold, up.release = listing, release
	up.mu.Unlock()

	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)

	const n = 8

	codes := make(chan int, n)
	for range n {
		go func() {
			w := httptest.NewRecorder()
			f.svc.Serve(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil), f.repo, listing)
			codes <- w.Code
		}()
	}

	// Every request but the one fetching waits on the same flight.
	key := flightKey(f.repo, f.svc.cranArchiveDoc(f.repo, "glue").key)
	for deadline := time.Now().Add(5 * time.Second); ; {
		f.svc.flights.mu.Lock()
		fl := f.svc.flights.calls[key]
		waiting := fl != nil && fl.waiters == n-1
		f.svc.flights.mu.Unlock()

		if waiting {
			break
		}

		if time.Now().After(deadline) {
			open()
			t.Fatalf("requests did not join one flight; upstream listing hits %d", up.hitsOf(listing))
		}

		runtime.Gosched()
	}

	open()

	for range n {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("status %d", code)
		}
	}

	if hits := up.hitsOf(listing); hits != 2 {
		t.Errorf("listing fetched %d times, want 2 (the first fetch and one refresh)", hits)
	}
}
