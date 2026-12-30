// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
)

// The formats of an externally produced scan result.
const (
	// ExternalSARIF is SARIF 2.1.0 (trivy, grype, clair-action and Konflux's
	// scanners can write it).
	ExternalSARIF = "sarif"
	// ExternalOSVScanner is the JSON output of osv-scanner.
	ExternalOSVScanner = "osv-scanner"
	// ExternalOA is OpenArtifact's own minimal schema: {"vulnerabilities":[...]}
	// with the findings as the API returns them.
	ExternalOA = "oa"
)

const (
	// MaxExternalFindings bounds the findings of one imported scan.
	MaxExternalFindings = 50_000

	maxExternalText = 2048
	// maxMatchedVersion bounds the package version matched against advisories.
	maxMatchedVersion = 4096
	maxSARIFRuns      = 16

	// maxExternalValues bounds the arrays, objects and elements of a scan
	// result, and so what decoding it can allocate.
	maxExternalValues = 4_000_000
	// The parts of a SARIF entry read beyond its first ones are ignored.
	maxSARIFLocations = 16
)

// ErrExternalInvalid is returned for a scan result that cannot be read in the
// format it was declared in.
var ErrExternalInvalid = errors.New("scan result is not valid")

// ExternalFormats lists the accepted formats.
func ExternalFormats() []string { return []string{ExternalSARIF, ExternalOSVScanner, ExternalOA} }

// ParseExternal reads the findings of a scan result produced by another tool.
// A document that is not in the declared format is refused rather than read as
// a scan without findings: a clean scan has its (empty) list of findings.
// Every text is bounded and severities are normalized to CRITICAL, HIGH,
// MEDIUM, LOW or UNKNOWN, so what is stored never depends on the producer.
func ParseExternal(format string, data []byte) ([]models.Vulnerability, error) {
	var (
		vulns []models.Vulnerability
		err   error
	)

	if jsonValues(data) > maxExternalValues {
		return nil, fmt.Errorf("%w: more than %d JSON values", ErrExternalInvalid, maxExternalValues)
	}

	switch format {
	case ExternalSARIF:
		vulns, err = parseSARIF(data)
	case ExternalOSVScanner:
		vulns, err = parseOSVScanner(data)
	case ExternalOA:
		vulns, err = parseOA(data)
	default:
		return nil, fmt.Errorf("%w: unknown format %q", ErrExternalInvalid, format)
	}

	if err != nil {
		return nil, err
	}

	if len(vulns) > MaxExternalFindings {
		return nil, fmt.Errorf("%w: more than %d findings", ErrExternalInvalid, MaxExternalFindings)
	}

	out := make([]models.Vulnerability, 0, len(vulns))

	for i, v := range vulns {
		if v = normalizeFinding(v); v.ID == "" {
			return nil, fmt.Errorf("%w: finding %d has no id", ErrExternalInvalid, i+1)
		}

		out = append(out, v)
	}

	return out, nil
}

// normalizeFinding bounds the texts of a finding and fixes its severity.
func normalizeFinding(v models.Vulnerability) models.Vulnerability {
	v.ID = clip(strings.TrimSpace(v.ID), 256)
	v.Summary = clip(v.Summary, maxExternalText)
	v.FixedIn = clip(v.FixedIn, 256)
	v.Package = clip(v.Package, 512)
	v.PublishedAt = clip(v.PublishedAt, 64)

	v.Severity = strings.ToUpper(strings.TrimSpace(v.Severity))
	switch v.Severity {
	case "CRITICAL", "HIGH", "MEDIUM", "LOW":
	case "MODERATE":
		v.Severity = "MEDIUM"
	default:
		v.Severity = "UNKNOWN"
	}

	if v.CVSS < 0 || v.CVSS > 10 || v.CVSS != v.CVSS {
		v.CVSS = 0
	}

	rateMalicious(&v, v.Aliases)

	v.References = clipList(v.References, 32, 1024)
	v.Aliases = clipList(cleanAliases(v.ID, v.Aliases), maxAliases, 256)
	v.CWEs = clipList(v.CWEs, 32, 64)

	return v
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return strings.ToValidUTF8(s[:n], "")
}

func clipList(in []string, maxLen, maxItem int) []string {
	if len(in) > maxLen {
		in = in[:maxLen]
	}

	out := make([]string, len(in))
	for i, s := range in {
		out[i] = clip(s, maxItem)
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// errNoArray refuses a document without the array key of its format. A key that
// is missing or null decodes to a nil slice, an empty array does not.
func errNoArray(key, format string) error {
	return fmt.Errorf("%w: no %q array, so this is not a %s result", ErrExternalInvalid, key, format)
}

func parseOA(data []byte) ([]models.Vulnerability, error) {
	var doc struct {
		Vulnerabilities capped[models.Vulnerability] `json:"vulnerabilities"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalInvalid, err)
	}

	if doc.Vulnerabilities == nil {
		return nil, errNoArray("vulnerabilities", ExternalOA)
	}

	return doc.Vulnerabilities, nil
}

func parseOSVScanner(data []byte) ([]models.Vulnerability, error) {
	var doc struct {
		Results capped[struct {
			Packages capped[struct {
				Package *struct {
					Name      string `json:"name"`
					Version   string `json:"version"`
					Ecosystem string `json:"ecosystem"`
				} `json:"package"`
				Vulnerabilities capped[osvVulnerability] `json:"vulnerabilities"`
			}] `json:"packages"`
		}] `json:"results"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalInvalid, err)
	}

	if doc.Results == nil {
		return nil, errNoArray("results", ExternalOSVScanner)
	}

	var out []models.Vulnerability

	for _, res := range doc.Results {
		// Trivy's own JSON has a list named Results too, of another shape.
		if res.Packages == nil {
			return nil, errNoArray("packages", ExternalOSVScanner)
		}

		for _, p := range res.Packages {
			if p.Package == nil {
				return nil, fmt.Errorf("%w: a package entry without %q, so this is not a %s result",
					ErrExternalInvalid, "package", ExternalOSVScanner)
			}

			// Every finding of the package is matched against these whole:
			// normalize and bound what is returned once.
			ecosystem, version := p.Package.Ecosystem, p.Package.Version
			name := osv.NormalizeName(ecosystem, p.Package.Name)
			label := clip(clip(p.Package.Name, 512)+"@"+clip(version, 256), 512)

			// Comparing reads the version anew for every advisory; no real one
			// is this long, and one that is goes unmatched rather than cut.
			unmatched := len(version) > maxMatchedVersion

			for _, v := range p.Vulnerabilities {
				if unmatched {
					v.Affected = nil
				}

				f := convertNormalizedOSV(v, ecosystem, name, version)
				f.Package = label
				out = append(out, f)

				if len(out) > MaxExternalFindings {
					return out, nil
				}
			}
		}
	}

	return out, nil
}

// sarifFixed finds the fixed version trivy and grype write into a rule's help
// text or a result's message. The version is on the same line: trivy leaves the
// rest of the line empty when there is no fix.
var sarifFixed = regexp.MustCompile(`(?i)fixed[ \t]+version(?::[ \t]*|[ \t]+)([^\s|,;:][^\s|,;]*)`)

// The sarif types use lower-case tags: Go matches JSON keys case-insensitively,
// so they read the camelCase keys of SARIF 2.1.
type sarifRule struct {
	ID               string `json:"id"`
	ShortDescription struct {
		Text string `json:"text"`
	} `json:"shortdescription"`
	FullDescription struct {
		Text string `json:"text"`
	} `json:"fulldescription"`
	Help struct {
		Text string `json:"text"`
	} `json:"help"`
	HelpURI    string          `json:"helpuri"`
	Properties sarifProperties `json:"properties"`
}

// sarifProperties are the members of a property bag that are read.
type sarifProperties struct {
	SecuritySeverity any         `json:"security-severity"` //nolint:tagliatelle // the SARIF property name
	Tags             tagSeverity `json:"tags"`
}

// tagSeverity is the first severity in a list of tags; the others are not kept.
type tagSeverity string

// UnmarshalJSON implements json.Unmarshaler.
func (s *tagSeverity) UnmarshalJSON(data []byte) error {
	*s = ""

	return eachElement(data, func(dec *json.Decoder) (bool, error) {
		var t sarifTag
		if err := dec.Decode(&t); err != nil {
			return false, fmt.Errorf("read tag: %w", err)
		}

		switch up := strings.ToUpper(string(t)); up {
		case "CRITICAL", "HIGH", "MEDIUM", "LOW":
			*s = tagSeverity(up)
		}

		return *s == "", nil
	})
}

// sarifTag is a tag of a rule; a tag that is not a string reads as "".
type sarifTag string

// UnmarshalJSON implements json.Unmarshaler.
func (t *sarifTag) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, (*string)(t))
	}

	return nil
}

type sarifLocation struct {
	PhysicalLocation struct {
		ArtifactLocation struct {
			URI string `json:"uri"`
		} `json:"artifactlocation"`
	} `json:"physicallocation"`
	LogicalLocations head[struct {
		Name string `json:"name"`
	}, locations] `json:"logicallocations"`
}

type sarifResult struct {
	RuleID    string `json:"ruleid"`
	RuleIndex int    `json:"ruleindex"`
	Level     string `json:"level"`
	Message   struct {
		Text string `json:"text"`
	} `json:"message"`
	Locations  head[sarifLocation, locations] `json:"locations"`
	Properties sarifProperties                `json:"properties"`
}

type sarifRun struct {
	Tool struct {
		Driver struct {
			Rules capped[sarifRule] `json:"rules"`
		} `json:"driver"`
	} `json:"tool"`
	Invocations capped[struct {
		ExecutionSuccessful *bool `json:"executionsuccessful"`
	}] `json:"invocations"`
	Results capped[sarifResult] `json:"results"`
}

// ruleInfo is what a rule says about every result that names it, read from the
// rule once however many results do.
type ruleInfo struct {
	id, summary, helpURI, fixedIn, tagSeverity string
	score                                      float64
}

func newRuleInfo(rule *sarifRule) ruleInfo {
	info := ruleInfo{
		id:      clip(strings.TrimSpace(rule.ID), 256),
		summary: clip(firstNonEmpty(rule.ShortDescription.Text, rule.FullDescription.Text), maxExternalText),
		helpURI: rule.HelpURI,
		fixedIn: clip(fixedFrom(rule.Help.Text), 256),

		tagSeverity: string(rule.Properties.Tags),
	}

	if score, ok := numberProp(rule.Properties.SecuritySeverity); ok && score > 0 {
		info.score = score
	}

	return info
}

// sarifRules finds the rule of a result, by id or by index.
type sarifRules struct {
	list []ruleInfo
	byID map[string]*ruleInfo
}

func indexRules(rules []sarifRule) sarifRules {
	idx := sarifRules{list: make([]ruleInfo, len(rules)), byID: make(map[string]*ruleInfo, len(rules))}

	for i := range rules {
		idx.list[i] = newRuleInfo(&rules[i])

		if _, dup := idx.byID[rules[i].ID]; !dup {
			idx.byID[rules[i].ID] = &idx.list[i]
		}
	}

	return idx
}

// of returns the rule a result names; nil for none.
func (idx sarifRules) of(res *sarifResult) *ruleInfo {
	if res.RuleID != "" {
		return idx.byID[res.RuleID]
	}

	if res.RuleIndex >= 0 && res.RuleIndex < len(idx.list) {
		return &idx.list[res.RuleIndex]
	}

	return nil
}

// check refuses a run that does not hold the result of a finished scan: SARIF
// leaves results out (or null) when the tool did not scan.
func (r *sarifRun) check() error {
	for _, inv := range r.Invocations {
		if inv.ExecutionSuccessful != nil && !*inv.ExecutionSuccessful {
			return fmt.Errorf("%w: the run reports that the scanner failed", ErrExternalInvalid)
		}
	}

	if r.Results == nil {
		return errNoArray("results", ExternalSARIF)
	}

	return nil
}

func parseSARIF(data []byte) ([]models.Vulnerability, error) {
	var doc struct {
		Version string           `json:"version"`
		Runs    capped[sarifRun] `json:"runs"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalInvalid, err)
	}

	if !strings.HasPrefix(doc.Version, "2.") {
		return nil, fmt.Errorf("%w: SARIF version %q is not 2.x", ErrExternalInvalid, doc.Version)
	}

	if len(doc.Runs) == 0 {
		return nil, fmt.Errorf("%w: the document has no run", ErrExternalInvalid)
	}

	if len(doc.Runs) > maxSARIFRuns {
		return nil, fmt.Errorf("%w: more than %d runs", ErrExternalInvalid, maxSARIFRuns)
	}

	var out []models.Vulnerability

	for i := range doc.Runs {
		if err := doc.Runs[i].check(); err != nil {
			return nil, err
		}

		rules := indexRules(doc.Runs[i].Tool.Driver.Rules)

		for j := range doc.Runs[i].Results {
			res := &doc.Runs[i].Results[j]
			out = append(out, sarifFinding(res, rules.of(res)))

			if len(out) > MaxExternalFindings {
				return out, nil
			}
		}
	}

	return out, nil
}

func sarifFinding(res *sarifResult, rule *ruleInfo) models.Vulnerability {
	v := models.Vulnerability{ID: res.RuleID, Summary: res.Message.Text}

	if rule != nil {
		if v.ID == "" {
			v.ID = rule.id
		}

		if rule.summary != "" {
			v.Summary = rule.summary
		}

		if rule.helpURI != "" {
			v.References = []string{rule.helpURI}
		}

		v.FixedIn = rule.fixedIn
	}

	if v.FixedIn == "" {
		v.FixedIn = fixedFrom(res.Message.Text)
	}

	v.Severity, v.CVSS = sarifSeverity(res, rule)

	for _, loc := range res.Locations {
		if len(loc.LogicalLocations) > 0 && loc.LogicalLocations[0].Name != "" {
			v.Package = loc.LogicalLocations[0].Name
			break
		}

		if uri := loc.PhysicalLocation.ArtifactLocation.URI; uri != "" {
			v.Package = uri
			break
		}
	}

	return v
}

// sarifSeverity reads the severity of a result: the GitHub "security-severity"
// score (a CVSS number) of the result or its rule, then a severity word among
// the rule's tags (trivy), then the SARIF level.
func sarifSeverity(res *sarifResult, rule *ruleInfo) (string, float64) {
	if score, ok := numberProp(res.Properties.SecuritySeverity); ok && score > 0 {
		return cvssScoreToSeverity(score), score
	}

	if rule != nil {
		if rule.score > 0 {
			return cvssScoreToSeverity(rule.score), rule.score
		}

		if rule.tagSeverity != "" {
			return rule.tagSeverity, 0
		}
	}

	switch strings.ToLower(res.Level) {
	case "error":
		return "HIGH", 0
	case "warning":
		return "MEDIUM", 0
	case "note":
		return "LOW", 0
	}

	return "UNKNOWN", 0
}

func numberProp(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}

	return 0, false
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}

	return ""
}

// fixedFrom returns the fixed version named in the first of texts that names one.
func fixedFrom(texts ...string) string {
	for _, t := range texts {
		if m := sarifFixed.FindStringSubmatch(t); m != nil {
			return m[1]
		}
	}

	return ""
}
