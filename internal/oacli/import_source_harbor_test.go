// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
)

// ─── fake Harbor ─────────────────────────────────────────────────────────────

// fakeHarbor serves the two APIs a Harbor import reads: the management API
// under /api/v2.0 and the registry API under /v2. It is deliberately literal
// about the wire shapes Harbor uses: the artifact path carries the repository
// name escaped twice, a short page ends the listing, and tags are folded into
// the artifact row.
type fakeHarbor struct {
	srv *httptest.Server
	// projects maps a project name to its repositories.
	projects map[string][]*fakeHarborRepo
	// rawPaths records the undecoded request path of every request, so the
	// escaping the source sent can be asserted.
	rawPaths []string
	// referrers maps "<image>@<digest>" to the manifests naming it as subject.
	referrers map[string][]ociDescriptor
	// failReferrers makes the referrers endpoint answer 404.
	failReferrers bool
	// referrerStatus is the status the referrers endpoint answers when it is
	// not failReferrers (0 answers 200). A 500 or a 401 must not be swallowed.
	referrerStatus int
}

type fakeHarborRepo struct {
	// name is the full repository name Harbor reports, "<project>/<image>".
	name      string
	artifacts []fakeHarborArtifact
}

type fakeHarborArtifact struct {
	digest   string
	tags     []string
	pushTime string
}

func newFakeHarbor(t *testing.T) *fakeHarbor {
	t.Helper()

	h := &fakeHarbor{
		projects:  map[string][]*fakeHarborRepo{},
		referrers: map[string][]ociDescriptor{},
	}

	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)

	return h
}

func (h *fakeHarbor) project(name string, repos ...*fakeHarborRepo) {
	h.projects[name] = repos
}

func harborRepo(name string, artifacts ...fakeHarborArtifact) *fakeHarborRepo {
	return &fakeHarborRepo{name: name, artifacts: artifacts}
}

func (h *fakeHarbor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.rawPaths = append(h.rawPaths, r.URL.EscapedPath())

	decoded := r.URL.Path

	switch {
	case strings.HasPrefix(decoded, harborAPIPrefix):
		h.serveAPI(w, r, decoded)
	case strings.HasPrefix(decoded, "/v2"):
		h.serveRegistry(w, r, decoded)
	default:
		http.NotFound(w, r)
	}
}

func (h *fakeHarbor) serveAPI(w http.ResponseWriter, r *http.Request, decoded string) {
	if decoded == harborAPIPrefix+"/projects" {
		var out []harborProject

		for name, repos := range h.projects {
			out = append(out, harborProject{Name: name, RepoCount: len(repos)})
		}

		writeJSON(w, out)

		return
	}

	rest, ok := strings.CutPrefix(decoded, harborAPIPrefix+"/projects/")
	if !ok {
		http.NotFound(w, r)

		return
	}

	switch {
	// GET /api/v2.0/projects/{name}: the single-project lookup findProject now
	// uses instead of paging the whole listing.
	case !strings.Contains(rest, "/"):
		repos, ok := h.projects[rest]
		if !ok {
			http.NotFound(w, r)

			return
		}

		writeJSON(w, harborProject{Name: rest, RepoCount: len(repos)})
	case strings.HasSuffix(rest, "/repositories"):
		project := strings.TrimSuffix(rest, "/repositories")

		var out []harborRepository

		for _, repo := range h.projects[project] {
			out = append(out, harborRepository{Name: repo.name, ArtifactCount: len(repo.artifacts)})
		}

		writeJSON(w, out)
	case strings.Contains(rest, "/repositories/") && strings.HasSuffix(rest, "/artifacts"):
		project, tail, _ := strings.Cut(rest, "/repositories/")

		// net/http decoded the path once; the source escaped the repository
		// name twice, so one more unescape yields the real name.
		name, err := url.PathUnescape(strings.TrimSuffix(tail, "/artifacts"))
		if err != nil {
			http.Error(w, "bad escape", http.StatusBadRequest)

			return
		}

		h.serveArtifacts(w, project, name)
	default:
		http.NotFound(w, r)
	}
}

// serveArtifacts answers the artifact listing. Harbor addresses a repository
// by its name below the project, not by the full name its listing reports: a
// full name must answer an empty list, which is what a real Harbor does.
func (h *fakeHarbor) serveArtifacts(w http.ResponseWriter, project, name string) {
	// The repository listing reports "<project>/<image>", while the artifacts
	// endpoint is addressed with "<image>"; a name still carrying the project
	// is the mistake this pins.
	if strings.HasPrefix(name, project+"/") {
		writeJSON(w, []any{})

		return
	}

	for _, repo := range h.projects[project] {
		if harborImageOf(project, repo.name) != name {
			continue
		}

		out := make([]map[string]any, 0, len(repo.artifacts))

		for _, a := range repo.artifacts {
			tags := make([]map[string]string, 0, len(a.tags))
			for _, tg := range a.tags {
				tags = append(tags, map[string]string{"name": tg})
			}

			out = append(out, map[string]any{
				"digest": a.digest, "type": "IMAGE", "tags": tags,
				"push_time": a.pushTime, "manifest_media_type": ociMediaOCIIndex,
			})
		}

		writeJSON(w, out)

		return
	}

	http.NotFound(w, nil)
}

func (h *fakeHarbor) serveRegistry(w http.ResponseWriter, r *http.Request, decoded string) {
	// /v2/<project>/<image>/referrers/<digest>; the image the source queues is
	// relative to the project, which the registry base already carries.
	image, digest, ok := strings.Cut(strings.TrimPrefix(decoded, "/v2/"), "/referrers/")
	if !ok {
		http.NotFound(w, r)

		return
	}

	if _, rest, ok := strings.Cut(image, "/"); ok {
		image = rest
	}

	if h.failReferrers {
		http.NotFound(w, r)

		return
	}

	if h.referrerStatus != 0 && h.referrerStatus != http.StatusOK {
		http.Error(w, "referrers refused", h.referrerStatus)

		return
	}

	writeJSON(w, map[string]any{"manifests": h.referrers[image+"@"+digest]})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// harborForTest builds a source pointed at the fake.
func harborForTest(t *testing.T, h *fakeHarbor) *harborSource {
	t.Helper()

	u, err := url.Parse(h.srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	return &harborSource{http: newSourceHTTP(u, "", "", h.srv.Client())}
}

func digestOf(label string) string {
	sum := sha256.Sum256([]byte(label))

	return ociDigestPrefix + hex.EncodeToString(sum[:])
}

func pathSet(assets []sourceAsset) map[string]bool {
	out := make(map[string]bool, len(assets))
	for _, a := range assets {
		out[a.Path] = true
	}

	return out
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

// ─── tests ───────────────────────────────────────────────────────────────────

func TestHarborRepositoryResolvesAProject(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}}))

	repo, err := harborForTest(t, h).Repository(context.Background(), "docker.io")
	if err != nil {
		t.Fatal(err)
	}

	if repo.Format != formatDocker || repo.Name != "docker.io" {
		t.Fatalf("repo = %+v, want docker/docker.io", repo)
	}
}

func TestHarborRepositoryRejectsAMissingProject(t *testing.T) {
	_, err := harborForTest(t, newFakeHarbor(t)).Repository(context.Background(), "nope")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want a not-found error", err)
	}
}

// TestHarborAssetsNamesTagsAndUntaggedManifests pins the asset paths the
// shared docker importer parses: a tag is addressed as the registry does, and
// a manifest no tag leads to is addressed by its digest.
func TestHarborAssetsNamesTagsAndUntaggedManifests(t *testing.T) {
	orphan := digestOf("orphan")

	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("tagged"), tags: []string{"1.36", "latest"}},
		fakeHarborArtifact{digest: orphan, tags: nil},
	))

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
	if err != nil {
		t.Fatal(err)
	}

	got := pathSet(assets)

	for _, want := range []string{
		"v2/library/busybox/manifests/1.36",
		"v2/library/busybox/manifests/latest",
		"v2/library/busybox/manifests/" + orphan,
	} {
		if !got[want] {
			t.Errorf("missing asset %q; got %v", want, keysOf(got))
		}
	}

	// Every path must be parseable by the docker importer, or it is counted as
	// "not importable" and silently dropped.
	for _, a := range assets {
		if _, ok := dockerParsePath(a.Path); ok {
			continue
		}

		if _, ok := dockerParseDigestPath(a.Path); !ok {
			t.Errorf("asset %q is neither a tag nor a digest path", a.Path)
		}
	}
}

// TestHarborAssetsStripsTheProjectFromTheImage is the mapping rule: Harbor
// "quay.io/prometheus/node-exporter" in project "quay.io" is image
// "prometheus/node-exporter", so destination image names match the source's.
func TestHarborAssetsStripsTheProjectFromTheImage(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("quay.io", harborRepo("quay.io/prometheus/node-exporter",
		fakeHarborArtifact{digest: digestOf("x"), tags: []string{"v1.8.0"}}))

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "quay.io", Format: formatDocker})
	if err != nil {
		t.Fatal(err)
	}

	if len(assets) != 1 {
		t.Fatalf("assets = %d, want 1", len(assets))
	}

	id, ok := dockerIdentity(assets[0])
	if !ok {
		t.Fatalf("not a tag asset: %q", assets[0].Path)
	}

	if id.Image != "prometheus/node-exporter" || id.Tag != "v1.8.0" {
		t.Fatalf("id = %+v, want prometheus/node-exporter:v1.8.0", id)
	}
}

// TestHarborAssetsDoubleEscapesRepositoryNames guards the one wire detail that
// silently 404s: Harbor needs the repository name escaped twice.
func TestHarborAssetsDoubleEscapesRepositoryNames(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}}))

	if _, err := harborForTest(t, h).Assets(
		context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker},
	); err != nil {
		t.Fatal(err)
	}

	var sawArtifacts bool

	for _, p := range h.rawPaths {
		if !strings.Contains(p, "/artifacts") {
			continue
		}

		sawArtifacts = true

		if !strings.Contains(p, "%252F") {
			t.Errorf("artifacts path %q is not double-escaped", p)
		}
	}

	if !sawArtifacts {
		t.Fatal("the artifacts endpoint was never called")
	}
}

// TestHarborAssetsFollowsReferrers: signatures, SBOMs and attestations are
// manifests with no tag, reachable only through the referrers endpoint.
func TestHarborAssetsFollowsReferrers(t *testing.T) {
	subject := digestOf("image")
	sig := digestOf("sig")

	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: subject, tags: []string{"1.36"}}))
	h.referrers["library/busybox@"+subject] = []ociDescriptor{
		{MediaType: ociMediaOCIManifest, Digest: sig, Size: 512},
	}

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
	if err != nil {
		t.Fatal(err)
	}

	want := "v2/library/busybox/manifests/" + sig

	got := pathSet(assets)
	if !got[want] {
		t.Fatalf("referrer %q not listed; got %v", want, keysOf(got))
	}

	for _, a := range assets {
		if a.Path == want && a.SHA256 != strings.TrimPrefix(sig, ociDigestPrefix) {
			t.Errorf("referrer sha256 = %q, want %q", a.SHA256, strings.TrimPrefix(sig, ociDigestPrefix))
		}
	}
}

// TestHarborReferrersAbsentIsNotFatal: an older Harbor, or a proxy project it
// cannot forward for, must not fail the whole run.
func TestHarborReferrersAbsentIsNotFatal(t *testing.T) {
	h := newFakeHarbor(t)
	h.failReferrers = true
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}}))

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
	if err != nil {
		t.Fatalf("a missing referrers endpoint must not fail the run: %v", err)
	}

	if len(assets) != 1 {
		t.Fatalf("assets = %d, want the tagged manifest only", len(assets))
	}
}

// TestHarborRegistryCarriesTheProject pins the base URL the docker importer
// uses: the project lives in it and image names stay relative to it.
func TestHarborRegistryCarriesTheProject(t *testing.T) {
	h := newFakeHarbor(t)

	reg := harborForTest(t, h).registry("docker.io")
	if want := h.srv.URL + "/v2/docker.io"; reg.base != want {
		t.Fatalf("registry base = %q, want %q", reg.base, want)
	}
}

// TestHarborAssetsSkipsUnsafeNames: names come from the source server and must
// not smuggle a traversal segment into a URL path. The unsafe name here is an
// untagged artifact, so the whole artifact — not just a tag — is dropped; a
// tag carrying a slash, a colon or ".." is dropped too.
func TestHarborAssetsSkipsUnsafeNames(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("p",
		harborRepo("p/../../etc", fakeHarborArtifact{digest: digestOf("a"), tags: nil}),
		harborRepo("p/ok", fakeHarborArtifact{digest: digestOf("b"), tags: []string{"../evil", "a/b", "sha256:x", "good"}}),
	)

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "p", Format: formatDocker})
	if err != nil {
		t.Fatal(err)
	}

	// Only the safe tag of the safe image survives.
	if len(assets) != 1 {
		t.Fatalf("assets = %v, want only the safe tag", keysOf(pathSet(assets)))
	}

	if assets[0].Path != "v2/ok/manifests/good" {
		t.Fatalf("asset path = %q, want v2/ok/manifests/good", assets[0].Path)
	}

	for _, a := range assets {
		if strings.Contains(a.Path, "..") {
			t.Fatalf("unsafe path reached the importer: %q", a.Path)
		}
	}
}

// TestHarborAssetCarriesThePushTime: an imported image keeps its Harbor push
// time, which the importer sends as X-OA-Import-Created-At.
func TestHarborAssetCarriesThePushTime(t *testing.T) {
	const pushed = "2024-03-01T10:20:30Z"

	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}, pushTime: pushed},
		fakeHarborArtifact{digest: digestOf("orphan"), tags: nil, pushTime: pushed},
	))

	assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
	if err != nil {
		t.Fatal(err)
	}

	want := parseSourceTime(pushed)

	for _, a := range assets {
		if !a.Created.Equal(want) {
			t.Errorf("asset %q created = %v, want %v", a.Path, a.Created, want)
		}
	}
}

// TestHarborReferrersFailureIsReported: a referrers endpoint that fails for a
// reason other than being absent (401, 5xx, exhausted retries) must not be
// swallowed as "the registry has no endpoint"; the walk reports it.
func TestHarborReferrersFailureIsReported(t *testing.T) {
	h := newFakeHarbor(t)
	h.referrerStatus = http.StatusInternalServerError
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}}))

	_, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
	if err == nil {
		t.Fatal("a failing referrers endpoint was swallowed")
	}

	if !strings.Contains(err.Error(), "referrers of") {
		t.Fatalf("err = %v, want a referrers failure", err)
	}
}

// TestHarborReferrersNotImplementedIsNotFatal keeps the absent-endpoint case:
// 404/405 mean the registry has no referrers API, which is not an error.
func TestHarborReferrersNotImplementedIsNotFatal(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusBadRequest} {
		h := newFakeHarbor(t)
		h.referrerStatus = status
		h.project("docker.io", harborRepo("docker.io/library/busybox",
			fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1.36"}}))

		assets, err := harborForTest(t, h).Assets(context.Background(), sourceRepo{Name: "docker.io", Format: formatDocker})
		if err != nil {
			t.Fatalf("status %d: an absent referrers endpoint must not fail the run: %v", status, err)
		}

		if len(assets) != 1 {
			t.Fatalf("status %d: assets = %d, want the tagged manifest only", status, len(assets))
		}
	}
}

// TestHarborFindProjectReadsOneProject: the lookup is GET
// /api/v2.0/projects/{name}, not a walk of the whole listing.
func TestHarborFindProjectReadsOneProject(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox"))

	if _, err := harborForTest(t, h).Repository(context.Background(), "docker.io"); err != nil {
		t.Fatal(err)
	}

	var sawProjects, sawProject bool

	for _, p := range h.rawPaths {
		switch p {
		case harborAPIPrefix + "/projects":
			sawProjects = true
		case harborAPIPrefix + "/projects/docker.io":
			sawProject = true
		}
	}

	if !sawProject {
		t.Errorf("GET %s/projects/docker.io was never called; paths = %v", harborAPIPrefix, h.rawPaths)
	}

	if sawProjects {
		t.Errorf("the whole project listing was paged for one lookup: %v", h.rawPaths)
	}
}

// TestHarborValidName covers the traversal guard directly, so a future
// refactor cannot make it pass vacuously through a filtered listing.
func TestHarborValidName(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"library/busybox", true},
		{"busybox", true},
		{"a/b/c", true},
		{"", false},
		{"..", false},
		{"p/../../etc", false},
		{"../etc", false},
		{"/abs", false},
		{"trailing/", false},
		{"a//b", false},
		{".", false},
		{"a\\b", false},
		{"a?b", false},
		{"a#b", false},
		{" lead", false},
	} {
		if got := harborValidName(tc.name); got != tc.ok {
			t.Errorf("harborValidName(%q) = %v, want %v", tc.name, got, tc.ok)
		}
	}
}

// TestHarborAllProjects covers --all: every project is copied under its own
// name, and only --formats docker selects anything (a Harbor source has only
// docker).
func TestHarborAllProjects(t *testing.T) {
	h := newFakeHarbor(t)
	h.project("docker.io", harborRepo("docker.io/library/busybox",
		fakeHarborArtifact{digest: digestOf("a"), tags: []string{"1"}}))
	h.project("quay.io", harborRepo("quay.io/prometheus/node-exporter",
		fakeHarborArtifact{digest: digestOf("b"), tags: []string{"v1"}}))

	src := harborForTest(t, h)

	hosted, skipped, err := src.hostedRepositories(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(hosted) != 2 || len(skipped) != 0 {
		t.Fatalf("hosted=%d skipped=%d, want 2 and 0", len(hosted), len(skipped))
	}

	hosted, skipped, err = src.hostedRepositories(context.Background(), []string{"maven"})
	if err != nil {
		t.Fatal(err)
	}

	if len(hosted) != 0 || len(skipped) != 2 {
		t.Fatalf("with --formats maven: hosted=%d skipped=%d, want 0 and 2", len(hosted), len(skipped))
	}
}

// TestHarborSourceSatisfiesTheContracts pins the interfaces the importer
// reaches a source through.
func TestHarborSourceSatisfiesTheContracts(t *testing.T) {
	var (
		_ importSource = (*harborSource)(nil)
		_ ociSource    = (*harborSource)(nil)
	)
}
