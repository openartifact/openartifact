// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
	"github.com/openartifact/openartifact/pkg/logger"
)

// alpineMirrorStore serves the real Alpine records in testdata the way the
// mirror stores them: by ecosystem of one release and package name.
type alpineMirrorStore struct {
	database.OSVMirror

	advisories map[string]map[string][]models.OSVAdvisoryMatch
}

func (*alpineMirrorStore) GetOSVMirrorState(_ context.Context, ecosystem string) (*models.OSVMirrorState, error) {
	if ecosystem != "Alpine" {
		return nil, nil
	}

	now := time.Now()

	return &models.OSVMirrorState{Ecosystem: ecosystem, HighWater: &now}, nil
}

func (s *alpineMirrorStore) ListOSVAdvisoriesForPackages(
	_ context.Context, ecosystem string, names []string,
) (map[string][]models.OSVAdvisoryMatch, error) {
	out := map[string][]models.OSVAdvisoryMatch{}
	for _, n := range names {
		out[n] = s.advisories[ecosystem][n]
	}

	return out, nil
}

func newAlpineMirror(t *testing.T) *Mirror {
	t.Helper()

	store := &alpineMirrorStore{advisories: map[string]map[string][]models.OSVAdvisoryMatch{}}

	for _, id := range []string{"ALPINE-CVE-2024-5535", "ALPINE-CVE-2024-6119"} {
		raw, err := os.ReadFile("testdata/alpine/" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}

		adv, err := osv.ParseRecord(raw, map[string]bool{"Alpine": true})
		if err != nil {
			t.Fatal(err)
		}

		for _, aff := range adv.Affected {
			if store.advisories[aff.Ecosystem] == nil {
				store.advisories[aff.Ecosystem] = map[string][]models.OSVAdvisoryMatch{}
			}

			store.advisories[aff.Ecosystem][aff.NameNorm] = append(store.advisories[aff.Ecosystem][aff.NameNorm],
				models.OSVAdvisoryMatch{Advisory: *adv, Affected: []models.OSVAffected{aff}})
		}
	}

	return NewMirror(store)
}

// fixes renders findings as "package id fixed-in".
func fixes(vulns []models.Vulnerability) []string {
	out := []string{}
	for _, v := range vulns {
		out = append(out, strings.TrimSpace(v.Package+" "+v.ID+" "+v.FixedIn))
	}

	slices.Sort(out)

	return out
}

// An Alpine image with a vulnerable openssl reports the fixed version, against
// every package built from it; the fixed revision reports nothing, and what
// cannot be scanned is named.
func TestRunComponentsAlpine(t *testing.T) {
	t.Parallel()

	mirror := newAlpineMirror(t)
	backend := func(string) ScannerBackend { return NewOSVScanner(newTestLogger(t)).WithMirror(mirror) }

	image := func(version, distro string) ImageOutcome {
		return RunComponents(context.Background(), newTestLogger(t), backend, []string{"osv"}, []string{
			"pkg:apk/alpine/openssl@" + version + "?distro=" + distro,
			"pkg:apk/alpine/libssl3@" + version + "?distro=" + distro + "&upstream=openssl",
			"pkg:apk/wolfi/openssl@3.3.0-r2?distro=20230201",
		})
	}

	got := image("3.3.0-r2", "alpine-3.20.3")
	want := []string{
		"libssl3@3.3.0-r2 ALPINE-CVE-2024-5535 3.3.1-r1",
		"libssl3@3.3.0-r2 ALPINE-CVE-2024-6119 3.3.2-r0",
		"openssl@3.3.0-r2 ALPINE-CVE-2024-5535 3.3.1-r1",
		"openssl@3.3.0-r2 ALPINE-CVE-2024-6119 3.3.2-r0",
	}

	if got.Status != StatusCompleted || !slices.Equal(fixes(got.Vulnerabilities), want) {
		t.Fatalf("status %s findings %q, want %q", got.Status, fixes(got.Vulnerabilities), want)
	}

	// The CVE is what trivy and grype name it by.
	if !slices.Contains(got.Vulnerabilities[0].Aliases, "CVE-2024-5535") &&
		!slices.Contains(got.Vulnerabilities[0].Aliases, "CVE-2024-6119") {
		t.Errorf("aliases = %q, want the CVE", got.Vulnerabilities[0].Aliases)
	}

	if note := got.SkippedNote(); !strings.Contains(note, "1 apk") {
		t.Errorf("skipped note = %q, want the Wolfi package", note)
	}

	// The revision that fixes both, and one revision below it.
	if fixed := image("3.3.2-r0", "3.20.3"); fixed.Status != StatusCompleted || len(fixed.Vulnerabilities) != 0 {
		t.Errorf("fixed revision: status %s findings %q", fixed.Status, fixes(fixed.Vulnerabilities))
	}

	if below := image("3.3.1-r1", "3.20.3"); len(below.Vulnerabilities) != 2 {
		t.Errorf("3.3.1-r1: findings %q, want only CVE-2024-6119", fixes(below.Vulnerabilities))
	}

	// The same version in another release is matched against that release:
	// 3.3.0 is not in the range of v3.17 (introduced 3.0.0, fixed 3.0.x).
	if other := image("3.3.0-r2", "3.17.0"); len(other.Vulnerabilities) != 0 {
		t.Errorf("3.17: findings %q", fixes(other.Vulnerabilities))
	}

	unknown := image("3.3.0-r2", "edge")
	if unknown.Scanned != 0 || unknown.Skipped["apk"] != 3 {
		t.Errorf("edge: scanned %d, skipped %v; want every package skipped", unknown.Scanned, unknown.Skipped)
	}
}

// No scanner matches an apk without a known release: that would read as clean,
// or mix releases.
func TestScannersRefuseApkWithoutRelease(t *testing.T) {
	t.Parallel()

	log := newTestLogger(t)
	pkg := Package{Name: "openssl", Version: "3.3.0-r2", Ecosystem: "apk"}

	for _, distro := range []string{"", "alpine-3.99", "alpine-edge", "wolfi-20230201", "debian-12"} {
		pkg.Distro = distro
		out := Run(context.Background(), log,
			[]ScannerBackend{NewOSVScanner(log), &TrivyScanner{log: log}, &GrypeScanner{log: log}}, pkg)

		if out.Status != StatusFailed || len(out.Failures) != 3 || !strings.Contains(out.PublicError(), "Alpine release") {
			t.Errorf("distro %q: status %s, %q", distro, out.Status, out.PublicError())
		}

		if names := ScannersFor([]string{"grype", "trivy"}, pkg); !slices.Equal(names, []string{"grype", "trivy"}) {
			t.Errorf("distro %q: scanners = %v, an apk must not fall back to osv by name", distro, names)
		}
	}
}

// The API is asked for the release's ecosystem and the source package.
func TestOSVScannerAlpineAPIQuery(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		query string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		mu.Lock()
		query = string(body)
		mu.Unlock()

		raw, _ := os.ReadFile("testdata/alpine/ALPINE-CVE-2024-6119.json")
		_, _ = w.Write([]byte(`{"vulns":[` + string(raw) + `]}`))
	}))
	defer srv.Close()

	s := NewOSVScanner(newTestLogger(t))
	s.osvBaseURL, s.httpClient = srv.URL, srv.Client()

	vulns, err := s.Scan(context.Background(), Package{
		Name: "libcrypto3", Version: "3.3.0-r2", Ecosystem: "apk", Distro: "alpine-3.20", Source: "openssl",
	})
	if err != nil {
		t.Fatal(err)
	}

	var sent struct {
		Package struct{ Name, Ecosystem string } `json:"package"`
	}

	mu.Lock()
	defer mu.Unlock()

	if err := json.Unmarshal([]byte(query), &sent); err != nil {
		t.Fatal(err)
	}

	if sent.Package.Name != "openssl" || sent.Package.Ecosystem != "Alpine:v3.20" {
		t.Errorf("query package = %+v", sent.Package)
	}

	if len(vulns) != 1 || vulns[0].FixedIn != "3.3.2-r0" || !slices.Contains(vulns[0].Aliases, "CVE-2024-6119") {
		t.Errorf("findings = %+v", vulns)
	}
}

// Grype takes the source package from "upstream", trivy from the SrcName
// properties; both need the release.
func TestAlpineScannerInputs(t *testing.T) {
	t.Parallel()

	pkg := Package{Name: "libssl3", Version: "3.3.0-r2", Ecosystem: "apk", Distro: "alpine-3.20", Source: "openssl"}

	purl, err := buildPURL(pkg)
	if err != nil || purl != "pkg:apk/alpine/libssl3@3.3.0-r2?distro=alpine-3.20&upstream=openssl" {
		t.Fatalf("purl = %q, %v", purl, err)
	}

	data, err := buildTrivySBOM(pkg)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`"type":"operating-system","name":"alpine","version":"3.20"`,
		`{"name":"aquasecurity:trivy:SrcName","value":"openssl"}`,
		`{"name":"aquasecurity:trivy:SrcVersion","value":"3.3.0-r2"}`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("trivy SBOM lacks %s:\n%s", want, data)
		}
	}
}

func newTestLogger(t *testing.T) *logger.Logger {
	t.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	return log
}
