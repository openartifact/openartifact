// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContractBundleSupply(t *testing.T) {
	const (
		base = "/api/v1/bundles/{name}/{version}"
		// Spacing and key order must reach the server untouched.
		bom = "{\"specVersion\": \"1.6\",   \"bomFormat\":\"CycloneDX\"}\n"
	)

	file := filepath.Join(t.TempDir(), "bom.json")
	if err := os.WriteFile(file, []byte(bom), 0o600); err != nil {
		t.Fatal(err)
	}

	attached := reply{status: 200, body: `{"sha256":"ab","size_bytes":9,"spec_version":"1.6","components":2}`}

	runCases(t, []contractCase{
		{
			name:    "attach sends the file as it is",
			args:    []string{"bundle", "sbom", "attach", "p", "1.0", file},
			replies: map[string]reply{"PUT " + base + "/bom": attached},
			calls: []call{{
				method: "PUT", pattern: base + "/bom", bodyHas: bom,
				header: map[string]string{"Content-Type": "application/vnd.cyclonedx+json"},
			}},
			out: "2 component(s), sha256:ab",
		},
		{
			name:    "attach reads stdin",
			args:    []string{"bundle", "sbom", "attach", "p", "1.0", "-"},
			stdin:   bom,
			replies: map[string]reply{"PUT " + base + "/bom": attached},
			calls:   []call{{method: "PUT", pattern: base + "/bom", bodyHas: bom}},
		},
		{
			name:    "get prints the document",
			args:    []string{"bundle", "sbom", "get", "p", "1.0"},
			replies: map[string]reply{"GET " + base + "/bom": ok(bom)},
			calls:   []call{{method: "GET", pattern: base + "/bom"}},
			out:     bom,
		},
		{
			name:    "remove",
			args:    []string{"bundle", "sbom", "remove", "p", "1.0"},
			replies: map[string]reply{"DELETE " + base + "/bom": {status: 204}},
			calls:   []call{{method: "DELETE", pattern: base + "/bom"}},
			out:     "BOM removed",
		},
		{
			name: "push",
			args: []string{"bundle", "dtrack", "push", "p", "1.0"},
			replies: map[string]reply{"POST " + base + "/dependency-track/push": {
				status: 202, body: `{"state":"queued","project_name":"p","project_version":"1.0"}`,
			}},
			calls: []call{{method: "POST", pattern: base + "/dependency-track/push"}},
			out:   "queued, project p 1.0",
		},
		{
			name: "status of a finished push",
			args: []string{"bundle", "dtrack", "status", "p", "1.0"},
			replies: map[string]reply{"GET " + base + "/dependency-track": ok(`{"configured":true,"push":` +
				`{"state":"done","project_name":"p","project_version":"1.0","components":3,"latest":true}}`)},
			calls: []call{{method: "GET", pattern: base + "/dependency-track"}},
			out:   "done, project p 1.0, 3 component(s), latest",
		},
		{
			name:    "status before any push",
			args:    []string{"bundle", "dtrack", "status", "p", "1.0"},
			replies: map[string]reply{"GET " + base + "/dependency-track": ok(`{"configured":false}`)},
			calls:   []call{{method: "GET", pattern: base + "/dependency-track"}},
			out:     "never pushed",
		},
	})
}
