// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ociref"
)

// Reference kinds recorded in docker_manifest_refs.
const (
	dockerRefBlob     = "blob"
	dockerRefManifest = "manifest"
	// dockerRefIndexed marks a manifest whose references are fully recorded.
	dockerRefIndexed = "indexed"
)

// DockerGCStore is the storage side of Docker registry garbage collection
// (internal/worker.DockerGCWorker). PostgresDB implements it; the worker
// reports GC as unsupported for databases that do not.
//
// Soft-deleted (trashed) manifests are not GC candidates (purge removes them),
// but their recorded references keep counting: layers and child manifests that a
// trashed manifest references are never collected, and a live manifest that a
// trashed tag points at stays "tagged" until that tag is purged, so restoring
// from the trash never yields a dangling reference.
//
// Mutations take the repository's exclusive docker lock for the length of one
// transaction. Manifest and tag writes and the release bundle items that pin a
// manifest take the same lock shared, so each either completes before a GC
// transaction starts (and is then visible to it) or starts after it ends.
type DockerGCStore interface {
	// ListUnindexedDockerManifests returns up to limit manifests of the
	// repository whose references have not been recorded yet, leaving out the
	// manifests in skipIDs (ones the caller could not index this run).
	ListUnindexedDockerManifests(ctx context.Context, repoID string, skipIDs []string, limit int) ([]*models.DockerGCManifest, error)

	// SetDockerManifestRefs records the references of a manifest body and marks
	// the manifest indexed. A manifest deleted meanwhile is skipped silently.
	SetDockerManifestRefs(ctx context.Context, repoID string, m *models.DockerGCManifest, refs models.DockerManifestRefs) error

	// ListDockerGCManifests returns every live manifest of the repository with its
	// tagged/young flags (young: pushed within grace), index children and, for a
	// manifest held by dependent tags (cosign .sig/.att/.sbom/.src, referrers tag
	// schema), the subject digests of those tags.
	ListDockerGCManifests(ctx context.Context, repoID string, grace time.Duration) ([]*models.DockerGCManifest, error)

	// DeleteDockerManifestsForGC deletes those of the given manifests (by row id)
	// that are still live, older than grace, untagged (a dependent tag whose
	// subject is absent or deleted with them does not count) and that need no
	// manifest that stays: an index listing them, a referrer, their subject or the
	// subject of a dependent tag, directly or through others. Their dependent tags
	// go with them. It returns the ones actually deleted.
	DeleteDockerManifestsForGC(ctx context.Context, repoID string, ids []string, grace time.Duration) ([]*models.DockerGCManifest, error)

	// ExpireDockerManifests deletes the live manifests whose quay.expires-after
	// deadline has passed, with every tag that points at them, their referrers,
	// the manifests held only by their cosign/referrers dependent tags and the
	// children of a deleted index nothing else lists, bypassing the grace period.
	// A manifest a release bundle pins, and a child of a live index that stays, are
	// left. With dryRun it only reports what it would delete.
	ExpireDockerManifests(ctx context.Context, repoID string, dryRun bool) ([]*models.DockerGCManifest, error)

	// ListDockerGCBlobs returns up to limit blob records of the repository that
	// no manifest other than excludeManifestIDs references and that have not
	// been used within grace.
	ListDockerGCBlobs(
		ctx context.Context,
		repoID string,
		grace time.Duration,
		excludeManifestIDs []string,
		limit int,
	) ([]*models.DockerGCBlob, error)

	// DeleteDockerBlobsForGC deletes the given blob records (by digest) that are
	// still unreferenced and unused within grace, and returns the ones actually
	// deleted. The caller removes the underlying blobs with storage.SafeDeleteBlob.
	DeleteDockerBlobsForGC(ctx context.Context, repoID string, digests []string, grace time.Duration) ([]*models.DockerGCBlob, error)

	// BlobRowExists reports whether the global blobs table still has sha256.
	BlobRowExists(ctx context.Context, sha256 string) (bool, error)
}

var _ DockerGCStore = (*PostgresDB)(nil)

// dockerRepoLockKey is the advisory-lock key serialising registry GC
// mutations of one repository against manifest pushes.
func dockerRepoLockKey(repoID string) string { return "docker-repo:" + repoID }

// lockDockerRepoShared holds the repository's docker lock shared until tx ends,
// as writers that registry GC must not overlap do.
func lockDockerRepoShared(ctx context.Context, tx pgx.Tx, repoID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, dockerRepoLockKey(repoID)); err != nil {
		return fmt.Errorf("lock docker repository: %w", err)
	}

	return nil
}

// beginDockerGCTx starts a transaction holding the repository's exclusive
// docker lock until it ends.
func (p *DockerStore) beginDockerGCTx(ctx context.Context, repoID string) (pgx.Tx, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin docker gc tx: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, dockerRepoLockKey(repoID)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))

		return nil, fmt.Errorf("lock docker repository: %w", err)
	}

	return tx, nil
}

// DockerBlobImages is implemented by databases that track which images of a
// repository a blob belongs to, so RBAC path_pattern scoped to one image also
// scopes the blob digests it can read and reference.
type DockerBlobImages interface {
	// DockerBlobVisible reports whether the image may serve and reference the
	// blob: it is linked to the image, or it predates image links and has none.
	DockerBlobVisible(ctx context.Context, repoID, image, digest string) (bool, error)
	// LinkDockerBlob links a blob the repository holds to the image.
	LinkDockerBlob(ctx context.Context, repoID, image, digest string) error
}

var _ DockerBlobImages = (*PostgresDB)(nil)

func (p *DockerStore) DockerBlobVisible(ctx context.Context, repoID, image, digest string) (bool, error) {
	v, err := p.q.DockerBlobVisibleToImage(ctx, dbsqlc.DockerBlobVisibleToImageParams{RepositoryID: repoID, Image: image, Digest: digest})
	if err != nil {
		return false, fmt.Errorf("check docker blob image link: %w", err)
	}

	return v != nil && *v, nil
}

func (p *DockerStore) LinkDockerBlob(ctx context.Context, repoID, image, digest string) error {
	if err := p.q.LinkDockerBlobImages(
		ctx,
		dbsqlc.LinkDockerBlobImagesParams{RepositoryID: repoID, Image: image, Digests: []string{digest}},
	); err != nil {
		return fmt.Errorf("link docker blob to image: %w", err)
	}

	return nil
}

func insertDockerManifestRefs(
	ctx context.Context,
	q *dbsqlc.Queries,
	manifestID, repoID, image string,
	refs *models.DockerManifestRefs,
) error {
	for _, set := range []struct {
		kind    string
		digests []string
	}{
		{dockerRefBlob, refs.Blobs},
		{dockerRefManifest, refs.Manifests},
		{dockerRefIndexed, []string{""}},
	} {
		if len(set.digests) == 0 {
			continue
		}

		if err := q.InsertDockerManifestRefs(ctx, dbsqlc.InsertDockerManifestRefsParams{
			ManifestID:   manifestID,
			RepositoryID: repoID,
			Image:        image,
			Kind:         set.kind,
			Digests:      set.digests,
		}); err != nil {
			return fmt.Errorf("record docker manifest %s refs: %w", set.kind, err)
		}

		// An image that references a blob may serve it (covers manifests that
		// GC indexes after the fact).
		if set.kind == dockerRefBlob {
			if err := q.LinkDockerBlobImages(ctx, dbsqlc.LinkDockerBlobImagesParams{
				RepositoryID: repoID,
				Image:        image,
				Digests:      set.digests,
			}); err != nil {
				return fmt.Errorf("link docker blobs to image: %w", err)
			}
		}
	}

	return nil
}

func (p *DockerStore) ListUnindexedDockerManifests(
	ctx context.Context,
	repoID string,
	skipIDs []string,
	limit int,
) ([]*models.DockerGCManifest, error) {
	if skipIDs == nil {
		skipIDs = []string{}
	}

	rows, err := p.q.ListUnindexedDockerManifests(ctx, dbsqlc.ListUnindexedDockerManifestsParams{
		RepositoryID:    repoID,
		SkipManifestIds: skipIDs,
		RowLimit:        toInt32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list unindexed docker manifests: %w", err)
	}

	out := make([]*models.DockerGCManifest, len(rows))
	for i, r := range rows {
		out[i] = &models.DockerGCManifest{ID: r.ID, Image: r.Image, Digest: r.Digest, BlobSHA256: r.BlobSha256}
	}

	return out, nil
}

func (p *DockerStore) SetDockerManifestRefs(
	ctx context.Context,
	repoID string,
	m *models.DockerGCManifest,
	refs models.DockerManifestRefs,
) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin docker refs tx: %w", err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := insertDockerManifestRefs(ctx, p.q.WithTx(tx), m.ID, repoID, m.Image, &refs); err != nil {
		if IsForeignKeyViolation(err) {
			return nil // manifest deleted since it was listed
		}

		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit docker refs: %w", err)
	}

	return nil
}

func (p *DockerStore) ListDockerGCManifests(ctx context.Context, repoID string, grace time.Duration) ([]*models.DockerGCManifest, error) {
	rows, err := p.q.ListDockerGCManifests(ctx, dbsqlc.ListDockerGCManifestsParams{
		RepositoryID:   repoID,
		GraceSeconds:   grace.Seconds(),
		DependentTagRe: ociref.TagPattern,
	})
	if err != nil {
		return nil, fmt.Errorf("list docker gc manifests: %w", err)
	}

	out := make([]*models.DockerGCManifest, len(rows))
	for i, r := range rows {
		m := &models.DockerGCManifest{
			ID:            r.ID,
			Image:         r.Image,
			Digest:        r.Digest,
			SubjectDigest: r.SubjectDigest,
			Size:          r.Size,
			BlobSHA256:    r.BlobSha256,
			Tagged:        r.Tagged,
			Young:         r.Young,
			Quarantined:   r.Quarantined,
		}
		if r.Children != "" {
			m.Children = strings.Split(r.Children, ",")
		}

		if r.DependentOf != "" {
			m.DependentOf = strings.Split(r.DependentOf, ",")
		}

		out[i] = m
	}

	return out, nil
}

func (p *DockerStore) DeleteDockerManifestsForGC(
	ctx context.Context,
	repoID string,
	ids []string,
	grace time.Duration,
) ([]*models.DockerGCManifest, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	tx, err := p.beginDockerGCTx(ctx, repoID)
	if err != nil {
		return nil, err
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := p.q.WithTx(tx)

	needs, err := q.ListDockerGCDeleteRequirements(ctx, dbsqlc.ListDockerGCDeleteRequirementsParams{
		RepositoryID:   repoID,
		Ids:            ids,
		GraceSeconds:   grace.Seconds(),
		DependentTagRe: ociref.TagPattern,
	})
	if err != nil {
		return nil, fmt.Errorf("list docker gc delete requirements: %w", err)
	}

	eligible := dockerGCEligible(needs)
	if len(eligible) == 0 {
		return nil, nil
	}

	rows, err := q.DeleteDockerManifestsForGC(ctx, dbsqlc.DeleteDockerManifestsForGCParams{RepositoryID: repoID, Ids: eligible})
	if err != nil {
		return nil, fmt.Errorf("delete docker manifests for gc: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit docker manifest gc: %w", err)
	}

	out := make([]*models.DockerGCManifest, len(rows))
	for i, r := range rows {
		out[i] = &models.DockerGCManifest{ID: r.ID, Image: r.Image, Digest: r.Digest, Size: r.Size, BlobSHA256: r.BlobSha256}
	}

	return out, nil
}

// dockerGCEligible returns the candidates that may be deleted: those that need
// only manifests deleted with them. One needing a manifest that is not a
// candidate stays, and so does everything that needs one that stays. Each
// requirement is visited once, however long the chains are.
func dockerGCEligible(needs []dbsqlc.ListDockerGCDeleteRequirementsRow) []string {
	// stays holds every candidate, true once it is known to stay.
	stays := make(map[string]bool, len(needs))
	for _, n := range needs {
		stays[n.ID] = false
	}

	neededBy := make(map[string][]string)

	var queue []string

	keep := func(id string) {
		if !stays[id] {
			stays[id] = true

			queue = append(queue, id)
		}
	}

	for _, n := range needs {
		if _, candidate := stays[n.Needs]; candidate {
			neededBy[n.Needs] = append(neededBy[n.Needs], n.ID)
		} else {
			keep(n.ID)
		}
	}

	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]

		for _, dependent := range neededBy[id] {
			keep(dependent)
		}
	}

	eligible := make([]string, 0, len(stays))

	for id, kept := range stays {
		if !kept {
			eligible = append(eligible, id)
		}
	}

	return eligible
}

// expiryClosureRounds bounds how many times dependents of dependents are
// followed (a signature of a signature of an image).
const expiryClosureRounds = 4

func gcManifest(id, image, digest string, size int64, blobSHA256 string) *models.DockerGCManifest {
	return &models.DockerGCManifest{ID: id, Image: image, Digest: digest, Size: size, BlobSHA256: blobSHA256}
}

func (p *DockerStore) ExpireDockerManifests(ctx context.Context, repoID string, dryRun bool) ([]*models.DockerGCManifest, error) {
	tx, err := p.beginDockerGCTx(ctx, repoID)
	if err != nil {
		return nil, err
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := p.q.WithTx(tx)

	roots, err := q.ListDockerExpiredManifests(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("list expired docker manifests: %w", err)
	}

	if len(roots) == 0 {
		return nil, nil
	}

	doomed := make([]*models.DockerGCManifest, 0, len(roots))
	frontier := make([]string, 0, len(roots))

	for _, r := range roots {
		doomed = append(doomed, gcManifest(r.ID, r.Image, r.Digest, r.Size, r.BlobSha256))
		frontier = append(frontier, r.ID)
	}

	all := slices.Clone(frontier)

	for range expiryClosureRounds {
		deps, err := q.ListDockerExpiryDependents(ctx, dbsqlc.ListDockerExpiryDependentsParams{
			RepositoryID: repoID, Ids: all, DependentTagRe: ociref.TagPattern,
		})
		if err != nil {
			return nil, fmt.Errorf("list dependents of expired docker manifests: %w", err)
		}

		if len(deps) == 0 {
			break
		}

		for _, d := range deps {
			doomed = append(doomed, gcManifest(d.ID, d.Image, d.Digest, d.Size, d.BlobSha256))
			all = append(all, d.ID)
		}
	}

	if dryRun {
		return doomed, nil
	}

	rows, err := q.DeleteDockerExpiredManifests(ctx, dbsqlc.DeleteDockerExpiredManifestsParams{RepositoryID: repoID, Ids: all})
	if err != nil {
		return nil, fmt.Errorf("delete expired docker manifests: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit docker manifest expiry: %w", err)
	}

	out := make([]*models.DockerGCManifest, len(rows))
	for i, r := range rows {
		out[i] = gcManifest(r.ID, r.Image, r.Digest, r.Size, r.BlobSha256)
	}

	return out, nil
}

func (p *DockerStore) ListDockerGCBlobs(
	ctx context.Context,
	repoID string,
	grace time.Duration,
	excludeManifestIDs []string,
	limit int,
) ([]*models.DockerGCBlob, error) {
	if excludeManifestIDs == nil {
		excludeManifestIDs = []string{}
	}

	rows, err := p.q.ListDockerGCBlobs(ctx, dbsqlc.ListDockerGCBlobsParams{
		RepositoryID:       repoID,
		GraceSeconds:       grace.Seconds(),
		ExcludeManifestIds: excludeManifestIDs,
		RowLimit:           toInt32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list docker gc blobs: %w", err)
	}

	out := make([]*models.DockerGCBlob, len(rows))
	for i, r := range rows {
		out[i] = &models.DockerGCBlob{Digest: r.Digest, BlobSHA256: r.BlobSha256, Size: r.Size}
	}

	return out, nil
}

func (p *DockerStore) DeleteDockerBlobsForGC(
	ctx context.Context,
	repoID string,
	digests []string,
	grace time.Duration,
) ([]*models.DockerGCBlob, error) {
	if len(digests) == 0 {
		return nil, nil
	}

	tx, err := p.beginDockerGCTx(ctx, repoID)
	if err != nil {
		return nil, err
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rows, err := p.q.WithTx(tx).DeleteDockerBlobsForGC(ctx, dbsqlc.DeleteDockerBlobsForGCParams{
		RepositoryID: repoID,
		Digests:      digests,
		GraceSeconds: grace.Seconds(),
	})
	if err != nil {
		return nil, fmt.Errorf("delete docker blobs for gc: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit docker blob gc: %w", err)
	}

	out := make([]*models.DockerGCBlob, len(rows))
	for i, r := range rows {
		out[i] = &models.DockerGCBlob{Digest: r.Digest, BlobSHA256: r.BlobSha256, Size: r.Size}
	}

	return out, nil
}

func (p *DockerStore) BlobRowExists(ctx context.Context, sha256 string) (bool, error) {
	exists, err := p.q.BlobRowExists(ctx, sha256)
	if err != nil {
		return false, fmt.Errorf("check blob row: %w", err)
	}

	return exists, nil
}

// DockerBlobToucher is implemented by databases that track when a registry
// blob was last used, so registry GC keeps recently used blobs.
type DockerBlobToucher interface {
	// TouchDockerBlob records a use of the blob and reports false when the
	// repository no longer has it.
	TouchDockerBlob(ctx context.Context, repoID, digest string) (bool, error)
}

var _ DockerBlobToucher = (*PostgresDB)(nil)
