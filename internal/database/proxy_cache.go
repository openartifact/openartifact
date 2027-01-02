// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// ProxyCacheStore owns the proxy cache entries.
type ProxyCacheStore struct{ *core }

func (p *ProxyCacheStore) GetProxyCacheEntry(ctx context.Context, repoID, cacheKey string) (*models.ProxyCacheEntry, error) {
	row, err := p.q.GetProxyCacheEntry(ctx, dbsqlc.GetProxyCacheEntryParams{
		RepositoryID: repoID,
		CacheKey:     cacheKey,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get proxy cache entry: %w", err)
	}

	release, err := decodeProxyRelease(row.ReleaseIdentity)
	if err != nil {
		return nil, fmt.Errorf("failed to read release of proxy cache entry: %w", err)
	}

	return &models.ProxyCacheEntry{
		Release:      release,
		ID:           row.ID,
		RepositoryID: row.RepositoryID,
		CacheKey:     row.CacheKey,
		BlobKey:      row.BlobKey,
		ContentType:  row.ContentType,
		StatusCode:   int(row.StatusCode),
		SizeBytes:    row.SizeBytes,
		HitCount:     int(row.HitCount),
		LastHitAt:    row.LastHitAt,
		ExpiresAt:    row.ExpiresAt,
		UpstreamGone: row.UpstreamGone,
		CreatedAt:    row.CreatedAt,
		UpdatedAt:    row.UpdatedAt,
		Origin: proxyOrigin(
			row.FilledAt, row.FilledActorType, row.FilledBy, row.FilledTokenID, row.FilledIp, row.FilledUserAgent),
		LastDownloadedAt: row.LastDownloadedAt,
	}, nil
}

func decodeProxyRelease(stored string) (*models.ProxyRelease, error) {
	if stored == "" {
		return nil, nil //nolint:nilnil // nothing recorded
	}

	var release models.ProxyRelease
	if err := json.Unmarshal([]byte(stored), &release); err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the caller
	}

	return &release, nil
}

// proxyOrigin assembles the recorded origin of a cache entry; nil when none was
// recorded (a file cached before the origin was).
func proxyOrigin(filledAt *time.Time, actor, by, tokenID, ip, userAgent *string) *models.ProxyCacheOrigin {
	if filledAt == nil || actor == nil {
		return nil
	}

	return &models.ProxyCacheOrigin{
		FilledAt:  *filledAt,
		ActorType: *actor,
		Username:  derefStr(by),
		TokenID:   derefStr(tokenID),
		IP:        derefStr(ip),
		UserAgent: derefStr(userAgent),
	}
}

// GetProxyCacheProvenance returns the origin of the live cached file with the
// given entry id of a repository, nil when the repository has no such file.
func (p *ProxyCacheStore) GetProxyCacheProvenance(ctx context.Context, repoID, id string) (*models.ProxyCacheProvenance, error) {
	if !isUUID(id) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	row, err := p.q.GetProxyCacheOrigin(ctx, dbsqlc.GetProxyCacheOriginParams{RepoID: repoID, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get proxy cache origin: %w", err)
	}

	return &models.ProxyCacheProvenance{
		ID: row.ID, CacheKey: row.CacheKey, CachedAt: row.CreatedAt,
		Origin: proxyOrigin(
			row.FilledAt, row.FilledActorType, row.FilledBy, row.FilledTokenID, row.FilledIp, row.FilledUserAgent),
		LastDownloadedAt: row.LastDownloadedAt,
	}, nil
}

// TouchProxyCacheDownload records that the cached file was served now, unless
// it was recorded less than minAge ago.
func (p *ProxyCacheStore) TouchProxyCacheDownload(ctx context.Context, id string, minAge time.Duration) error {
	if err := p.q.TouchProxyCacheDownload(ctx, dbsqlc.TouchProxyCacheDownloadParams{
		ID: id, MinAgeSeconds: int32(minAge / time.Second), //nolint:gosec // G115: the callers' throttle is a small constant
	}); err != nil {
		return fmt.Errorf("failed to touch proxy cache download: %w", err)
	}

	return nil
}

// ListProxyVersionFiles implements OSVMirror.
func (p *ProxyCacheStore) ListProxyVersionFiles(ctx context.Context, repoID, prefix string, limit int) ([]models.ProxyCacheKey, error) {
	rows, err := p.q.ListProxyVersionFiles(ctx, dbsqlc.ListProxyVersionFilesParams{
		RepoID: repoID, Prefix: prefix, MaxFiles: int32(limit), //nolint:gosec // G115: the callers' limits are small constants
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list proxy version files: %w", err)
	}

	files := make([]models.ProxyCacheKey, len(rows))
	for i, r := range rows {
		files[i] = models.ProxyCacheKey{ID: r.ID, RepositoryID: repoID, CacheKey: r.CacheKey}
	}

	return files, nil
}

// ListCachedProxyKeys lists the cache keys of the cached files of a repository
// that start with prefix, at most limit of them.
func (p *ProxyCacheStore) ListCachedProxyKeys(ctx context.Context, repoID, prefix string, limit int) ([]string, error) {
	keys, err := p.q.ListCachedProxyKeys(ctx, dbsqlc.ListCachedProxyKeysParams{
		RepoID:  repoID,
		Prefix:  prefix,
		MaxKeys: int32(limit), //nolint:gosec // G115: the callers' limits are small constants
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list cached proxy keys: %w", err)
	}

	return keys, nil
}

// ListCachedProxyFiles pages the cached files of the repository that sort after
// the cache key `after`, in cache key order.
func (p *ProxyCacheStore) ListCachedProxyFiles(
	ctx context.Context, repoID, after string, limit int,
) ([]models.CachedProxyFile, error) {
	//nolint:gosec // G202: the concatenated prefix is a constant
	rows, err := p.db.QueryContext(ctx, `
		SELECT e.id::text, e.cache_key, e.size_bytes, e.created_at, e.last_downloaded_at
		FROM proxy_cache_entries e
		WHERE e.repository_id = $1 AND e.cache_key > $2 AND e.status_code = 200 AND e.blob_key IS NOT NULL
		  AND NOT starts_with(e.cache_key, '`+models.ProxySidecarPrefix+`')
		ORDER BY e.cache_key
		LIMIT $3`, repoID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list cached proxy files: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var files []models.CachedProxyFile

	for rows.Next() {
		var f models.CachedProxyFile
		if err := rows.Scan(&f.ID, &f.CacheKey, &f.SizeBytes, &f.CachedAt, &f.LastDownloadedAt); err != nil {
			return nil, fmt.Errorf("scan cached proxy file: %w", err)
		}

		files = append(files, f)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list cached proxy files: %w", err)
	}

	return files, nil
}

// maxNegativeProxyEntriesPerRepo bounds the live 404 rows one proxy repository
// may hold; beyond it new missing paths are simply not negative-cached.
const maxNegativeProxyEntriesPerRepo = 10000

// UpsertProxyCacheEntry records a cached file or 404. When the repository's
// upstream is no longer entry.Upstream, nothing is written, entry is left
// unchanged (a new one keeps its empty ID) and there is no error: the caller may
// still answer the request that fetched the file, but no later one may be
// answered from it.
func (p *ProxyCacheStore) UpsertProxyCacheEntry(ctx context.Context, entry *models.ProxyCacheEntry) error {
	if entry.StatusCode == http.StatusNotFound && entry.BlobKey == "" {
		if err := p.q.UpsertNegativeProxyCacheEntry(ctx, dbsqlc.UpsertNegativeProxyCacheEntryParams{
			RepositoryID: entry.RepositoryID,
			CacheKey:     entry.CacheKey,
			ExpiresAt:    entry.ExpiresAt,
			Limit:        maxNegativeProxyEntriesPerRepo,
			Column5:      entry.Upstream.URL,
			Column6:      entry.Upstream.Username,
			Column7:      entry.Upstream.PasswordEnc,
		}); err != nil {
			return fmt.Errorf("failed to upsert negative proxy cache entry: %w", err)
		}

		return nil
	}

	var origin models.ProxyCacheOrigin
	if entry.Origin != nil {
		origin = *entry.Origin
	}

	var filledAt *time.Time
	if !origin.FilledAt.IsZero() {
		filledAt = &origin.FilledAt
	}

	var release []byte

	if entry.Release != nil {
		var err error
		if release, err = json.Marshal(entry.Release); err != nil {
			return fmt.Errorf("failed to encode release of proxy cache entry: %w", err)
		}
	}

	row, err := p.q.UpsertProxyCacheEntry(ctx, dbsqlc.UpsertProxyCacheEntryParams{
		ID:         entry.RepositoryID,
		CacheKey:   entry.CacheKey,
		Column3:    entry.BlobKey,
		Column4:    entry.ContentType,
		StatusCode: int32(entry.StatusCode), //nolint:gosec // G115: status code is bounded
		SizeBytes:  entry.SizeBytes,
		HitCount:   int64(entry.HitCount),
		LastHitAt:  entry.LastHitAt,
		ExpiresAt:  entry.ExpiresAt,
		// The zero time is never stored: an entry without an origin leaves the
		// columns NULL (unknown), and the statement keeps the first fill's.
		FilledAt:        filledAt,
		FilledActorType: strPtr(origin.ActorType),
		FilledBy:        strPtr(origin.Username),
		FilledTokenID:   strPtr(origin.TokenID),
		FilledIp:        strPtr(origin.IP),
		FilledUserAgent: strPtr(origin.UserAgent),
		Column16:        entry.Upstream.URL,
		Column17:        entry.Upstream.Username,
		Column18:        entry.Upstream.PasswordEnc,
		Column19:        string(release),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to upsert proxy cache entry: %w", err)
	}

	entry.ID = row.ID
	entry.CreatedAt = row.CreatedAt
	entry.UpdatedAt = row.UpdatedAt

	return nil
}

// MarkProxyCacheEntryGone implements proxy.ServiceStore.
func (p *ProxyCacheStore) MarkProxyCacheEntryGone(
	ctx context.Context, repoID, cacheKey, blobKey string, expiresAt time.Time,
) error {
	if err := p.q.MarkProxyCacheEntryGone(ctx, dbsqlc.MarkProxyCacheEntryGoneParams{
		RepoID:    repoID,
		CacheKey:  cacheKey,
		BlobKey:   blobKey,
		ExpiresAt: expiresAt,
	}); err != nil {
		return fmt.Errorf("failed to mark proxy cache entry gone: %w", err)
	}

	return nil
}

// DeleteProxyCacheEntry removes the cache entry of a key.
func (p *ProxyCacheStore) DeleteProxyCacheEntry(ctx context.Context, repoID, cacheKey string) error {
	if err := p.q.DeleteProxyCacheEntry(ctx, dbsqlc.DeleteProxyCacheEntryParams{
		RepositoryID: repoID,
		CacheKey:     cacheKey,
	}); err != nil {
		return fmt.Errorf("failed to delete proxy cache entry: %w", err)
	}

	return nil
}

// DeleteProxyCacheEntryByID removes one cache row. A row stored under the same
// key after this one was deleted has another ID and stays.
func (p *ProxyCacheStore) DeleteProxyCacheEntryByID(ctx context.Context, id string) error {
	if err := p.q.DeleteProxyCacheEntryByID(ctx, id); err != nil {
		return fmt.Errorf("failed to delete proxy cache entry: %w", err)
	}

	return nil
}

func (p *ProxyCacheStore) DeleteExpiredProxyCacheEntries(ctx context.Context) (int64, error) {
	n, err := p.q.DeleteExpiredProxyCacheEntries(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to delete expired proxy cache entries: %w", err)
	}

	return n, nil
}

// ListProxyCacheKeys implements OSVMirror.
func (p *ProxyCacheStore) ListProxyCacheKeys(ctx context.Context, format, afterID string, limit int) ([]models.ProxyCacheKey, error) {
	var after *string
	if afterID != "" {
		after = &afterID
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT t.id::text, t.repository_id::text, t.cache_key, t.created_at
		FROM proxy_cache_entries t
		JOIN repositories r ON r.id = t.repository_id AND r.deleted_at IS NULL AND r.format = $1
		WHERE t.status_code = 200 AND t.blob_key IS NOT NULL AND ($2::uuid IS NULL OR t.id > $2::uuid)
		ORDER BY t.id
		LIMIT $3`, format, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list proxy cache keys: %w", err)
	}
	defer rows.Close()

	var keys []models.ProxyCacheKey

	for rows.Next() {
		var k models.ProxyCacheKey
		if err := rows.Scan(&k.ID, &k.RepositoryID, &k.CacheKey, &k.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan proxy cache key: %w", err)
		}

		keys = append(keys, k)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list proxy cache keys: %w", err)
	}

	return keys, nil
}
