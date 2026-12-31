// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"fmt"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// PropertyStore owns artifact properties.
type PropertyStore struct{ *core }

// DeleteArtifactProperty deletes an artifact property.
func (p *PropertyStore) DeleteArtifactProperty(ctx context.Context, repoID, artifactID, key string) error {
	err := p.q.DeleteArtifactProperty(ctx, dbsqlc.DeleteArtifactPropertyParams{
		RepositoryID: repoID,
		ArtifactPath: artifactID,
		Key:          key,
	})
	if err != nil {
		return fmt.Errorf("failed to delete artifact property: %w", err)
	}

	return nil
}

// ListArtifactProperties lists all properties for an artifact.
func (p *PropertyStore) ListArtifactProperties(ctx context.Context, repoID, artifactID string) (map[string]string, error) {
	rows, err := p.q.ListArtifactProperties(ctx, dbsqlc.ListArtifactPropertiesParams{
		RepositoryID: repoID,
		ArtifactPath: artifactID,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list artifact properties: %w", err)
	}

	result := make(map[string]string, len(rows))

	for _, row := range rows {
		result[row.Key] = row.Value
	}

	return result, nil
}

// SearchByProperty returns the artifacts of a repository whose property key equals value,
// sorted by id, each resolved to the stored file or docker tag it names when there is one
// (see models.PropertyMatch).
func (p *PropertyStore) SearchByProperty(ctx context.Context, repoID, key, value string) ([]models.PropertyMatch, error) {
	rows, err := p.q.SearchByProperty(ctx, dbsqlc.SearchByPropertyParams{
		RepositoryID: repoID,
		Key:          key,
		Value:        value,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to search by property: %w", err)
	}

	out := make([]models.PropertyMatch, 0, len(rows))
	for _, r := range rows {
		m := models.PropertyMatch{ArtifactID: r.ArtifactID}

		switch {
		case r.PackageName != nil:
			m.Name, m.Version, m.Format = r.PackageName, r.PackageVersion, r.PackageFormat
		case r.TagName != nil && r.TagRepository != nil:
			// Named as the package listing names a tag (catalog dockerBranch).
			name, format := *r.TagRepository, dockerFmt
			if r.TagImage != nil && *r.TagImage != "" {
				name += "/" + *r.TagImage
			}

			m.Name, m.Version, m.Format = &name, r.TagName, &format
		}

		out = append(out, m)
	}

	return out, nil
}

const lockArtifactPropertyRefSQL = `
	INSERT INTO artifact_refs (repository_id, artifact_path, format)
	VALUES ($1, $2, COALESCE((SELECT format FROM repositories WHERE id = $1), 'unknown'))
	ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path
	RETURNING id`

const upsertArtifactPropertySQL = `
	INSERT INTO artifact_properties (repository_id, artifact_ref_id, key, value)
	VALUES ($1, $2, $3, $4)
	ON CONFLICT (repository_id, artifact_ref_id, key) DO UPDATE
	SET value = EXCLUDED.value, updated_at = now()`

// SetArtifactProperties upserts all props for an artifact in a single
// transaction. When replace is true the artifact's existing properties are
// deleted first, in the same transaction.
func (p *PropertyStore) SetArtifactProperties(ctx context.Context, repoID, artifactID string, props map[string]string, replace bool) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if len(props) == 0 && !replace {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit artifact properties: %w", err)
		}

		return nil
	}

	// Serialize every set/replace on the same artifact reference before reading
	// or deleting its properties. Use a separate statement so the subsequent
	// writes see the previously committed properties after a lock wait.
	var refID string
	if err := tx.QueryRowContext(ctx, lockArtifactPropertyRefSQL, repoID, artifactID).Scan(&refID); err != nil {
		return fmt.Errorf("failed to lock artifact property reference: %w", err)
	}

	if replace {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM artifact_properties WHERE repository_id = $1 AND artifact_ref_id = $2`,
			repoID, refID); err != nil {
			return fmt.Errorf("failed to clear artifact properties: %w", err)
		}
	}

	for key, value := range props {
		if _, err := tx.ExecContext(ctx, upsertArtifactPropertySQL, repoID, refID, key, value); err != nil {
			return fmt.Errorf("failed to set artifact property %q: %w", key, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit artifact properties: %w", err)
	}

	return nil
}
