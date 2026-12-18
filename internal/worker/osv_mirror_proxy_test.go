// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	testMavenRepo = "00000000-0000-0000-0000-0000000000a1"
	libKeyPrefix  = "org/example/lib/1.0/"
	libPom        = libKeyPrefix + "lib-1.0.pom"
	libJar        = libKeyPrefix + "lib-1.0.jar"
)

// fakeOSVStore is the slice of database.OSVMirror a proxy re-match reads and
// writes, over in-memory cache entries: lib 1.0 is affected by GHSA-lib.
type fakeOSVStore struct {
	database.OSVMirror // the methods a proxy re-match does not call stay nil

	mu      sync.Mutex
	files   []models.ProxyCacheKey
	results map[string]*models.VulnScanResult
	saves   int
}

func newFakeOSVStore() *fakeOSVStore {
	return &fakeOSVStore{results: map[string]*models.VulnScanResult{}}
}

// cache adds a live cached file; ids order like the database's (by id).
func (s *fakeOSVStore) cache(id, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.files = append(s.files, models.ProxyCacheKey{ID: id, RepositoryID: testMavenRepo, CacheKey: key, CreatedAt: time.Now()})
	sort.Slice(s.files, func(i, j int) bool { return s.files[i].ID < s.files[j].ID })
}

func (s *fakeOSVStore) ListProxyCacheKeys(_ context.Context, _, afterID string, limit int) ([]models.ProxyCacheKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []models.ProxyCacheKey

	for _, f := range s.files {
		if f.ID > afterID && len(out) < limit {
			out = append(out, f)
		}
	}

	return out, nil
}

func (s *fakeOSVStore) ListProxyVersionFiles(_ context.Context, repoID, prefix string, limit int) ([]models.ProxyCacheKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []models.ProxyCacheKey

	for _, f := range s.files {
		if f.RepositoryID == repoID && strings.HasPrefix(f.CacheKey, prefix) && len(out) < limit {
			out = append(out, f)
		}
	}

	return out, nil
}

func (s *fakeOSVStore) ListOSVAdvisoriesForPackages(
	_ context.Context,
	_ string,
	names []string,
) (map[string][]models.OSVAdvisoryMatch, error) {
	out := map[string][]models.OSVAdvisoryMatch{}

	for _, n := range names {
		if n == "org.example:lib" {
			out[n] = []models.OSVAdvisoryMatch{{
				Advisory: models.OSVAdvisory{ID: "GHSA-lib", DBSeverity: "HIGH"},
				Affected: []models.OSVAffected{{Ecosystem: "Maven", Name: n, NameNorm: n, Versions: []string{"1.0"}}},
			}}
		}
	}

	return out, nil
}

func (s *fakeOSVStore) GetOSVScanResults(_ context.Context, pkgs []models.StoredPackage) (map[string]*models.VulnScanResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := map[string]*models.VulnScanResult{}

	for _, p := range pkgs {
		if r, ok := s.results[database.OSVResultKey(p.RepositoryID, p.ArtifactID)]; ok {
			cp := *r
			out[database.OSVResultKey(p.RepositoryID, p.ArtifactID)] = &cp
		}
	}

	return out, nil
}

func (s *fakeOSVStore) SaveOSVScanResult(_ context.Context, r *models.VulnScanResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cp := *r
	cp.ScanStatus = "completed"
	s.results[database.OSVResultKey(r.RepositoryID, r.ArtifactID)] = &cp
	s.saves++

	return nil
}

// result is the stored result of the file id, nil when none is stored.
func (s *fakeOSVStore) result(id string) *models.VulnScanResult {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.results[database.OSVResultKey(testMavenRepo, id)]
}

type fakeOSVDB struct {
	OSVMirrorStore

	repo *models.Repository
}

func (d *fakeOSVDB) GetRepositoryByID(context.Context, string) (*models.Repository, error) {
	return d.repo, nil
}

type webhookCount struct {
	mu sync.Mutex
	n  int
}

func (c *webhookCount) Dispatch(context.Context, string, string, map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.n++
}

// matchProxy runs the proxy part of a full Maven re-match.
func matchProxy(t *testing.T, store *fakeOSVStore, repo *models.Repository, hooks *webhookCount) {
	t.Helper()

	matchProxyWith(t, store, repo, hooks, nil)
}

// matchProxyWith is matchProxy with the findings hook of the worker set to onChanged.
func matchProxyWith(
	t *testing.T, store *fakeOSVStore, repo *models.Repository, hooks *webhookCount,
	onChanged func(ctx context.Context, repoID, artifactID string) error,
) {
	t.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	w := &OSVMirrorWorker{
		lifecycle: newLifecycle(), db: &fakeOSVDB{repo: repo}, store: store, mirror: vuln.NewMirror(store), log: log, publisher: hooks,
		onChanged: onChanged,
	}
	run := &rematchRun{
		eco: "Maven", format: "maven", scope: rematchScope{full: true},
		repos: map[string]*models.Repository{}, seen: map[uint64]struct{}{},
	}

	if err := w.rematchProxy(context.Background(), run); err != nil {
		t.Fatalf("rematchProxy: %v", err)
	}
}

func mavenRepo(skip bool) *models.Repository {
	return &models.Repository{ID: testMavenRepo, Name: "central", Format: "maven", RepoType: "proxy", SkipMetadataOnlyFindings: skip}
}

func TestRematchProxyFlagsAPomOnlyVersion(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)

	matchProxy(t, store, mavenRepo(false), &webhookCount{})

	r := store.result("01")
	if r == nil || r.VulnCount != 1 || !r.MetadataOnly {
		t.Fatalf("result = %+v, want one finding flagged metadata-only", r)
	}
}

func TestRematchProxyDoesNotFlagAVersionWithItsJar(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)
	store.cache("02", libJar)
	store.cache("03", libJar+".sha1") // a checksum is neither the jar nor metadata

	matchProxy(t, store, mavenRepo(false), &webhookCount{})

	r := store.result("01")
	if r == nil || r.VulnCount != 1 || r.MetadataOnly {
		t.Fatalf("result = %+v, want one finding, not metadata-only", r)
	}

	if store.result("02") != nil || store.saves != 1 {
		t.Errorf("the version must have one finding, under its lowest file id (%d saves)", store.saves)
	}
}

func TestRematchProxyFlagFollowsTheJarArrivingLater(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("02", libPom)

	matchProxy(t, store, mavenRepo(false), &webhookCount{})

	if r := store.result("02"); r == nil || !r.MetadataOnly {
		t.Fatalf("result = %+v, want metadata-only while only the pom is cached", r)
	}

	// The jar is cached afterwards and has the lower id: the finding stays where it is.
	store.cache("01", libJar)
	matchProxy(t, store, mavenRepo(false), &webhookCount{})

	if r := store.result("01"); r == nil || r.MetadataOnly || r.VulnCount != 1 {
		t.Fatalf("result = %+v, want the finding no longer metadata-only", r)
	}
}

func TestRematchProxySkipOptionSuppressesMetadataOnlyFindings(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)
	hooks := &webhookCount{}

	matchProxy(t, store, mavenRepo(true), hooks)

	if r := store.result("01"); r != nil && r.VulnCount != 0 {
		t.Fatalf("result = %+v, want no finding for a pom-only version", r)
	}

	if hooks.n != 0 {
		t.Errorf("%d webhooks raised for a finding that is suppressed", hooks.n)
	}
}

func TestRematchProxySkipOptionKeepsFindingsOfVersionsWithTheirJar(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)
	store.cache("02", libJar)

	matchProxy(t, store, mavenRepo(true), &webhookCount{})

	if r := store.result("01"); r == nil || r.VulnCount != 1 {
		t.Fatalf("result = %+v, want the finding of a version cached with its jar", r)
	}
}

func TestRematchProxySkipOptionClosesAnExistingMetadataOnlyFindingQuietly(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)

	matchProxy(t, store, mavenRepo(false), &webhookCount{})

	if r := store.result("01"); r == nil || r.VulnCount != 1 {
		t.Fatalf("setup: result = %+v, want one finding", r)
	}

	hooks := &webhookCount{}

	matchProxy(t, store, mavenRepo(true), hooks)

	if r := store.result("01"); r == nil || r.VulnCount != 0 || !r.MetadataOnly {
		t.Fatalf("result = %+v, want the finding closed", r)
	}

	if hooks.n != 0 {
		t.Errorf("%d webhooks raised, closing by policy is not an advisory resolution", hooks.n)
	}
}

func TestRematchProxyTellsTheFindingsHookOfEveryChange(t *testing.T) {
	t.Parallel()

	store := newFakeOSVStore()
	store.cache("01", libPom)

	var changed []string

	hook := func(_ context.Context, repoID, artifactID string) error {
		changed = append(changed, repoID+"/"+artifactID)
		return nil
	}

	matchProxyWith(t, store, mavenRepo(false), &webhookCount{}, hook)

	if len(changed) != 1 {
		t.Fatalf("hook told %v, want one change for the new finding", changed)
	}

	// Nothing changed on the next run.
	matchProxyWith(t, store, mavenRepo(false), &webhookCount{}, hook)

	if len(changed) != 1 {
		t.Fatalf("hook told again of an unchanged finding: %v", changed)
	}

	// The repository now suppresses pom-only findings: the finding closes, quietly for webhooks, but not for the issues.
	hooks := &webhookCount{}

	matchProxyWith(t, store, mavenRepo(true), hooks, hook)

	if len(changed) != 2 || hooks.n != 0 {
		t.Fatalf("hook told %v, webhooks %d: a finding closed by policy must still close its issue", changed, hooks.n)
	}
}
