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
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// Errors of project token creation.
var (
	// ErrProjectTokenLimit: the project already has the maximum of active tokens.
	ErrProjectTokenLimit = errors.New("project token limit reached")
	// ErrProjectTokenName: an active token of the project already has the name.
	ErrProjectTokenName = errors.New("project token name already in use")
	// ErrProjectTokenRole: the creator does not hold the token's role.
	ErrProjectTokenRole = errors.New("token role exceeds the creator's role")
)

// ProjectTokenSpec describes a project token to mint.
type ProjectTokenSpec struct {
	ProjectID string
	// ProjectSlug seeds the service user's name.
	ProjectSlug string
	Name        string
	// Role is the token's project role (viewer or developer).
	Role      string
	CreatedBy string
	TokenHash string
	ExpiresAt *time.Time
	// MaxActive caps the active (not revoked) tokens of the project.
	MaxActive int
}

// CreateProjectToken creates, in one transaction that holds the project row
// lock, the service user, its membership with the token's role and the deploy
// token. The creator's role is judged here, under the locks that every write
// able to lower it also needs. It returns ErrProjectNotFound,
// ErrProjectTokenRole, ErrProjectTokenLimit or ErrProjectTokenName when the
// token cannot be minted.
func (p *ProjectStore) CreateProjectToken(ctx context.Context, spec ProjectTokenSpec) (*models.Token, error) {
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin project token: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := checkTokenCreator(ctx, tx, spec); err != nil {
		return nil, err
	}

	var active int

	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM auth_tokens WHERE project_id = $1 AND revoked_at IS NULL`, spec.ProjectID,
	).Scan(&active); err != nil {
		return nil, fmt.Errorf("count project tokens: %w", err)
	}

	if spec.MaxActive > 0 && active >= spec.MaxActive {
		return nil, ErrProjectTokenLimit
	}

	var taken bool

	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM auth_tokens WHERE project_id = $1 AND name = $2 AND revoked_at IS NULL)`,
		spec.ProjectID, spec.Name,
	).Scan(&taken); err != nil {
		return nil, fmt.Errorf("check project token name: %w", err)
	}

	if taken {
		return nil, ErrProjectTokenName
	}

	var userID string

	if err := tx.QueryRowContext(ctx,
		`INSERT INTO auth_users (username, disabled, kind, project_id)
		VALUES ('svc-' || $1 || '-' || substr(replace(gen_random_uuid()::text, '-', ''), 1, 10), false, 'service', $2)
		RETURNING id`,
		spec.ProjectSlug, spec.ProjectID,
	).Scan(&userID); err != nil {
		return nil, fmt.Errorf("create service user: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO project_members (project_id, user_id, role) VALUES ($1, $2, $3)`,
		spec.ProjectID, userID, spec.Role,
	); err != nil {
		return nil, fmt.Errorf("add service user to project: %w", err)
	}

	token := &models.Token{
		UserID: userID, Name: spec.Name, Kind: "deploy", TokenHash: spec.TokenHash, Scopes: []string{},
		ExpiresAt: spec.ExpiresAt, ProjectID: &spec.ProjectID, CreatedBy: &spec.CreatedBy, ProjectRole: &spec.Role,
	}

	if err := tx.QueryRowContext(ctx,
		`INSERT INTO auth_tokens (user_id, name, kind, token_hash, scopes, expires_at, project_id, created_by, project_role)
		VALUES ($1, $2, 'deploy', $3, '[]'::jsonb, $4, $5, $6, $7)
		RETURNING id, created_at`,
		userID, spec.Name, spec.TokenHash, spec.ExpiresAt, spec.ProjectID, spec.CreatedBy, spec.Role,
	).Scan(&token.ID, &token.CreatedAt); err != nil {
		if IsUniqueViolation(err) {
			return nil, ErrProjectTokenName
		}

		return nil, fmt.Errorf("create project token: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit project token: %w", err)
	}

	return token, nil
}

// checkTokenCreator locks the creator and the project for the rest of the
// transaction and reports whether the creator may mint a token of spec.Role.
//
// The creator's row is locked first, so that disabling or deleting the user
// waits for the token or is seen here. The project lock covers its members and
// groups, and the revocation lock covers group memberships and permission
// targets.
func checkTokenCreator(ctx context.Context, tx *sql.Tx, spec ProjectTokenSpec) error {
	var disabled bool

	err := tx.QueryRowContext(ctx, `SELECT disabled FROM auth_users WHERE id = $1 FOR SHARE`, spec.CreatedBy).Scan(&disabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && disabled) {
		return ErrProjectTokenRole
	}

	if err != nil {
		return fmt.Errorf("lock token creator: %w", err)
	}

	if _, err := lockProject(ctx, tx, spec.ProjectID); err != nil {
		return err
	}

	admins, err := lockProjectRoles(ctx, tx)
	if err != nil {
		return err
	}

	var rank int

	if err := tx.QueryRowContext(ctx,
		heldProjectRolesSQL+` SELECT COALESCE(max(r), 0) FROM held WHERE project_id = $2::uuid AND user_id = $3::uuid`,
		admins, spec.ProjectID, spec.CreatedBy,
	).Scan(&rank); err != nil {
		return fmt.Errorf("read token creator role: %w", err)
	}

	if models.ProjectRoleRank(spec.Role) > rank {
		return ErrProjectTokenRole
	}

	return nil
}

// lockProjectRoles takes the advisory lock that serialises the checks of
// project tokens against their creators' roles, and returns the global admins.
func lockProjectRoles(ctx context.Context, tx *sql.Tx) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('openartifact.project-token-revocation'))`); err != nil {
		return nil, fmt.Errorf("lock project token revocation: %w", err)
	}

	return globalAdminIDs(ctx, tx)
}

// heldProjectRolesSQL defines held(project_id, user_id, r): the project role
// ranks users hold by recorded ownership, membership, group attachment or as
// global admins ($1). Ranks mirror models.ProjectRoleRank (viewer 1 .. owner 4).
const heldProjectRolesSQL = `WITH held AS (
	SELECT p.id AS project_id, p.owner_id AS user_id, 4 AS r
	FROM projects p WHERE p.owner_id IS NOT NULL
	UNION ALL
	SELECT pm.project_id, pm.user_id,
	       CASE pm.role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
	FROM project_members pm
	UNION ALL
	SELECT pg.project_id, ug.user_id,
	       CASE pg.role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
	FROM project_groups pg JOIN auth_user_groups ug ON ug.group_id = pg.group_id
	UNION ALL
	-- Global admins are implicit owners of every project.
	SELECT p.id, a.user_id::uuid, 4
	FROM projects p CROSS JOIN unnest($1::text[]) AS a(user_id)
)`

// ListProjectTokens returns the project's tokens that are not revoked, newest
// first. createdBy limits them to the tokens minted by that user.
func (p *ProjectStore) ListProjectTokens(ctx context.Context, projectID string, createdBy *string) ([]*models.Token, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT `+tokenColumns+` FROM `+tokenFrom+`
		WHERE t.project_id = $1 AND t.revoked_at IS NULL AND ($2::uuid IS NULL OR t.created_by = $2)
		ORDER BY t.created_at DESC, t.id`,
		projectID, createdBy,
	)
	if err != nil {
		return nil, fmt.Errorf("list project tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tokens []*models.Token

	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan project token: %w", err)
		}

		tokens = append(tokens, t)
	}

	return tokens, rows.Err()
}

// RevokeProjectToken revokes a token of the project and disables its service
// user in one transaction; the auth cache is dropped so the token stops working
// at once. It reports false when the project has no such active token.
func (p *ProjectStore) RevokeProjectToken(ctx context.Context, projectID, tokenID string) (bool, error) {
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin project token revoke: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var userID string

	err = tx.QueryRowContext(ctx,
		`UPDATE auth_tokens SET revoked_at = now()
		WHERE id = $1 AND project_id = $2 AND revoked_at IS NULL RETURNING user_id`,
		tokenID, projectID,
	).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("revoke project token: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE auth_users SET disabled = true WHERE id = $1 AND kind = 'service'`, userID); err != nil {
		return false, fmt.Errorf("disable service user: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit project token revoke: %w", err)
	}

	return true, nil
}

// revokeProjectTokensOf revokes the project tokens minted by creatorID (in
// projectID, or in every project when empty) and disables their service
// users. It runs inside the caller's transaction so the revocation commits
// with the change that caused it: the creator leaving the project, being
// disabled or deleted.
func revokeProjectTokensOf(ctx context.Context, tx *sql.Tx, creatorID, projectID string) error {
	_, err := tx.ExecContext(ctx,
		`WITH revoked AS (
			UPDATE auth_tokens SET revoked_at = now()
			WHERE created_by = $1 AND project_id IS NOT NULL AND revoked_at IS NULL
			  AND ($2 = '' OR project_id = $2::uuid)
			RETURNING user_id)
		UPDATE auth_users SET disabled = true WHERE id IN (SELECT user_id FROM revoked) AND kind = 'service'`,
		creatorID, projectID)
	if err != nil {
		return fmt.Errorf("revoke project tokens of creator: %w", err)
	}

	return nil
}

// revokeExcessProjectTokens revokes the live project tokens whose role outranks
// what their creator still holds in that project (recorded owner, membership,
// or group attachment), and disables the service accounts behind them. It
// runs in the caller's transaction after any change that can lower a user's
// project role: demotion, group detachment, group membership removal. An empty
// projectID checks every project.
//
// The advisory lock serialises the check: of two concurrent changes that each
// leave the other's grant in place, the second one sees the first committed.
func revokeExcessProjectTokens(ctx context.Context, tx *sql.Tx, projectID string) error {
	admins, err := lockProjectRoles(ctx, tx)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx,
		heldProjectRolesSQL+`, revoked AS (
			UPDATE auth_tokens t SET revoked_at = now()
			WHERE t.project_id IS NOT NULL AND t.revoked_at IS NULL AND t.created_by IS NOT NULL
			  AND ($2 = '' OR t.project_id = $2::uuid)
			  AND CASE t.project_role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
			      > COALESCE((SELECT max(h.r) FROM held h WHERE h.project_id = t.project_id AND h.user_id = t.created_by), 0)
			RETURNING user_id)
		UPDATE auth_users SET disabled = true WHERE id IN (SELECT user_id FROM revoked) AND kind = 'service'`,
		admins, projectID)
	if err != nil {
		return fmt.Errorf("revoke project tokens above creator role: %w", err)
	}

	return nil
}

// globalAdminIDs returns the users who hold, directly or through a group, a
// target that makes them global admins. The patterns are judged in Go, like the
// permission evaluator judges them; SQL cannot.
func globalAdminIDs(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT a.user_id::text, pt.repository_filter, pt.path_pattern, array_to_string(pt.actions, ',')
		FROM (
			SELECT principal_id AS user_id, permission_target_id FROM permission_assignments WHERE principal_type = 'user'
			UNION
			SELECT ug.user_id, pa.permission_target_id
			FROM permission_assignments pa JOIN auth_user_groups ug ON ug.group_id = pa.principal_id
			WHERE pa.principal_type = 'group'
		) a
		JOIN permission_targets pt ON pt.id = a.permission_target_id
		WHERE 'manage' = ANY(pt.actions)`)
	if err != nil {
		return nil, fmt.Errorf("list global admins: %w", err)
	}
	defer func() { _ = rows.Close() }()

	admins := []string{}

	for rows.Next() {
		var (
			id, actions string
			target      models.PermissionTarget
		)

		if err := rows.Scan(&id, &target.RepositoryFilter, &target.PathPattern, &actions); err != nil {
			return nil, fmt.Errorf("scan global admin: %w", err)
		}

		target.Actions = strings.Split(actions, ",")
		if target.GrantsGlobalAdmin() {
			admins = append(admins, id)
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list global admins: %w", err)
	}

	return admins, nil
}
