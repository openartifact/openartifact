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

// UpsertBundleCheck stores a check result: one row per (bundle, name), a new
// report replacing the previous one. c.ID, CreatedAt and UpdatedAt are filled
// from the stored row. The bundle row is locked first, against a change of the
// draft's content that is dropping the checks (see dropBundleChecks).
// ErrBundleNotFound is returned when the bundle is gone.
func (p *BundleStore) UpsertBundleCheck(ctx context.Context, c *models.BundleCheck) error {
	err := p.db.QueryRowContext(ctx,
		`WITH bundle AS (SELECT id FROM release_bundles WHERE id = $1 FOR SHARE)
		 INSERT INTO bundle_checks (bundle_id, name, status, summary, details_url, reported_by, expires_at, created_at, updated_at)
		 SELECT bundle.id, $2, $3, $4, $5, $6, $7, now(), now() FROM bundle
		 ON CONFLICT (bundle_id, name) DO UPDATE
		   SET status = EXCLUDED.status, summary = EXCLUDED.summary, details_url = EXCLUDED.details_url,
		       reported_by = EXCLUDED.reported_by, expires_at = EXCLUDED.expires_at, updated_at = now()
		 RETURNING id, created_at, updated_at`,
		c.BundleID, c.Name, string(c.Status), c.Summary, c.DetailsURL, c.ReportedBy, c.ExpiresAt,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBundleNotFound
	}

	if err != nil {
		return fmt.Errorf("failed to upsert bundle check: %w", err)
	}

	return nil
}

// dropBundleChecks deletes the checks of a draft whose items or BOM tx changes:
// they vouched for the content before it. The caller holds the bundle row
// (lockDraftBundle), so a report that is being stored commits before this and is
// deleted too.
func dropBundleChecks(ctx context.Context, tx *sql.Tx, bundleID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM bundle_checks WHERE bundle_id = $1`, bundleID); err != nil {
		return fmt.Errorf("failed to drop bundle checks: %w", err)
	}

	return nil
}

// ListBundleChecks returns the latest result of every check reported against
// the bundle, by name.
func (p *BundleStore) ListBundleChecks(ctx context.Context, bundleID string) ([]*models.BundleCheck, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT id, bundle_id, name, status, summary, details_url, reported_by, expires_at, created_at, updated_at
		 FROM bundle_checks WHERE bundle_id = $1 ORDER BY name`, bundleID)
	if err != nil {
		return nil, fmt.Errorf("failed to list bundle checks: %w", err)
	}

	return collectRows(rows, "failed to scan bundle check", "failed to list bundle checks",
		func(row rowScanner) (*models.BundleCheck, error) {
			c := &models.BundleCheck{}
			if err := row.Scan(&c.ID, &c.BundleID, &c.Name, &c.Status, &c.Summary, &c.DetailsURL, &c.ReportedBy,
				&c.ExpiresAt, &c.CreatedAt, &c.UpdatedAt); err != nil {
				return nil, err //nolint:wrapcheck // collectRows wraps with the caller's message
			}

			return c, nil
		})
}
