// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The configuration and policy tables a backup carries row by row, as JSON
// objects of their columns. Each query drops the secrets of its table.
var configExports = map[string]string{ //nolint:gochecknoglobals // immutable queries
	"curation_rules":                `SELECT to_jsonb(t) FROM curation_rules t ORDER BY t.id`,
	"license_policies":              `SELECT to_jsonb(t) FROM license_policies t ORDER BY t.id`,
	"repository_attestation_trust":  `SELECT to_jsonb(t) FROM repository_attestation_trust t ORDER BY t.repository_id`,
	"repository_attestation_attach": `SELECT to_jsonb(t) FROM repository_attestation_attach t ORDER BY t.repository_id`,
	"storage_tiers":                 `SELECT to_jsonb(t) FROM storage_tiers t ORDER BY t.id`,
	"storage_policies":              `SELECT to_jsonb(t) FROM storage_policies t ORDER BY t.id`,
	"bundle_checks":                 `SELECT to_jsonb(t) FROM bundle_checks t ORDER BY t.id`,
	// The import cursor stays behind, so the restored server reads the whole
	// feed again.
	"vex_feeds": `SELECT to_jsonb(t) - 'cursor_at' - 'last_attempt_at' - 'last_success_at' FROM vex_feeds t ORDER BY t.id`,
	// An override that had its own API key is restored switched off.
	"repository_dependency_track": `SELECT (to_jsonb(t) - 'api_key') ||
			CASE WHEN t.api_key <> '' THEN '{"enabled": false}'::jsonb ELSE '{}'::jsonb END
		FROM repository_dependency_track t ORDER BY t.repository_id`,
	// Only the settings listed here: the others hold generated private keys or
	// API keys.
	"system_settings": `SELECT jsonb_build_object('key', t.key, 'value', CASE
			WHEN t.key = 'dependency_track.global' AND t.value <> '' THEN ((t.value::jsonb - 'api_key') ||
				CASE WHEN COALESCE(t.value::jsonb->>'api_key', '') <> '' THEN '{"enabled": false}'::jsonb ELSE '{}'::jsonb END)::text
			ELSE t.value END)
		FROM system_settings t
		WHERE t.key IN ('projects.self_create', 'dependency_track.global') OR starts_with(t.key, 'branding.')
			OR (starts_with(t.key, 'ai.') AND t.key <> 'ai.api_key')
		ORDER BY t.key`,
}

// The id a restored row of these tables ends up with: the row that is already
// there when the insert gave way to it.
var configIDs = map[string]string{ //nolint:gochecknoglobals // immutable queries
	"vex_feeds": `SELECT id::text FROM vex_feeds WHERE name = $1::jsonb->>'name'`,
	"storage_tiers": `SELECT id::text FROM storage_tiers
		WHERE name = $1::jsonb->>'name' OR backend_id IS NOT DISTINCT FROM ($1::jsonb->>'backend_id')::uuid
		ORDER BY (name = $1::jsonb->>'name') DESC LIMIT 1`,
}

// ErrConfigTable reports a table or column a backup does not restore into.
var ErrConfigTable = errors.New("invalid configuration row")

// ExportConfigRows streams the rows of one configuration table, as of the
// snapshot, to fn as JSON objects (fn owns the bytes).
func (p *BackupStore) ExportConfigRows(ctx context.Context, table string, fn func(row []byte) error) error {
	query, ok := configExports[table]
	if !ok {
		return fmt.Errorf("%w: table %q", ErrConfigTable, table)
	}

	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("export %s rows: %w", table, err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return fmt.Errorf("scan %s row: %w", table, err)
		}

		if err := fn(raw); err != nil {
			return err
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("read %s rows: %w", table, err)
	}

	return nil
}

// RestoreConfigRow inserts one archived row of a configuration table. Columns
// the archive does not name take their default. A row that already exists is
// kept, except a system setting, which takes the archived value. For vex_feeds
// and storage_tiers it returns the id rows referencing this one must use.
func (p *BackupStore) RestoreConfigRow(ctx context.Context, table string, row json.RawMessage) (string, error) {
	if _, ok := configExports[table]; !ok {
		return "", fmt.Errorf("%w: table %q", ErrConfigTable, table)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row, &fields); err != nil {
		return "", fmt.Errorf("decode %s row: %w", table, err)
	}

	columns := slices.Sorted(maps.Keys(fields))
	if len(columns) == 0 || slices.ContainsFunc(columns, func(c string) bool { return !tableIdentifier.MatchString(c) }) {
		return "", fmt.Errorf("%w: columns of %s", ErrConfigTable, table)
	}

	list := `"` + strings.Join(columns, `", "`) + `"`
	conflict := "ON CONFLICT DO NOTHING"

	if table == "system_settings" {
		conflict = "ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value"
	}

	//nolint:gosec // G201: table is a key of configExports, columns are plain identifiers
	query := fmt.Sprintf("INSERT INTO %[1]s (%[2]s) SELECT %[2]s FROM jsonb_populate_record(NULL::%[1]s, $1::jsonb) %[3]s",
		table, list, conflict)

	if _, err := p.db.ExecContext(ctx, query, string(row)); err != nil {
		return "", fmt.Errorf("insert %s row: %w", table, err)
	}

	idQuery, ok := configIDs[table]
	if !ok {
		return "", nil
	}

	var id string
	if err := p.db.QueryRowContext(ctx, idQuery, string(row)).Scan(&id); err != nil {
		return "", fmt.Errorf("find restored %s row: %w", table, err)
	}

	return id, nil
}

// RestoredRowExists reports whether id is a row of the package model.
func (p *BackupStore) RestoredRowExists(ctx context.Context, id string) (bool, error) {
	var exists bool

	err := p.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM package_files WHERE id = $1::uuid)
			OR EXISTS (SELECT 1 FROM package_versions WHERE id = $1::uuid)
			OR EXISTS (SELECT 1 FROM packages WHERE id = $1::uuid)
			OR EXISTS (SELECT 1 FROM package_tags WHERE id = $1::uuid)`, id).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("look up restored row: %w", err)
	}

	return exists, nil
}

// ProxyCacheKeys maps those of ids that are proxy cache entries of the
// repository to their cache keys.
func (p *BackupStore) ProxyCacheKeys(ctx context.Context, repoID string, ids []string) (map[string]string, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT id::text, cache_key FROM proxy_cache_entries WHERE repository_id = $1::uuid AND id::text = ANY($2::text[])`,
		repoID, ids)
	if err != nil {
		return nil, fmt.Errorf("list proxy cache keys: %w", err)
	}

	defer func() { _ = rows.Close() }()

	keys := map[string]string{}

	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, fmt.Errorf("scan proxy cache key: %w", err)
		}

		keys[id] = key
	}

	return keys, rows.Err()
}
