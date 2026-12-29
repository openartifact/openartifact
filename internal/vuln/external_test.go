// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import "testing"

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
