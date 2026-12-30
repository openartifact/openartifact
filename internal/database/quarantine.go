// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/quarantine"
)

// QuarantineStore owns the quarantine flag of secret-scanned artifacts.
type QuarantineStore struct{ *core }

var _ quarantine.ReasonChecker = (*QuarantineStore)(nil)

// IsArtifactQuarantined reports whether any of keys (artifact_refs.artifact_path
// values) identifies an artifact of the repository whose vulnerability, secret
// or license scan result is flagged quarantined.
func (p *QuarantineStore) IsArtifactQuarantined(ctx context.Context, repoID string, keys []string) (bool, error) {
	if len(keys) == 0 {
		return false, nil
	}

	var quarantined bool

	err := p.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM artifact_refs ref
			JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
			WHERE ref.repository_id = $1
			  AND ref.artifact_path = ANY($2::text[])
			  AND (
				EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
				OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
				OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
			  )
		)`, repoID, keys).Scan(&quarantined)
	if err != nil {
		return false, fmt.Errorf("check artifact quarantine: %w", err)
	}

	return quarantined, nil
}

// ArtifactHoldReason says why the quarantined artifact identified by keys is
// held: quarantine.ReasonLicense when a license result flags it and no
// vulnerability or secret result does, quarantine.ReasonScan otherwise.
func (p *QuarantineStore) ArtifactHoldReason(ctx context.Context, repoID string, keys []string) (quarantine.Reason, error) {
	var scan bool

	err := p.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM artifact_refs ref
			JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
			WHERE ref.repository_id = $1
			  AND ref.artifact_path = ANY($2::text[])
			  AND (
				EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
				OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
			  )
		)`, repoID, keys).Scan(&scan)
	if err != nil {
		return "", fmt.Errorf("check artifact hold reason: %w", err)
	}

	if scan {
		return quarantine.ReasonScan, nil
	}

	return quarantine.ReasonLicense, nil
}

// QuarantinedKeys is IsArtifactQuarantined for many artifacts at once: it
// returns the subset of keys that identify a quarantined artifact of the
// repository, in one query (a listing checks every version it advertises).
func (p *QuarantineStore) QuarantinedKeys(ctx context.Context, repoID string, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT DISTINCT ref.artifact_path
		FROM artifact_refs ref
		JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
		WHERE ref.repository_id = $1
		  AND ref.artifact_path = ANY($2::text[])
		  AND (
			EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
			OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
			OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
		  )`, repoID, keys)
	if err != nil {
		return nil, fmt.Errorf("list quarantined keys: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("scan quarantined key: %w", err)
		}

		out = append(out, k)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list quarantined keys: %w", err)
	}

	return out, nil
}

// SetSecretScanQuarantine sets the quarantined flag of exactly one secret scan
// result (by ID, scoped to repoID), see setScanQuarantine. Returns
// ErrSecretScanNotFound when nothing matched.
func (p *QuarantineStore) SetSecretScanQuarantine(
	ctx context.Context, repoID, id string, quarantined bool, unchangedSince *time.Time,
) (*models.SecretScanResult, error) {
	return setScanQuarantine(
		ctx, p.core, setSecretQuarantineSQL, scanSecretResult, ErrSecretScanNotFound, repoID, id, quarantined, unchangedSince)
}

// ErrScanChanged is returned by a quarantine decision made on condition that the
// scan is unchanged, when it was decided, scanned again or deleted meanwhile.
var ErrScanChanged = errors.New("scan result changed meanwhile")

// The statements of setScanQuarantine. The job row is the lock and the revision
// of a decision: every decision and re-scan sets its updated_at (a trigger), so
// a decision that repeats the current flag is a new revision too. Every writer of
// both rows takes the job first (a re-scan's upsert, UpdateVulnScanResult, a
// delete cascading from the job): the other order deadlocks with them.
const (
	setVulnQuarantineSQL = `
		WITH job AS (
			UPDATE scan_jobs sj SET updated_at = now()
			FROM vuln_results res, artifact_refs ref
			WHERE res.id = $2 AND sj.id = res.scan_job_id AND sj.scan_type = 'vuln'
			  AND ref.id = sj.artifact_ref_id AND ref.repository_id = $1
			  AND ($4::timestamptz IS NULL OR sj.updated_at = $4)
			RETURNING sj.*
		)
		UPDATE vuln_results vr SET quarantined = $3
		FROM job sj JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE vr.scan_job_id = sj.id RETURNING ` + vulnResultColumns

	setSecretQuarantineSQL = `
		WITH job AS (
			UPDATE scan_jobs sj SET updated_at = now()
			FROM secret_results res, artifact_refs ref
			WHERE res.id = $2 AND sj.id = res.scan_job_id AND sj.scan_type = 'secret'
			  AND ref.id = sj.artifact_ref_id AND ref.repository_id = $1
			  AND ($4::timestamptz IS NULL OR sj.updated_at = $4)
			RETURNING sj.*
		)
		UPDATE secret_results sr SET quarantined = $3
		FROM job sj JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sr.scan_job_id = sj.id RETURNING ` + secretResultColumns

	setLicenseQuarantineSQL = `
		WITH job AS (
			UPDATE scan_jobs sj SET updated_at = now()
			FROM license_results res, artifact_refs ref
			WHERE res.id = $2 AND sj.id = res.scan_job_id AND sj.scan_type = 'license'
			  AND ref.id = sj.artifact_ref_id AND ref.repository_id = $1
			  AND ($4::timestamptz IS NULL OR sj.updated_at = $4)
			RETURNING sj.*
		)
		UPDATE license_results lr SET quarantined = $3, quarantine_approved = NOT $3
		FROM job sj JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE lr.scan_job_id = sj.id RETURNING ` + licenseResultColumns
)

// setScanQuarantine stores a quarantine decision and returns the scan as that
// decision left it, so its state and updated_at belong together. With
// unchangedSince (the updated_at the caller saw) it stores nothing and returns
// ErrScanChanged unless the scan still has that updated_at.
func setScanQuarantine[T any](
	ctx context.Context, p *core, query string, scan func(rowScanner) (*T, error), notFound error,
	repoID, id string, quarantined bool, unchangedSince *time.Time,
) (*T, error) {
	result, err := scan(p.db.QueryRowContext(ctx, query, repoID, id, quarantined, unchangedSince))

	switch {
	case errors.Is(err, sql.ErrNoRows) && unchangedSince != nil:
		return nil, ErrScanChanged
	case errors.Is(err, sql.ErrNoRows):
		return nil, notFound
	case err != nil:
		return nil, fmt.Errorf("failed to set scan quarantine: %w", err)
	}

	return result, nil
}

// PackageVersionHolds reports the scan holds of the live files of one version of
// a package of a repository whose format uses the generic package tables.
// Scan results hang on artifact_refs, keyed by the path a file is fetched from
// or its id, so a version is matched through its files' id, path and filename.
// pkg matches the package's display name or its identity key, version the
// version or its version key. A version without files, or a repository of a
// format outside the generic tables (docker), has no holds here.
func (p *QuarantineStore) PackageVersionHolds(ctx context.Context, repoID, pkg, version string) (models.VersionHolds, error) {
	var holds models.VersionHolds

	err := p.db.QueryRowContext(ctx, `
		WITH keys AS (
			SELECT k
			FROM packages pk
			JOIN package_versions pv ON pv.package_id = pk.id AND pv.deleted_at IS NULL
			JOIN package_files pf ON pf.version_id = pv.id AND pf.deleted_at IS NULL
			CROSS JOIN LATERAL unnest(ARRAY[pf.id::text, pf.path, '/' || pf.path, pf.filename]) AS k
			WHERE pk.repository_id = $1
			  AND (pk.name = $2 OR pk.name_key = $2)
			  AND (pv.version = $3 OR pv.version_key = $3)
		), jobs AS (
			SELECT sj.id
			FROM artifact_refs ref
			JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
			WHERE ref.repository_id = $1 AND ref.artifact_path IN (SELECT k FROM keys)
		)
		SELECT
			EXISTS (
				SELECT 1 FROM jobs j
				WHERE EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = j.id AND vr.quarantined)
				   OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = j.id AND sr.quarantined)
			),
			EXISTS (
				SELECT 1 FROM jobs j
				WHERE EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = j.id AND lr.quarantined)
			)`, repoID, pkg, version).Scan(&holds.Quarantined, &holds.LicenseBlocked)
	if err != nil {
		return models.VersionHolds{}, fmt.Errorf("check package version holds: %w", err)
	}

	return holds, nil
}

// QuarantinedManifestDigests lists the manifests the quarantine records of a
// proxy repository point at: the digest a record names, or the content of the
// cached manifest whose cache entry id or path it names, each with why it is
// held and the image it was recorded under ("" when the record names none).
func (p *QuarantineStore) QuarantinedManifestDigests(ctx context.Context, repoID string) ([]quarantine.HeldManifest, error) {
	rows, err := p.db.QueryContext(ctx, `
		WITH held AS MATERIALIZED (
			SELECT ltrim(ref.artifact_path, '/') AS path, bool_or(q.scan) AS scan
			FROM (
				SELECT scan_job_id, true AS scan FROM vuln_results WHERE quarantined
				UNION ALL
				SELECT scan_job_id, true FROM secret_results WHERE quarantined
				UNION ALL
				SELECT scan_job_id, false FROM license_results WHERE quarantined
			) q
			JOIN scan_jobs sj ON sj.id = q.scan_job_id
			JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
			WHERE ref.repository_id = $1
			GROUP BY 1
		)
		SELECT sum, bool_or(scan), image
		FROM (
			SELECT substring(h.path FROM 'sha256:([a-f0-9]{64})$') AS sum, h.scan,
			       COALESCE(substring(regexp_replace(h.path, '^(v2/)?' || r.name || '/', '')
			                          FROM '^(.+)/manifests/[^/]+$'), '') AS image
			FROM held h
			JOIN repositories r ON r.id = $1
			WHERE h.path ~ 'sha256:[a-f0-9]{64}$'
			UNION ALL
			SELECT e.blob_key, h.scan, COALESCE(substring(e.cache_key FROM '^(.+)/manifests/[^/]+$'), '')
			FROM held h
			JOIN proxy_cache_entries e
			  ON e.id = CASE WHEN h.path ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' THEN h.path::uuid END
			WHERE e.repository_id = $1 AND e.cache_key LIKE '%/manifests/%' AND e.blob_key <> ''
			UNION ALL
			SELECT e.blob_key, h.scan, COALESCE(substring(e.cache_key FROM '^(.+)/manifests/[^/]+$'), '')
			FROM held h
			JOIN repositories r ON r.id = $1
			JOIN proxy_cache_entries e
			  ON e.repository_id = r.id
			 AND e.cache_key = ANY(ARRAY[h.path, regexp_replace(h.path, '^(v2/)?' || r.name || '/', '')])
			WHERE e.cache_key LIKE '%/manifests/%' AND e.blob_key <> ''
		) m
		GROUP BY sum, image`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list quarantined manifests: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var held []quarantine.HeldManifest

	for rows.Next() {
		var (
			m    = quarantine.HeldManifest{Reason: quarantine.ReasonLicense}
			scan bool
		)

		if err := rows.Scan(&m.Sum, &scan, &m.Image); err != nil {
			return nil, fmt.Errorf("list quarantined manifests: %w", err)
		}

		if scan {
			m.Reason = quarantine.ReasonScan
		}

		held = append(held, m)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list quarantined manifests: %w", err)
	}

	return held, nil
}
