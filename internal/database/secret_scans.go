// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/openartifact/openartifact/internal/database/models"
)

// SecretScanStore owns secret scan results.
type SecretScanStore struct{ *core }

// secretScanStatusToJob maps SecretScanResult.ScanStatus's "clean"/"flagged"
// values (set from finding_count at scan time) onto scan_jobs' CHECK-constrained
// status vocabulary (pending/running/completed/failed). The clean/flagged
// distinction is recovered on read from secret_results.finding_count instead
// of being stored redundantly (see secretScanStatusFromJob).
func secretScanStatusToJob(status string) string {
	if status == "clean" || status == "flagged" {
		return "completed"
	}

	return status
}

func secretScanStatusFromJob(jobStatus string, findingCount int) string {
	if jobStatus == "completed" {
		if findingCount > 0 {
			return "flagged"
		}

		return "clean"
	}

	return jobStatus
}

// CreateSecretScanResult creates a new secret scan result (UPSERT).
func (p *SecretScanStore) CreateSecretScanResult(ctx context.Context, result *models.SecretScanResult) error {
	findingsJSON, err := json.Marshal(result.Findings)
	if err != nil {
		return fmt.Errorf("failed to marshal findings: %w", err)
	}

	// A nil ScannedAt (a job still scanning) is stored as NULL, not the zero time.
	scannedAt := sql.NullTime{}
	if result.ScannedAt != nil {
		scannedAt = sql.NullTime{Time: *result.ScannedAt, Valid: true}
	}

	err = p.db.QueryRowContext(ctx, `
		WITH ref AS (
			INSERT INTO artifact_refs (repository_id, artifact_path, format)
			VALUES ($1, $2, COALESCE((SELECT format FROM repositories WHERE id = $1), 'unknown'))
			ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path
			RETURNING id
		), job AS (
			INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, error_message, completed_at)
			SELECT ref.id, 'secret', '', $3, NULLIF($4, ''), $5 FROM ref
			ON CONFLICT (artifact_ref_id, scan_type, scanner) DO UPDATE SET
				status = EXCLUDED.status, error_message = EXCLUDED.error_message,
				completed_at = EXCLUDED.completed_at, updated_at = now()
			RETURNING id
		)
		INSERT INTO secret_results (scan_job_id, findings, finding_count, quarantined)
		SELECT job.id, $6, $7, $8 FROM job
		ON CONFLICT (scan_job_id) DO UPDATE SET
			findings = EXCLUDED.findings, finding_count = EXCLUDED.finding_count,
				quarantined = secret_results.quarantined OR EXCLUDED.quarantined
		RETURNING id`,
		result.RepositoryID, result.ArtifactID, secretScanStatusToJob(result.ScanStatus), result.ScanError, scannedAt,
		findingsJSON, result.FindingCount, result.Quarantined,
	).Scan(&result.ID)
	if err != nil {
		return fmt.Errorf("failed to create secret scan result: %w", err)
	}

	return nil
}

// ListSecretScanResults lists all secret scan results for a repository.
func (p *SecretScanStore) ListSecretScanResults(ctx context.Context, repoID string, flaggedOnly bool) ([]*models.SecretScanResult, error) {
	return p.querySecretScanResults(ctx, repoID, nil, flaggedOnly)
}

// ListArtifactSecretScanResults lists the secret scan results of the given
// artifacts of a repository.
func (p *SecretScanStore) ListArtifactSecretScanResults(
	ctx context.Context, repoID string, artifactIDs []string, flaggedOnly bool,
) ([]*models.SecretScanResult, error) {
	if len(artifactIDs) == 0 {
		return nil, nil
	}

	return p.querySecretScanResults(ctx, repoID, artifactIDs, flaggedOnly)
}

// querySecretScanResults lists the results of a repository, of some artifacts
// when artifactIDs is not empty, newest first.
func (p *SecretScanStore) querySecretScanResults(
	ctx context.Context, repoID string, artifactIDs []string, flaggedOnly bool,
) ([]*models.SecretScanResult, error) {
	args := []any{repoID}
	query := `
		SELECT ` + secretResultColumns + `
		FROM secret_results sr
		JOIN scan_jobs sj ON sj.id = sr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'secret' AND ref.repository_id = $1`
	if len(artifactIDs) > 0 {
		args = append(args, artifactIDs)
		query += ` AND ref.artifact_path = ANY($2::text[])`
	}

	if flaggedOnly {
		query += ` AND sr.quarantined = true`
	}

	query += ` ORDER BY sj.created_at DESC`

	rows, err := p.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list secret scan results: %w", err)
	}

	return collectRows(rows, "failed to scan secret scan result", "failed to list secret scan results", scanSecretResult)
}

// DeleteSecretScanResult deletes a secret scan result (and its owning scan job)
// by ID, scoped to repoID. Returns ErrSecretScanNotFound when nothing matched.
func (p *SecretScanStore) DeleteSecretScanResult(ctx context.Context, repoID, id string) error {
	return p.execMatching(ctx, "delete secret scan result", ErrSecretScanNotFound, `
		WITH held AS MATERIALIZED (
			-- The artifact is locked before its scan, as the writers of scans do.
			SELECT sj.id
			FROM artifact_refs ref
			JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id AND sj.scan_type = 'secret'
			JOIN secret_results sr ON sr.scan_job_id = sj.id
			WHERE sr.id = $2 AND ref.repository_id = $1
			FOR NO KEY UPDATE OF ref
		)
		DELETE FROM scan_jobs sj USING held WHERE sj.id = held.id`, repoID, id)
}
