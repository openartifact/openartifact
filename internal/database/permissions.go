// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// PermissionStore owns permission targets and their user/group assignments.
type PermissionStore struct{ *core }

// userColumns is the column list scanUser reads; queries select it FROM auth_users u.
const userColumns = `u.id, u.username, u.email, u.password_hash, u.full_name, u.disabled, u.must_change_password, u.last_login_at,
	u.created_at, u.updated_at, u.external_id, u.provider_slug, u.sso_managed_groups, u.kind, u.project_id`

// scanUser reads one row selected with userColumns.
func scanUser(row rowScanner) (*models.User, error) {
	u := &models.User{}

	var (
		email, passwordHash, fullName, externalID, providerSlug, userProject sql.NullString
		lastLoginAt                                                          sql.NullTime
	)

	if err := row.Scan(&u.ID, &u.Username, &email, &passwordHash, &fullName, &u.Disabled, &u.MustChangePassword, &lastLoginAt,
		&u.CreatedAt, &u.UpdatedAt, &externalID, &providerSlug, &u.SSOManagedGroups, &u.Kind, &userProject); err != nil {
		return nil, err //nolint:wrapcheck // callers wrap with their own context and test sql.ErrNoRows
	}

	u.Email = nullStringPtr(email)
	u.PasswordHash = nullStringPtr(passwordHash)
	u.FullName = nullStringPtr(fullName)
	u.ExternalID = nullStringPtr(externalID)
	u.ProviderSlug = nullStringPtr(providerSlug)
	u.ProjectID = nullStringPtr(userProject)

	if lastLoginAt.Valid {
		u.LastLoginAt = &lastLoginAt.Time
	}

	return u, nil
}

func (p *PermissionStore) CreatePermissionTarget(ctx context.Context, target *models.PermissionTarget) (*models.PermissionTarget, error) {
	row, err := p.q.CreatePermissionTarget(ctx, dbsqlc.CreatePermissionTargetParams{
		Name:             target.Name,
		RepositoryFilter: target.RepositoryFilter,
		PathPattern:      target.PathPattern,
		Actions:          target.Actions,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create permission target: %w", err)
	}

	target.ID = row.ID
	target.CreatedAt = row.CreatedAt
	target.UpdatedAt = row.UpdatedAt

	return target, nil
}

func permissionTargetFromRow(row dbsqlc.GetPermissionTargetByIDRow) *models.PermissionTarget {
	return &models.PermissionTarget{
		ID:               row.ID,
		Name:             row.Name,
		RepositoryFilter: row.RepositoryFilter,
		PathPattern:      row.PathPattern,
		Actions:          row.Actions,
		CreatedAt:        row.CreatedAt,
		UpdatedAt:        row.UpdatedAt,
	}
}

func (p *PermissionStore) GetPermissionTargetByID(ctx context.Context, id string) (*models.PermissionTarget, error) {
	row, err := p.q.GetPermissionTargetByID(ctx, id)

	return mapRow(row, err, "get permission target by id", permissionTargetFromRow)
}

func (p *PermissionStore) GetPermissionTargetByName(ctx context.Context, name string) (*models.PermissionTarget, error) {
	row, err := p.q.GetPermissionTargetByName(ctx, name)

	return mapRow(dbsqlc.GetPermissionTargetByIDRow(row), err, "get permission target by name", permissionTargetFromRow)
}

// PermissionTargetPatch names the columns an edit writes; nil fields leave the
// stored value alone.
type PermissionTargetPatch struct {
	Name             *string
	RepositoryFilter *string
	PathPattern      *string
	Actions          []string
}

// withTokenRevocation runs write in a transaction that also revokes the
// project tokens whose creator no longer holds their role, for writes that can
// take an admin grant away.
func withTokenRevocation(ctx context.Context, db *sql.DB, write func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := write(tx); err != nil {
		return err
	}

	if err := revokeExcessProjectTokens(ctx, tx, ""); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// PatchPermissionTarget writes only the columns in patch, so a concurrent edit
// of other columns is not reverted by a stale snapshot. It returns the updated
// row, or nil when the target does not exist.
func (p *PermissionStore) PatchPermissionTarget(
	ctx context.Context, id string, patch PermissionTargetPatch,
) (*models.PermissionTarget, error) {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	err := withTokenRevocation(ctx, p.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE permission_targets SET
				name = COALESCE($2, name),
				repository_filter = COALESCE($3, repository_filter),
				path_pattern = COALESCE($4, path_pattern),
				actions = COALESCE($5::text[], actions)
			WHERE id = $1`,
			id, patch.Name, patch.RepositoryFilter, patch.PathPattern, patch.Actions,
		); err != nil {
			return fmt.Errorf("failed to update permission target: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return p.GetPermissionTargetByID(ctx, id)
}

func (p *PermissionStore) DeletePermissionTarget(ctx context.Context, id string) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	err := withTokenRevocation(ctx, p.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM permission_targets WHERE id = $1`, id)

		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil {
		return fmt.Errorf("failed to delete permission target: %w", err)
	}

	return nil
}

func (p *PermissionStore) ListPermissionTargets(ctx context.Context) ([]*models.PermissionTarget, error) {
	rows, err := p.q.ListPermissionTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list permission targets: %w", err)
	}

	var targets []*models.PermissionTarget
	for _, row := range rows {
		targets = append(targets, &models.PermissionTarget{
			ID:               row.ID,
			Name:             row.Name,
			RepositoryFilter: row.RepositoryFilter,
			PathPattern:      row.PathPattern,
			Actions:          row.Actions,
			CreatedAt:        row.CreatedAt,
			UpdatedAt:        row.UpdatedAt,
		})
	}

	return targets, nil
}

func (p *PermissionStore) CreatePermissionAssignment(ctx context.Context, assignment *models.PermissionAssignment) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	err := p.q.CreatePermissionAssignment(ctx, dbsqlc.CreatePermissionAssignmentParams{
		PermissionTargetID: assignment.PermissionTargetID,
		PrincipalType:      assignment.PrincipalType,
		PrincipalID:        assignment.PrincipalID,
	})
	if err != nil {
		return fmt.Errorf("failed to create permission assignment: %w", err)
	}

	return nil
}

// DeletePermissionAssignment removes one assignment. Removing the admin-all
// grant of the last enabled admin returns ErrLastAdmin.
func (p *PermissionStore) DeletePermissionAssignment(ctx context.Context, targetID, principalType, principalID string) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to delete permission assignment: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	before, err := lockAndCountAdmins(ctx, tx)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM permission_assignments
		WHERE permission_target_id = $1 AND principal_type = $2 AND principal_id = $3`,
		targetID, principalType, principalID,
	); err != nil {
		return fmt.Errorf("failed to delete permission assignment: %w", err)
	}

	if err := requireAdminRemains(ctx, tx, before); err != nil {
		return err
	}

	if err := revokeExcessProjectTokens(ctx, tx, ""); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to delete permission assignment: %w", err)
	}

	return nil
}

func (p *PermissionStore) GetPermissionTargetsForPrincipalUncached(
	ctx context.Context,
	userID string,
	groupIDs []string,
) ([]*models.PermissionTarget, error) {
	rows, err := p.q.GetPermissionTargetsForPrincipal(ctx, dbsqlc.GetPermissionTargetsForPrincipalParams{
		PrincipalID: userID,
		GroupIds:    groupIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get permission targets for principal: %w", err)
	}

	var targets []*models.PermissionTarget
	for _, row := range rows {
		targets = append(targets, &models.PermissionTarget{
			ID:               row.ID,
			Name:             row.Name,
			RepositoryFilter: row.RepositoryFilter,
			PathPattern:      row.PathPattern,
			Actions:          row.Actions,
			CreatedAt:        row.CreatedAt,
			UpdatedAt:        row.UpdatedAt,
		})
	}

	return targets, nil
}

func clonePermTargets(ts []*models.PermissionTarget) []*models.PermissionTarget {
	out := make([]*models.PermissionTarget, len(ts))

	for i, t := range ts {
		cp := *t
		cp.Actions = append([]string(nil), t.Actions...)
		out[i] = &cp
	}

	return out
}

// GetPermissionTargetsForPrincipal returns the permission targets held by a
// user and its groups, from the auth cache when fresh.
func (p *PermissionStore) GetPermissionTargetsForPrincipal(
	ctx context.Context,
	userID string,
	groupIDs []string,
) ([]*models.PermissionTarget, error) {
	key := userID + "\x00" + strings.Join(groupIDs, "\x00")

	return cachedList(ctx, &p.authCache, &p.authCache.perms, key, clonePermTargets,
		func(ctx context.Context, _ string) ([]*models.PermissionTarget, error) {
			return p.GetPermissionTargetsForPrincipalUncached(ctx, userID, groupIDs)
		})
}

// GetPermissionTargetsByIDs returns the permission targets with the given IDs
// (unknown IDs are skipped), whether or not they are assigned to anyone. It is
// how the evaluator loads the scope targets of an API token, from the auth
// cache when fresh.
func (p *PermissionStore) GetPermissionTargetsByIDs(ctx context.Context, ids []string) ([]*models.PermissionTarget, error) {
	// The prefix keeps these keys apart from the "<user id>\x00<group ids>" ones.
	key := "ids\x00" + strings.Join(ids, "\x00")

	return cachedList(ctx, &p.authCache, &p.authCache.perms, key, clonePermTargets,
		func(ctx context.Context, _ string) ([]*models.PermissionTarget, error) {
			rows, err := p.q.GetPermissionTargetsByIDs(ctx, ids)
			if err != nil {
				return nil, fmt.Errorf("failed to get permission targets by ids: %w", err)
			}

			targets := make([]*models.PermissionTarget, 0, len(rows))
			for _, row := range rows {
				targets = append(targets, permissionTargetFromRow(dbsqlc.GetPermissionTargetByIDRow(row)))
			}

			return targets, nil
		})
}

func (p *PermissionStore) GetOrCreatePermissionAssignment(ctx context.Context, targetID, principalType, principalID string) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	_, err := p.db.ExecContext(ctx,
		`INSERT INTO permission_assignments (permission_target_id, principal_type, principal_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (permission_target_id, principal_type, principal_id) DO NOTHING`,
		targetID, principalType, principalID,
	)
	if err != nil {
		return fmt.Errorf("failed to get or create permission assignment: %w", err)
	}

	return nil
}
