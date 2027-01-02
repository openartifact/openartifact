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

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// Docker blob methods

// DockerStore owns the OCI/Docker tables: blobs, uploads, manifests, tags, the catalog and garbage collection.
type DockerStore struct{ *core }

// CreateDockerBlob upserts the blob's content into the global blobs table
// (docker_blobs.blob_id FKs into blobs, which holds the media type, size
// and sha256) and inserts the per-repo
// docker_blobs registry row referencing it. blob.Inserted reports whether the
// repository's row is new (false: it already held the blob).
func (p *DockerStore) CreateDockerBlob(ctx context.Context, blob *models.DockerBlob) error {
	blobID, err := p.upsertBlobWithMediaType(ctx, blob.BlobSHA256, blob.BlobSHA256, blob.MediaType, blob.Size)
	if err != nil {
		return fmt.Errorf("failed to upsert blob for docker blob: %w", err)
	}

	size := blob.Size

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin docker blob tx: %w", err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := p.q.WithTx(tx)

	row, err := q.CreateDockerBlob(ctx, dbsqlc.CreateDockerBlobParams{
		RepositoryID: blob.RepositoryID,
		Digest:       blob.Digest,
		BlobID:       blobID,
		SizeBytes:    &size,
	})
	if err != nil {
		return fmt.Errorf("failed to create docker blob: %w", err)
	}

	if blob.Image != nil {
		if err := q.LinkDockerBlobImages(ctx, dbsqlc.LinkDockerBlobImagesParams{
			RepositoryID: blob.RepositoryID,
			Image:        *blob.Image,
			Digests:      []string{blob.Digest},
		}); err != nil {
			return fmt.Errorf("link docker blob to image: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit docker blob: %w", err)
	}

	blob.ID = row.ID
	blob.CreatedAt = row.CreatedAt
	blob.Inserted = row.Inserted

	return nil
}

// upsertBlobWithMediaType is like UpsertBlob but also sets media_type on
// insert. The blobs row is shared by every repository and format: the first
// writer's media_type stays (a later writer, possibly another tenant storing
// the same bytes, never overwrites it), and a size recorded as 0 is corrected
// by the first writer that knows the real one.
func (p *core) upsertBlobWithMediaType(ctx context.Context, sha256, blobKey, mediaType string, sizeBytes int64) (string, error) {
	if err := validateBlobSHA256(sha256); err != nil {
		return "", err
	}

	var blobID string

	err := p.db.QueryRowContext(ctx,
		`INSERT INTO blobs (sha256, size_bytes, media_type, blob_key)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (sha256) DO UPDATE SET
		     size_bytes = CASE WHEN blobs.size_bytes = 0 THEN EXCLUDED.size_bytes ELSE blobs.size_bytes END
		 RETURNING id`,
		sha256, sizeBytes, mediaType, blobKey,
	).Scan(&blobID)
	if err != nil {
		return "", fmt.Errorf("upsert blob: %w", err)
	}

	return blobID, nil
}

func (p *DockerStore) GetDockerBlob(ctx context.Context, repoID, digest string) (*models.DockerBlob, error) {
	row, err := p.q.GetDockerBlob(ctx, dbsqlc.GetDockerBlobParams{
		RepositoryID: repoID,
		Digest:       digest,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // nil, nil is the standard Go "not found" pattern
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get docker blob: %w", err)
	}

	return &models.DockerBlob{
		ID:           row.ID,
		RepositoryID: row.RepositoryID,
		Digest:       row.Digest,
		MediaType:    row.MediaType,
		Size:         row.Size,
		BlobSHA256:   row.BlobSha256,
		CreatedAt:    row.CreatedAt,
	}, nil
}

// ErrDockerRowNotFound is returned by DeleteDockerBlobFromImage and DeleteDockerManifest
// when no row matched: a concurrent request removed it first. Callers release
// the row's storage quota only when the delete removed it.
var ErrDockerRowNotFound = errors.New("docker row not found")

// DockerBlobDeletion is what DeleteDockerBlobFromImage did.
type DockerBlobDeletion int

const (
	// DockerBlobUnlinked: the image no longer reaches the blob, but other
	// images or manifests still hold the repository's record of it.
	DockerBlobUnlinked DockerBlobDeletion = iota + 1
	// DockerBlobRemoved: nothing held the blob, so the repository's record is
	// gone. The caller releases its storage quota and bytes.
	DockerBlobRemoved
	// DockerBlobInUse: a live manifest of the image references the blob (or the
	// blob has no image link and another image's manifest does); nothing was
	// changed.
	DockerBlobInUse
)

// DeleteDockerBlobFromImage deletes the blob for one image: it drops the
// image's link, and the repository's record of the blob only when no other
// image link and no manifest holds it. A blob a live manifest of the image
// references is refused with DockerBlobInUse. It returns ErrDockerRowNotFound
// when the record vanished meanwhile. It runs under the repository's exclusive
// docker lock, so a concurrent manifest push cannot reference the blob between
// the checks and the delete.
func (p *DockerStore) DeleteDockerBlobFromImage(ctx context.Context, repoID, image, digest string) (DockerBlobDeletion, error) {
	tx, err := p.beginDockerGCTx(ctx, repoID)
	if err != nil {
		return 0, err
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := p.q.WithTx(tx)

	inUse, err := q.DockerImageReferencesBlob(
		ctx,
		dbsqlc.DockerImageReferencesBlobParams{RepositoryID: repoID, Image: image, Digest: digest},
	)
	if err != nil {
		return 0, fmt.Errorf("check docker blob references: %w", err)
	}

	if inUse {
		return DockerBlobInUse, nil
	}

	if _, err := q.DeleteDockerBlobImageLink(
		ctx,
		dbsqlc.DeleteDockerBlobImageLinkParams{RepositoryID: repoID, Image: image, Digest: digest},
	); err != nil {
		return 0, fmt.Errorf("unlink docker blob: %w", err)
	}

	held, err := q.DockerBlobStillHeld(ctx, dbsqlc.DockerBlobStillHeldParams{RepositoryID: repoID, Digest: digest})
	if err != nil {
		return 0, fmt.Errorf("check docker blob holders: %w", err)
	}

	result := DockerBlobUnlinked

	if held {
		// A blob without any image link predates image links and stays visible
		// to every image: unlinking cannot hide it from this one.
		visible, err := q.DockerBlobVisibleToImage(
			ctx,
			dbsqlc.DockerBlobVisibleToImageParams{RepositoryID: repoID, Image: image, Digest: digest},
		)
		if err != nil {
			return 0, fmt.Errorf("check docker blob image link: %w", err)
		}

		if visible != nil && *visible {
			return DockerBlobInUse, nil
		}
	} else {
		n, err := q.DeleteDockerBlob(ctx, dbsqlc.DeleteDockerBlobParams{RepositoryID: repoID, Digest: digest})
		if err != nil {
			return 0, fmt.Errorf("failed to delete docker blob: %w", err)
		}

		if n == 0 {
			return 0, ErrDockerRowNotFound
		}

		result = DockerBlobRemoved
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit docker blob delete: %w", err)
	}

	return result, nil
}

func (p *DockerStore) ListDockerBlobs(ctx context.Context, repoID string) ([]*models.DockerBlob, error) {
	rows, err := p.q.ListDockerBlobs(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to list docker blobs: %w", err)
	}

	blobs := make([]*models.DockerBlob, len(rows))
	for i, row := range rows {
		blobs[i] = &models.DockerBlob{
			ID:           row.ID,
			RepositoryID: row.RepositoryID,
			Digest:       row.Digest,
			MediaType:    row.MediaType,
			Size:         row.Size,
			BlobSHA256:   row.BlobSha256,
			CreatedAt:    row.CreatedAt,
		}
	}

	return blobs, nil
}

// Docker upload methods

func (p *DockerStore) CreateDockerUpload(ctx context.Context, upload *models.DockerUpload) error {
	row, err := p.q.CreateDockerUpload(ctx, dbsqlc.CreateDockerUploadParams{
		RepositoryID: upload.RepositoryID,
		Image:        upload.Image,
		UploadUuid:   upload.UploadUUID,
		Offset:       upload.Offset,
	})

	return finishCreate(insertedRow(row), err, "create docker upload", &upload.ID, &upload.CreatedAt, &upload.UpdatedAt)
}

// GetDockerUpload returns the session started for image in the repository, nil
// when there is none: a session asked through another image, or one that
// predates the image column, does not exist for the caller.
func (p *DockerStore) GetDockerUpload(ctx context.Context, repositoryID, image, uploadUUID string) (*models.DockerUpload, error) {
	row, err := p.q.GetDockerUpload(ctx, dbsqlc.GetDockerUploadParams{
		RepositoryID: repositoryID,
		Image:        image,
		UploadUuid:   uploadUUID,
	})

	return mapRow(row, err, "get docker upload", dockerUploadFromRow)
}

func dockerUploadFromRow(row dbsqlc.DockerUpload) *models.DockerUpload {
	var image string
	if row.Image != nil {
		image = *row.Image
	}

	return &models.DockerUpload{
		ID:           row.ID,
		RepositoryID: row.RepositoryID,
		Image:        image,
		UploadUUID:   row.UploadUuid,
		Offset:       row.Offset,
		HashState:    row.HashState,
		StageState:   row.StageState,
		CreatedAt:    row.CreatedAt,
		UpdatedAt:    row.UpdatedAt,
	}
}

// AcquireDockerUploadLease takes the session's lease for token (a UUID) for ttl
// and returns the session as it stands, so the caller starts from the committed
// position. It returns nil when the session does not exist for image or another
// live lease holds it.
func (p *DockerStore) AcquireDockerUploadLease(
	ctx context.Context,
	repositoryID, image, uploadUUID, token string,
	ttl time.Duration,
) (*models.DockerUpload, error) {
	row, err := p.q.AcquireDockerUploadLease(ctx, dbsqlc.AcquireDockerUploadLeaseParams{
		RepositoryID: repositoryID,
		Image:        image,
		UploadUuid:   uploadUUID,
		Token:        token,
		TtlSeconds:   ttl.Seconds(),
	})

	return mapRow(row, err, "acquire docker upload lease", dockerUploadFromRow)
}

// RenewDockerUploadLease extends the lease held by token to ttl from now. It
// reports false when the lease is no longer held (expired and taken over, or
// the session is gone).
func (p *DockerStore) RenewDockerUploadLease(
	ctx context.Context,
	repositoryID, uploadUUID, token string,
	ttl time.Duration,
) (bool, error) {
	n, err := p.q.RenewDockerUploadLease(ctx, dbsqlc.RenewDockerUploadLeaseParams{
		RepositoryID: repositoryID,
		UploadUuid:   uploadUUID,
		Token:        token,
		TtlSeconds:   ttl.Seconds(),
	})
	if err != nil {
		return false, fmt.Errorf("failed to renew docker upload lease: %w", err)
	}

	return n == 1, nil
}

// ReleaseDockerUploadLease clears the lease if token still holds it; it is not
// an error when it does not.
func (p *DockerStore) ReleaseDockerUploadLease(ctx context.Context, repositoryID, uploadUUID, token string) error {
	if err := p.q.ReleaseDockerUploadLease(ctx, dbsqlc.ReleaseDockerUploadLeaseParams{
		RepositoryID: repositoryID,
		UploadUuid:   uploadUUID,
		Token:        token,
	}); err != nil {
		return fmt.Errorf("failed to release docker upload lease: %w", err)
	}

	return nil
}

// AdvanceDockerUpload moves the session from oldOffset to newOffset and records
// hashState and stageState with it, in one compare-and-set statement. keepLease
// extends the lease held by token to ttl; otherwise the lease is released with
// the move. It reports whether the session moved: false means the lease was
// lost, the offset is not oldOffset, or the session is gone, and nothing
// changed.
func (p *DockerStore) AdvanceDockerUpload(
	ctx context.Context,
	repositoryID, uploadUUID, token string,
	oldOffset, newOffset int64,
	hashState []byte,
	stageState string,
	ttl time.Duration,
	keepLease bool,
) (bool, error) {
	n, err := p.q.AdvanceDockerUpload(ctx, dbsqlc.AdvanceDockerUploadParams{
		NewOffset:    newOffset,
		HashState:    hashState,
		StageState:   stageState,
		KeepLease:    keepLease,
		TtlSeconds:   ttl.Seconds(),
		RepositoryID: repositoryID,
		UploadUuid:   uploadUUID,
		Token:        token,
		OldOffset:    oldOffset,
	})
	if err != nil {
		return false, fmt.Errorf("failed to advance docker upload: %w", err)
	}

	return n == 1, nil
}

// ExistingDockerUploadIDs returns the ids among ids that are the upload UUID of
// a live session.
func (p *DockerStore) ExistingDockerUploadIDs(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	found, err := p.q.ExistingDockerUploadIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to look up docker uploads: %w", err)
	}

	return found, nil
}

func (p *DockerStore) DeleteDockerUpload(ctx context.Context, repositoryID, uploadUUID string) error {
	if err := p.q.DeleteDockerUpload(ctx, dbsqlc.DeleteDockerUploadParams{
		RepositoryID: repositoryID,
		UploadUuid:   uploadUUID,
	}); err != nil {
		return fmt.Errorf("failed to delete docker upload: %w", err)
	}

	return nil
}

// DeleteStaleDockerUploads deletes the upload sessions idle since before the
// cutoff and returns their UUIDs.
func (p *DockerStore) DeleteStaleDockerUploads(ctx context.Context, cutoff time.Time) ([]string, error) {
	uuids, err := p.q.DeleteStaleDockerUploads(ctx, cutoff)
	if err != nil {
		return nil, fmt.Errorf("failed to delete stale docker uploads: %w", err)
	}

	return uuids, nil
}

// DockerUploadSweepStore is implemented by PostgresDB; the upload sweeper
// reports itself unsupported for databases that do not.
type DockerUploadSweepStore interface {
	DeleteStaleDockerUploads(ctx context.Context, cutoff time.Time) ([]string, error)
	ExistingDockerUploadIDs(ctx context.Context, ids []string) ([]string, error)
}

var _ DockerUploadSweepStore = (*PostgresDB)(nil)

// ErrDockerBlobsMissing is returned by CreateDockerManifest when a blob the
// manifest requires is not (or no longer) available to its image.
var ErrDockerBlobsMissing = errors.New("manifest references a blob that is not available to the image")

// Docker manifest methods

// CreateDockerManifest upserts the manifest row. When m.Refs is set, the
// references of the manifest body are recorded in the same transaction, under
// the shared per-repository docker lock that registry GC takes exclusively
// before it deletes anything: GC then sees either none of this push or all of
// it, never a manifest whose references it cannot see yet. m.Inserted reports
// whether the live row is new (false: a re-push refreshed the existing one).
func (p *DockerStore) CreateDockerManifest(ctx context.Context, m *models.DockerManifest) error {
	params := dbsqlc.CreateDockerManifestParams{
		RepositoryID: m.RepositoryID,
		Image:        m.Image,
		Digest:       m.Digest,
		MediaType:    m.MediaType,
		BlobID:       m.BlobID,
		Size:         m.Size,
		Column7:      m.SubjectDigest,
		CreatedAt:    createdAtOrNil(m.CreatedAt),
		ExpiresAt:    m.ExpiresAt,
	}

	if m.Refs == nil {
		row, err := p.q.CreateDockerManifest(ctx, params)
		if err != nil {
			return fmt.Errorf("failed to create docker manifest: %w", err)
		}

		m.ID = row.ID
		m.CreatedAt = row.CreatedAt
		m.UpdatedAt = row.UpdatedAt
		m.Inserted = row.Inserted

		return nil
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin docker manifest tx: %w", err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := lockDockerRepoShared(ctx, tx, m.RepositoryID); err != nil {
		return err
	}

	q := p.q.WithTx(tx)

	// GC deletes unused blobs under the exclusive lock, so under the shared
	// lock every required blob that is present stays until this commit.
	if len(m.RequiredBlobs) > 0 {
		n, err := q.CountDockerBlobsVisibleToImage(ctx, dbsqlc.CountDockerBlobsVisibleToImageParams{
			RepositoryID: m.RepositoryID,
			Image:        m.Image,
			Digests:      m.RequiredBlobs,
		})
		if err != nil {
			return fmt.Errorf("verify docker manifest blobs: %w", err)
		}

		if n != int64(len(m.RequiredBlobs)) {
			return ErrDockerBlobsMissing
		}
	}

	row, err := q.CreateDockerManifest(ctx, params)
	if err != nil {
		return fmt.Errorf("failed to create docker manifest: %w", err)
	}

	if err := insertDockerManifestRefs(ctx, q, row.ID, m.RepositoryID, m.Image, m.Refs); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit docker manifest: %w", err)
	}

	m.ID = row.ID
	m.CreatedAt = row.CreatedAt
	m.UpdatedAt = row.UpdatedAt
	m.Inserted = row.Inserted

	return nil
}

// TouchDockerBlob records that a client has just relied on the blob (HEAD
// probe, re-push, mount), so registry GC keeps it for its grace period. It
// reports false when the repository no longer has the blob.
func (p *DockerStore) TouchDockerBlob(ctx context.Context, repoID, digest string) (bool, error) {
	_, err := p.q.TouchDockerBlob(ctx, dbsqlc.TouchDockerBlobParams{RepositoryID: repoID, Digest: digest})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to touch docker blob: %w", err)
	}

	return true, nil
}

// DockerImageExists reports whether the image holds a live manifest.
func (p *DockerStore) DockerImageExists(ctx context.Context, repoID, image string) (bool, error) {
	exists, err := p.q.DockerImageExists(ctx, dbsqlc.DockerImageExistsParams{RepositoryID: repoID, Image: image})
	if err != nil {
		return false, fmt.Errorf("failed to check docker image: %w", err)
	}

	return exists, nil
}

func (p *DockerStore) GetDockerManifest(ctx context.Context, repoID, image, digest string) (*models.DockerManifest, error) {
	row, err := p.q.GetDockerManifest(ctx, dbsqlc.GetDockerManifestParams{
		RepositoryID: repoID,
		Image:        image,
		Digest:       digest,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // nil, nil is the standard Go "not found" pattern
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get docker manifest: %w", err)
	}

	return &models.DockerManifest{
		ID:            row.ID,
		RepositoryID:  row.RepositoryID,
		Image:         row.Image,
		Digest:        row.Digest,
		MediaType:     row.MediaType,
		BlobID:        row.BlobID,
		Size:          row.Size,
		SubjectDigest: row.SubjectDigest,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
		ExpiresAt:     row.ExpiresAt,
	}, nil
}

// ListDockerManifestsByRepo lists every manifest for a repository, with its
// blob's sha256 resolved via a JOIN (unlike BlobID above, which is the raw,
// restore-incompatible blobs.id UUID). Used only by backup export.
func (p *DockerStore) ListDockerManifestsByRepo(ctx context.Context, repoID string) ([]*models.DockerManifest, error) {
	rows, err := p.q.ListDockerManifestsByRepo(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to list docker manifests by repo: %w", err)
	}

	manifests := make([]*models.DockerManifest, len(rows))
	for i, row := range rows {
		manifests[i] = &models.DockerManifest{
			ID:            row.ID,
			RepositoryID:  row.RepositoryID,
			Image:         row.Image,
			Digest:        row.Digest,
			MediaType:     row.MediaType,
			Size:          row.Size,
			SubjectDigest: row.SubjectDigest,
			BlobSHA256:    row.BlobSha256,
			CreatedAt:     row.CreatedAt,
			UpdatedAt:     row.UpdatedAt,
			ExpiresAt:     row.ExpiresAt,
		}
	}

	return manifests, nil
}

// ListDockerManifestsBySubject returns manifests in repoID whose OCI
// `subject` field points at subjectDigest, for the Referrers API
// (GET /v2/<name>/referrers/<digest>). No sqlc query exists for this
// lookup, so it runs directly against p.db.
func (p *DockerStore) ListDockerManifestsBySubject(
	ctx context.Context,
	repoID, image, subjectDigest string,
) ([]*models.DockerManifest, error) {
	rows, err := p.db.QueryContext(ctx,
		`SELECT id, repository_id, image, digest, media_type, blob_id, size,
		        COALESCE(subject_digest, ''), created_at, updated_at
		 FROM docker_manifests
		 WHERE repository_id = $1 AND image = $2 AND subject_digest = $3 AND deleted_at IS NULL
		 ORDER BY created_at`,
		repoID, image, subjectDigest,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list docker manifests by subject: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var manifests []*models.DockerManifest

	for rows.Next() {
		m := &models.DockerManifest{}
		if err := rows.Scan(&m.ID, &m.RepositoryID, &m.Image, &m.Digest, &m.MediaType, &m.BlobID, &m.Size,
			&m.SubjectDigest, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan docker manifest: %w", err)
		}

		manifests = append(manifests, m)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list docker manifests by subject: %w", err)
	}

	return manifests, nil
}

// DeleteDockerManifest permanently removes the live manifest row and returns
// ErrDockerRowNotFound when there was none.
func (p *DockerStore) DeleteDockerManifest(ctx context.Context, repoID, image, digest string) error {
	n, err := p.q.DeleteDockerManifest(ctx, dbsqlc.DeleteDockerManifestParams{
		RepositoryID: repoID,
		Image:        image,
		Digest:       digest,
	})
	if err != nil {
		return fmt.Errorf("failed to delete docker manifest: %w", err)
	}

	if n == 0 {
		return ErrDockerRowNotFound
	}

	return nil
}

// Docker tag methods

// UpsertDockerTag creates the tag or moves it to tag.ManifestDigest. With
// tag.KeepExisting a live tag on another digest is left alone and the write is
// ErrDuplicate.
func (p *DockerStore) UpsertDockerTag(ctx context.Context, tag *models.DockerTag) error {
	// The shared docker lock keeps a tag from appearing between registry GC
	// judging its manifest and deleting it.
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin docker tag tx: %w", err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := lockDockerRepoShared(ctx, tx, tag.RepositoryID); err != nil {
		return err
	}

	row, err := p.q.WithTx(tx).UpsertDockerTag(ctx, dbsqlc.UpsertDockerTagParams{
		RepositoryID:   tag.RepositoryID,
		Image:          tag.Image,
		Name:           tag.Name,
		ManifestDigest: tag.ManifestDigest,
		CreatedAt:      createdAtOrNil(tag.CreatedAt),
		KeepExisting:   tag.KeepExisting,
	})
	if isNoRows(err) {
		return ErrDuplicate
	}

	if err != nil {
		return fmt.Errorf("failed to upsert docker tag: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit docker tag: %w", err)
	}

	tag.ID = row.ID
	tag.CreatedAt = row.CreatedAt
	tag.UpdatedAt = row.UpdatedAt

	return nil
}

func (p *DockerStore) GetDockerTag(ctx context.Context, repoID, image, name string) (*models.DockerTag, error) {
	row, err := p.q.GetDockerTag(ctx, dbsqlc.GetDockerTagParams{
		RepositoryID: repoID,
		Image:        image,
		Name:         name,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // nil, nil is the standard Go "not found" pattern
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get docker tag: %w", err)
	}

	return &models.DockerTag{
		ID:             row.ID,
		RepositoryID:   row.RepositoryID,
		Image:          row.Image,
		Name:           row.Name,
		ManifestDigest: row.ManifestDigest,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}, nil
}

// ListDockerTagIDsByDigest returns the ids of the live tags of the image that
// point at digest: the identifiers a scan of the image is recorded under.
func (p *DockerStore) ListDockerTagIDsByDigest(ctx context.Context, repoID, image, digest string) ([]string, error) {
	ids, err := p.q.ListDockerTagIDsByDigest(ctx, dbsqlc.ListDockerTagIDsByDigestParams{
		RepositoryID:   repoID,
		Image:          image,
		ManifestDigest: digest,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list docker tag ids by digest: %w", err)
	}

	return ids, nil
}

// ListDockerTagsByDigest returns every live tag in the repository that points
// at digest, including aliases across different images.
func (p *DockerStore) ListDockerTagsByDigest(ctx context.Context, repoID, digest string) ([]*models.DockerTag, error) {
	rows, err := p.q.ListDockerTagsByDigest(ctx, dbsqlc.ListDockerTagsByDigestParams{
		RepositoryID:   repoID,
		ManifestDigest: digest,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list docker tags by digest: %w", err)
	}

	tags := make([]*models.DockerTag, len(rows))
	for i, row := range rows {
		tags[i] = &models.DockerTag{
			ID:             row.ID,
			RepositoryID:   row.RepositoryID,
			Image:          row.Image,
			Name:           row.Name,
			ManifestDigest: row.ManifestDigest,
			CreatedAt:      row.CreatedAt,
			UpdatedAt:      row.UpdatedAt,
		}
	}

	return tags, nil
}

// DockerBlobQuarantined reports whether a live manifest of the repository that
// references the blob is quarantined (see the query for the keys).
func (p *DockerStore) DockerBlobQuarantined(ctx context.Context, repoID, digest string) (bool, error) {
	quarantined, err := p.q.DockerBlobQuarantined(ctx, dbsqlc.DockerBlobQuarantinedParams{RepositoryID: repoID, Digest: digest})
	if err != nil {
		return false, fmt.Errorf("failed to check docker blob quarantine: %w", err)
	}

	return quarantined, nil
}

// DockerIndexesOfManifest returns the digests of the newest image indexes of a
// hosted repository that list the manifest with this digest.
func (p *DockerStore) DockerIndexesOfManifest(ctx context.Context, repoID, digest string) ([]string, error) {
	out, err := p.q.DockerIndexesOfManifest(ctx, dbsqlc.DockerIndexesOfManifestParams{RepositoryID: repoID, Digest: digest})
	if err != nil {
		return nil, fmt.Errorf("failed to look up docker indexes: %w", err)
	}

	return out, nil
}

// DockerImagesByDigest returns the images with the manifest digest in any
// repository, the best match for the reference name:tag first, then those of
// the repository repoID. The caller filters them by who may read them.
func (p *DockerStore) DockerImagesByDigest(ctx context.Context, repoID, digest, name, tag string) ([]models.StoredImage, error) {
	rows, err := p.q.DockerImagesByDigest(
		ctx,
		dbsqlc.DockerImagesByDigestParams{RepositoryID: repoID, Digest: digest, Name: name, Tag: tag},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to look up docker images by digest: %w", err)
	}

	out := make([]models.StoredImage, len(rows))
	for i, row := range rows {
		out[i] = models.StoredImage{RepositoryID: row.RepositoryID, Package: row.Package, Version: row.Version}
	}

	return out, nil
}

// DockerContentHeld reports whether the repository, hosted or proxy, holds the
// manifest or blob with this digest ("sha256:<hex>").
func (p *DockerStore) DockerContentHeld(ctx context.Context, repoID, digest string) (bool, error) {
	held, err := p.q.DockerContentHeld(ctx, dbsqlc.DockerContentHeldParams{RepositoryID: repoID, Digest: digest})
	if err != nil {
		return false, fmt.Errorf("failed to look up docker content: %w", err)
	}

	return held, nil
}

func (p *DockerStore) DeleteDockerTag(ctx context.Context, repoID, image, name string) error {
	if err := p.q.DeleteDockerTag(ctx, dbsqlc.DeleteDockerTagParams{
		RepositoryID: repoID,
		Image:        image,
		Name:         name,
	}); err != nil {
		return fmt.Errorf("failed to delete docker tag: %w", err)
	}

	return nil
}

// DeleteDockerTagsByDigest removes every tag of the image that points at digest.
func (p *DockerStore) DeleteDockerTagsByDigest(ctx context.Context, repoID, image, digest string) error {
	if err := p.q.DeleteDockerTagsByDigest(ctx, dbsqlc.DeleteDockerTagsByDigestParams{
		RepositoryID:   repoID,
		Image:          image,
		ManifestDigest: digest,
	}); err != nil {
		return fmt.Errorf("failed to delete docker tags by digest: %w", err)
	}

	return nil
}

func (p *DockerStore) ListDockerTags(ctx context.Context, repoID, image, last string, n int) ([]*models.DockerTag, error) {
	if n <= 0 {
		n = 100
	}

	var dbTags []dbsqlc.DockerTag

	if last != "" {
		rows, err := p.q.ListDockerTagsAfter(ctx, dbsqlc.ListDockerTagsAfterParams{
			RepositoryID: repoID,
			Image:        image,
			Name:         last,
			Limit:        toInt32(n),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to list docker tags: %w", err)
		}

		dbTags = rows
	} else {
		rows, err := p.q.ListDockerTags(ctx, dbsqlc.ListDockerTagsParams{
			RepositoryID: repoID,
			Image:        image,
			Limit:        toInt32(n),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to list docker tags: %w", err)
		}

		dbTags = rows
	}

	return dockerTagsFromRows(dbTags), nil
}

// ListDockerTagsByRepo lists tags across every image of a repository, for
// backup export.
func (p *DockerStore) ListDockerTagsByRepo(ctx context.Context, repoID string, limit int) ([]*models.DockerTag, error) {
	rows, err := p.q.ListDockerTagsByRepo(ctx, dbsqlc.ListDockerTagsByRepoParams{
		RepositoryID: repoID,
		Limit:        toInt32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list docker tags by repo: %w", err)
	}

	return dockerTagsFromRows(rows), nil
}

func dockerTagsFromRows(rows []dbsqlc.DockerTag) []*models.DockerTag {
	tags := make([]*models.DockerTag, len(rows))
	for i, row := range rows {
		tags[i] = &models.DockerTag{
			ID:             row.ID,
			RepositoryID:   row.RepositoryID,
			Image:          row.Image,
			Name:           row.Name,
			ManifestDigest: row.ManifestDigest,
			CreatedAt:      row.CreatedAt,
			UpdatedAt:      row.UpdatedAt,
		}
	}

	return tags
}
