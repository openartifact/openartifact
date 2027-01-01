// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/telemetry"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Package is what a scan looks up: one package of one ecosystem.
type Package struct {
	Name      string
	Version   string
	Ecosystem string
	// Distro is the distribution release a deb or rpm package belongs to, as
	// "<id>-<version>" ("debian-12", "ubuntu-22.04", "rhel-9"); empty when it is
	// unknown or the ecosystem has no distributions. Only grype and trivy read it.
	Distro string
	// Release and Epoch complete an rpm's Version when the repository stores
	// them separately; zero values add nothing. Only grype and trivy read them.
	Release string
	Epoch   int
	// Source is the source (origin) package an apk or deb package was built
	// from, which Alpine and Debian advisories name; empty means Name. Distro of
	// an apk package is "alpine-<release>".
	Source string
	// SourceVersion is the version of Source when it is not Version, as for a
	// deb whose source package is versioned on its own.
	SourceVersion string
	// File is the blob of the stored package file, which a scan of its
	// configuration reads (ConfigScanned). The server sets it, never a client.
	File string
}

// sourcePackage returns the name and version distribution advisories are
// written against: those of the source package, which its binary packages share
// (libssl3 of openssl).
func (p Package) sourcePackage() (string, string) {
	return cmp.Or(p.Source, p.Name), cmp.Or(p.SourceVersion, p.Version)
}

// setSource records the source package of p. An empty name means p's own, an
// empty version p's own; what does not differ from p is left empty, so equal
// packages compare equal.
func (p *Package) setSource(name, version string) {
	if name != p.Name {
		p.Source = name
	}

	if version != p.Version {
		p.SourceVersion = version
	}
}

// WithDebSource returns p with the source package of a deb's Source control
// field: "openssl", or "lvm2 (2.03.16-2)" when it has a version of its own. An
// empty field means the package is its own source.
func (p Package) WithDebSource(field string) Package {
	name, version, _ := strings.Cut(field, "(")
	p.setSource(strings.TrimSpace(name), strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(version), ")")))

	return p
}

// ScannerBackend is the interface for vulnerability scanning backends.
type ScannerBackend interface {
	Scan(ctx context.Context, pkg Package) ([]models.Vulnerability, error)
	Name() string
}

// OSVScanner queries the OSV API for vulnerabilities.
type OSVScanner struct {
	log        *logger.Logger
	httpClient *http.Client
	osvBaseURL string
	// mirror, when set, answers the ecosystems it holds from the local OSV
	// mirror; the online API serves the others and any mirror failure.
	mirror *Mirror
}

// WithMirror makes the scanner match against the local OSV mirror whenever it
// is populated for the package's ecosystem, keeping the online API as the
// fallback.
func (s *OSVScanner) WithMirror(m *Mirror) *OSVScanner {
	s.mirror = m

	return s
}

// scanMirror matches pkg against the local mirror. ok is false when the mirror
// is not configured, holds no completed import of the ecosystem or failed: the
// caller then queries the online API.
func (s *OSVScanner) scanMirror(ctx context.Context, osvEcosystem string, pkg Package) ([]models.Vulnerability, bool) {
	if s.mirror == nil {
		return nil, false
	}

	ready, err := s.mirror.Ready(ctx, osvEcosystem)
	if err != nil {
		s.log.Warnw("osv mirror unavailable, using the online API", "error", err)

		return nil, false
	}

	if !ready {
		return nil, false
	}

	res, err := s.mirror.Match(ctx, osvEcosystem, []NameVersion{{Name: pkg.Name, Version: pkg.Version}})
	if err != nil {
		s.log.Warnw("osv mirror lookup failed, using the online API", "error", err)

		return nil, false
	}

	return res[0], true
}

// NewOSVScanner creates a new OSV vulnerability scanner.
func NewOSVScanner(log *logger.Logger) *OSVScanner {
	return &OSVScanner{
		log: log,
		httpClient: telemetry.WrapClient(&http.Client{
			Timeout: 30 * time.Second,
		}),
		osvBaseURL: "https://api.osv.dev/v1",
	}
}

func (s *OSVScanner) Name() string { return "osv" }

// osvQueryRequest is the request format for OSV API.
type osvQueryRequest struct {
	Version string `json:"version"`
	Package struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
	// PageToken continues a query the previous response did not finish.
	PageToken string `json:"page_token,omitempty"`
}

// osvQueryResponse is the response format from OSV API.
type osvQueryResponse struct {
	Vulns []osvVulnerability `json:"vulns"`
	// NextPageToken is set while the answer has more pages.
	NextPageToken string `json:"next_page_token"`
}

// maxOSVPages bounds the pages one scan follows. OSV answers a query in pages
// of up to a few hundred findings, so a package that needs more than this is
// not a real package; the scan fails instead of returning a partial answer.
const maxOSVPages = 10

// maxOSVResponseBytes bounds one page of the OSV API answer.
const maxOSVResponseBytes = 8 << 20

// osvAffected is one affected entry of an OSV advisory.
type osvAffected struct {
	Package struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
	Ranges   json.RawMessage `json:"ranges"`
	Versions []string        `json:"versions"`
}

// osvVulnerability represents a vulnerability from OSV API.
type osvVulnerability struct {
	ID      string   `json:"id"`
	Aliases []string `json:"aliases"`
	// Upstream names the vulnerabilities a distribution record was made from.
	Upstream []string `json:"upstream"`
	Summary  string   `json:"summary"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected   []osvAffected `json:"affected"`
	References []struct {
		URL string `json:"url"`
	} `json:"references"`
	Published        string `json:"published"`
	DatabaseSpecific struct {
		Severity string   `json:"severity"`
		CWEIDs   []string `json:"cwe_ids"`
	} `json:"database_specific"`
}

// convertOSV converts an OSV advisory that affects the package version to a
// finding.
func convertOSV(osvVuln osvVulnerability, osvEcosystem, name, version string) models.Vulnerability {
	return convertNormalizedOSV(osvVuln, osvEcosystem, osv.NormalizeName(osvEcosystem, name), version)
}

// convertNormalizedOSV is convertOSV for a name already normalized.
func convertNormalizedOSV(osvVuln osvVulnerability, osvEcosystem, nameNorm, version string) models.Vulnerability {
	aliases := osv.Aliases(osvVuln.ID, osvVuln.Aliases, osvVuln.Upstream)
	vuln := models.Vulnerability{
		ID:          osvVuln.ID,
		Aliases:     cleanAliases(osvVuln.ID, aliases),
		Summary:     osvVuln.Summary,
		PublishedAt: osvVuln.Published,
		References:  extractReferencesFromOSV(osvVuln.References),
		CWEs:        osvVuln.DatabaseSpecific.CWEIDs,
	}

	vuln.Severity, vuln.CVSS = parseSeverityFromOSV(osvVuln.Severity, osvVuln.DatabaseSpecific.Severity)
	rateMalicious(&vuln, aliases)

	vuln.FixedIn = extractFixedVersionFromOSV(osvVuln.Affected, osvEcosystem, nameNorm, version)

	return vuln
}

// Scan queries OSV API for vulnerabilities in a package.
func (s *OSVScanner) Scan(ctx context.Context, pkg Package) ([]models.Vulnerability, error) {
	packageName, version := pkg.Name, pkg.Version

	// Map ecosystem to OSV format
	osvEcosystem := mapEcosystem(pkg.Ecosystem)
	if osvEcosystem == "" {
		return nil, newScanError(s.Name(), FailureUnsupported, fmt.Errorf("%w: %q", errUnsupportedEcosystem, pkg.Ecosystem))
	}

	// Alpine publishes its advisories by release and source package, Debian by
	// source package.
	switch strings.ToLower(pkg.Ecosystem) {
	case ecosystemAPK:
		if refusal := apkScanRefusal(s.Name(), pkg); refusal != nil {
			return nil, refusal
		}

		osvEcosystem = AlpineEcosystem(pkg.Distro)
		packageName, version = pkg.sourcePackage()
	case ecosystemDeb:
		packageName, version = pkg.sourcePackage()
	}

	pkg.Name, pkg.Version = packageName, version

	if vulns, ok := s.scanMirror(ctx, osvEcosystem, pkg); ok {
		return vulns, nil
	}

	req := osvQueryRequest{
		Version: version,
	}
	req.Package.Name = packageName
	req.Package.Ecosystem = osvEcosystem

	// OSV answers a query in pages; every page but the last carries the token
	// that fetches the next. Findings after the first page are not optional.
	var vulns []models.Vulnerability

	for page := 0; ; page++ {
		if page == maxOSVPages {
			return nil, newScanError(s.Name(), FailureUpstream, fmt.Errorf( //nolint:err113 // dynamic error with runtime context
				"OSV API still has more results for %s %s@%s after %d pages", osvEcosystem, packageName, version, maxOSVPages))
		}

		osvResp, err := s.queryPage(ctx, &req)
		if err != nil {
			return nil, err
		}

		for _, osvVuln := range osvResp.Vulns {
			vulns = append(vulns, convertOSV(osvVuln, osvEcosystem, packageName, version))
		}

		if osvResp.NextPageToken == "" {
			return vulns, nil
		}

		req.PageToken = osvResp.NextPageToken
	}
}

// queryPage posts one /query request and decodes the page it answers with.
func (s *OSVScanner) queryPage(ctx context.Context, req *osvQueryRequest) (*osvQueryResponse, *ScanError) {
	reqBody, err := json.Marshal(req)
	if err != nil {
		return nil, newScanError(s.Name(), FailureInternal, fmt.Errorf("failed to marshal OSV request: %w", err))
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.osvBaseURL+"/query", bytes.NewReader(reqBody))
	if err != nil {
		return nil, newScanError(s.Name(), FailureInternal, fmt.Errorf("failed to create OSV request: %w", err))
	}

	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(httpReq)
	if err != nil {
		return nil, s.requestFailure(ctx, fmt.Errorf("OSV API request failed: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOSVResponseBytes))
	if err != nil {
		return nil, s.requestFailure(ctx, fmt.Errorf("failed to read OSV response: %w", err))
	}

	if resp.StatusCode != http.StatusOK {
		return nil, newScanError(s.Name(), FailureUpstream, fmt.Errorf( //nolint:err113 // dynamic error with runtime context
			"OSV API returned status %d for %s %s@%s", resp.StatusCode, req.Package.Ecosystem, req.Package.Name, req.Version))
	}

	var osvResp osvQueryResponse
	if err := json.Unmarshal(body, &osvResp); err != nil {
		return nil, newScanError(s.Name(), FailureInvalidOutput, fmt.Errorf("failed to parse OSV response: %w", err))
	}

	return &osvResp, nil
}

// requestFailure classifies a transport error: an expired scan context is a
// timeout or cancellation, any other failure means OSV was unreachable.
func (s *OSVScanner) requestFailure(ctx context.Context, err error) *ScanError {
	if ctx.Err() != nil {
		return ctxFailure(s.Name(), ctx.Err())
	}

	return newScanError(s.Name(), FailureUpstream, err)
}

// TrivyScanner scans vulnerabilities using the Trivy CLI.
type TrivyScanner struct {
	log  *logger.Logger
	tool *cliTool
	// blobs reads the chart of a configuration scan.
	blobs BlobReader
}

func (s *TrivyScanner) Name() string { return "trivy" }

// trivyOutput represents the JSON output from trivy fs.
type trivyOutput struct {
	Results []trivyResult `json:"Results"`
}

type trivyResult struct {
	Vulnerabilities []trivyVulnerability `json:"Vulnerabilities"`
}

type trivyVulnerability struct {
	VulnerabilityID string               `json:"VulnerabilityID"`
	Title           string               `json:"Title"`
	Severity        string               `json:"Severity"`
	CVSS            map[string]trivyCVSS `json:"CVSS"`
	FixedVersion    string               `json:"FixedVersion"`
	References      []string             `json:"References"`
	PublishedDate   string               `json:"PublishedDate"`
	CweIDs          []string             `json:"CweIDs"`
}

type trivyCVSS struct {
	V3Score float64 `json:"V3Score"`
}

// Scan runs trivy on a temporary manifest file.
func (s *TrivyScanner) Scan(ctx context.Context, pkg Package) ([]models.Vulnerability, error) {
	packageName, version, ecosystem := pkg.Name, pkg.Version, pkg.Ecosystem

	// Create temp directory with a manifest file
	tmpDir, err := os.MkdirTemp("", "trivy-scan-*")
	if err != nil {
		return nil, newScanError(s.Name(), FailureInternal, fmt.Errorf("failed to create temp dir: %w", err))
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if !validPackageToken(packageName) || !validPackageToken(version) || (pkg.Release != "" && !validPackageToken(pkg.Release)) {
		return nil, newScanError(s.Name(), FailureInternal, errInvalidPackage)
	}

	if ConfigScanned(ecosystem) {
		return s.scanChart(ctx, pkg, tmpDir)
	}

	if strings.EqualFold(ecosystem, ecosystemAPK) {
		if refusal := apkScanRefusal(s.Name(), pkg); refusal != nil {
			return nil, refusal
		}
	}

	// A deb, rpm or apk is read from a CycloneDX SBOM with the operating system in
	// it (`trivy sbom`); every other ecosystem from a generated lockfile.
	sbom := NeedsDistro(ecosystem)

	if sbom {
		err = s.writeSBOM(tmpDir, pkg)
	} else {
		err = s.writeManifest(tmpDir, packageName, version, ecosystem)
	}

	if err != nil {
		if errors.Is(err, errDistroRequired) {
			err = fmt.Errorf("%w: %q", errUnsupportedEcosystem, ecosystem)
		}

		if errors.Is(err, errUnsupportedEcosystem) {
			return nil, newScanError(s.Name(), FailureUnsupported, err)
		}

		return nil, newScanError(s.Name(), FailureInternal, err)
	}

	bin, pre := s.tool.preflight()
	if pre != nil {
		return nil, pre
	}

	// The database is managed by the registry (Registry.Start), never fetched
	// by a scan: a download inside the scan deadline would time out on a cold
	// cache and needs a writable cache on every run.
	target := []string{"fs", tmpDir}
	if sbom {
		target = []string{"sbom", filepath.Join(tmpDir, trivySBOMFile)}
	}

	args := append([]string{target[0],
		"--scanners", "vuln", "--format", "json", "--quiet", "--offline-scan",
		"--skip-version-check", "--skip-db-update", "--skip-java-db-update",
		"--cache-dir=" + s.tool.cacheDir}, target[1:]...)

	stdout, stderr, err := runScanner(ctx, nil, bin, args...)
	if err != nil {
		// stderr is server-side detail only; it is logged, never returned.
		s.log.Warnw("trivy scan failed",
			"error", err,
			"stderr", stderr,
			"package", packageName,
			"version", version,
			"ecosystem", ecosystem,
		)

		return nil, runFailure(ctx, s.Name(), err, stderr)
	}

	return s.parseTrivyOutput(stdout)
}

// trivySBOMFile is the SBOM written for a deb or rpm.
const trivySBOMFile = "scan.cdx.json"

func (s *TrivyScanner) writeSBOM(dir string, pkg Package) error {
	data, err := buildTrivySBOM(pkg)
	if err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(dir, trivySBOMFile), data, 0600)
}

func (s *TrivyScanner) writeManifest(dir, packageName, version, ecosystem string) error {
	if h, ok := hooks.Lookup(strings.ToLower(ecosystem)); ok && h.TrivyManifest != nil {
		return h.TrivyManifest(dir, packageName, version)
	}

	return fmt.Errorf("%w: %s", errUnsupportedEcosystem, ecosystem)
}

func (s *TrivyScanner) parseTrivyOutput(data []byte) ([]models.Vulnerability, error) {
	var output trivyOutput
	if err := json.Unmarshal(data, &output); err != nil {
		return nil, newScanError(s.Name(), FailureInvalidOutput, fmt.Errorf("failed to parse trivy output: %w", err))
	}

	var vulns []models.Vulnerability

	seen := make(map[string]bool)

	for _, result := range output.Results {
		for _, tv := range result.Vulnerabilities {
			if seen[tv.VulnerabilityID] {
				continue
			}

			seen[tv.VulnerabilityID] = true

			vuln := models.Vulnerability{
				ID:          tv.VulnerabilityID,
				Summary:     tv.Title,
				FixedIn:     tv.FixedVersion,
				PublishedAt: tv.PublishedDate,
				References:  tv.References,
				CWEs:        tv.CweIDs,
			}

			// The report holds one score per source (nvd, ghsa, redhat, ...) in a
			// map: take the highest, so the stored score does not depend on the
			// order the map happens to be iterated.
			var cvssScore float64

			for _, cvss := range tv.CVSS {
				cvssScore = max(cvssScore, cvss.V3Score)
			}

			vuln.CVSS = cvssScore

			// Map trivy severity to our format
			vuln.Severity = mapScannerSeverity(tv.Severity, cvssScore)
			rateMalicious(&vuln, nil)

			vulns = append(vulns, vuln)
		}
	}

	if vulns == nil {
		vulns = []models.Vulnerability{}
	}

	return vulns, nil
}

// mapScannerSeverity maps the severity a scanner (Trivy, Grype) reports to the
// OpenArtifact severity format; an unrecognised one is derived from the CVSS score.
func mapScannerSeverity(severity string, cvssScore float64) string {
	sev := strings.ToUpper(severity)
	switch sev {
	case "CRITICAL":
		return "CRITICAL"
	case "HIGH":
		return "HIGH"
	case "MEDIUM":
		return "MEDIUM"
	case "LOW":
		return "LOW"
	default:
		if cvssScore > 0 {
			return cvssScoreToSeverity(cvssScore)
		}

		return "UNKNOWN"
	}
}

// GrypeScanner scans vulnerabilities using the Grype CLI.
type GrypeScanner struct {
	log  *logger.Logger
	tool *cliTool
}

func (s *GrypeScanner) Name() string { return "grype" }

// grypeOutput represents the JSON output from grype.
type grypeOutput struct {
	Matches []grypeMatch `json:"matches"`
}

type grypeMatch struct {
	Vulnerability grypeVulnerability `json:"vulnerability"`
	// RelatedVulnerabilities are the same vulnerability under other ids (a GHSA
	// match lists its CVE).
	RelatedVulnerabilities []grypeRelated `json:"relatedVulnerabilities"`
	Artifact               grypeArtifact  `json:"artifact"`
}

type grypeRelated struct {
	ID string `json:"id"`
}

type grypeVulnerability struct {
	ID          string      `json:"id"`
	Description string      `json:"description"`
	Severity    string      `json:"severity"`
	CVSS        []grypeCVSS `json:"cvss"`
	Fix         grypeFix    `json:"fix"`
}

type grypeCVSS struct {
	Metrics grypeCVSSMetrics `json:"metrics"`
}

type grypeCVSSMetrics struct {
	BaseScore float64 `json:"baseScore"`
}

type grypeFix struct {
	Versions []string `json:"versions"`
	State    string   `json:"state"`
}

type grypeArtifact struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Type    string `json:"type"`
}

// Scan runs grype on the given package.
func (s *GrypeScanner) Scan(ctx context.Context, pkg Package) ([]models.Vulnerability, error) {
	packageName, version, ecosystem := pkg.Name, pkg.Version, pkg.Ecosystem

	if !validPackageToken(packageName) || !validPackageToken(version) || (pkg.Release != "" && !validPackageToken(pkg.Release)) {
		return nil, newScanError(s.Name(), FailureInternal, errInvalidPackage)
	}

	if strings.EqualFold(ecosystem, ecosystemAPK) {
		if refusal := apkScanRefusal(s.Name(), pkg); refusal != nil {
			return nil, refusal
		}
	}

	// grype takes the package as a Package URL (pkg:pypi/django@3.0). A deb or
	// rpm only means something inside a distribution release (the distro
	// qualifier): without one grype reports no match at all, which would read
	// as a clean package, so such a package is refused instead.
	pkgRef, err := buildPURL(pkg)
	if err != nil {
		if errors.Is(err, errUnsupportedEcosystem) || errors.Is(err, errDistroRequired) {
			return nil, newScanError(s.Name(), FailureUnsupported, fmt.Errorf("%w: %q", err, ecosystem))
		}

		return nil, newScanError(s.Name(), FailureInternal, err)
	}

	bin, pre := s.tool.preflight()
	if pre != nil {
		return nil, pre
	}

	// The database is managed by the registry (Registry.Start), never fetched by a scan.
	env := append(s.tool.env(), "GRYPE_DB_AUTO_UPDATE=false")

	// Without --quiet grype writes its warnings and errors to stderr (stdout
	// stays pure JSON), which is captured with a cap and logged on failure.
	stdout, stderr, err := runScanner(ctx, env, bin, pkgRef, "-o", "json")
	if err != nil {
		// stderr is server-side detail only; it is logged, never returned.
		s.log.Warnw("grype scan failed",
			"error", err,
			"stderr", stderr,
			"package", packageName,
			"version", version,
			"ecosystem", ecosystem,
		)

		return nil, runFailure(ctx, s.Name(), err, stderr)
	}

	return s.parseGrypeOutput(stdout)
}

func (s *GrypeScanner) parseGrypeOutput(data []byte) ([]models.Vulnerability, error) {
	var output grypeOutput
	if err := json.Unmarshal(data, &output); err != nil {
		return nil, newScanError(s.Name(), FailureInvalidOutput, fmt.Errorf("failed to parse grype output: %w", err))
	}

	var vulns []models.Vulnerability

	seen := make(map[string]bool)

	for _, match := range output.Matches {
		if seen[match.Vulnerability.ID] {
			continue
		}

		seen[match.Vulnerability.ID] = true

		related := make([]string, len(match.RelatedVulnerabilities))
		for i, r := range match.RelatedVulnerabilities {
			related[i] = r.ID
		}

		vuln := models.Vulnerability{
			ID:      match.Vulnerability.ID,
			Aliases: cleanAliases(match.Vulnerability.ID, related),
			Summary: match.Vulnerability.Description,
		}

		// Extract CVSS score
		var cvssScore float64

		for _, cvss := range match.Vulnerability.CVSS {
			if cvss.Metrics.BaseScore > 0 {
				cvssScore = cvss.Metrics.BaseScore
				break
			}
		}

		vuln.CVSS = cvssScore

		// Map severity
		vuln.Severity = mapScannerSeverity(match.Vulnerability.Severity, cvssScore)
		rateMalicious(&vuln, related)

		// Extract fixed version
		if len(match.Vulnerability.Fix.Versions) > 0 {
			vuln.FixedIn = match.Vulnerability.Fix.Versions[0]
		}

		// References are not directly in grype output at top level,
		// but we can leave them empty

		vulns = append(vulns, vuln)
	}

	if vulns == nil {
		vulns = []models.Vulnerability{}
	}

	return vulns, nil
}

// mapEcosystem maps internal ecosystem names to OSV ecosystem names.
func mapEcosystem(ecosystem string) string {
	s, _ := repotype.Lookup(strings.ToLower(ecosystem))

	return s.OSVEcosystem
}

// rateMalicious makes the report of a malicious package critical. OSV publishes
// these as MAL- advisories without a severity, which would leave the most
// urgent finding out of every count and filter. aliases is the list as the
// source gave it, before cleanAliases cuts it: any length, so one linear pass.
func rateMalicious(v *models.Vulnerability, aliases []string) {
	malicious := func(id string) bool { return strings.HasPrefix(strings.TrimSpace(id), "MAL-") }
	if malicious(v.ID) || slices.ContainsFunc(aliases, malicious) {
		// The score parseSeverityFromOSV gives a critical record without one.
		v.Severity, v.CVSS = "CRITICAL", max(v.CVSS, 9.0)
	}
}

// parseSeverityFromOSV extracts severity level and CVSS score from OSV response.
func parseSeverityFromOSV(severities []struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}, dbSeverity string) (string, float64) {
	// Try to get severity from database_specific first
	if dbSeverity != "" {
		severity := strings.ToUpper(dbSeverity)
		switch severity {
		case "CRITICAL":
			return "CRITICAL", 9.0
		case "HIGH":
			return "HIGH", 7.0
		case "MEDIUM", "MODERATE":
			return "MEDIUM", 5.0
		case "LOW":
			return "LOW", 2.0
		}
	}

	// Score from the CVSS entries: v3 first, then v4 and v2 when the record has
	// no v3 entry or none of them can be scored.
	for _, typ := range []string{"CVSS_V3", "CVSS_V4", "CVSS_V2"} {
		for _, sev := range severities {
			if sev.Type != typ {
				continue
			}

			if cvssScore := osvSeverityScore(typ, sev.Score); cvssScore > 0 {
				return cvssScoreToSeverity(cvssScore), cvssScore
			}
		}
	}

	// Default to UNKNOWN
	return "UNKNOWN", 0.0
}

// osvSeverityScore returns the base score of one OSV severity entry, 0 when it
// cannot be scored. A v3 vector like "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
// and a v2 vector like "AV:N/AC:L/Au:N/C:P/I:P/A:P" are computed; a bare number
// is taken as is. A v4 vector is not computed (its score needs the FIRST
// MacroVector tables), so only a v4 entry holding a number counts.
func osvSeverityScore(typ, score string) float64 {
	if typ == "CVSS_V2" {
		if s, ok := cvss2BaseScore(score); ok {
			return s
		}
	}

	return extractCVSSScore(score)
}

// extractCVSSScore returns the CVSS v3 base score for a vector string or a
// bare numeric score. It returns 0 when the input cannot be scored.
func extractCVSSScore(cvssVector string) float64 {
	if score, ok := cvss3BaseScore(cvssVector); ok {
		return score
	}

	if score, err := strconv.ParseFloat(strings.TrimSpace(cvssVector), 64); err == nil && score >= 0 && score <= 10 {
		return score
	}

	return 0
}

// cvssScoreToSeverity converts CVSS score to severity level.
func cvssScoreToSeverity(score float64) string {
	switch {
	case score >= 9.0:
		return "CRITICAL"
	case score >= 7.0:
		return "HIGH"
	case score >= 4.0:
		return "MEDIUM"
	case score >= 0.1:
		return "LOW"
	default:
		return "UNKNOWN"
	}
}

// extractReferencesFromOSV extracts URLs from OSV references.
func extractReferencesFromOSV(refs []struct {
	URL string `json:"url"`
}) []string {
	var urls []string

	for _, ref := range refs {
		if ref.URL != "" {
			urls = append(urls, ref.URL)
		}
	}

	return urls
}

// extractFixedVersionFromOSV returns the lowest fixed version above the queried
// version among the entries that name the queried package.
func extractFixedVersionFromOSV(affected []osvAffected, ecosystem, nameNorm, version string) string {
	entries := make([]models.OSVAffected, 0, len(affected))

	for _, a := range affected {
		entries = append(entries, models.OSVAffected{
			Ecosystem: a.Package.Ecosystem,
			Name:      a.Package.Name,
			Ranges:    a.Ranges,
			Versions:  a.Versions,
		})
	}

	return osv.FixedVersion(entries, ecosystem, nameNorm, version)
}

var errInvalidPackage = errors.New("package name or version contains unsupported characters")

// validPackageToken reports whether a package name or version only uses
// characters that are inert in every manifest format written by
// writeManifest (no quotes, angle brackets, whitespace or control chars).
func validPackageToken(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}

	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("._-+~@/:!", r):
		default:
			return false
		}
	}

	return true
}

// maxAliases caps the aliases kept per finding; real advisories list a few.
const maxAliases = 16

// cleanAliases returns the aliases other than the finding's own id, trimmed,
// without duplicates and in the scanner's order; nil when there are none.
func cleanAliases(id string, aliases []string) []string {
	var out []string

	for _, a := range aliases {
		a = strings.TrimSpace(a)
		if a == "" || a == id || slices.Contains(out, a) {
			continue
		}

		if out = append(out, a); len(out) == maxAliases {
			break
		}
	}

	return out
}
