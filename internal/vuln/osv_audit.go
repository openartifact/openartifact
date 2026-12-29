// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
)

// PackageAdvisory is an advisory of the mirror that affects a queried package,
// with what an audit answer says about the whole package.
type PackageAdvisory struct {
	// Finding is the advisory as a match reports it; FixedIn is empty.
	Finding models.Vulnerability
	// CVSSScore and CVSSVector are the record's CVSS v3 entry, zero values when
	// it has none (Finding.CVSS may be a score derived from a severity label).
	CVSSScore  float64
	CVSSVector string
	// Affected are the affected entries of the advisory that name the package.
	Affected []models.OSVAffected
}

// Affecting returns, per queried package name, the advisories that affect one
// of the queried versions, by advisory id: Match for callers that need to say
// which versions an advisory covers. Names without any are left out.
func (m *Mirror) Affecting(ctx context.Context, ecosystem string, versions map[string][]string) (map[string][]PackageAdvisory, error) {
	norms := make([]string, 0, len(versions))
	for name := range versions {
		norms = append(norms, osv.NormalizeName(ecosystem, name))
	}

	slices.Sort(norms)

	byName, err := m.store.ListOSVAdvisoriesForPackages(ctx, ecosystem, slices.Compact(norms))
	if err != nil {
		return nil, fmt.Errorf("list osv advisories: %w", err)
	}

	out := make(map[string][]PackageAdvisory)

	for name, queried := range versions {
		for _, match := range byName[osv.NormalizeName(ecosystem, name)] {
			hit := slices.ContainsFunc(match.Affected, func(aff models.OSVAffected) bool {
				return slices.ContainsFunc(queried, func(v string) bool {
					affected, _ := osv.Affects(aff, v)
					return affected
				})
			})
			if !hit {
				continue
			}

			adv := PackageAdvisory{Finding: findingFromAdvisory(&match.Advisory, ""), Affected: match.Affected}
			adv.CVSSScore, adv.CVSSVector = cvssV3(match.Advisory.Severity)
			out[name] = append(out[name], adv)
		}
	}

	return out, nil
}

// cvssV3 returns the score and vector of the CVSS v3 entry of an OSV record's
// severity list, zero values when it has none that can be scored.
func cvssV3(raw json.RawMessage) (float64, string) {
	var severities []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	}

	if len(raw) == 0 || json.Unmarshal(raw, &severities) != nil {
		return 0, ""
	}

	for _, s := range severities {
		if s.Type != "CVSS_V3" {
			continue
		}

		if score, ok := cvss3BaseScore(s.Score); ok {
			return score, s.Score
		}
	}

	return 0, ""
}
