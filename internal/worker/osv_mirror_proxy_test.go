// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"sort"
	"strconv"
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
	// outcome is what every save reports; OSVScanKept stores nothing.
	outcome database.OSVSaveOutcome
	// takeOver is what the last save was allowed to do.
	takeOver bool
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

func (s *fakeOSVStore) MoveOSVScanResult(_ context.Context, repositoryID, fromID, toID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if fromID == "" || toID == "" || fromID == toID {
		return nil
	}

	from := database.OSVResultKey(repositoryID, fromID)
	to := database.OSVResultKey(repositoryID, toID)
	r, ok := s.results[from]
	if !ok {
		return nil
	}

	if _, exists := s.results[to]; !exists {
		cp := *r
		cp.ArtifactID = toID
		s.results[to] = &cp
	}

	delete(s.results, from)

	return nil
}

func (s *fakeOSVStore) SaveOSVScanResult(
	_ context.Context, r *models.VulnScanResult, takeOver bool,
) (database.OSVSaveOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.takeOver = takeOver

	if s.outcome == database.OSVScanKept {
		return s.outcome, nil
	}

	cp := *r
	cp.ScanStatus = "completed"
	s.results[database.OSVResultKey(r.RepositoryID, r.ArtifactID)] = &cp
	s.saves++

	return s.outcome, nil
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

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	w := &OSVMirrorWorker{
		lifecycle: newLifecycle(), db: &fakeOSVDB{repo: repo}, store: store, mirror: vuln.NewMirror(store), log: log, publisher: hooks,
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

	// The jar is cached afterwards and has the lower id: the finding moves to it.
	store.cache("01", libJar)
	hooks := &webhookCount{}
	matchProxy(t, store, mavenRepo(false), hooks)

	if r := store.result("01"); r == nil || r.MetadataOnly || r.VulnCount != 1 {
		t.Fatalf("result = %+v, want the finding no longer metadata-only", r)
	}

	if store.result("02") != nil {
		t.Fatal("the metadata-only finding of the pom was left behind")
	}

	if hooks.n != 0 {
		t.Errorf("%d webhooks raised, moving the finding is not a new detection", hooks.n)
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

	if !store.takeOver {
		t.Error("a match without a skip policy must be able to end a waiting scan")
	}

	hooks := &webhookCount{}

	matchProxy(t, store, mavenRepo(true), hooks)

	if r := store.result("01"); r == nil || r.VulnCount != 0 || !r.MetadataOnly {
		t.Fatalf("result = %+v, want the finding closed", r)
	}

	if store.takeOver {
		t.Error("findings suppressed by policy must not stand in for a requested scan")
	}

	if hooks.n != 0 {
		t.Errorf("%d webhooks raised, closing by policy is not an advisory resolution", hooks.n)
	}
}

// A version no advisory affects is classified like an affected one when its
// empty match replaces a stored result: the result keeps the flag, and a
// repository that skips metadata-only findings leaves a waiting scan alone.
func TestRematchProxyClassifiesAnUnaffectedVersionWithAStoredResult(t *testing.T) {
	t.Parallel()

	const (
		pom = "org/example/lib/2.0/lib-2.0.pom"
		jar = "org/example/lib/2.0/lib-2.0.jar"
	)

	for _, tt := range []struct {
		name         string
		files        []string
		skip         bool
		metadataOnly bool
		takeOver     bool
	}{
		{"pom only", []string{pom}, false, true, true},
		{"pom only, findings skipped", []string{pom}, true, true, false},
		{"with its jar, findings skipped", []string{pom, jar}, true, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			store := newFakeOSVStore()
			for i, f := range tt.files {
				store.cache("0"+strconv.Itoa(i+1), f)
			}

			store.results[database.OSVResultKey(testMavenRepo, "01")] = &models.VulnScanResult{
				RepositoryID: testMavenRepo, ArtifactID: "01", ScanStatus: "scanning",
			}

			matchProxy(t, store, mavenRepo(tt.skip), &webhookCount{})

			if store.saves != 1 {
				t.Fatalf("%d saves, want 1", store.saves)
			}

			if r := store.result("01"); r.MetadataOnly != tt.metadataOnly || r.VulnCount != 0 {
				t.Errorf("result = %+v, want no finding and metadata-only %t", r, tt.metadataOnly)
			}

			if store.takeOver != tt.takeOver {
				t.Errorf("may end a waiting scan = %t, want %t", store.takeOver, tt.takeOver)
			}
		})
	}
}
