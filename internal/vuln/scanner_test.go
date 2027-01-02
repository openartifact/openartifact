// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/pkg/logger"

	"github.com/openartifact/openartifact/internal/database/models"
)

func newTestScanner(t *testing.T) *OSVScanner {
	t.Helper()

	log, _ := logger.New("error", "json", "stderr")

	return NewOSVScanner(log)
}

// Test ecosystem mapping
func TestMapEcosystem(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"npm", "npm"},
		{"pypi", "PyPI"},
		{"go", "Go"},
		{"cargo", "crates.io"},
		{"rubygems", "RubyGems"},
		{"maven", "Maven"},
		{"nuget", "NuGet"},
		{"deb", "Debian"},
		{"rpm", "Red Hat"},
		{"helm", ""},
		{"swift", ""},
		{"unknown", ""},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := mapEcosystem(tt.input)
			if got != tt.expected {
				t.Errorf("mapEcosystem(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test CVSS score to severity conversion
func TestCvssScoreToSeverity(t *testing.T) {
	tests := []struct {
		score    float64
		expected string
	}{
		{9.5, "CRITICAL"},
		{9.0, "CRITICAL"},
		{7.5, "HIGH"},
		{7.0, "HIGH"},
		{5.0, "MEDIUM"},
		{4.0, "MEDIUM"},
		{2.0, "LOW"},
		{0.5, "LOW"},
		{0.0, "UNKNOWN"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%.1f", tt.score), func(t *testing.T) {
			got := cvssScoreToSeverity(tt.score)
			if got != tt.expected {
				t.Errorf("cvssScoreToSeverity(%.1f) = %q, want %q", tt.score, got, tt.expected)
			}
		})
	}
}

// Test scanner construction
func TestNewScanner_NotNil(t *testing.T) {
	s := newTestScanner(t)
	if s == nil {
		t.Fatal("expected non-nil scanner")
	}

	if s.osvBaseURL == "" {
		t.Error("expected non-empty OSV base URL")
	}
}

// Test OSV base URL is set correctly
func TestNewScanner_OSVBaseURL(t *testing.T) {
	s := newTestScanner(t)
	if s.osvBaseURL != "https://api.osv.dev/v1" {
		t.Errorf("expected OSV base URL to be https://api.osv.dev/v1, got %q", s.osvBaseURL)
	}
}

// Test HTTP client is initialized
func TestNewScanner_HTTPClient(t *testing.T) {
	s := newTestScanner(t)
	if s.httpClient == nil {
		t.Error("expected non-nil HTTP client")
	}
}

// Test CVSS score extraction
func TestExtractCVSSScore(t *testing.T) {
	tests := []struct {
		name     string
		vector   string
		expected float64
	}{
		{name: "critical", vector: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", expected: 9.8},
		{name: "3.0 critical", vector: "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:L", expected: 9.4},
		{name: "high", vector: "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:L/A:L", expected: 8.6},
		{name: "all low impact", vector: "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:L/A:L", expected: 7.3},
		{name: "scope changed", vector: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", expected: 10.0},
		{name: "medium", vector: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N", expected: 5.3},
		{name: "no impact", vector: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N", expected: 0},
		{name: "bare number", vector: "7.5", expected: 7.5},
		{name: "garbage", vector: "CVSS:3.1/AV:X", expected: 0},
		{name: "v4 not scored", vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", expected: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractCVSSScore(tt.vector)
			if got != tt.expected {
				t.Errorf("extractCVSSScore(%q) = %f, want %f", tt.vector, got, tt.expected)
			}
		})
	}
}

// Test ecosystem mapping case insensitivity
func TestMapEcosystem_CaseInsensitive(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"NPM", "npm"},
		{"PyPI", "PyPI"},
		{"GO", "Go"},
		{"Cargo", "crates.io"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := mapEcosystem(tt.input)
			if got != tt.expected {
				t.Errorf("mapEcosystem(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test severity boundary conditions
func TestCvssScoreToSeverity_Boundaries(t *testing.T) {
	tests := []struct {
		score    float64
		expected string
	}{
		{8.99, "HIGH"},
		{9.0, "CRITICAL"},
		{6.99, "MEDIUM"},
		{7.0, "HIGH"},
		{3.99, "LOW"},
		{4.0, "MEDIUM"},
		{0.09, "UNKNOWN"},
		{0.1, "LOW"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%.2f", tt.score), func(t *testing.T) {
			got := cvssScoreToSeverity(tt.score)
			if got != tt.expected {
				t.Errorf("cvssScoreToSeverity(%.2f) = %q, want %q", tt.score, got, tt.expected)
			}
		})
	}
}

func TestParseSeverityFromOSV_Moderate(t *testing.T) {
	sev, _ := parseSeverityFromOSV(nil, "MODERATE")
	if sev != "MEDIUM" {
		t.Fatalf("MODERATE = %q, want MEDIUM", sev)
	}
}

func TestValidPackageToken(t *testing.T) {
	for _, ok := range []string{"@babel/core", "1.2.3-rc.1+build", "github.com/a/b", "v1.0.0+incompatible", "g:a"} {
		if !validPackageToken(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}

	for _, bad := range []string{"", "x\ny", "a</version>", `a"b`, "a b", "a=b"} {
		if validPackageToken(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

// SupportsEcosystem must agree with what trivy and grype refuse when they run,
// or a request is refused that would have worked, or stored as a failed scan.
func TestSupportsEcosystem(t *testing.T) {
	for _, format := range repotype.Names() {
		t.Run("agrees with the scanners/"+format, func(t *testing.T) {
			pkg := Package{Name: "a/b", Version: "1.0.0", Ecosystem: strings.ToUpper(format), Distro: "debian-12"}

			_, err := buildPURL(pkg)
			if got, want := SupportsEcosystem("grype", pkg.Ecosystem), !errors.Is(err, errUnsupportedEcosystem); got != want {
				t.Errorf("grype = %v, want %v", got, want)
			}

			if NeedsDistro(format) {
				_, err = buildTrivySBOM(pkg)
			} else {
				err = (&TrivyScanner{}).writeManifest(t.TempDir(), pkg.Name, pkg.Version, pkg.Ecosystem)
			}

			if got, want := SupportsEcosystem("trivy", pkg.Ecosystem), !errors.Is(err, errUnsupportedEcosystem); got != want {
				t.Errorf("trivy = %v, want %v", got, want)
			}
		})
	}

	for _, tt := range []struct {
		name, ecosystem string
		want            bool
	}{
		{"npm", "npm", true},
		{"upper case", "CRAN", true},
		{"distribution scoped", "deb", true},
		{"helm", "helm", false},
		{"swift", "swift", false},
		{"conda", "conda", false},
		{"not a format", "nope", false},
		{"empty", "", false},
	} {
		t.Run("osv/"+tt.name, func(t *testing.T) {
			if got := SupportsEcosystem("osv", tt.ecosystem); got != tt.want {
				t.Errorf("osv supports %q = %v, want %v", tt.ecosystem, got, tt.want)
			}
		})
	}
}

func TestScannerOutputMaliciousPackageIsCritical(t *testing.T) {
	t.Parallel()

	related := make([]string, 0, maxAliases+1)
	for _, id := range manyAliases(maxAliases, "MAL-2025-1") {
		related = append(related, `{"id":"`+id+`"}`)
	}

	for name, parse := range map[string]func() ([]models.Vulnerability, error){
		"grype": func() ([]models.Vulnerability, error) {
			return (&GrypeScanner{}).parseGrypeOutput([]byte(`{"matches":[{"vulnerability":{"id":"MAL-2025-1","severity":"Unknown"}}]}`))
		},
		"grype, alias past the stored ones": func() ([]models.Vulnerability, error) {
			return (&GrypeScanner{}).parseGrypeOutput([]byte(`{"matches":[{"vulnerability":{"id":"GHSA-a","severity":"Unknown"},
				"relatedVulnerabilities":[` + strings.Join(related, ",") + `]}]}`))
		},
		"trivy": func() ([]models.Vulnerability, error) {
			return (&TrivyScanner{}).parseTrivyOutput([]byte(`{"Results":[{"Vulnerabilities":[{"VulnerabilityID":"MAL-2025-1"}]}]}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			vulns, err := parse()
			if err != nil || len(vulns) != 1 || vulns[0].Severity != "CRITICAL" {
				t.Errorf("findings = %+v, %v, want one CRITICAL", vulns, err)
			}
		})
	}
}

// Imports hand over alias lists of any length, so the rule must not collect them.
func TestRateMaliciousDoesNotAllocate(t *testing.T) {
	aliases := manyAliases(10_000, "MAL-2025-1")

	if n := testing.AllocsPerRun(10, func() {
		v := models.Vulnerability{ID: "GHSA-a"}
		rateMalicious(&v, aliases)
	}); n != 0 {
		t.Errorf("allocations = %v, want 0", n)
	}
}

func TestConvertOSVUsesDetailsForMissingSummary(t *testing.T) {
	for _, tc := range []struct{ summary, details, want string }{
		{"Existing title", "Longer detail", "Existing title"},
		{"", "Affected package description.\nFurther detail.", "Affected package description. Further detail."},
		{"", "", ""},
	} {
		got := convertOSV(osvVulnerability{ID: "DEBIAN-CVE-test", Summary: tc.summary, Details: tc.details}, "Debian:12", "example", "1.0")
		if got.Summary != tc.want {
			t.Errorf("summary = %q, want %q", got.Summary, tc.want)
		}
	}
}
