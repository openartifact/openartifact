// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/openartifact/openartifact/internal/curation"

	"github.com/openartifact/openartifact/internal/database/models"
)

// RepositoryStore owns the repositories table: lookup, create/update/delete, the repository flags and the project move.
type RepositoryStore struct{ *core }

// GetRepositoryByName returns the repository with the given name, from the
// auth cache when fresh.
func (p *RepositoryStore) GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error) {
	return cachedPtr(ctx, &p.authCache, &p.authCache.repos, name, cloneRepository, p.GetRepositoryByNameUncached)
}

// cloneRepository copies r with its own list of upstreams.
func cloneRepository(r *models.Repository) *models.Repository {
	cp := cloneShallow(r)
	cp.UpstreamURLs = slices.Clone(r.UpstreamURLs)
	cp.UpstreamKeyURLs = slices.Clone(r.UpstreamKeyURLs)

	return cp
}

func (p *RepositoryStore) GetRepositoryByNameUncached(ctx context.Context, name string) (*models.Repository, error) {
	return p.getRepositoryWhere(ctx, "name", "name = $1", name)
}

// getRepositoryWhere returns the live repository matching the WHERE clause, or nil when there is none.
func (p *RepositoryStore) getRepositoryWhere(ctx context.Context, what, where string, arg any) (*models.Repository, error) {
	r, err := scanRepository(
		p.db.QueryRowContext(ctx, `SELECT `+repoColumns+` FROM repositories WHERE `+where+` AND deleted_at IS NULL`, arg),
	)

	return orNotFound(r, err, "get repository by "+what)
}

// ListPublicRepositoryNames returns the names of all repositories flagged public.
func (p *RepositoryStore) ListPublicRepositoryNames(ctx context.Context) ([]string, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT name FROM repositories WHERE COALESCE(public, false) AND deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("failed to list public repositories: %w", err)
	}

	return collectRows(rows, "failed to scan public repository", "failed to iterate public repositories", scanString)
}

// GetRepositoryByID retrieves a repository by its primary key.
func (p *RepositoryStore) GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error) {
	return p.getRepositoryWhere(ctx, "id", "id = $1", id)
}

// GetRepositoriesByIDs returns the live repositories among ids, keyed by id;
// ids that do not exist (or are in the trash) are absent from the map.
func (p *RepositoryStore) GetRepositoriesByIDs(ctx context.Context, ids []string) (map[string]*models.Repository, error) {
	if len(ids) == 0 {
		return map[string]*models.Repository{}, nil
	}

	rows, err := p.db.QueryContext(ctx,
		`SELECT `+repoColumns+` FROM repositories WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL`, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to get repositories by id: %w", err)
	}

	repos, err := collectRows(rows, "failed to scan repository", "failed to iterate repositories", scanRepository)
	if err != nil {
		return nil, err
	}

	byID := make(map[string]*models.Repository, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
	}

	return byID, nil
}

func (p *RepositoryStore) ListRepositories(ctx context.Context, page, limit int, formatFilter string) ([]*models.Repository, error) {
	offset := (page - 1) * limit

	var (
		rows *sql.Rows
		err  error
	)
	if formatFilter != "" {
		rows, err = p.db.QueryContext(
			ctx,
			`SELECT `+repoColumns+` FROM repositories WHERE format = $1 AND deleted_at IS NULL ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`,
			formatFilter,
			limit,
			offset,
		)
	} else {
		rows, err = p.db.QueryContext(ctx,
			`SELECT `+repoColumns+` FROM repositories WHERE deleted_at IS NULL ORDER BY created_at DESC, id LIMIT $1 OFFSET $2`,
			limit, offset,
		)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list repositories: %w", err)
	}

	return collectRows(rows, "failed to scan repository", "failed to iterate repositories", scanRepository)
}

func (p *RepositoryStore) CountRepositories(ctx context.Context, formatFilter string) (int, error) {
	var (
		count int
		err   error
	)
	if formatFilter != "" {
		err = p.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM repositories WHERE format = $1 AND deleted_at IS NULL`, formatFilter,
		).Scan(&count)
	} else {
		err = p.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM repositories WHERE deleted_at IS NULL`,
		).Scan(&count)
	}

	if err != nil {
		return 0, fmt.Errorf("failed to count repositories: %w", err)
	}

	return count, nil
}

func (p *RepositoryStore) UpdateRepository(ctx context.Context, repo *models.Repository) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	return p.inTx(ctx, func(tx *sql.Tx) error {
		err := updateRepositoryRow(
			ctx,
			tx,
			repo,
			rowWrites{project: true, upstreamProxy: true, allowFullUnpublish: true, loginChallenge: true},
		)
		if errors.Is(err, ErrRepositoryNotFound) {
			return nil // a missing or trashed repository is left alone
		}

		return err
	})
}

// rowWrites names the repository columns updateRepositoryRow writes besides
// the settings every update carries.
type rowWrites struct {
	project            bool // project_id
	upstreamProxy      bool // upstream_proxy_mode, _url, _username, _password_enc
	allowFullUnpublish bool // allow_full_unpublish
	loginChallenge     bool // login_challenge
}

// updateRepositoryRow writes the settings of repo. When the upstream URL,
// username or password of a proxy repository changes, it also drops the
// repository's proxy cache rows (cached metadata and negative entries
// included): they describe the old upstream, and a 404 or a document it served
// must not outlive the change. A repository that retains its cached files
// keeps the rows of those files: they are permanent by the repository's own
// setting, so only its negative entries are dropped. Cached blobs are
// reclaimed by the blob cleanup.
//
// The row is locked first and the cache rows go in a statement of their own,
// because a fetch from the old upstream may be storing its file right now
// (UpsertProxyCacheEntry takes a share lock on the same row). One that came
// first is committed when the lock is granted, and only a later statement sees
// its row; one that comes after waits, finds the new upstream and writes
// nothing.
//
// The columns in rowWrites are written only when their flag is set: a settings
// update from a stale snapshot must not revert a concurrent project transfer, a
// concurrent change of the upstream proxy (routing and credentials), of
// allow_full_unpublish or of login_challenge.
//
// A missing or trashed repository is ErrRepositoryNotFound.
func updateRepositoryRow(ctx context.Context, tx *sql.Tx, repo *models.Repository, w rowWrites) error {
	var upstreamChanged bool

	err := tx.QueryRowContext(
		ctx,
		`SELECT upstream_url IS DISTINCT FROM NULLIF($2,'')
		     OR upstream_username IS DISTINCT FROM NULLIF($3,'')
		     OR upstream_password_enc IS DISTINCT FROM NULLIF($4,'')
		     OR upstream_urls IS DISTINCT FROM COALESCE($5::text[], '{}')
		   FROM repositories WHERE id = $1 AND deleted_at IS NULL FOR NO KEY UPDATE`,
		repo.ID,
		repo.UpstreamURL,
		repo.UpstreamUsername,
		repo.UpstreamPasswordEnc,
		repo.UpstreamURLs,
	).Scan(&upstreamChanged)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRepositoryNotFound
	}

	if err != nil {
		return fmt.Errorf("failed to lock repository: %w", err)
	}

	// These columns are read back: when they were not written, repo gets
	// the stored ones, so the caller answers with what the row holds.
	if err := tx.QueryRowContext(
		ctx,
		`UPDATE repositories SET description = $1, public = $2, repo_type = $3, upstream_url = NULLIF($4,''), upstream_username =
			NULLIF($5,''), upstream_password_enc = NULLIF($6,''), cache_ttl_seconds = $7, negative_cache_ttl_seconds = $8,
			max_stale_seconds = $9, blocked = $10, project_id = CASE WHEN $20::boolean THEN $11 ELSE project_id END, trash_retention_days = $12,
			immutable_releases = $13, presign_downloads = $15, merge_proxy_versions = $16, sign_packages = $17, updated_at = now(),
			min_age_hours = $18, curation_mode = $19, honour_quay_expiry = $21, retain_cached_files = $22,
			cache_max_age_days = $34, cache_max_idle_days = $35, npm_audit_upstream = $36, upstream_key_urls = COALESCE($37::text[], '{}'),
			skip_metadata_only_findings = $23, upstream_urls = COALESCE($29::text[], '{}'),
			allow_full_unpublish = CASE WHEN $31::boolean THEN $30 ELSE allow_full_unpublish END,
			login_challenge = CASE WHEN $33::boolean THEN $32 ELSE login_challenge END,
			upstream_proxy_mode = CASE WHEN $28::boolean THEN $24 ELSE upstream_proxy_mode END,
			upstream_proxy_url = CASE WHEN $28::boolean THEN $25 ELSE upstream_proxy_url END,
			upstream_proxy_username = CASE WHEN $28::boolean THEN $26 ELSE upstream_proxy_username END,
			upstream_proxy_password_enc = CASE WHEN $28::boolean THEN $27 ELSE upstream_proxy_password_enc END
			WHERE id = $14 AND deleted_at IS NULL
			RETURNING upstream_proxy_mode, upstream_proxy_url, upstream_proxy_username, upstream_proxy_password_enc,
				allow_full_unpublish, login_challenge`,
		repo.Description,
		repo.Public,
		repo.RepoType,
		repo.UpstreamURL,
		repo.UpstreamUsername,
		repo.UpstreamPasswordEnc,
		repo.CacheTTLSeconds,
		repo.NegativeCacheTTLSeconds,
		repo.MaxStaleSeconds,
		repo.Blocked,
		repo.ProjectID,
		repo.TrashRetentionDays,
		repo.ImmutableReleases,
		repo.ID,
		repo.PresignDownloads,
		repo.MergeProxyVersions,
		repo.SignPackages,
		repo.MinAgeHours,
		curationModeOrOff(repo.CurationMode),
		w.project,
		repo.HonourQuayExpiry,
		repo.RetainCachedFiles,
		repo.SkipMetadataOnlyFindings,
		upstreamProxyModeOrInherit(repo.UpstreamProxyMode),
		repo.UpstreamProxyURL,
		repo.UpstreamProxyUsername,
		repo.UpstreamProxyPasswordEnc,
		w.upstreamProxy,
		repo.UpstreamURLs,
		repo.AllowFullUnpublish,
		w.allowFullUnpublish,
		repo.LoginChallenge,
		w.loginChallenge,
		repo.CacheMaxAgeDays,
		repo.CacheMaxIdleDays,
		repo.NPMAuditUpstream,
		repo.UpstreamKeyURLs,
	).Scan(&repo.UpstreamProxyMode, &repo.UpstreamProxyURL, &repo.UpstreamProxyUsername, &repo.UpstreamProxyPasswordEnc,
		&repo.AllowFullUnpublish, &repo.LoginChallenge); err != nil {
		return fmt.Errorf("failed to update repository: %w", err)
	}

	if !upstreamChanged {
		return nil
	}

	if _, err := tx.ExecContext(
		ctx,
		`WITH held AS (
			UPDATE proxy_cache_entries e
			SET blob_key = NULL, content_type = NULL, status_code = 404, size_bytes = 0,
			    expires_at = 'epoch', updated_at = now()
			WHERE e.repository_id = $1 AND NOT ($2::boolean AND e.blob_key IS NOT NULL) AND `+ProxyCacheQuarantined+`
		)
		DELETE FROM proxy_cache_entries e
		WHERE e.repository_id = $1 AND NOT ($2::boolean AND e.blob_key IS NOT NULL) AND NOT `+ProxyCacheQuarantined,
		repo.ID,
		repo.RetainCachedFiles,
	); err != nil {
		return fmt.Errorf("failed to clear the proxy cache: %w", err)
	}

	return nil
}

// DeleteRepository removes a repository, everything it contains and the
// principals and permission targets the Quay-compatible API created in it.
func (p *RepositoryStore) DeleteRepository(ctx context.Context, id string) error {
	// Cached auth lookups must not outlive this write.
	defer p.authCache.invalidate()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete repository: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Blocks a Quay object from being created while the existing ones go.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM repositories WHERE id = $1 FOR UPDATE`, id); err != nil {
		return fmt.Errorf("lock repository: %w", err)
	}

	dropped, err := dropQuayState(ctx, tx, id)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM repositories WHERE id = $1`, id); err != nil {
		return fmt.Errorf("failed to delete repository: %w", err)
	}

	if dropped {
		if err := revokeExcessProjectTokens(ctx, tx, ""); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete repository: %w", err)
	}

	return nil
}

func (p *RepositoryStore) CreateRepository(ctx context.Context, repo *models.Repository) error {
	// A new repository joins the readable set of whoever's grants match it.
	defer p.authCache.invalidate()

	repoType := repo.RepoType
	if repoType == "" {
		repoType = "hosted"
	}

	return p.db.QueryRowContext(
		ctx,
		`INSERT INTO repositories (id, name, format, description, public, repo_type, upstream_url, upstream_username,
			upstream_password_enc, cache_ttl_seconds, negative_cache_ttl_seconds, max_stale_seconds, min_age_hours, curation_mode,
			blocked, project_id, trash_retention_days, immutable_releases, presign_downloads, allow_full_unpublish, merge_proxy_versions,
			sign_packages, honour_quay_expiry, retain_cached_files, skip_metadata_only_findings, upstream_proxy_mode, upstream_proxy_url,
			upstream_proxy_username, upstream_proxy_password_enc, upstream_urls, login_challenge, cache_max_age_days,
			cache_max_idle_days, npm_audit_upstream, upstream_key_urls)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, NULLIF($6,''), NULLIF($7,''),
			NULLIF($8,''), $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24,
			$25, $26, $27, $28, COALESCE($29::text[], '{}'), $30, $31, $32, $33, COALESCE($34::text[], '{}')) RETURNING id, created_at, updated_at`,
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
		repo.TrashRetentionDays,
		repo.ImmutableReleases,
		repo.PresignDownloads,
		repo.AllowFullUnpublish,
		repo.MergeProxyVersions,
		repo.SignPackages,
		repo.HonourQuayExpiry,
		repo.RetainCachedFiles,
		repo.SkipMetadataOnlyFindings,
		upstreamProxyModeOrInherit(repo.UpstreamProxyMode),
		repo.UpstreamProxyURL,
		repo.UpstreamProxyUsername,
		repo.UpstreamProxyPasswordEnc,
		repo.UpstreamURLs,
		repo.LoginChallenge,
		repo.CacheMaxAgeDays,
		repo.CacheMaxIdleDays,
		repo.NPMAuditUpstream,
		repo.UpstreamKeyURLs,
	).Scan(&repo.ID, &repo.CreatedAt, &repo.UpdatedAt)
}

// upstreamProxyModeOrInherit is mode, or "inherit" for a model that never set it.
func upstreamProxyModeOrInherit(mode string) string {
	if mode == "" {
		return models.UpstreamProxyInherit
	}

	return mode
}

// curationModeOrOff is mode, or "off" for a model that never set it.
func curationModeOrOff(mode string) string {
	if mode == "" {
		return curation.ModeOff
	}

	return mode
}
