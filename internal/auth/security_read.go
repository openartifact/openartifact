// SPDX-FileCopyrightText: 2026 Gianluca Boiano <morf3089@gmail.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
)

// ActionSecurityRead lets its holder read the security results of the matching
// repositories (findings, scan results, SBOM and VEX documents) and nothing
// else. No other action implies it and it implies no other action.
const ActionSecurityRead = "security_read"

// UniversalPathPattern reports whether a path_pattern covers every artifact.
// Security results cannot be filtered exactly by artifact path, so a target
// with a narrower pattern grants no security_read.
func UniversalPathPattern(pattern string) bool {
	return pattern == "*" || pattern == ".*"
}

// EvaluateSecurityRead reports whether principal may read the security results
// of repoName: a global admin, or a holder of security_read on it.
func (e *Evaluator) EvaluateSecurityRead(ctx context.Context, principal Principal, repoName string) (bool, error) {
	admin, err := e.Evaluate(ctx, principal, "", "", "manage")
	if err != nil || admin {
		return admin, err
	}

	return e.Evaluate(ctx, principal, repoName, "", ActionSecurityRead)
}

// SecurityReadFilter returns a predicate on repository names that reports
// whether principal holds security_read on them, loading the principal's
// permission targets once. It returns nil when no target of the principal can
// grant the action, so callers need not list the repositories. Global admin
// access is not part of it.
func (e *Evaluator) SecurityReadFilter(ctx context.Context, principal Principal) (func(repoName string) (bool, error), error) {
	if principal.IsAnonymous || principal.IsLegacy || principal.TokenKind == TokenKindDeploy {
		return nil, nil //nolint:nilnil // no filter: nothing can match
	}

	held, err := e.principalGrants(ctx, principal)
	if err != nil {
		return nil, err
	}

	targets := held.owner
	if held.scoped {
		targets = held.scopes
	}

	if !slices.ContainsFunc(targets, grantsSecurityRead) {
		return nil, nil //nolint:nilnil // no filter: nothing can match
	}

	return func(repoName string) (bool, error) {
		return e.grantsAllow(held, repoName, "", ActionSecurityRead)
	}, nil
}

func grantsSecurityRead(target *models.PermissionTarget) bool {
	return slices.Contains(target.Actions, ActionSecurityRead) && UniversalPathPattern(target.PathPattern)
}
