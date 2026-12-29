// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
)

// RepoReadFilter returns a predicate reporting whether the principal may read a
// repository by name. The principal's permission targets are loaded once, so
// filtering N repositories costs one query instead of N. Project
// roles apply as in Evaluate (decided from the repository's ProjectID).
func (e *Evaluator) RepoReadFilter(ctx context.Context, principal Principal) (func(repo *models.Repository) (bool, error), error) {
	canRead, err := e.PathReadFilter(ctx, principal)
	if err != nil {
		return nil, err
	}

	return func(repo *models.Repository) (bool, error) { return canRead(repo, "") }, nil
}

// PathReadFilter is RepoReadFilter for an artifact path inside the repository:
// the returned predicate reports whether the principal may read artifactPath of
// a repository, so a permission target whose path_pattern limits it to part of
// the repository (one docker image, say) is matched against the path. The
// targets are loaded once, however many (repository, path) pairs are checked.
func (e *Evaluator) PathReadFilter(
	ctx context.Context,
	principal Principal,
) (func(repo *models.Repository, artifactPath string) (bool, error), error) {
	return e.pathReadFilter(ctx, principal, func(t []*models.PermissionTarget) []*models.PermissionTarget { return t })
}

// WholeRepoReadFilter is RepoReadFilter for answers drawn from any artifact of
// a repository: a permission target counts only when its path_pattern covers
// every path.
func (e *Evaluator) WholeRepoReadFilter(
	ctx context.Context, principal Principal,
) (func(repo *models.Repository) (bool, error), error) {
	canRead, err := e.pathReadFilter(ctx, principal, everyPathTargets)
	if err != nil {
		return nil, err
	}

	return func(repo *models.Repository) (bool, error) { return canRead(repo, "") }, nil
}

// everyPathTargets keeps the targets that are not limited to some paths.
func everyPathTargets(targets []*models.PermissionTarget) []*models.PermissionTarget {
	return slices.DeleteFunc(slices.Clone(targets), func(t *models.PermissionTarget) bool {
		return t.PathPattern != ".*" && t.PathPattern != "*"
	})
}

// pathReadFilter is PathReadFilter over the targets usable keeps.
func (e *Evaluator) pathReadFilter(
	ctx context.Context,
	principal Principal,
	usable func([]*models.PermissionTarget) []*models.PermissionTarget,
) (func(repo *models.Repository, artifactPath string) (bool, error), error) {
	if principal.IsLegacy {
		return func(*models.Repository, string) (bool, error) { return true, nil }, nil
	}

	if principal.IsAnonymous {
		return e.anonymousReadFilter(ctx, usable)
	}

	held, err := e.principalGrants(ctx, principal)
	if err != nil {
		return nil, err
	}

	held.owner, held.scopes = usable(held.owner), usable(held.scopes)

	roles, err := e.projectRoles(ctx, principal)
	if err != nil {
		return nil, err
	}

	return func(repo *models.Repository, artifactPath string) (bool, error) {
		if repo.ProjectID != nil {
			if role, ok := roles[*repo.ProjectID]; ok && projectRoleAllows(role, "read") {
				return true, nil
			}
		}

		return e.grantsAllow(held, repo.Name, artifactPath, "read")
	}, nil
}

// anonymousReadFilter is PathReadFilter for an anonymous principal: public
// repositories, then the anonymous-read target when anonymous reads are on.
func (e *Evaluator) anonymousReadFilter(
	ctx context.Context, usable func([]*models.PermissionTarget) []*models.PermissionTarget,
) (func(repo *models.Repository, artifactPath string) (bool, error), error) {
	publicNames, err := e.db.ListPublicRepositoryNames(ctx)
	if err != nil {
		return nil, err
	}

	public := make(map[string]struct{}, len(publicNames))
	for _, n := range publicNames {
		public[n] = struct{}{}
	}

	var target *models.PermissionTarget

	if e.allowAnonymousRead {
		target, err = e.db.GetPermissionTargetByName(ctx, "anonymous-read")
		if err != nil {
			return nil, err
		}

		if target != nil && len(usable([]*models.PermissionTarget{target})) == 0 {
			target = nil
		}
	}

	return func(repo *models.Repository, artifactPath string) (bool, error) {
		if _, ok := public[repo.Name]; ok {
			return true, nil
		}

		if target == nil {
			return false, nil
		}

		return e.matchTarget(target, repo.Name, artifactPath, "read")
	}, nil
}
