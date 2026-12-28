// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/vuln"
)

// AdvisoryMirror is the local OSV mirror (vuln.Mirror) the batch availability
// check matches package versions against.
type AdvisoryMirror interface {
	Ready(ctx context.Context, ecosystem string) (bool, error)
	Match(ctx context.Context, ecosystem string, pkgs []vuln.NameVersion) ([][]models.Vulnerability, error)
}

// AddBatchVulnerabilities adds to resp, the answer of ExplainAvailabilityBatch
// for queries on repo, the advisories of the local OSV mirror that affect each
// queried package version, in one match for the whole batch. Only the mirror is
// asked, never api.osv.dev. resp.Vulnerabilities says "unavailable" rather
// than nothing when mirror is nil (the mirror is off), the mirror does not
// cover the OSV ecosystem of repo's format, or its first import of that
// ecosystem has not finished.
//
// A version is matched as the query spells it, whatever the repository that
// decided its availability: an advisory affects the package version, not one
// copy of it. No VEX decision applies: a decision is recorded on a stored
// artifact, which most queried versions are not.
func AddBatchVulnerabilities(
	ctx context.Context, mirror AdvisoryMirror, repo *models.Repository,
	queries []responses.AvailabilityQuery, resp *responses.AvailabilityBatchResponse,
) error {
	resp.Vulnerabilities = responses.VulnerabilitiesUnavailable

	spec, _ := repotype.Lookup(repo.Format)
	// A distribution package is affected in one release, which a query does not
	// name: matching across releases would answer wrongly either way.
	if mirror == nil || spec.OSVEcosystem == "" || spec.DistroScoped {
		return nil
	}

	ready, err := mirror.Ready(ctx, spec.OSVEcosystem)
	if err != nil {
		return fmt.Errorf("osv mirror state: %w", err)
	}

	if !ready {
		return nil
	}

	distinct, index := dedupeQueries(queries)

	pkgs := make([]vuln.NameVersion, len(distinct))
	for i, nv := range distinct {
		pkgs[i] = vuln.NameVersion{Name: nv.Name, Version: nv.Version}
	}

	matches, err := mirror.Match(ctx, spec.OSVEcosystem, pkgs)
	if err != nil {
		return fmt.Errorf("osv mirror match: %w", err)
	}

	advisories := make([][]responses.AvailabilityAdvisory, len(matches))
	for i, vulns := range matches {
		advisories[i] = availabilityAdvisories(vulns)
	}

	for i := range resp.Results {
		resp.Results[i].Vulnerabilities = advisories[index[i]]
	}

	resp.Vulnerabilities = responses.VulnerabilitiesChecked

	return nil
}

func availabilityAdvisories(vulns []models.Vulnerability) []responses.AvailabilityAdvisory {
	if len(vulns) == 0 {
		return nil
	}

	out := make([]responses.AvailabilityAdvisory, len(vulns))
	for i, v := range vulns {
		out[i] = responses.AvailabilityAdvisory{
			ID: v.ID, Aliases: v.Aliases, Severity: v.Severity, Summary: v.Summary, FixedIn: v.FixedIn,
		}
	}

	return out
}
