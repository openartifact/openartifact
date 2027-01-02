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

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/itempath"
)

// SetReleaseBundleBOM attaches bom to a draft bundle, replacing the one it had,
// and returns the digest of the replaced document ("" for none). Another
// document than the one it had drops the bundle's checks. The blob
// bom.SHA256 names must have its row (UpsertBlob) under the caller's blob lock.
func (p *BundleStore) SetReleaseBundleBOM(ctx context.Context, bom *models.BundleBOM) (string, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("attach bundle BOM: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockDraftBundle(ctx, tx, bom.BundleID); err != nil {
		return "", err
	}

	previous, err := bundleBOMSHA(ctx, tx, bom.BundleID)
	if err != nil {
		return "", fmt.Errorf("attach bundle BOM: %w", err)
	}

	if err := upsertBundleBOM(ctx, tx, bom); err != nil {
		return "", fmt.Errorf("attach bundle BOM: %w", err)
	}

	if previous != bom.SHA256 {
		if err := dropBundleChecks(ctx, tx, bom.BundleID); err != nil {
			return "", err
		}
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("attach bundle BOM: %w", err)
	}

	return previous, nil
}

// RestoreReleaseBundleBOM writes the BOM of a restored bundle whatever its
// state; it keeps the upload time of bom.
func (p *BundleStore) RestoreReleaseBundleBOM(ctx context.Context, bom *models.BundleBOM) error {
	if err := upsertBundleBOM(ctx, p.db, bom); err != nil {
		return fmt.Errorf("restore bundle BOM: %w", err)
	}

	return nil
}

func upsertBundleBOM(ctx context.Context, q rowQuerier, bom *models.BundleBOM) error {
	return q.QueryRowContext(ctx,
		`INSERT INTO release_bundle_boms (bundle_id, blob_id, spec_version, components, uploaded_by, uploaded_at)
		 SELECT $1, id, $3, $4, $5, COALESCE($6, now()) FROM blobs WHERE sha256 = $2
		 ON CONFLICT (bundle_id) DO UPDATE SET blob_id = EXCLUDED.blob_id, spec_version = EXCLUDED.spec_version,
		     components = EXCLUDED.components, uploaded_by = EXCLUDED.uploaded_by, uploaded_at = EXCLUDED.uploaded_at
		 RETURNING id, uploaded_at`,
		bom.BundleID, bom.SHA256, bom.SpecVersion, clampInt32(bom.Components), bom.UploadedBy, createdAtOrNil(bom.UploadedAt),
	).Scan(&bom.ID, &bom.UploadedAt)
}

// bundleBOMSHA is the digest of the bundle's BOM, "" without one.
func bundleBOMSHA(ctx context.Context, q rowQuerier, bundleID string) (string, error) {
	var sha string

	err := q.QueryRowContext(ctx,
		`SELECT b.sha256 FROM release_bundle_boms x JOIN blobs b ON b.id = x.blob_id WHERE x.bundle_id = $1`, bundleID,
	).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return sha, err //nolint:wrapcheck // wrapped by the callers
}

// DeleteReleaseBundleBOM removes the BOM of a draft bundle, and with it the
// bundle's checks, and returns its digest, "" when it had none.
func (p *BundleStore) DeleteReleaseBundleBOM(ctx context.Context, bundleID string) (string, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("remove bundle BOM: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockDraftBundle(ctx, tx, bundleID); err != nil {
		return "", err
	}

	previous, err := bundleBOMSHA(ctx, tx, bundleID)
	if err != nil {
		return "", fmt.Errorf("remove bundle BOM: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM release_bundle_boms WHERE bundle_id = $1`, bundleID); err != nil {
		return "", fmt.Errorf("remove bundle BOM: %w", err)
	}

	if previous != "" {
		if err := dropBundleChecks(ctx, tx, bundleID); err != nil {
			return "", err
		}
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("remove bundle BOM: %w", err)
	}

	return previous, nil
}

// HasLaterSealedBundle reports whether another version of the bundle's name was
// sealed after b. Versions are ordered by sealing time (ties by id); a bundle
// restored without its sealing time counts from its creation.
func (p *BundleStore) HasLaterSealedBundle(ctx context.Context, b *models.ReleaseBundle) (bool, error) {
	at := b.CreatedAt
	if b.SealedAt != nil {
		at = *b.SealedAt
	}

	var later bool

	err := p.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM release_bundles
		  WHERE name = $1 AND id <> $2::uuid AND state <> 'draft'
		    AND (COALESCE(sealed_at, created_at), id) > ($3::timestamptz, $2::uuid))`,
		b.Name, b.ID, at,
	).Scan(&later)
	if err != nil {
		return false, fmt.Errorf("find later bundle versions: %w", err)
	}

	return later, nil
}

// WithBundlePushLock runs fn while no other process or goroutine pushes a
// bundle of that name, so that deciding which version is the latest and
// uploading it cannot interleave. fn uses other pooled connections, so holders
// share the lock slots that keep enough of the pool free for them. An error
// means the lock may not have been held for the whole of fn.
func (p *BundleStore) WithBundlePushLock(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	release, err := p.acquireLockSlot(ctx)
	if err != nil {
		return err
	}
	defer release()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("lock bundle push: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// The transaction idles while fn uploads: a server-side idle timeout must
	// not drop the lock under it.
	if _, err := tx.ExecContext(ctx,
		`SELECT set_config('idle_in_transaction_session_timeout', '0', true),
		        pg_advisory_xact_lock(hashtextextended('bundle-push:' || $1, 0))`, name,
	); err != nil {
		return fmt.Errorf("lock bundle push: %w", err)
	}

	if err := fn(ctx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("release bundle push lock: %w", err)
	}

	return nil
}

// GetBundleDependencyTrackPush returns the last push of a bundle, nil when it
// was never pushed.
func (p *BundleStore) GetBundleDependencyTrackPush(ctx context.Context, bundleID string) (*models.BundleDependencyTrackPush, error) {
	s := &models.BundleDependencyTrackPush{BundleID: bundleID}

	var pushedAt sql.NullTime

	err := p.db.QueryRowContext(ctx,
		`SELECT state, detail, project_uuid, project_name, project_version, components, latest, bom_pushed_at,
		        created_at, updated_at
		   FROM release_bundle_dependency_track_pushes WHERE bundle_id = $1`, bundleID,
	).Scan(&s.State, &s.Detail, &s.ProjectUUID, &s.ProjectName, &s.ProjectVersion, &s.Components, &s.Latest,
		&pushedAt, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // nil, nil is the standard Go "not found" pattern
	}

	if err != nil {
		return nil, fmt.Errorf("get bundle Dependency-Track push: %w", err)
	}

	if pushedAt.Valid {
		s.BOMPushedAt = &pushedAt.Time
	}

	return s, nil
}

// UpsertBundleDependencyTrackPush records the state of a bundle's push and
// fills in the stored times.
func (p *BundleStore) UpsertBundleDependencyTrackPush(ctx context.Context, s *models.BundleDependencyTrackPush) error {
	err := p.db.QueryRowContext(ctx,
		`INSERT INTO release_bundle_dependency_track_pushes
		     (bundle_id, state, detail, project_uuid, project_name, project_version, components, latest, bom_pushed_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (bundle_id) DO UPDATE SET state = EXCLUDED.state, detail = EXCLUDED.detail,
		     project_uuid = EXCLUDED.project_uuid, project_name = EXCLUDED.project_name,
		     project_version = EXCLUDED.project_version, components = EXCLUDED.components,
		     latest = EXCLUDED.latest, bom_pushed_at = EXCLUDED.bom_pushed_at, updated_at = now()
		 RETURNING created_at, updated_at`,
		s.BundleID, s.State, s.Detail, s.ProjectUUID, s.ProjectName, s.ProjectVersion, clampInt32(s.Components),
		s.Latest, s.BOMPushedAt,
	).Scan(&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert bundle Dependency-Track push: %w", err)
	}

	return nil
}

// BundleItemArtifact returns the live artifact of repository repoID that a
// bundle item (format, sha256, path) names, nil when the repository no longer
// holds it.
func (p *BundleStore) BundleItemArtifact(
	ctx context.Context, repo *models.Repository, format, sha256, path string,
) (*models.BundleItemArtifact, error) {
	loc := itempath.New(format, repo.Name, path)

	var (
		art *models.BundleItemArtifact
		err error
	)

	if format == "docker" {
		art, err = p.manifestArtifact(ctx, repo, sha256, loc)
	} else {
		art, err = p.fileArtifact(ctx, repo.ID, sha256, loc)
	}

	if err != nil {
		return nil, fmt.Errorf("resolve bundle item %s in repository %s: %w", sha256, repo.ID, err)
	}

	return art, nil
}

const bundleItemArtifactFilesSQL = `
SELECT f.id::text, f.path, f.filename, pk.name, v.version, v.id::text
  FROM package_files f
  JOIN blobs b ON b.id = f.blob_id
  JOIN package_versions v ON v.id = f.version_id
  JOIN packages pk ON pk.id = v.package_id
 WHERE f.repository_id = $1::uuid AND f.deleted_at IS NULL AND b.sha256 = $2
 ORDER BY pk.name, v.version, f.path`

func (p *BundleStore) fileArtifact(
	ctx context.Context, repoID, sha256 string, loc itempath.Locator,
) (*models.BundleItemArtifact, error) {
	art, versionID, err := p.pinnedFile(ctx, repoID, sha256, loc)
	if err != nil || art == nil {
		return nil, err
	}

	art.Files, err = p.versionFiles(ctx, versionID)
	if err != nil {
		return nil, err
	}

	return art, nil
}

// pinnedFile is the stored file the item names and the id of its version.
func (p *BundleStore) pinnedFile(
	ctx context.Context, repoID, sha256 string, loc itempath.Locator,
) (*models.BundleItemArtifact, string, error) {
	rows, err := p.db.QueryContext(ctx, bundleItemArtifactFilesSQL, repoID, sha256)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			f                        itempath.File
			name, version, versionID string
		)

		if err := rows.Scan(&f.ID, &f.Path, &f.Filename, &name, &version, &versionID); err != nil {
			return nil, "", err
		}

		if loc.File(f) {
			// The id its properties and scans are stored under: a file of an
			// unversioned package (raw) is known by its name alone.
			id := name
			if version != "" {
				id += "@" + version
			}

			return &models.BundleItemArtifact{ArtifactID: id, Name: name, Version: version, Filename: f.Filename},
				versionID, nil
		}
	}

	return nil, "", rows.Err()
}

// maxVersionFiles bounds the files of one package version looked at for the
// one that declares its dependencies.
const maxVersionFiles = 1000

// versionFiles lists the files stored under one package version (for a Maven
// snapshot: one build).
func (p *BundleStore) versionFiles(ctx context.Context, versionID string) ([]models.BundleArtifactFile, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT pk.format, f.filename, b.sha256
		   FROM package_files f
		   JOIN blobs b ON b.id = f.blob_id
		   JOIN package_versions v ON v.id = f.version_id
		   JOIN packages pk ON pk.id = v.package_id
		  WHERE f.version_id = $1::uuid AND f.deleted_at IS NULL AND f.listed
		  ORDER BY f.filename, f.id
		  LIMIT $2`, versionID, maxVersionFiles)
	if err != nil {
		return nil, fmt.Errorf("list version files: %w", err)
	}
	defer rows.Close()

	var files []models.BundleArtifactFile

	for rows.Next() {
		var f models.BundleArtifactFile
		if err := rows.Scan(&f.Format, &f.Filename, &f.SHA256); err != nil {
			return nil, fmt.Errorf("scan version file: %w", err)
		}

		files = append(files, f)
	}

	return files, rows.Err()
}

func (p *BundleStore) manifestArtifact(
	ctx context.Context, repo *models.Repository, sha256 string, loc itempath.Locator,
) (*models.BundleItemArtifact, error) {
	rows, err := p.db.QueryContext(ctx, bundleItemManifestsSQL, repo.ID, sha256)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			m    itempath.Manifest
			tags []byte
		)

		if err := rows.Scan(&m.ID, &m.Image, &m.Digest, &m.SHA256, &tags); err != nil {
			return nil, err
		}

		if err := json.Unmarshal(tags, &m.Tags); err != nil {
			return nil, fmt.Errorf("decode docker tags: %w", err)
		}

		if !loc.Docker(m) {
			continue
		}

		name := repo.Name
		if m.Image != "" {
			name += "/" + m.Image
		}

		version := namedTag(loc, m)

		return &models.BundleItemArtifact{ArtifactID: name + "@" + version, Name: name, Version: version, Digest: m.Digest}, nil
	}

	return nil, rows.Err()
}

// namedTag is the tag an image is known by for an item: the one the item's path
// names, else (a digest or bare image path) its first tag, else its digest.
func namedTag(loc itempath.Locator, m itempath.Manifest) string {
	bare := m
	bare.Tags = nil

	if !loc.Docker(bare) {
		for _, t := range m.Tags {
			one := bare
			one.Tags = []string{t}

			if loc.Docker(one) {
				return t
			}
		}
	}

	if len(m.Tags) > 0 {
		return m.Tags[0]
	}

	return m.Digest
}
