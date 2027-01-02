// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fakeDB struct {
	GeneratorStore

	lic   *models.LicenseScanResult
	vuln  *models.VulnScanResult
	vulns []*models.VulnScanResult
	stmts []*models.VEXStatement
	comps []*models.Component
	held  bool                             // another scan than vuln holds the artifact
	rows  map[string]*models.ComponentBlob // the package listing by row id
}

func (f *fakeDB) GetRepoComponentBlob(_ context.Context, _, id string) (*models.ComponentBlob, error) {
	return f.rows[id], nil
}

func (f *fakeDB) GetLicenseScanResult(context.Context, string, string) (*models.LicenseScanResult, error) {
	return f.lic, nil
}

func (f *fakeDB) GetFinishedVulnScanResult(context.Context, string, string) (*models.VulnScanResult, error) {
	return f.vuln, nil
}

func (f *fakeDB) HasVulnQuarantine(context.Context, string, string) (bool, error) {
	return f.held || f.vuln != nil && f.vuln.Quarantined, nil
}

func (f *fakeDB) ListVulnScanResults(context.Context, string, bool) ([]*models.VulnScanResult, error) {
	return f.vulns, nil
}

func (f *fakeDB) ListVEXStatements(_ context.Context, _, artifactID string) ([]*models.VEXStatement, error) {
	var out []*models.VEXStatement

	for _, s := range f.stmts {
		if artifactID == "" || s.ArtifactID == artifactID {
			out = append(out, s)
		}
	}

	return out, nil
}

func (f *fakeDB) SearchComponents(context.Context, string, database.ComponentListOptions) ([]*models.Component, int, error) {
	return f.comps, len(f.comps), nil
}

func scanned(vulns ...models.Vulnerability) *models.VulnScanResult {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	return &models.VulnScanResult{
		ArtifactID: "lib@1.0.0", ScanStatus: "completed", Scanner: "osv",
		Vulnerabilities: vulns, ScannedAt: &now,
	}
}

//nolint:gochecknoglobals // read-only fixture copied by value
var testVuln = models.Vulnerability{
	ID: "CVE-2024-0001", Summary: "bad", Severity: "HIGH", CVSS: 7.5, FixedIn: "1.0.5",
	References: []string{"https://example.com/a", "javascript:alert(1)"}, CWEs: []string{"CWE-79"},
	PublishedAt: "2024-01-01T00:00:00Z",
}

func newFakeGen(db *fakeDB) *Generator {
	return NewGenerator(db, nil).WithToolVersion("9.9.9")
}

// A repository document carries the scan of an artifact that finished last, as
// the document of that artifact does, not the one created last.
func TestVEXInputsUseTheScanThatFinishedLast(t *testing.T) {
	newerRow, olderRow, undated := scanned(), scanned(testVuln), scanned()
	finished := newerRow.ScannedAt.Add(time.Hour)
	newerRow.Scanner, olderRow.ScannedAt, undated.ScannedAt = "trivy", &finished, nil

	// The list is in creation order, newest first.
	gen := newFakeGen(&fakeDB{vulns: []*models.VulnScanResult{undated, newerRow, olderRow}})

	all, err := gen.VEXInputs(context.Background(), "r", "npm")
	if err != nil || len(all) != 1 || all[0].Scan != olderRow {
		t.Fatalf("inputs = %+v, %v; want the scan that finished last", all, err)
	}
}

const (
	rowWheel = "00000000-0000-4000-8000-000000000001"
	rowSdist = "00000000-0000-4000-8000-000000000002"
	rowCache = "00000000-0000-4000-8000-000000000003"
)

// A row id is named by the package listing, and the cached file of a proxy by
// its scan: the listing knows no version of it.
func TestCoordinatesNameARowID(t *testing.T) {
	db := &fakeDB{rows: map[string]*models.ComponentBlob{
		rowWheel: {Name: "@acme/lib", Version: "1.0.0"}, rowCache: {Name: "g/a/2/a-2.jar"}, rowSdist: {Name: "dir/file.txt"},
	}}

	for _, tc := range []struct {
		id, want string
		scan     *models.VulnScanResult
	}{
		{id: "lib@1.0.0", want: "lib@1.0.0"},
		{id: rowWheel, want: "@acme/lib@1.0.0", scan: &models.VulnScanResult{PackageName: "other", PackageVersion: "9"}},
		{id: rowCache, want: "g:a@2", scan: &models.VulnScanResult{PackageName: "g:a", PackageVersion: "2"}},
		{id: rowSdist, want: "dir/file.txt"},
		{id: "00000000-0000-4000-8000-000000000009", want: "00000000-0000-4000-8000-000000000009"},
	} {
		db.vuln = tc.scan
		if got, err := newFakeGen(db).Coordinates(context.Background(), "r", tc.id); err != nil || got != tc.want {
			t.Errorf("Coordinates(%s) = %q, %v, want %q", tc.id, got, err, tc.want)
		}
	}
}

// A scan started in the web UI is kept under the row id of the file: its VEX
// document names the package, and the files of one version and the decisions of
// any of them make one product.
func TestVEXInputsOfPackageRowIDs(t *testing.T) {
	ctx := context.Background()
	wheel, sdist := scanned(testVuln), scanned(testVuln)
	wheel.ArtifactID, wheel.PackageName, wheel.PackageVersion = rowWheel, "lib", "1.0.0"
	sdist.ArtifactID, sdist.PackageName, sdist.PackageVersion = rowSdist, "lib", "1.0.0"

	decided := func(artifactID, status string, at time.Time) *models.VEXStatement {
		return &models.VEXStatement{ArtifactID: artifactID, VulnID: testVuln.ID, Status: status, UpdatedAt: at}
	}

	now := time.Now()
	gen := newFakeGen(&fakeDB{
		rows:  map[string]*models.ComponentBlob{rowWheel: {Name: "lib", Version: "1.0.0"}},
		vuln:  wheel,
		vulns: []*models.VulnScanResult{wheel, sdist},
		stmts: []*models.VEXStatement{
			decided(rowSdist, models.VEXFixed, now), decided(rowWheel, models.VEXAffected, now.Add(-time.Hour)),
			decided("other@2", models.VEXFixed, now),
		},
	})

	one, err := gen.VEXInput(ctx, "r", "pypi", rowWheel, nil)
	if err != nil || one.PURL != "pkg:pypi/lib@1.0.0" || one.Version != "1.0.0" || one.Scan != wheel || len(one.Decisions) != 1 {
		t.Errorf("artifact input = %+v, %v; want lib 1.0.0 with its scan and decision", one, err)
	}

	all, err := gen.VEXInputs(ctx, "r", "pypi")
	if err != nil || len(all) != 2 || all[0].PURL != "pkg:pypi/lib@1.0.0" || all[1].PURL != "pkg:pypi/other@2" {
		t.Fatalf("repository inputs = %+v, %v; want lib and other, once each", all, err)
	}

	if d := all[0].Decisions[testVuln.ID]; d == nil || d.Status != models.VEXFixed {
		t.Errorf("decision = %+v, want the newest", d)
	}
}

// The quarantine of any scanner's scan marks the documents, not only that of the
// scan whose findings they carry.
func TestQuarantineOfAnotherScanMarksTheExports(t *testing.T) {
	ctx := context.Background()
	rescanning := scanned()
	rescanning.ScanStatus, rescanning.Scanner, rescanning.Quarantined = "scanning", "trivy", true

	gen := newFakeGen(&fakeDB{
		vuln: scanned(testVuln), held: true,
		vulns: []*models.VulnScanResult{scanned(testVuln), rescanning},
	})

	one, err := gen.VEXInput(ctx, "r", "npm", "lib@1.0.0", nil)
	if err != nil || !one.Quarantined || one.Scan == nil || one.Scan.Scanner != "osv" {
		t.Errorf("artifact input = %+v, %v; want quarantined with the osv findings", one, err)
	}

	all, err := gen.VEXInputs(ctx, "r", "npm")
	if err != nil || len(all) != 1 || !all[0].Quarantined || all[0].Scan.Scanner != "osv" {
		t.Errorf("repository inputs = %+v, %v; want one, quarantined with the osv findings", all, err)
	}

	res, err := gen.GenerateCycloneDX(ctx, "r", "lib@1.0.0", "npm", nil, "1.6")
	if err != nil || !strings.Contains(string(res.Body), "openartifact:quarantined") {
		t.Errorf("CycloneDX lacks the quarantine marker (%v)", err)
	}
}

//nolint:gocyclo,cyclop // one scenario asserting every part of the document
func TestCycloneDXFullDocument(t *testing.T) {
	db := &fakeDB{
		lic:   &models.LicenseScanResult{ScanStatus: "completed", SPDXExpressions: []string{"mit or apache-2.0"}},
		vuln:  scanned(testVuln),
		comps: []*models.Component{{Name: "lib", Version: "1.0.0", SHA256: testSHA}},
	}

	meta := map[string]any{"dependencies": []any{
		map[string]any{"name": "left-pad", "version": "1.3.0", "license": "MIT"},
		map[string]any{"name": "left-pad", "version": "1.3.0"},
	}}

	res, err := newFakeGen(db).GenerateCycloneDX(context.Background(), "r", "lib@1.0.0", "npm", meta, "1.6")
	if err != nil {
		t.Fatal(err)
	}

	var bom cdxBOM
	if err := json.Unmarshal(res.Body, &bom); err != nil {
		t.Fatal(err)
	}

	root := bom.Metadata.Component
	if bom.SpecVersion != "1.6" || root.PURL != "pkg:npm/lib@1.0.0" {
		t.Fatalf("spec=%s purl=%s", bom.SpecVersion, root.PURL)
	}

	if len(root.Hashes) != 1 || root.Hashes[0].Content != testSHA {
		t.Errorf("hashes = %+v", root.Hashes)
	}

	if len(root.Licenses) != 1 || root.Licenses[0].Expression != "MIT OR Apache-2.0" {
		t.Errorf("licenses = %+v", root.Licenses)
	}

	if len(bom.Components) != 1 || res.Components != 1 {
		t.Errorf("duplicate dependency not collapsed: %d components", len(bom.Components))
	}

	if len(bom.Dependencies) != 2 || bom.Dependencies[0].DependsOn[0] != "pkg:npm/left-pad@1.3.0" {
		t.Errorf("dependencies = %+v", bom.Dependencies)
	}

	if len(bom.Vulnerabilities) != 1 {
		t.Fatalf("vulnerabilities = %d", len(bom.Vulnerabilities))
	}

	v := bom.Vulnerabilities[0]
	if v.Ratings[0].Severity != "high" || *v.Ratings[0].Score != 7.5 || len(v.CWEs) != 1 || v.CWEs[0] != 79 {
		t.Errorf("vuln = %+v", v)
	}

	if len(v.Advisories) != 1 || v.Affects[0].Ref != root.BOMRef || v.Analysis.State != "in_triage" {
		t.Errorf("advisories=%+v affects=%+v analysis=%+v", v.Advisories, v.Affects, v.Analysis)
	}
}

func TestCycloneDXRejectsUnknownSpec(t *testing.T) {
	if _, err := NewGenerator(nil, nil).GenerateCycloneDX(context.Background(), "r", "a@1", "npm", nil, "1.3"); err == nil {
		t.Fatal("want an error for CycloneDX 1.3")
	}
}

func TestSPDXJSONAndTagValueFillLicensesChecksumsAndPurl(t *testing.T) {
	db := &fakeDB{
		lic:   &models.LicenseScanResult{ScanStatus: "completed", Licenses: []string{"Apache License, 2.0", "Weird Custom EULA"}},
		vuln:  scanned(testVuln),
		comps: []*models.Component{{Name: "lib", Version: "1.0.0", SHA256: testSHA}},
	}
	g := newFakeGen(db)

	res, err := g.GenerateSPDXJSON(context.Background(), "r", "lib@1.0.0", "npm", nil)
	if err != nil {
		t.Fatal(err)
	}

	var doc spdxDoc
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		t.Fatal(err)
	}

	p := doc.Packages[0]
	if p.LicenseConcluded != "Apache-2.0 AND LicenseRef-Weird-Custom-EULA" || p.LicenseDeclared == noAssertion {
		t.Errorf("licenses = %q / %q", p.LicenseConcluded, p.LicenseDeclared)
	}

	if len(doc.ExtractedLicenses) != 1 || doc.SPDXVersion != "SPDX-2.3" {
		t.Errorf("extracted = %+v version=%s", doc.ExtractedLicenses, doc.SPDXVersion)
	}

	if p.Checksums[0].Algorithm != "SHA256" || p.ExternalRefs[0].Locator != "pkg:npm/lib@1.0.0" || p.ExternalRefs[0].Type != "purl" {
		t.Errorf("package = %+v", p)
	}

	tv, err := g.GenerateSPDX(context.Background(), "r", "lib@1.0.0", "npm", nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"PackageChecksum: SHA256: " + testSHA,
		"PackageLicenseConcluded: Apache-2.0 AND LicenseRef-Weird-Custom-EULA",
		"ExternalRef: PACKAGE-MANAGER purl pkg:npm/lib@1.0.0",
		"Relationship: SPDXRef-DOCUMENT DESCRIBES SPDXRef-RootPackage",
		"LicenseID: LicenseRef-Weird-Custom-EULA",
	} {
		if !strings.Contains(tv.Text, want) {
			t.Errorf("tag-value missing %q:\n%s", want, tv.Text)
		}
	}
}

func TestSPDXLicensesWithoutScanFallBackToNoAssertion(t *testing.T) {
	res, err := NewGenerator(nil, nil).GenerateSPDX(context.Background(), "r", "lib@1", "npm", nil)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(res.Text, "PackageLicenseDeclared: NOASSERTION") {
		t.Errorf("unknown license must stay NOASSERTION:\n%s", res.Text)
	}
}

func TestCanonicalSPDXExpression(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"mit", "MIT", true},
		{"(MIT or Apache-2.0) and bsd-3-clause", "(MIT OR Apache-2.0) AND BSD-3-Clause", true},
		{"GPL-2.0-or-later WITH classpath-exception-2.0", "GPL-2.0-or-later WITH Classpath-exception-2.0", true},
		{"Apache-2.0+", "Apache-2.0+", true},
		{"Custom License", "", false},
		{"MIT AND", "", false},
		{"(MIT", "", false},
		{"", "", false},
	}

	for _, c := range cases {
		got, ok := canonicalSPDXExpression(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("canonicalSPDXExpression(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestFindingsStatusRules(t *testing.T) {
	decision := func(status, just string) *models.VEXStatement {
		return &models.VEXStatement{
			VulnID:          "CVE-2024-0001",
			Status:          status,
			Justification:   just,
			ImpactStatement: "not reachable",
			UpdatedAt:       time.Now(),
		}
	}
	fixed := testVuln
	fixed.ID = "CVE-2024-0002"
	fixed.FixedIn = "1.0.0"

	cases := []struct {
		name        string
		in          *Input
		want        string
		wantAction  bool
		wantJustify string
	}{
		{
			"default is under_investigation",
			&Input{Version: "1.0.0", Scan: scanned(testVuln), Decisions: map[string]*models.VEXStatement{}},
			"under_investigation",
			false,
			"",
		},
		{
			"quarantine means affected",
			&Input{Version: "1.0.0", Quarantined: true, Scan: scanned(testVuln), Decisions: map[string]*models.VEXStatement{}},
			"affected",
			true,
			"",
		},
		{
			"fixed_in <= version means fixed",
			&Input{Version: "1.0.0", Scan: scanned(fixed), Decisions: map[string]*models.VEXStatement{}},
			"fixed",
			false,
			"",
		},
		{
			"decision wins over quarantine",
			&Input{
				Version:     "1.0.0",
				Quarantined: true,
				Scan:        scanned(testVuln),
				Decisions:   map[string]*models.VEXStatement{"CVE-2024-0001": decision("not_affected", "vulnerable_code_not_present")},
			},
			"not_affected",
			false,
			"vulnerable_code_not_present",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := c.in.Findings()
			if len(f) != 1 || f[0].Status != c.want || (f[0].Action != "") != c.wantAction || f[0].Justification != c.wantJustify {
				t.Fatalf("findings = %+v", f)
			}
		})
	}
}

func TestOpenVEXDocument(t *testing.T) {
	db := &fakeDB{
		vulns: []*models.VulnScanResult{scanned(testVuln)},
		stmts: []*models.VEXStatement{
			{
				ArtifactID:      "other@2",
				VulnID:          "CVE-2023-9",
				Status:          "not_affected",
				Justification:   "component_not_present",
				ImpactStatement: "n/a",
				UpdatedAt:       time.Now(),
			},
		},
		comps: []*models.Component{{Version: "1.0.0", SHA256: testSHA}},
	}
	g := newFakeGen(db)

	inputs, err := g.VEXInputs(context.Background(), "r", "npm")
	if err != nil || len(inputs) != 2 {
		t.Fatalf("inputs = %d, err = %v", len(inputs), err)
	}

	res, err := g.GenerateOpenVEX(inputs)
	if err != nil {
		t.Fatal(err)
	}

	var doc openVEXDoc
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		t.Fatal(err)
	}

	if doc.Context != "https://openvex.dev/ns/v0.2.0" || len(doc.Statements) != 2 {
		t.Fatalf("doc = %+v", doc)
	}

	byVuln := map[string]openVEXStmt{}
	for _, s := range doc.Statements {
		byVuln[s.Vulnerability.Name] = s
	}

	if s := byVuln["CVE-2024-0001"]; s.Status != "under_investigation" || s.Products[0].Identifiers["purl"] != "pkg:npm/lib@1.0.0" ||
		s.Products[0].Hashes["sha-256"] != testSHA {
		t.Errorf("scan statement = %+v", s)
	}

	if s := byVuln["CVE-2023-9"]; s.Status != "not_affected" || s.Justification != "component_not_present" {
		t.Errorf("decision statement = %+v", s)
	}
}

func TestCycloneDXVEXMapsAnalysis(t *testing.T) {
	in := &Input{
		Format: "npm", ArtifactID: "lib@1.0.0", Name: "lib", Version: "1.0.0", PURL: "pkg:npm/lib@1.0.0",
		Scan: scanned(testVuln),
		Decisions: map[string]*models.VEXStatement{"CVE-2024-0001": {
			VulnID:          "CVE-2024-0001",
			Status:          "not_affected",
			Justification:   "vulnerable_code_not_in_execute_path",
			ImpactStatement: "never called",
		}},
	}

	res, err := NewGenerator(nil, nil).GenerateCycloneDXVEX([]*Input{in}, "")
	if err != nil {
		t.Fatal(err)
	}

	var bom cdxBOM
	if err := json.Unmarshal(res.Body, &bom); err != nil {
		t.Fatal(err)
	}

	a := bom.Vulnerabilities[0].Analysis
	if a.State != "not_affected" || a.Justification != "code_not_reachable" || a.Detail != "never called" {
		t.Errorf("analysis = %+v", a)
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		format, v, fixed string
		ge, ok           bool
	}{
		{"npm", "1.0.5", "1.0.5", true, true},
		{"npm", "1.0.4", "1.0.5", false, true},
		{"npm", "1.10.0", "1.9.9", true, true},
		{"npm", "1.0.0-rc1", "1.0.0", false, true},
		{"npm", "2.0.0", "1.0.0-rc1", true, true},
		{"npm", "unknown", "1.0.0", false, false},
		{"maven", "1.2.3", "1.2.3", true, true},
		{"npm", "abc", "1.0.0", false, false},
		{"deb", "2.36-9", "2.36-9+deb12u3", false, true},
		{"deb", "2.36-9+deb12u3", "2.36-9+deb12u3", true, true},
		{"deb", "2.36-9+deb12u10", "2.36-9+deb12u3", true, true},
		{"deb", "1:1.0-1", "2.0-1", true, true},
		{"deb", "1.0~rc1-1", "1.0-1", false, true},
		{"deb", "1.0-1", "1.0~rc1-1", true, true},
		{"rpm", "1.0-1.el9", "1.0-1.el9_2.1", false, true},
		{"rpm", "1:1.0-1", "2.0-1", true, true},
		{"rpm", "1.0~rc1-1", "1.0-1", false, true},
		{"rpm", "1.10-1", "1.9-1", true, true},
		{"pacman", "1:1.0-1", "2.0-1", true, true},
		{"pypi", "1.0.post1", "1.0", true, true},
		{"pypi", "1.0rc1", "1.0", false, true},
		{"gem", "1.0.0.pre", "1.0.0", false, true},
		{"nuget", "1.0.0-beta", "1.0.0", false, true},
		{"apk", "1.0-r1", "1.0-r2", false, true},
		{"apk", "1.0_p1-r0", "1.0-r2", true, true},
		{"apk", "1.0_alpha1", "1.0", false, true},
	}

	for _, c := range cases {
		ge, ok := versionAtLeast(c.format, c.v, c.fixed)
		if ge != c.ge || ok != c.ok {
			t.Errorf("versionAtLeast(%s, %q, %q) = %v,%v want %v,%v", c.format, c.v, c.fixed, ge, ok, c.ge, c.ok)
		}
	}

	if !fixedByAny("npm", "2.1.0", "1.2.9, 2.0.4") || fixedByAny("npm", "2.0.1", "1.2.9, 2.0.4") {
		t.Error("multi-version fixed_in must be matched per major line")
	}
}

// A scanner that lists one fix per release line names versions that are older
// than an artifact of a newer line without fixing it.
func TestFixedByAnyComparesWithinTheReleaseLine(t *testing.T) {
	for _, c := range []struct {
		format, version, fixedIn string
		want                     bool
	}{
		{"maven", "5.3.10", "5.3.18, 5.2.20", false},
		{"maven", "5.3.18", "5.3.18, 5.2.20", true},
		{"maven", "5.2.20", "5.3.18, 5.2.20", true},
		{"maven", "5.2.19", "5.3.18, 5.2.20", false},
		{"npm", "3.5.0", "3.4.2, 3.5.1", false},
		{"npm", "3.4.2", "3.4.2, 3.5.1", true},
		{"npm", "v3.5.1", "3.4.2, 3.5.1", true},
		{"maven", "2.13.1", "2.12.7.1, 2.13.4.2", false},
		{"maven", "2.12.7.1", "2.12.7.1, 2.13.4.2", true},
		{"maven", "2.13.5", "2.12.7.1, 2.13.4.2", true},
		// No fix for the 5.3 line: at least every fix of the major version.
		{"maven", "5.3.10", "5.2.20, 5.4.1", false},
		{"maven", "5.5.0", "5.2.20, 5.4.1", true},
		{"npm", "3.0.0", "1.2.9, 2.0.4", false},
		{"npm", "1.10.0", "1.1.5, 1.10.2", false},
		{"npm", "2.0.4", "1.2.9, , 2.0.4,", true},
		{"npm", "1.0.0", "1.0.0,", true},
		{"npm", "nightly", "1.2.9, 2.0.4", false},
	} {
		if got := fixedByAny(c.format, c.version, c.fixedIn); got != c.want {
			t.Errorf("fixedByAny(%s, %q, %q) = %v, want %v", c.format, c.version, c.fixedIn, got, c.want)
		}
	}
}

func TestGeneratePURL(t *testing.T) {
	cases := map[[3]string]string{
		{"npm", "@babel/core", "7.0.0"}:           "pkg:npm/%40babel/core@7.0.0",
		{"maven", "org.x:lib", "1.0+b"}:           "pkg:maven/org.x/lib@1.0%2Bb",
		{"pypi", "My_Pkg", "1.0"}:                 "pkg:pypi/my-pkg@1.0",
		{"go", "github.com/a/b", "v1.2.3"}:        "pkg:golang/github.com/a/b@v1.2.3",
		{"raw", "file.bin", "unknown"}:            "pkg:generic/file.bin",
		{"terraform", "modules/vpc/aws", "1.2.0"}: "pkg:generic/modules/vpc/aws@1.2.0",
	}

	for in, want := range cases {
		if got := generatePURL(in[0], in[1], in[2]); got != want {
			t.Errorf("generatePURL%v = %q, want %q", in, got, want)
		}
	}
}

// A quarantined artifact is never published as fixed, whatever fix the scanner
// lists; a recorded decision still wins.
func TestQuarantinedFindingIsNotExportedAsFixed(t *testing.T) {
	fixed := testVuln
	fixed.FixedIn = "1.2.9, 2.0.4"

	for _, c := range []struct {
		name             string
		decisions        map[string]*models.VEXStatement
		openVEX, cycloDX string
	}{
		{"derived", nil, "affected", "exploitable"},
		{"decided", map[string]*models.VEXStatement{"CVE-2024-0001": {VulnID: "CVE-2024-0001", Status: "fixed"}}, "fixed", "resolved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			inputs := []*Input{{
				Format: "npm", ArtifactID: "lib@2.1.0", Name: "lib", Version: "2.1.0", PURL: "pkg:npm/lib@2.1.0",
				Quarantined: true, Scan: scanned(fixed), Decisions: c.decisions,
			}}
			g := NewGenerator(nil, nil)

			res, err := g.GenerateOpenVEX(inputs)
			if err != nil {
				t.Fatal(err)
			}

			var vex openVEXDoc
			if err := json.Unmarshal(res.Body, &vex); err != nil {
				t.Fatal(err)
			}

			if len(vex.Statements) != 1 || vex.Statements[0].Status != c.openVEX {
				t.Errorf("OpenVEX statements = %+v, want status %s", vex.Statements, c.openVEX)
			}

			res, err = g.GenerateCycloneDXVEX(inputs, "")
			if err != nil {
				t.Fatal(err)
			}

			var bom cdxBOM
			if err := json.Unmarshal(res.Body, &bom); err != nil {
				t.Fatal(err)
			}

			if len(bom.Vulnerabilities) != 1 || bom.Vulnerabilities[0].Analysis.State != c.cycloDX {
				t.Errorf("CycloneDX vulnerabilities = %+v, want state %s", bom.Vulnerabilities, c.cycloDX)
			}
		})
	}
}
