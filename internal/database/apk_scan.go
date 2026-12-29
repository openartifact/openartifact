// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
)

// ListApkArtifacts returns, for the listing row ids among ids (live hosted apk
// files and cached files of apk proxies), what a vulnerability scan needs to
// know about them. Other ids, and ids that are no UUID, are left out.
func (p *APKStore) ListApkArtifacts(ctx context.Context, ids []string) ([]models.ApkArtifact, error) {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !isUUID(id) })
	if len(ids) == 0 {
		return nil, nil
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT f.id::text, f.repository_id::text, COALESCE(pk.attrs->>'branch', ''), pk.name, COALESCE(pk.attrs->>'name', ''),
		       v.version, COALESCE(v.metadata->>'origin', ''), ''
		FROM package_files f
		JOIN package_versions v ON v.id = f.version_id
		JOIN packages pk ON pk.id = v.package_id
		WHERE f.id = ANY($1::uuid[]) AND f.deleted_at IS NULL AND pk.format = 'apk'
		UNION ALL
		SELECT t.id::text, t.repository_id::text, '', '', '', '', '', t.cache_key
		FROM proxy_cache_entries t
		JOIN repositories r ON r.id = t.repository_id AND r.deleted_at IS NULL AND r.format = 'apk'
		WHERE t.id = ANY($1::uuid[]) AND t.status_code = 200 AND t.blob_key IS NOT NULL`, ids)
	if err != nil {
		return nil, fmt.Errorf("list apk artifacts: %w", err)
	}
	defer rows.Close()

	var out []models.ApkArtifact

	for rows.Next() {
		var a models.ApkArtifact
		if err := rows.Scan(&a.ID, &a.RepositoryID, &a.Branch, &a.ListName, &a.Name, &a.Version, &a.Origin, &a.CacheKey); err != nil {
			return nil, fmt.Errorf("scan apk artifact: %w", err)
		}

		out = append(out, a)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list apk artifacts: %w", err)
	}

	return out, nil
}
