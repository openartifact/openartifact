// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"errors"
	"testing"
)

// A report from another tool is rated like one of the server's own.
func TestMaliciousPackageImportIsCritical(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ format, doc string }{
		"own format": {ExternalOA, `{"vulnerabilities":[{"id":"GHSA-aaaa-bbbb-cccc","aliases":[" MAL-2025-1"],"severity":"LOW"}]}`},
		"sarif": {ExternalSARIF, `{"version":"2.1.0","runs":[{"tool":{"driver":{"rules":[{"id":"MAL-2025-1"}]}},
			"results":[{"ruleId":"MAL-2025-1","level":"warning","message":{"text":"x"}}]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			vulns, err := ParseExternal(tc.format, []byte(tc.doc))
			if err != nil || len(vulns) != 1 || vulns[0].Severity != "CRITICAL" {
				t.Errorf("findings = %+v, %v, want one CRITICAL", vulns, err)
			}
		})
	}
}

// A document of another format, or of a scan that did not finish, must not be
// stored as a scan that found nothing.
func TestParseExternalRefusesWhatIsNotAResult(t *testing.T) {
	t.Parallel()

	const trivyJSON = `{"SchemaVersion":2,"Results":[{"Target":"app","Vulnerabilities":[{"VulnerabilityID":"CVE-2025-1"}]}]}`

	for name, tc := range map[string]struct{ format, doc string }{
		"oa: empty object":                {ExternalOA, `{}`},
		"oa: null":                        {ExternalOA, `null`},
		"oa: null list":                   {ExternalOA, `{"vulnerabilities":null}`},
		"oa: trivy JSON":                  {ExternalOA, trivyJSON},
		"oa: finding without id":          {ExternalOA, `{"vulnerabilities":[{"id":"CVE-1"},{"id":" ","severity":"HIGH"}]}`},
		"osv-scanner: empty object":       {ExternalOSVScanner, `{}`},
		"osv-scanner: null":               {ExternalOSVScanner, `null`},
		"osv-scanner: trivy JSON":         {ExternalOSVScanner, trivyJSON},
		"osv-scanner: trivy all packages": {ExternalOSVScanner, `{"Results":[{"Packages":[{"ID":"a@1","Name":"a"}]}]}`},
		"sarif: no runs":                  {ExternalSARIF, `{"version":"2.1.0"}`},
		"sarif: empty runs":               {ExternalSARIF, `{"version":"2.1.0","runs":[]}`},
		"sarif: run without results":      {ExternalSARIF, `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}}}]}`},
		"sarif: failed run": {ExternalSARIF, `{"version":"2.1.0","runs":[{"invocations":[{"executionSuccessful":false}],
			"results":[]}]}`},
		"sarif: result without rule": {ExternalSARIF, `{"version":"2.1.0","runs":[{"results":[{"message":{"text":"x"}}]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			vulns, err := ParseExternal(tc.format, []byte(tc.doc))
			if !errors.Is(err, ErrExternalInvalid) {
				t.Errorf("findings = %+v, err = %v, want ErrExternalInvalid", vulns, err)
			}
		})
	}
}

// What the scanners write for an image without findings stays a clean scan.
func TestParseExternalAcceptsCleanScans(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ format, doc string }{
		"oa":          {ExternalOA, `{"vulnerabilities":[]}`},
		"osv-scanner": {ExternalOSVScanner, `{"results":[]}`},
		"osv-scanner package": {ExternalOSVScanner, `{"results":[{"packages":[{"package":{"name":"a","version":"1","ecosystem":"npm"},
			"licenses":["MIT"]}]}]}`},
		"sarif":                   {ExternalSARIF, `{"version":"2.1.0","runs":[{"tool":{"driver":{"rules":[]}},"results":[]}]}`},
		"osv-scanner no packages": {ExternalOSVScanner, `{"results":[{"packages":[]}]}`},
		"sarif with invocation": {ExternalSARIF, `{"version":"2.1.0","runs":[{"invocations":[{"executionSuccessful":true}],
			"results":[]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			vulns, err := ParseExternal(tc.format, []byte(tc.doc))
			if err != nil || len(vulns) != 0 {
				t.Errorf("findings = %+v, err = %v, want a clean scan", vulns, err)
			}
		})
	}
}
