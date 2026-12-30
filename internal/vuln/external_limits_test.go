// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func allocatedPerParse(t *testing.T, format string, data []byte) int64 {
	t.Helper()

	// b.Fatal inside testing.Benchmark does not fail t.
	if _, err := ParseExternal(format, data); err != nil {
		t.Fatal(err)
	}

	res := testing.Benchmark(func(b *testing.B) {
		b.Helper()

		for b.Loop() {
			if _, err := ParseExternal(format, data); err != nil {
				b.Fatal(err)
			}
		}
	})

	return res.AllocedBytesPerOp()
}

func sarifDoc(rules, results string) []byte {
	return []byte(`{"version":"2.1.0","runs":[{"tool":{"driver":{"rules":[` + rules + `]}},"results":[` + results + `]}]}`)
}

func repeatJSON(element string, n int) string {
	return strings.TrimSuffix(strings.Repeat(element+",", n), ",")
}

// TestParseSARIFReadsEachRuleOnce: what a rule says is derived once, so many
// results naming a large rule cost no more than the document.
func TestParseSARIFReadsEachRuleOnce(t *testing.T) {
	big := strings.Repeat("a", 1<<20)
	rule := `{"id":"R","help":{"text":"` + big + `"},"properties":{"tags":["` + big + `"]}}`
	data := sarifDoc(rule, repeatJSON(`{"ruleId":"R"}`, 200))

	if got := allocatedPerParse(t, ExternalSARIF, data); got > int64(16*len(data)) {
		t.Fatalf("allocated %d bytes for a %d byte document", got, len(data))
	}
}

// TestParseSARIFLargeReport: a report of several MB with thousands of rules and
// results reads in full.
func TestParseSARIFLargeReport(t *testing.T) {
	var rules, results []string

	for i := range 3000 {
		rules = append(rules, fmt.Sprintf(`{"id":"CVE-%d","shortDescription":{"text":"summary %d"},`+
			`"help":{"text":"%s\nFixed Version: 2.%d\n"},"properties":{"security-severity":"8.1","tags":["vulnerability","HIGH"]}}`,
			i, i, strings.Repeat("detail ", 200), i))
	}

	for i := range 20_000 {
		results = append(results, fmt.Sprintf(`{"ruleId":"CVE-%d","level":"error","message":{"text":"m"},`+
			`"locations":[{"physicalLocation":{"artifactLocation":{"uri":"usr/lib/x"}}}]}`, i%3000))
	}

	vulns, err := ParseExternal(ExternalSARIF, sarifDoc(strings.Join(rules, ","), strings.Join(results, ",")))
	if err != nil {
		t.Fatal(err)
	}

	if len(vulns) != 20_000 {
		t.Fatalf("got %d findings, want 20000", len(vulns))
	}

	v := vulns[3001]
	if v.ID != "CVE-1" || v.FixedIn != "2.1" || v.Summary != "summary 1" || v.Severity != "HIGH" || v.Package != "usr/lib/x" {
		t.Fatalf("finding = %+v", v)
	}
}

func TestParseExternalRefusesOversizedCollections(t *testing.T) {
	over := MaxExternalFindings + 1

	for name, tc := range map[string]struct {
		format string
		data   []byte
	}{
		"sarif results":   {ExternalSARIF, sarifDoc("", repeatJSON("{}", over))},
		"sarif rules":     {ExternalSARIF, sarifDoc(repeatJSON("{}", over), "")},
		"oa findings":     {ExternalOA, []byte(`{"vulnerabilities":[` + repeatJSON("null", over) + `]}`)},
		"too many values": {ExternalOSVScanner, []byte(`{"results":[],"x":[` + repeatJSON("0", maxExternalValues) + `]}`)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseExternal(tc.format, tc.data); !errors.Is(err, ErrExternalInvalid) {
				t.Fatalf("err = %v, want ErrExternalInvalid", err)
			}
		})
	}
}

// TestParseOSVScannerSharesPackageName: every finding of a package repeats its
// name, which is bounded once rather than copied per finding.
func TestParseOSVScannerSharesPackageName(t *testing.T) {
	data := []byte(`{"results":[{"packages":[{"package":{"name":"` + strings.Repeat("n", 1<<20) +
		`","version":"1","ecosystem":"PyPI"},"vulnerabilities":[` + repeatJSON(`{"id":"X"}`, 200) + `]}]}]}`)

	if got := allocatedPerParse(t, ExternalOSVScanner, data); got > int64(16*len(data)) {
		t.Fatalf("allocated %d bytes for a %d byte document", got, len(data))
	}
}

// TestParseOSVScannerMatchesLongNames: the fixed version is found by the whole
// package name, while the returned label is bounded.
func TestParseOSVScannerMatchesLongNames(t *testing.T) {
	name := strings.Repeat("n", 600)
	data := []byte(`{"results":[{"packages":[{"package":{"name":"` + name + `","version":"1.0.0","ecosystem":"npm"},` +
		`"vulnerabilities":[{"id":"X","affected":[{"package":{"name":"` + name + `","ecosystem":"npm"},` +
		`"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"2.0.0"}]}]}]}]}]}]}`)

	vulns, err := ParseExternal(ExternalOSVScanner, data)
	if err != nil {
		t.Fatal(err)
	}

	if len(vulns) != 1 || vulns[0].FixedIn != "2.0.0" || len(vulns[0].Package) != 512 {
		t.Fatalf("findings = %+v", vulns)
	}
}

// The severity word counts wherever it stands in the tags of a rule.
func TestParseSARIFSeverityBehindManyTags(t *testing.T) {
	t.Parallel()

	rule := `{"id":"R","properties":{"tags":[1,` + strings.Repeat(`"other",`, 1000) + `"high","LOW"]}}`

	vulns, err := ParseExternal(ExternalSARIF, sarifDoc(rule, `{"ruleId":"R","level":"note","message":{"text":"m"}}`))
	if err != nil {
		t.Fatal(err)
	}

	if len(vulns) != 1 || vulns[0].Severity != "HIGH" {
		t.Errorf("findings = %+v, want one of severity HIGH", vulns)
	}
}

// A version too long to compare names no fixed version, rather than one matched
// for another version.
func TestParseOSVScannerLongVersionHasNoFix(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, version, want string }{
		{"compared", "3.0.1", "4"},
		{"too long to compare", "3." + strings.Repeat("0.", 2100) + "1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := `{"results":[{"packages":[{"package":{"name":"g:a","version":"` + tc.version + `","ecosystem":"Maven"},` +
				`"vulnerabilities":[{"id":"CVE-2024-1","affected":[{"package":{"name":"g:a","ecosystem":"Maven"},"ranges":[` +
				`{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"2"}]},` +
				`{"type":"ECOSYSTEM","events":[{"introduced":"3"},{"fixed":"4"}]}]}]}]}]}]}`

			vulns, err := ParseExternal(ExternalOSVScanner, []byte(doc))
			if err != nil {
				t.Fatal(err)
			}

			if len(vulns) != 1 || vulns[0].FixedIn != tc.want {
				t.Errorf("findings = %+v, want one fixed in %q", vulns, tc.want)
			}
		})
	}
}
