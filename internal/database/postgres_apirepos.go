// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
)

const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	// ON DELETE RESTRICT reports restrict_violation instead of
	// foreign_key_violation.
	pgRestrictViolation = "23001"
)

// IsUniqueViolation reports whether err is a PostgreSQL unique_violation.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation
}

// IsForeignKeyViolation reports whether err is a PostgreSQL foreign_key_violation
// or restrict_violation: a referenced row cannot be removed or a referencing
// row points nowhere.
func IsForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && (pgErr.Code == pgForeignKeyViolation || pgErr.Code == pgRestrictViolation)
}

// CreateRepositoryWithMembers inserts a repository and (for group repos) its
// ordered member list in a single transaction, so a failing member insert
// cannot leave a half-created group behind.
func (p *RepositoryStore) CreateRepositoryWithMembers(ctx context.Context, repo *models.Repository, memberIDs []string) error {
	return p.createRepository(ctx, repo, memberIDs, 0)
}

// CreateProjectRepository is CreateRepositoryWithMembers under the project's
// repository cap: with the project row locked it refuses (ErrProjectRepoLimit)
// when the project already holds maxRepositories live repositories, so
// concurrent creations cannot overshoot the cap.
func (p *RepositoryStore) CreateProjectRepository(
	ctx context.Context,
	repo *models.Repository,
	memberIDs []string,
	maxRepositories int,
) error {
	return p.createRepository(ctx, repo, memberIDs, maxRepositories)
}

// MoveRepositoryToProject reassigns a repository to another project, under the
// target's repository cap when maxRepositories > 0 (ErrProjectRepoLimit). The
// repository's storage usage moves between the projects' ceilings in the same
// transaction and must fit the target's (ErrProjectQuotaExceeded).
func (p *RepositoryStore) MoveRepositoryToProject(ctx context.Context, repoID, toProjectID string, maxRepositories int) error {
	// Cached repository lookups carry the project; they must not outlive this write.
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockProjectCap(ctx, tx, toProjectID, maxRepositories); err != nil {
		return err
	}

	if err := moveRepositoryTx(ctx, tx, repoID, toProjectID); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit repository move: %w", err)
	}

	return nil
}

// moveRepositoryTx moves a repository and its storage usage to another project
// inside tx.
func moveRepositoryTx(ctx context.Context, tx *sql.Tx, repoID, toProjectID string) error {
	// The repository's usage follows it to the target project's ceiling.
	if err := moveRepositoryUsage(ctx, tx, repoID, toProjectID); err != nil {
		return err
	}

	res, err := tx.ExecContext(
		ctx,
		`UPDATE repositories SET project_id = $2, updated_at = now() WHERE id = $1 AND deleted_at IS NULL`,
		repoID,
		toProjectID,
	)
	if err != nil {
		return fmt.Errorf("failed to move repository: %w", err)
	}

	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrRepositoryNotFound
	}

	return nil
}

// lockProjectCap locks the project row and fails with ErrProjectRepoLimit when
// it already holds maxRepositories live repositories (0 = no check).
func lockProjectCap(ctx context.Context, tx *sql.Tx, projectID string, maxRepositories int) error {
	if maxRepositories <= 0 {
		return nil
	}

	// Lock first, count second: a count in the same statement would use the
	// snapshot taken before the lock was granted and miss a concurrent insert.
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE id = $1 FOR UPDATE`, projectID).Scan(&locked); err != nil {
		return fmt.Errorf("failed to lock project: %w", err)
	}

	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM repositories WHERE project_id = $1 AND deleted_at IS NULL`, projectID).Scan(&count); err != nil {
		return fmt.Errorf("failed to count project repositories: %w", err)
	}

	if count >= maxRepositories {
		return ErrProjectRepoLimit
	}

	return nil
}

func (p *RepositoryStore) createRepository(ctx context.Context, repo *models.Repository, memberIDs []string, maxRepositories int) error {
	// A new repository joins the readable set of whoever's grants match it.
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if repo.ProjectID != nil {
		if err := lockProjectCap(ctx, tx, *repo.ProjectID, maxRepositories); err != nil {
			return err
		}
	}

	repoType := repo.RepoType
	if repoType == "" {
		repoType = "hosted"
	}

	err = tx.QueryRowContext(
		ctx,
		`INSERT INTO repositories (id, name, format, description, public, repo_type, upstream_url, upstream_username,
			upstream_password_enc, cache_ttl_seconds, negative_cache_ttl_seconds, max_stale_seconds, min_age_hours, curation_mode,
			blocked, project_id, presign_downloads, trash_retention_days, immutable_releases, merge_proxy_versions, sign_packages,
			honour_quay_expiry, deploy_target_id, retain_cached_files, skip_metadata_only_findings, upstream_proxy_mode, upstream_proxy_url,
			upstream_proxy_username, upstream_proxy_password_enc, upstream_urls, allow_full_unpublish, login_challenge,
			cache_max_age_days, cache_max_idle_days, npm_audit_upstream) VALUES
			(gen_random_uuid(), $1, $2, $3, $4, $5, NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), $9, $10, $11, $12, $13, $14, $15,
			$16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, COALESCE($29::text[], '{}'), $30, $31, $32, $33, $34)
			RETURNING id, created_at, updated_at`,
		repo.Name,
		repo.Format,
		repo.Description,
		repo.Public,
		repoType,
		repo.UpstreamURL,
		repo.UpstreamUsername,
		repo.UpstreamPasswordEnc,
		repo.CacheTTLSeconds,
		repo.NegativeCacheTTLSeconds,
		repo.MaxStaleSeconds,
		repo.MinAgeHours,
		curationModeOrOff(repo.CurationMode),
		repo.Blocked,
		repo.ProjectID,
		repo.PresignDownloads,
		repo.TrashRetentionDays,
		repo.ImmutableReleases,
		repo.MergeProxyVersions,
		repo.SignPackages,
		repo.HonourQuayExpiry,
		repo.DeployTargetID,
		repo.RetainCachedFiles,
		repo.SkipMetadataOnlyFindings,
		upstreamProxyModeOrInherit(repo.UpstreamProxyMode),
		repo.UpstreamProxyURL,
		repo.UpstreamProxyUsername,
		repo.UpstreamProxyPasswordEnc,
		repo.UpstreamURLs,
		repo.AllowFullUnpublish,
		repo.LoginChallenge,
		repo.CacheMaxAgeDays,
		repo.CacheMaxIdleDays,
		repo.NPMAuditUpstream,
	).Scan(&repo.ID, &repo.CreatedAt, &repo.UpdatedAt)
	if err != nil {
		return fmt.Errorf("failed to create repository: %w", err)
	}

	if err := insertGroupMembers(ctx, tx, repo.ID, memberIDs); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit repository create: %w", err)
	}

	return nil
}

// RepositorySettingsChange is what UpdateRepositorySettings changes besides the
// repository row's settings.
type RepositorySettingsChange struct {
	// ReplaceMembers replaces the group's members with MemberIDs (which may be
	// empty, clearing the group).
	ReplaceMembers bool
	MemberIDs      []string
	// MoveToProjectID, when set, moves the repository (and its usage) to that
	// project in the same transaction.
	MoveToProjectID string
	// SetDeployTarget writes DeployTargetID (nil clears it) as the group's
	// deploy target; false leaves the column as it is. The caller has checked
	// that it is a hosted member of the group after ReplaceMembers.
	SetDeployTarget bool
	DeployTargetID  *string
	// RematchFindings flags the OSV ecosystem of the repository's format for a
	// full re-match: a setting that decides which package versions have findings
	// (skip_metadata_only_findings) changed, and the next pass applies it to the
	// versions already stored.
	RematchFindings bool
	// WriteUpstreamProxy writes the upstream proxy columns of repo (the request
	// set one of them); false keeps the stored ones, so an unrelated change
	// from a stale snapshot cannot revert a concurrent proxy change.
	WriteUpstreamProxy bool
	// WriteAllowFullUnpublish writes allow_full_unpublish of repo; false keeps
	// the stored one, so an unrelated change from a stale snapshot cannot
	// turn it on again.
	WriteAllowFullUnpublish bool
	// WriteLoginChallenge does the same for login_challenge.
	WriteLoginChallenge bool
}

// UpdateRepositorySettings writes the settings of repo, optionally moves it to
// another project and replaces its group members, all in one transaction: a
// failure leaves the repository untouched. The row's project_id is never taken
// from repo (a stale snapshot must not revert a concurrent transfer); only
// change.MoveToProjectID changes it. The project move fails with
// ErrProjectQuotaExceeded or ErrRepositoryNotFound.
func (p *RepositoryStore) UpdateRepositorySettings(ctx context.Context, repo *models.Repository, change RepositorySettingsChange) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if change.MoveToProjectID != "" {
		if err := moveRepositoryTx(ctx, tx, repo.ID, change.MoveToProjectID); err != nil {
			return err
		}
	}

	if err := updateRepositoryRow(ctx, tx, repo, rowWrites{
		upstreamProxy: change.WriteUpstreamProxy, allowFullUnpublish: change.WriteAllowFullUnpublish,
		loginChallenge: change.WriteLoginChallenge,
	}); err != nil {
		return err
	}

	if change.SetDeployTarget {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE repositories SET deploy_target_id = $2 WHERE id = $1`,
			repo.ID,
			change.DeployTargetID,
		); err != nil {
			return fmt.Errorf("failed to set deploy target: %w", err)
		}
	}

	if change.ReplaceMembers {
		if err := replaceGroupMembersTx(ctx, tx, repo.ID, change.MemberIDs); err != nil {
			return err
		}
	}

	if eco, ok := osv.EcosystemOf(repo.Format); ok && change.RematchFindings {
		if _, err := tx.ExecContext(ctx, `INSERT INTO osv_mirror_state (ecosystem, rematch_pending, full_rematch_generation)
			VALUES ($1, true, 1) ON CONFLICT (ecosystem) DO UPDATE SET rematch_pending = true,
			full_rematch_generation = osv_mirror_state.full_rematch_generation + 1`, eco); err != nil {
			return fmt.Errorf("failed to flag the OSV re-match: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit repository update: %w", err)
	}

	return nil
}

func replaceGroupMembersTx(ctx context.Context, tx *sql.Tx, groupRepoID string, memberIDs []string) error {
	// Members sitting in the trash are invisible to the caller (ListGroupMembers
	// skips them), so they are kept and rejoin the group on restore.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM repository_group_members m WHERE m.group_repo_id = $1
		   AND NOT EXISTS (SELECT 1 FROM repositories r WHERE r.id = m.member_repo_id AND r.deleted_at IS NOT NULL)`,
		groupRepoID); err != nil {
		return fmt.Errorf("failed to clear group members: %w", err)
	}

	// Kept members rank after the new list so their old priorities cannot
	// collide with it; on restore they rejoin at the end in their old order.
	if _, err := tx.ExecContext(ctx,
		`UPDATE repository_group_members m SET priority = $2 + k.rn - 1
		   FROM (SELECT member_repo_id, row_number() OVER (ORDER BY priority, created_at, member_repo_id) AS rn
		           FROM repository_group_members WHERE group_repo_id = $1) k
		  WHERE m.group_repo_id = $1 AND m.member_repo_id = k.member_repo_id`,
		groupRepoID, len(memberIDs)); err != nil {
		return fmt.Errorf("failed to renumber kept group members: %w", err)
	}

	if err := insertGroupMembers(ctx, tx, groupRepoID, memberIDs); err != nil {
		return err
	}

	// The deploy target is a member: a member that left the group is no longer one.
	if _, err := tx.ExecContext(ctx,
		`UPDATE repositories g SET deploy_target_id = NULL WHERE g.id = $1 AND g.deploy_target_id IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM repository_group_members m WHERE m.group_repo_id = g.id AND m.member_repo_id = g.deploy_target_id)`,
		groupRepoID); err != nil {
		return fmt.Errorf("failed to unset deploy target: %w", err)
	}

	return nil
}

func insertGroupMembers(ctx context.Context, tx *sql.Tx, groupRepoID string, memberIDs []string) error {
	for priority, memberID := range memberIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO repository_group_members (group_repo_id, member_repo_id, priority) VALUES ($1, $2, $3)`,
			groupRepoID, memberID, priority,
		); err != nil {
			return fmt.Errorf("failed to add group member: %w", err)
		}
	}

	return nil
}

// escapeLike escapes LIKE/ILIKE metacharacters so user input matches literally.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// UniqueViolationConstraint returns the violated constraint/index name when
// err is a unique_violation, and "" otherwise.
func UniqueViolationConstraint(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
		return pgErr.ConstraintName
	}

	return ""
}
