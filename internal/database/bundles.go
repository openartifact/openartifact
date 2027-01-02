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
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/itempath"
)

// PromotionPipeline methods

// BundleStore owns promotion pipelines and release bundles.
type BundleStore struct{ *core }

func (p *BundleStore) CreatePromotionPipeline(ctx context.Context, pp *models.PromotionPipeline) error {
	stagesJSON, err := json.Marshal(pp.Stages)
	if err != nil {
		return fmt.Errorf("failed to marshal pipeline stages: %w", err)
	}

	now := time.Now()
	pp.CreatedAt = now
	pp.UpdatedAt = now

	return p.db.QueryRowContext(ctx,
		`INSERT INTO promotion_pipelines (name, description, stages, creator_id, created_at, updated_at)
		 VALUES ($1, $2, $3, (SELECT id FROM auth_users WHERE username = $4), $5, $6)
		 RETURNING id`,
		pp.Name, pp.Description, stagesJSON, pp.CreatedBy, pp.CreatedAt, pp.UpdatedAt,
	).Scan(&pp.ID)
}

func (p *BundleStore) GetPromotionPipelineByName(ctx context.Context, name string) (*models.PromotionPipeline, error) {
	return p.getPromotionPipeline(ctx, "name", name)
}

func (p *BundleStore) GetPromotionPipelineByID(ctx context.Context, id string) (*models.PromotionPipeline, error) {
	return p.getPromotionPipeline(ctx, "id", id)
}

// getPromotionPipeline reads one promotion pipeline by its id or name column.
func (p *BundleStore) getPromotionPipeline(ctx context.Context, column, value string) (*models.PromotionPipeline, error) {
	pp := &models.PromotionPipeline{}

	err := p.db.QueryRowContext(ctx,
		`SELECT pp.id, pp.name, COALESCE(pp.description,''), pp.stages, COALESCE(u.username,''), pp.created_at, pp.updated_at
		 FROM promotion_pipelines pp
		 LEFT JOIN auth_users u ON u.id = pp.creator_id
		 WHERE pp.`+column+` = $1`, value,
	).Scan(&pp.ID, &pp.Name, &pp.Description, &pp.StagesRaw, &pp.CreatedBy, &pp.CreatedAt, &pp.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get promotion pipeline by %s: %w", column, err)
	}

	if err := json.Unmarshal(pp.StagesRaw, &pp.Stages); err != nil {
		return nil, fmt.Errorf("failed to unmarshal pipeline stages: %w", err)
	}

	return pp, nil
}

// PipelinePatch names the columns an edit writes; nil fields leave the stored
// value alone.
type PipelinePatch struct {
	Description *string
	Stages      *[]models.PipelineStage
}

// PatchPromotionPipeline writes only the columns in patch, so a concurrent edit
// of the other column is not reverted by a stale snapshot. It returns the
// updated pipeline, or nil when it does not exist.
func (p *BundleStore) PatchPromotionPipeline(ctx context.Context, id string, patch PipelinePatch) (*models.PromotionPipeline, error) {
	var stages []byte

	if patch.Stages != nil {
		var err error

		if stages, err = json.Marshal(*patch.Stages); err != nil {
			return nil, fmt.Errorf("failed to marshal pipeline stages: %w", err)
		}
	}

	var updatedID string

	err := p.db.QueryRowContext(ctx,
		`UPDATE promotion_pipelines SET
			description = COALESCE($2, description),
			stages = COALESCE($3::jsonb, stages),
			updated_at = now()
		 WHERE id = $1
		 RETURNING id`,
		id, patch.Description, stages,
	).Scan(&updatedID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to update promotion pipeline: %w", err)
	}

	return p.GetPromotionPipelineByID(ctx, updatedID)
}

func (p *BundleStore) DeletePromotionPipeline(ctx context.Context, id string) error {
	_, err := p.db.ExecContext(ctx, `DELETE FROM promotion_pipelines WHERE id=$1`, id)
	return err
}

func (p *BundleStore) ListPromotionPipelines(ctx context.Context) ([]*models.PromotionPipeline, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT pp.id, pp.name, COALESCE(pp.description,''), pp.stages, COALESCE(u.username,''), pp.created_at, pp.updated_at
		 FROM promotion_pipelines pp
		 LEFT JOIN auth_users u ON u.id = pp.creator_id
		 ORDER BY pp.name`,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list promotion pipelines: %w", err)
	}
	defer rows.Close()

	var result []*models.PromotionPipeline

	for rows.Next() {
		pp := &models.PromotionPipeline{}
		if err := rows.Scan(&pp.ID, &pp.Name, &pp.Description, &pp.StagesRaw, &pp.CreatedBy, &pp.CreatedAt, &pp.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan promotion pipeline: %w", err)
		}

		if err := json.Unmarshal(pp.StagesRaw, &pp.Stages); err != nil {
			return nil, fmt.Errorf("failed to unmarshal pipeline stages: %w", err)
		}

		result = append(result, pp)
	}

	return result, rows.Err()
}

// ReleaseBundle methods

func (p *BundleStore) CreateReleaseBundle(ctx context.Context, b *models.ReleaseBundle) error {
	now := time.Now()
	b.CreatedAt = now

	b.UpdatedAt = now
	if b.State == "" {
		b.State = models.BundleStateDraft
	}

	var lineage *string

	if len(b.RestoreLineage) > 0 {
		raw, err := json.Marshal(b.RestoreLineage)
		if err != nil {
			return fmt.Errorf("encode restore lineage: %w", err)
		}

		text := string(raw)
		lineage = &text
	}

	return p.db.QueryRowContext(ctx,
		`INSERT INTO release_bundles (name, version, description, state, pipeline_id, current_stage, creator_id,
		                              created_at, updated_at, sealed_at, archived_at, gpg_key_id, gpg_signature, signed_manifest,
		                              sealer_id, archiver_id, restore_lineage)
		 VALUES ($1, $2, $3, $4, $5, $6, (SELECT id FROM auth_users WHERE username = $7), $8, $9, $10, $11, $12, $13, $14,
		         (SELECT id FROM auth_users WHERE username = $15), (SELECT id FROM auth_users WHERE username = $16), $17)
		 RETURNING id`,
		b.Name, b.Version, b.Description, b.State, b.PipelineID, b.CurrentStage, b.CreatedBy, b.CreatedAt, b.UpdatedAt,
		b.SealedAt, b.ArchivedAt, b.GPGKeyID, b.GPGSignature, b.SignedManifest, b.SealedBy, b.ArchivedBy, lineage,
	).Scan(&b.ID)
}

// releaseBundleSelect is shared by GetReleaseBundle, GetReleaseBundleByID and
// ListReleaseBundles: created_by/sealed_by/archived_by are UUID FKs
// (creator_id/sealer_id/archiver_id) resolved back to usernames
// via a join against auth_users so callers keep seeing plain username strings.
const releaseBundleSelect = `SELECT rb.id, rb.name, rb.version, COALESCE(rb.description,''), rb.state, rb.pipeline_id, rb.current_stage,
	        COALESCE(uc.username,''), COALESCE(rb.creator_id::text,''), rb.sealed_at, us.username, rb.archived_at, ua.username,
	        rb.gpg_key_id, rb.gpg_signature, rb.signed_manifest, rb.restore_lineage, rb.created_at, rb.updated_at,
	        x.id::text, bl.sha256, bl.size_bytes, x.spec_version, x.components, x.uploaded_by, x.uploaded_at
	 FROM release_bundles rb
	 LEFT JOIN release_bundle_boms x ON x.bundle_id = rb.id
	 LEFT JOIN blobs bl ON bl.id = x.blob_id
	 LEFT JOIN auth_users uc ON uc.id = rb.creator_id
	 LEFT JOIN auth_users us ON us.id = rb.sealer_id
	 LEFT JOIN auth_users ua ON ua.id = rb.archiver_id`

func (p *BundleStore) GetReleaseBundle(ctx context.Context, name, version string) (*models.ReleaseBundle, error) {
	b, err := scanReleaseBundle(p.db.QueryRowContext(ctx, releaseBundleSelect+` WHERE rb.name=$1 AND rb.version=$2`, name, version))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get release bundle: %w", err)
	}

	return b, nil
}

func (p *BundleStore) GetReleaseBundleByID(ctx context.Context, id string) (*models.ReleaseBundle, error) {
	b, err := scanReleaseBundle(p.db.QueryRowContext(ctx, releaseBundleSelect+` WHERE rb.id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get release bundle by id: %w", err)
	}

	return b, nil
}

// scanReleaseBundle reads one row of releaseBundleSelect.
func scanReleaseBundle(row interface{ Scan(dest ...any) error }) (*models.ReleaseBundle, error) {
	var (
		b                            models.ReleaseBundle
		bomID, sha, spec, uploadedBy sql.NullString
		size, components             sql.NullInt64
		uploadedAt                   sql.NullTime
		lineage                      []byte
	)

	err := row.Scan(&b.ID, &b.Name, &b.Version, &b.Description, &b.State, &b.PipelineID, &b.CurrentStage,
		&b.CreatedBy, &b.CreatorID, &b.SealedAt, &b.SealedBy, &b.ArchivedAt, &b.ArchivedBy,
		&b.GPGKeyID, &b.GPGSignature, &b.SignedManifest, &lineage, &b.CreatedAt, &b.UpdatedAt,
		&bomID, &sha, &size, &spec, &components, &uploadedBy, &uploadedAt)
	if err == nil && lineage != nil {
		err = json.Unmarshal(lineage, &b.RestoreLineage)
	}

	if err != nil {
		return nil, err //nolint:wrapcheck // callers wrap, and test for sql.ErrNoRows
	}

	if bomID.Valid {
		b.BOM = &models.BundleBOM{
			ID: bomID.String, BundleID: b.ID, SHA256: sha.String, SizeBytes: size.Int64, SpecVersion: spec.String,
			Components: int(components.Int64), UploadedBy: uploadedBy.String, UploadedAt: uploadedAt.Time,
		}
	}

	return &b, nil
}

// ArchiveReleaseBundle moves a sealed bundle to archived with a conditional
// UPDATE of the archive columns only, so a concurrent promotion's progress is
// kept. It reports false when the bundle is not sealed (any more).
func (p *BundleStore) ArchiveReleaseBundle(
	ctx context.Context,
	bundleID, archivedBy string,
	archivedAt time.Time,
) (bool, error) {
	n, err := p.q.ArchiveReleaseBundle(ctx, dbsqlc.ArchiveReleaseBundleParams{
		ID:         bundleID,
		ArchivedAt: &archivedAt,
		ArchivedBy: archivedBy,
	})
	if err != nil {
		return false, fmt.Errorf("failed to archive release bundle: %w", err)
	}

	return n > 0, nil
}

// DeleteReleaseBundle deletes a draft bundle and reports whether it did: a
// bundle that was sealed meanwhile, or is gone, is left alone.
func (p *BundleStore) DeleteReleaseBundle(ctx context.Context, id string) (bool, error) {
	n, err := p.q.DeleteReleaseBundle(ctx, id)
	if err != nil {
		return false, fmt.Errorf("delete release bundle: %w", err)
	}

	return n > 0, nil
}

func (p *BundleStore) ListReleaseBundles(
	ctx context.Context,
	nameFilter, stateFilter string,
	page, limit int,
) ([]*models.ReleaseBundle, int, error) {
	args := []any{}
	where := "WHERE 1=1"

	i := 1
	if nameFilter != "" {
		where += fmt.Sprintf(" AND name ILIKE $%d", i)

		args = append(args, "%"+escapeLike(nameFilter)+"%")
		i++
	}

	if stateFilter != "" {
		where += fmt.Sprintf(" AND state = $%d", i)

		args = append(args, stateFilter)
		i++
	}

	var total int
	if err := p.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_bundles "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("failed to count release bundles: %w", err)
	}

	offset := (page - 1) * limit
	args = append(args, limit, offset)

	rows, err := p.db.QueryContext(ctx,
		releaseBundleSelect+` `+where+fmt.Sprintf(` ORDER BY rb.created_at DESC LIMIT $%d OFFSET $%d`, i, i+1),
		args...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list release bundles: %w", err)
	}
	defer rows.Close()

	var result []*models.ReleaseBundle

	for rows.Next() {
		b, err := scanReleaseBundle(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan release bundle: %w", err)
		}

		result = append(result, b)
	}

	return result, total, rows.Err()
}

// ReleaseBundleItem methods

// AddBundleItem inserts a bundle item. release_bundle_items has no
// component_id column, so item.ComponentID never round-trips through storage.
// The adder is stored as an adder_id UUID FK resolved from AddedBy (username) via a scalar subquery.
func (p *BundleStore) AddBundleItem(ctx context.Context, item *models.ReleaseBundleItem) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// No manifest check here: a restore may add the item before its content.
	if err := lockDockerPinSources(ctx, tx, item); err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx,
		`WITH ref AS (
		     INSERT INTO artifact_refs (repository_id, artifact_path, format)
		     VALUES ($3, $5, $6)
		     ON CONFLICT (repository_id, artifact_path) DO UPDATE SET format = EXCLUDED.format
		     RETURNING id
		 )
		 INSERT INTO release_bundle_items
		 (id, bundle_id, source_repo_id, artifact_ref_id, sha256, artifact_path, format, size_bytes, adder_id, added_at)
		 SELECT $1, $2, $3, ref.id, $4, $5, $6, $7, (SELECT id FROM auth_users WHERE username = $8), $9
		 FROM ref
		 ON CONFLICT (bundle_id, sha256) DO NOTHING`,
		item.ID, item.BundleID, item.SourceRepoID,
		item.SHA256, item.ArtifactPath, item.Format, item.SizeBytes, item.AddedBy, orNow(item.AddedAt),
	)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// lockDockerPinSources takes, shared and until tx ends, the docker lock of the
// source repository of every docker item. Registry GC holds it exclusively from
// reading what is pinned to deleting, so a pin commits before that or after it.
// The repositories are locked in id order, so two writers cannot deadlock.
func lockDockerPinSources(ctx context.Context, tx *sql.Tx, items ...*models.ReleaseBundleItem) error {
	var repoIDs []string

	for _, item := range items {
		if item.Format != "docker" {
			continue
		}

		// The lock key is text: other spellings of the id must give the same one.
		id, err := uuid.Parse(item.SourceRepoID)
		if err != nil {
			return fmt.Errorf("parse source repository id: %w", err)
		}

		repoIDs = append(repoIDs, id.String())
	}

	slices.Sort(repoIDs)

	for _, repoID := range slices.Compact(repoIDs) {
		if _, err := tx.ExecContext(
			ctx,
			`SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`,
			dockerRepoLockKey(repoID),
		); err != nil {
			return fmt.Errorf("lock docker repository: %w", err)
		}
	}

	return nil
}

// checkDockerItemStored reports ErrBundleItemNotStored when the manifest of a
// docker item was removed since the caller verified it. The caller holds the
// lock of lockDockerPinSources.
func checkDockerItemStored(ctx context.Context, tx *sql.Tx, item *models.ReleaseBundleItem) error {
	var repoName string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM repositories WHERE id = $1`, item.SourceRepoID).Scan(&repoName); err != nil {
		return fmt.Errorf("read source repository: %w", err)
	}

	stored, err := manifestStored(ctx, tx, item.SourceRepoID, item.SHA256, itempath.New(item.Format, repoName, item.ArtifactPath))
	if err != nil {
		return fmt.Errorf("check docker manifest: %w", err)
	}

	if !stored {
		return ErrBundleItemNotStored
	}

	return nil
}

// bundleItemFilesSQL lists the live package files of repository $1 stored as
// the blob with sha256 $2.
const bundleItemFilesSQL = `
SELECT f.id::text, f.path, f.filename
  FROM package_files f
  JOIN blobs b ON b.id = f.blob_id
 WHERE f.repository_id = $1::uuid AND f.deleted_at IS NULL AND b.sha256 = $2`

// bundleItemManifestsSQL lists the live docker manifests of repository $1
// stored as the blob with sha256 $2, with the names of their live tags.
const bundleItemManifestsSQL = `
SELECT m.id::text, m.image, m.digest, b.sha256,
       COALESCE((SELECT jsonb_agg(t.name ORDER BY t.name)
                   FROM docker_tags t
                  WHERE t.repository_id = m.repository_id AND t.image = m.image
                    AND t.manifest_digest = m.digest AND t.deleted_at IS NULL), '[]'::jsonb)
  FROM docker_manifests m
  JOIN blobs b ON b.id = m.blob_id
 WHERE m.repository_id = $1::uuid AND m.deleted_at IS NULL AND b.sha256 = $2`

// BundleItemStored reports whether repository repoID holds a live artifact of
// the given format whose content digest is sha256 and which path names. The
// path is read by itempath, the same reading the promotion engine resolves the
// item by. A bundle item that fails it would sign a claim about the repository
// that the repository does not back.
func (p *BundleStore) BundleItemStored(ctx context.Context, repoID, repoName, format, sha256, path string) (bool, error) {
	loc := itempath.New(format, repoName, path)

	var (
		stored bool
		err    error
	)

	if format == "docker" {
		stored, err = manifestStored(ctx, p.db, repoID, sha256, loc)
	} else {
		stored, err = p.fileStored(ctx, repoID, sha256, loc)
	}

	if err != nil {
		return false, fmt.Errorf("check bundle item %s in repository %s: %w", sha256, repoID, err)
	}

	return stored, nil
}

func (p *BundleStore) fileStored(ctx context.Context, repoID, sha256 string, loc itempath.Locator) (bool, error) {
	rows, err := p.db.QueryContext(ctx, bundleItemFilesSQL, repoID, sha256)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var f itempath.File
		if err := rows.Scan(&f.ID, &f.Path, &f.Filename); err != nil {
			return false, err
		}

		if loc.File(f) {
			return true, nil
		}
	}

	return false, rows.Err()
}

func manifestStored(
	ctx context.Context,
	db interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	},
	repoID, sha256 string,
	loc itempath.Locator,
) (bool, error) {
	rows, err := db.QueryContext(ctx, bundleItemManifestsSQL, repoID, sha256)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			m    itempath.Manifest
			tags []byte
		)

		if err := rows.Scan(&m.ID, &m.Image, &m.Digest, &m.SHA256, &tags); err != nil {
			return false, err
		}

		if err := json.Unmarshal(tags, &m.Tags); err != nil {
			return false, fmt.Errorf("decode docker tags: %w", err)
		}

		if loc.Docker(m) {
			return true, nil
		}
	}

	return false, rows.Err()
}

// RemoveBundleItem deletes an item, and with it the bundle's checks, only while
// the bundle is still a draft. The bundle row is locked first, so a concurrent
// seal cannot slip in between; a non-draft bundle yields ErrBundleNotDraft.
// Removing an item that is already gone is a no-op.
func (p *BundleStore) RemoveBundleItem(ctx context.Context, bundleID, sha256 string) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockDraftBundle(ctx, tx, bundleID); err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM release_bundle_items WHERE bundle_id = $1 AND sha256 = $2`, bundleID, sha256)
	if err != nil {
		return fmt.Errorf("failed to remove bundle item: %w", err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}

	if err := dropBundleChecks(ctx, tx, bundleID); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit bundle item removal: %w", err)
	}

	return nil
}

func (p *BundleStore) ListBundleItems(ctx context.Context, bundleID string) ([]*models.ReleaseBundleItem, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT rbi.id, rbi.bundle_id, rbi.source_repo_id, rbi.sha256, rbi.artifact_path, rbi.format, rbi.size_bytes,
		        COALESCE(u.username,''), rbi.added_at
		 FROM release_bundle_items rbi
		 LEFT JOIN auth_users u ON u.id = rbi.adder_id
		 WHERE rbi.bundle_id=$1 ORDER BY rbi.added_at`, bundleID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list bundle items: %w", err)
	}
	defer rows.Close()

	var result []*models.ReleaseBundleItem

	for rows.Next() {
		item := &models.ReleaseBundleItem{}
		if err := rows.Scan(&item.ID, &item.BundleID, &item.SourceRepoID,
			&item.SHA256, &item.ArtifactPath, &item.Format, &item.SizeBytes, &item.AddedBy, &item.AddedAt); err != nil {
			return nil, fmt.Errorf("failed to scan bundle item: %w", err)
		}

		result = append(result, item)
	}

	return result, rows.Err()
}

func (p *BundleStore) GetBundleItem(ctx context.Context, bundleID, sha256 string) (*models.ReleaseBundleItem, error) {
	item := &models.ReleaseBundleItem{}

	err := p.db.QueryRowContext(ctx,
		`SELECT rbi.id, rbi.bundle_id, rbi.source_repo_id, rbi.sha256, rbi.artifact_path, rbi.format, rbi.size_bytes,
		        COALESCE(u.username,''), rbi.added_at
		 FROM release_bundle_items rbi
		 LEFT JOIN auth_users u ON u.id = rbi.adder_id
		 WHERE rbi.bundle_id=$1 AND rbi.sha256=$2`, bundleID, sha256,
	).Scan(&item.ID, &item.BundleID, &item.SourceRepoID,
		&item.SHA256, &item.ArtifactPath, &item.Format, &item.SizeBytes, &item.AddedBy, &item.AddedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get bundle item: %w", err)
	}

	return item, nil
}

// BundlePromotion methods

func (p *BundleStore) CreateBundlePromotion(ctx context.Context, pr *models.BundlePromotion) error {
	pr.StartedAt = time.Now()
	if pr.Status == "" {
		pr.Status = models.PromotionStatusInProgress
	}

	return p.db.QueryRowContext(ctx,
		`INSERT INTO bundle_promotions (bundle_id, from_stage, to_stage, target_repo_id, status, promoter_id, notes, item_count, started_at)
		 VALUES ($1, $2, $3, $4, $5, (SELECT id FROM auth_users WHERE username = $6), $7, $8, $9)
		 RETURNING id`,
		pr.BundleID, pr.FromStage, pr.ToStage, pr.TargetRepoID, pr.Status,
		pr.PromotedBy, pr.Notes, pr.ItemCount, pr.StartedAt,
	).Scan(&pr.ID)
}

func (p *BundleStore) ListBundlePromotions(ctx context.Context, bundleID string) ([]*models.BundlePromotion, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT bp.id, bp.bundle_id, bp.from_stage, bp.to_stage, bp.target_repo_id, bp.status, COALESCE(u.username,''),
		        COALESCE(bp.notes,''), bp.error_message, bp.item_count, bp.started_at, bp.completed_at
		 FROM bundle_promotions bp
		 LEFT JOIN auth_users u ON u.id = bp.promoter_id
		 WHERE bp.bundle_id=$1 ORDER BY bp.started_at`, bundleID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list bundle promotions: %w", err)
	}
	defer rows.Close()

	var result []*models.BundlePromotion

	for rows.Next() {
		pr := &models.BundlePromotion{}
		if err := rows.Scan(&pr.ID, &pr.BundleID, &pr.FromStage, &pr.ToStage, &pr.TargetRepoID,
			&pr.Status, &pr.PromotedBy, &pr.Notes, &pr.ErrorMessage, &pr.ItemCount,
			&pr.StartedAt, &pr.CompletedAt); err != nil {
			return nil, fmt.Errorf("failed to scan bundle promotion: %w", err)
		}

		result = append(result, pr)
	}

	return result, rows.Err()
}

// lockDraftBundle row-locks the bundle for the rest of tx. It returns
// ErrBundleNotFound or ErrBundleNotDraft for a bundle that cannot change.
func lockDraftBundle(ctx context.Context, tx *sql.Tx, bundleID string) error {
	var state string

	err := tx.QueryRowContext(ctx, `SELECT state FROM release_bundles WHERE id = $1 FOR UPDATE`, bundleID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBundleNotFound
	}

	if err != nil {
		return fmt.Errorf("failed to lock release bundle: %w", err)
	}

	if state != string(models.BundleStateDraft) {
		return ErrBundleNotDraft
	}

	return nil
}

// AddBundleItems inserts all items atomically. The bundle row is locked and
// must be in draft state; otherwise ErrBundleNotDraft / ErrBundleNotFound is
// returned and nothing is inserted. Items whose (bundle_id, sha256) already
// exists are skipped. Each item's ID is filled in. A docker item whose manifest
// is no longer stored yields ErrBundleItemNotStored. A new item drops the
// bundle's checks.
func (p *BundleStore) AddBundleItems(ctx context.Context, bundleID string, items []*models.ReleaseBundleItem) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockDraftBundle(ctx, tx, bundleID); err != nil {
		return err
	}

	if err := lockDockerPinSources(ctx, tx, items...); err != nil {
		return err
	}

	changed := false

	for _, item := range items {
		if item.Format == "docker" {
			if err := checkDockerItemStored(ctx, tx, item); err != nil {
				return fmt.Errorf("failed to add bundle item %q: %w", item.SHA256, err)
			}
		}

		var added bool

		err := tx.QueryRowContext(ctx, `
			WITH ref AS (
				INSERT INTO artifact_refs (repository_id, artifact_path, format)
				VALUES ($2, $4, $5)
				ON CONFLICT (repository_id, artifact_path) DO UPDATE SET format = EXCLUDED.format
				RETURNING id
			), ins AS (
				INSERT INTO release_bundle_items
				(bundle_id, source_repo_id, artifact_ref_id, sha256, artifact_path, format, size_bytes, adder_id, added_at)
				SELECT $1, $2, ref.id, $3, $4, $5, $6, (SELECT id FROM auth_users WHERE username = $7), $8
				FROM ref
				ON CONFLICT (bundle_id, sha256) DO NOTHING
				RETURNING id
			)
			SELECT COALESCE(
				(SELECT id FROM ins),
				(SELECT id FROM release_bundle_items WHERE bundle_id = $1 AND sha256 = $3)), EXISTS (SELECT 1 FROM ins)`,
			bundleID, item.SourceRepoID, item.SHA256, item.ArtifactPath, item.Format, item.SizeBytes, item.AddedBy, orNow(item.AddedAt),
		).Scan(&item.ID, &added)
		if err != nil {
			return fmt.Errorf("failed to add bundle item %q: %w", item.SHA256, err)
		}

		item.BundleID = bundleID
		changed = changed || added
	}

	if changed {
		if err := dropBundleChecks(ctx, tx, bundleID); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit bundle items: %w", err)
	}

	return nil
}

// SealReleaseBundle moves a draft bundle to sealed with a conditional UPDATE
// (WHERE state = 'draft'), so concurrent item adds/seals cannot interleave.
// It reports whether the bundle was sealed; false means it was no longer a
// draft (or does not exist), or, when sig is given, that its items changed
// since the manifest was signed. A bundle with no items is never sealed.
func (p *BundleStore) SealReleaseBundle(
	ctx context.Context,
	bundleID, sealedBy string,
	sealedAt time.Time,
	sig *models.BundleSignature,
) (bool, error) {
	var keyID, signature, itemIDs, bomSHA *string

	if sig != nil {
		ids := strings.Join(sig.ItemIDs, ",")
		keyID, signature, itemIDs, bomSHA = &sig.KeyFingerprint, &sig.Signature, &ids, &sig.BOMSHA256
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failed to seal release bundle: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// The row is locked before the UPDATE, so the UPDATE's snapshot sees every
	// item and BOM change committed by a writer that held the lock.
	if err := lockDraftBundle(ctx, tx, bundleID); errors.Is(err, ErrBundleNotDraft) || errors.Is(err, ErrBundleNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("failed to seal release bundle: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE release_bundles
		SET state = 'sealed', sealed_at = $2, sealer_id = (SELECT id FROM auth_users WHERE username = $3),
		    gpg_key_id = $4, gpg_signature = $5, updated_at = now()
		WHERE id = $1 AND state = 'draft'
		  AND EXISTS (SELECT 1 FROM release_bundle_items WHERE bundle_id = $1)
		  AND ($6::text IS NULL OR $6::text = (
		        SELECT COALESCE(string_agg(id::text, ',' ORDER BY id::text COLLATE "C"), '')
		        FROM release_bundle_items WHERE bundle_id = $1))
		  AND ($7::text IS NULL OR $7::text = COALESCE((
		        SELECT bl.sha256 FROM release_bundle_boms x JOIN blobs bl ON bl.id = x.blob_id
		        WHERE x.bundle_id = $1), ''))`,
		bundleID, sealedAt, sealedBy, keyID, signature, itemIDs, bomSHA)
	if err != nil {
		return false, fmt.Errorf("failed to seal release bundle: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to seal release bundle: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to seal release bundle: %w", err)
	}

	return n > 0, nil
}
