// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/openartifact/openartifact/internal/database/models"
)

// ProxyCacheQuarantined is the condition on proxy_cache_entries e under which
// its cached file is quarantined. The quarantine is anchored on the row id, so
// no eviction or cleanup may delete such a row.
const ProxyCacheQuarantined = `EXISTS (
		SELECT 1
		FROM artifact_refs ref
		JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
		WHERE ref.repository_id = e.repository_id
		  AND ref.artifact_path = e.id::text
		  AND (
			EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
			OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
			OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
		  )
	)`

// proxyCacheRemovable is the condition on proxy_cache_entries e under which a
// row is a cached file retention or an administrator may remove: not a negative
// entry, not an internal sidecar (models.ProxySidecarPrefix, which verifies the
// refetch of another file), and not held by a quarantine recorded against the
// row's own id. A refetch gets a new id, so removing such a row would lift the
// quarantine.
const proxyCacheRemovable = `e.blob_key IS NOT NULL
	AND NOT starts_with(e.cache_key, '` + models.ProxySidecarPrefix + `')
	AND NOT ` + ProxyCacheQuarantined

// proxyCacheDue is the retention condition on proxy_cache_entries e for the
// settings maxAge and maxIdle (SQL integer expressions, NULL = off; a NULL
// setting makes its comparison unknown, so it deletes nothing). Entries written
// before the fill or download time was recorded fall back to the older
// timestamps.
func proxyCacheDue(maxAge, maxIdle string) string {
	return `(COALESCE(e.filled_at, e.created_at) < now() - make_interval(days => ` + maxAge + `)
		OR COALESCE(e.last_downloaded_at, e.filled_at, e.created_at) < now() - make_interval(days => ` + maxIdle + `))`
}

// ProxyRetentionUsage counts the cached files of the repository that the
// settings maxAgeDays and maxIdleDays (nil = off) would delete now, and their
// size. Nothing is changed.
func (p *ProxyCacheStore) ProxyRetentionUsage(ctx context.Context, repoID string, maxAgeDays, maxIdleDays *int) (int64, int64, error) {
	var files, bytes int64

	err := p.db.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(sum(e.size_bytes), 0)::bigint
		FROM proxy_cache_entries e
		WHERE e.repository_id = $1
		  AND `+proxyCacheDue("$2::int", "$3::int")+`
		  AND `+proxyCacheRemovable, repoID, maxAgeDays, maxIdleDays).Scan(&files, &bytes)
	if err != nil {
		return 0, 0, fmt.Errorf("count retention candidates: %w", err)
	}

	return files, bytes, nil
}

// DeleteRetainedProxyCacheEntries deletes up to limit cached files that the
// retention settings of their repository no longer keep, and returns the blob
// key of each deleted row (the caller reclaims the unreferenced ones). The
// condition is evaluated again by the DELETE, so a file downloaded after it was
// selected stays.
func (p *ProxyCacheStore) DeleteRetainedProxyCacheEntries(ctx context.Context, limit int) ([]string, error) {
	due := proxyCacheDue("r.cache_max_age_days", "r.cache_max_idle_days")

	//nolint:gosec // G202: the concatenated conditions are constants
	rows, err := p.db.QueryContext(ctx, `
		WITH victims AS (
			SELECT e.id
			FROM repositories r
			JOIN proxy_cache_entries e ON e.repository_id = r.id
			WHERE r.deleted_at IS NULL
			  AND (r.cache_max_age_days IS NOT NULL OR r.cache_max_idle_days IS NOT NULL)
			  AND `+due+`
			  AND `+proxyCacheRemovable+`
			LIMIT $1
			FOR UPDATE OF e SKIP LOCKED
		)
		DELETE FROM proxy_cache_entries e
		USING victims v, repositories r
		WHERE e.id = v.id AND r.id = e.repository_id AND r.deleted_at IS NULL
		  AND `+due+`
		RETURNING e.blob_key`, limit)
	if err != nil {
		return nil, fmt.Errorf("delete retained proxy cache entries: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var keys []string

	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("scan deleted proxy cache entry: %w", err)
		}

		keys = append(keys, k)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delete retained proxy cache entries: %w", err)
	}

	return keys, nil
}

// GetProxyCacheFile returns the removable or quarantine-held cached file id of
// the repository, or nil when the repository has no such cached file.
func (p *ProxyCacheStore) GetProxyCacheFile(ctx context.Context, repoID, id string) (*models.ProxyCacheKey, error) {
	f := &models.ProxyCacheKey{ID: id, RepositoryID: repoID}

	err := p.db.QueryRowContext(ctx, `
		SELECT e.cache_key FROM proxy_cache_entries e
		WHERE e.repository_id = $1 AND e.id = $2 AND e.blob_key IS NOT NULL
		  AND NOT starts_with(e.cache_key, '`+models.ProxySidecarPrefix+`')`, repoID, id).Scan(&f.CacheKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // not-found pattern, as GetProxyCacheEntry
	}

	if err != nil {
		return nil, fmt.Errorf("get proxy cache file: %w", err)
	}

	return f, nil
}

// ListProxyCacheFiles pages the cached files of the repository whose cache key
// starts with prefix and sorts after `after`, in cache key order.
func (p *ProxyCacheStore) ListProxyCacheFiles(
	ctx context.Context,
	repoID, prefix, after string,
	limit int,
) ([]models.ProxyCacheKey, error) {
	//nolint:gosec // G202: the concatenated prefix is a constant
	rows, err := p.db.QueryContext(ctx, `
		SELECT e.id::text, e.cache_key FROM proxy_cache_entries e
		WHERE e.repository_id = $1 AND e.blob_key IS NOT NULL AND starts_with(e.cache_key, $2) AND e.cache_key > $3
		  AND NOT starts_with(e.cache_key, '`+models.ProxySidecarPrefix+`')
		ORDER BY e.cache_key
		LIMIT $4`, repoID, prefix, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list proxy cache files: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var files []models.ProxyCacheKey

	for rows.Next() {
		f := models.ProxyCacheKey{RepositoryID: repoID}
		if err := rows.Scan(&f.ID, &f.CacheKey); err != nil {
			return nil, fmt.Errorf("scan proxy cache file: %w", err)
		}

		files = append(files, f)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list proxy cache files: %w", err)
	}

	return files, nil
}

// DeleteProxyCacheFiles removes the cached files ids of the repository, leaving
// those a quarantine holds, and returns the blob key and size of each removed
// row.
func (p *ProxyCacheStore) DeleteProxyCacheFiles(ctx context.Context, repoID string, ids []string) ([]models.RemovedProxyCacheFile, error) {
	rows, err := p.db.QueryContext(ctx, `
		DELETE FROM proxy_cache_entries e
		WHERE e.repository_id = $1 AND e.id = ANY($2::uuid[])
		  AND `+proxyCacheRemovable+`
		RETURNING e.blob_key, e.size_bytes`, repoID, ids)
	if err != nil {
		return nil, fmt.Errorf("delete proxy cache files: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var removed []models.RemovedProxyCacheFile

	for rows.Next() {
		var f models.RemovedProxyCacheFile
		if err := rows.Scan(&f.BlobKey, &f.SizeBytes); err != nil {
			return nil, fmt.Errorf("scan removed proxy cache file: %w", err)
		}

		removed = append(removed, f)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delete proxy cache files: %w", err)
	}

	return removed, nil
}
