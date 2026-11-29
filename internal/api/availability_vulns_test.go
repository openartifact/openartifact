// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
)

// fakeMirror is an AdvisoryMirror over advisories by name@version, ready for
// the ecosystems listed; it records its Match calls.
type fakeMirror struct {
	ready   []string
	vulns   map[string][]models.Vulnerability
	matched [][]vuln.NameVersion
}

func (m *fakeMirror) Ready(_ context.Context, ecosystem string) (bool, error) {
	return slices.Contains(m.ready, ecosystem), nil
}

func (m *fakeMirror) Match(_ context.Context, _ string, pkgs []vuln.NameVersion) ([][]models.Vulnerability, error) {
	m.matched = append(m.matched, pkgs)

	out := make([][]models.Vulnerability, len(pkgs))
	for i, p := range pkgs {
		out[i] = m.vulns[p.Name+"@"+p.Version]
	}

	return out, nil
}

// TestAddBatchVulnerabilities: every result gets the advisories of its version
// from one match of the distinct versions, and the answer is "unavailable",
// never an empty "checked", when the mirror cannot answer for the format.
func TestAddBatchVulnerabilities(t *testing.T) {
	npmGroup := &models.Repository{ID: "g", Name: "npm-all", Format: "npm", RepoType: "group"}
	queries := q("lodash", "4.17.20", "left-pad", "1.3.0", "lodash", "4.17.20")
	lodash := []models.Vulnerability{
		{ID: "GHSA-29mw-wpgm-hmr9", Aliases: []string{"CVE-2020-28500"}, Severity: "MEDIUM", Summary: "ReDoS", FixedIn: "4.17.21"},
	}

	for _, tc := range []struct {
		name   string
		mirror AdvisoryMirror
		repo   *models.Repository
		want   string
	}{
		{"mirror off", nil, npmGroup, responses.VulnerabilitiesUnavailable},
		{"ecosystem not imported", &fakeMirror{ready: []string{"PyPI"}}, npmGroup, responses.VulnerabilitiesUnavailable},
		{"format without an OSV ecosystem", &fakeMirror{ready: []string{"npm"}}, &models.Repository{Name: "files", Format: "raw"},
			responses.VulnerabilitiesUnavailable},
		{"checked", &fakeMirror{ready: []string{"npm"}, vulns: map[string][]models.Vulnerability{"lodash@4.17.20": lodash}}, npmGroup,
			responses.VulnerabilitiesChecked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := responses.AvailabilityBatchResponse{Results: make([]responses.AvailabilityBatchResult, len(queries))}
			for i, qu := range queries {
				resp.Results[i].Package, resp.Results[i].Version = qu.Package, qu.Version
			}

			if err := AddBatchVulnerabilities(context.Background(), tc.mirror, tc.repo, queries, &resp); err != nil {
				t.Fatal(err)
			}

			if resp.Vulnerabilities != tc.want {
				t.Fatalf("vulnerabilities = %q, want %q", resp.Vulnerabilities, tc.want)
			}

			want := [][]string{nil, nil, nil}
			if tc.want == responses.VulnerabilitiesChecked {
				want = [][]string{{"GHSA-29mw-wpgm-hmr9"}, nil, {"GHSA-29mw-wpgm-hmr9"}}

				if m := tc.mirror.(*fakeMirror); len(m.matched) != 1 || len(m.matched[0]) != 2 {
					t.Errorf("matches = %v, want one of the 2 distinct versions", m.matched)
				}

				a := resp.Results[0].Vulnerabilities[0]
				if a.FixedIn != "4.17.21" || a.Severity != "MEDIUM" || a.Aliases[0] != "CVE-2020-28500" {
					t.Errorf("advisory = %+v", a)
				}
			}

			for i, r := range resp.Results {
				var ids []string
				for _, a := range r.Vulnerabilities {
					ids = append(ids, a.ID)
				}

				if !slices.Equal(ids, want[i]) {
					t.Errorf("result %d (%s %s): advisories %v, want %v", i, r.Package, r.Version, ids, want[i])
				}
			}
		})
	}
}
