// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ocimanifest"
)

// Scan results, VEX decisions and bundle items name an artifact by path or by
// the id of its row. Restored rows have new ids, so those references are
// rewritten here. Proxy cache entries are not archived; a reference to one is
// written to the archive as the entry's cache key, which download checks too.

// restoredArtifactID rewrites a reference of the restored repository repoID.
// ok is false for a row id the restored data does not contain.
func (e *Engine) restoredArtifactID(ctx context.Context, st *restoreState, repoID, id string) (string, bool) {
	if docker, ok := st.dockerIDs[id]; ok {
		return docker, true
	}

	if uuid.Validate(id) != nil {
		return id, true
	}

	row := database.RestoredRowID(repoID, id)

	exists, err := e.db.RestoredRowExists(ctx, row)
	if err != nil {
		e.log.Warnw("failed to look up a restored artifact", "repo_id", repoID, "artifact_id", id, "error", err)
	}

	if !exists {
		return id, false
	}

	return row, true
}

// remapHold rewrites *artifactID and reports a quarantine that cannot follow
// its artifact.
func (e *Engine) remapHold(ctx context.Context, st *restoreState, repoID string, artifactID *string, quarantined bool) {
	id, ok := e.restoredArtifactID(ctx, st, repoID, *artifactID)
	if !ok && quarantined {
		e.restoreWarn("a quarantine refers to an artifact that is not in the restored data and is not enforced",
			"repo_id", repoID, "artifact_id", *artifactID)
	}

	*artifactID = id
}

func (e *Engine) restoreSBOMReport(ctx context.Context, st *restoreState, r *models.SBOMReport) error {
	r.ArtifactID, _ = e.restoredArtifactID(ctx, st, r.RepositoryID, r.ArtifactID)
	return e.db.CreateSBOMReport(ctx, r)
}

func (e *Engine) restoreAIAnalysis(ctx context.Context, st *restoreState, a *models.AIAnalysis) error {
	a.ArtifactID, _ = e.restoredArtifactID(ctx, st, a.RepositoryID, a.ArtifactID)
	return e.db.UpsertAIAnalysis(ctx, a)
}

func (e *Engine) restoreVEXStatement(ctx context.Context, st *restoreState, s *models.VEXStatement) error {
	s.ArtifactID, _ = e.restoredArtifactID(ctx, st, s.RepositoryID, s.ArtifactID)
	s.FeedID = st.feedIDMap[s.FeedID]
	s.PeerID = "" // federation peers are not archived

	return e.db.UpsertVEXStatement(ctx, s)
}

func (e *Engine) restoreVulnResult(ctx context.Context, st *restoreState, r *models.VulnScanResult) error {
	e.remapHold(ctx, st, r.RepositoryID, &r.ArtifactID, r.Quarantined)
	return e.db.CreateVulnScanResult(ctx, r)
}

func (e *Engine) restoreSecretResult(ctx context.Context, st *restoreState, r *models.SecretScanResult) error {
	e.remapHold(ctx, st, r.RepositoryID, &r.ArtifactID, r.Quarantined)
	return e.db.CreateSecretScanResult(ctx, r)
}

func (e *Engine) restoreLicenseResult(ctx context.Context, st *restoreState, r *models.LicenseScanResult) error {
	e.remapHold(ctx, st, r.RepositoryID, &r.ArtifactID, r.Quarantined)

	// Two archived results can name one artifact (a cache entry id and its
	// key); the license upsert replaces, so a clean one must not lift a hold.
	key := r.RepositoryID + "\x00" + r.ArtifactID
	if _, held := st.heldLicenses[key]; held && !r.Quarantined {
		return nil
	}

	if r.Quarantined {
		st.heldLicenses[key] = struct{}{}
	}

	return e.db.CreateLicenseScanResult(ctx, r)
}

func (e *Engine) restoreDockerBlob(ctx context.Context, st *restoreState, b *models.DockerBlob) error {
	old := b.ID
	if err := e.db.CreateDockerBlob(ctx, b); err != nil {
		return err
	}

	st.dockerIDs[old] = b.ID

	return nil
}

func (e *Engine) restoreDockerManifest(ctx context.Context, st *restoreState, m *models.DockerManifest) error {
	// The blob content lands separately (restoreBlob).
	if err := linkRowBlob(ctx, "docker manifest", m.BlobSHA256, &m.BlobID, m.MediaType, m.Size, e.db.EnsureBlob); err != nil {
		return err
	}

	old := m.ID
	if err := e.db.CreateDockerManifest(ctx, m); err != nil {
		return err
	}

	st.dockerIDs[old] = m.ID

	return nil
}

func (e *Engine) restoreDockerTag(ctx context.Context, st *restoreState, t *models.DockerTag) error {
	old := t.ID
	if err := e.db.UpsertDockerTag(ctx, t); err != nil {
		return err
	}

	st.dockerIDs[old] = t.ID

	return nil
}

// indexDockerManifests records the blobs each restored manifest references,
// which is how a blob of a quarantined image is recognized. It runs once the
// manifest bodies are in the blob store.
func (e *Engine) indexDockerManifests(ctx context.Context, st *restoreState) {
	for _, repo := range st.restoredRepos {
		if repo.Format != dockerFormat {
			continue
		}

		var skip []string

		for {
			batch, err := e.db.ListUnindexedDockerManifests(ctx, repo.ID, skip, dockerIndexBatch)
			if err != nil {
				e.restoreWarn("failed to list docker manifests to index", "repository", repo.Name, "error", err)
				break
			}

			if len(batch) == 0 {
				break
			}

			for _, m := range batch {
				if err := e.indexDockerManifest(ctx, repo.ID, m); err != nil {
					skip = append(skip, m.ID)

					e.restoreWarn("failed to index docker manifest", "repository", repo.Name, "digest", m.Digest, "error", err)
				}
			}
		}
	}
}

// dockerIndexBatch is how many manifests are listed at a time for indexing.
const dockerIndexBatch = 200

// maxManifestBody bounds a docker manifest read for indexing.
const maxManifestBody = 16 << 20

func (e *Engine) indexDockerManifest(ctx context.Context, repoID string, m *models.DockerGCManifest) error {
	rc, err := e.blobStore.Get(ctx, m.BlobSHA256)
	if err != nil {
		return fmt.Errorf("read manifest body: %w", err)
	}

	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(io.LimitReader(rc, maxManifestBody))
	if err != nil {
		return fmt.Errorf("read manifest body: %w", err)
	}

	return e.db.SetDockerManifestRefs(ctx, repoID, m, ocimanifest.ParseRefs(body))
}

// useCacheKeys replaces, in the rows listed for a proxy repository, the ids of
// its cache entries with their cache keys.
func (e *exporter) useCacheKeys(ctx context.Context, repoID string, refs []*string) error {
	var ids []string

	for _, ref := range refs {
		if uuid.Validate(*ref) == nil {
			ids = append(ids, *ref)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	keys, err := e.db.ProxyCacheKeys(ctx, repoID, ids)
	if err != nil {
		return err
	}

	for _, ref := range refs {
		if key, ok := keys[*ref]; ok {
			*ref = key
		}
	}

	return nil
}

// ownRows replaces each of rows with a copy, so rewriting it leaves the listed
// row alone, and appends the address of its artifact id to refs.
func ownRows[T any](refs []*string, rows []*T, artifactID func(*T) *string) []*string {
	for i, row := range rows {
		c := *row
		rows[i] = &c
		refs = append(refs, artifactID(&c))
	}

	return refs
}
