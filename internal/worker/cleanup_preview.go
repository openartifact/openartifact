// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
)

// CleanupPreviewLimit bounds the rows a CleanupPreview lists.
const CleanupPreviewLimit = 500

// CleanupPreviewItem is one row a run of the policy would remove.
type CleanupPreviewItem struct {
	ID      string
	Name    string
	Version string
}

// CleanupPreview is the outcome of a dry run: what a run of the policy would
// remove right now, without removing anything.
type CleanupPreview struct {
	// Repository is the repository the policy applies to.
	Repository string
	// Format is the repository's format.
	Format string
	// Rows is the number of package rows the run would remove (or move to the
	// trash). A version made of several files (jar and pom, sdist and wheel)
	// counts one row per file.
	Rows int
	// Bytes is the size of the blobs the rows reference (a blob shared by two
	// rows counts twice; docker tags count 0, their images are shared layers).
	Bytes int64
	// Items lists the rows, at most CleanupPreviewLimit.
	Items []CleanupPreviewItem
	// Truncated reports that Items is shorter than Rows.
	Truncated bool
	// Skipped is why a run leaves the repository alone ("" when it does not):
	// only set by the preview of a project default policy.
	Skipped string
}

// SkippedDownloadsNotRecorded is the CleanupPreview.Skipped of a repository
// whose format does not record downloads.
const SkippedDownloadsNotRecorded = "downloads_not_recorded"

// PreviewDraftPolicy is PreviewPolicy for a policy that is not stored (the one
// being edited): policy.RepositoryID names the repository and the policy is
// and the caller has validated it. It returns ErrRepositoryNotFound for an
// unknown repository.
func (w *CleanupWorker) PreviewDraftPolicy(ctx context.Context, policy *models.CleanupPolicy) (*CleanupPreview, error) {
	return w.previewRepository(ctx, policy)
}

// PreviewPolicy reports what a run of the repository policy would remove,
// applying every protection a run applies (immutable releases, release
// bundles, quarantine, dist-tagged and newest-snapshot rows), and removes
// nothing. It returns ErrPolicyNotFound for an unknown policy or a project
// default policy (see PreviewProjectPolicy).
func (w *CleanupWorker) PreviewPolicy(ctx context.Context, policyID string) (*CleanupPreview, error) {
	policy, err := w.loadPreviewPolicy(ctx, policyID)
	if err != nil {
		return nil, err
	}

	if policy.RepositoryID == "" {
		return nil, ErrPolicyNotFound
	}

	return w.previewRepository(ctx, policy)
}

// PreviewProjectPolicy reports what a run of a project default policy would
// remove, per repository: the policy expands over the live hosted repositories
// of the project that have no enabled policy of their own, exactly as a run
// does. Repositories of an unsupported format are left out; those the run skips
// because downloads are not recorded are listed with Skipped set.
func (w *CleanupWorker) PreviewProjectPolicy(ctx context.Context, policyID string) ([]*CleanupPreview, error) {
	policy, err := w.loadPreviewPolicy(ctx, policyID)
	if err != nil {
		return nil, err
	}

	if policy.RepositoryID != "" || policy.ProjectID == "" {
		return nil, ErrPolicyNotFound
	}

	return w.PreviewProjectDraftPolicy(ctx, policy)
}

// PreviewProjectDraftPolicy is PreviewProjectPolicy for a policy that is not
// stored (the one being edited): policy.ProjectID names the project and the
// caller has validated the policy.
func (w *CleanupWorker) PreviewProjectDraftPolicy(ctx context.Context, policy *models.CleanupPolicy) ([]*CleanupPreview, error) {
	repoIDs, err := w.db.ListProjectCleanupRepositories(ctx, policy.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("failed to list project repositories: %w", err)
	}

	out := make([]*CleanupPreview, 0, len(repoIDs))

	for _, repoID := range repoIDs {
		perRepo := *policy
		perRepo.RepositoryID = repoID

		prev, err := w.previewRepository(ctx, &perRepo)

		switch {
		case err == nil:
			out = append(out, prev)
		case errors.Is(err, errUnsupportedCleanupFormat), errors.Is(err, ErrRepositoryNotFound):
		case errors.Is(err, ErrDownloadsNotRecorded):
			repo, rerr := w.db.GetRepositoryByID(ctx, repoID)
			if rerr != nil {
				return nil, fmt.Errorf("repository %s: %w", repoID, rerr)
			}

			if repo != nil {
				out = append(out, &CleanupPreview{Repository: repo.Name, Format: repo.Format, Skipped: SkippedDownloadsNotRecorded})
			}
		default:
			return nil, fmt.Errorf("repository %s: %w", repoID, err)
		}
	}

	return out, nil
}

func (w *CleanupWorker) loadPreviewPolicy(ctx context.Context, policyID string) (*models.CleanupPolicy, error) {
	policy, err := w.db.GetCleanupPolicy(ctx, policyID)
	if err != nil {
		return nil, fmt.Errorf("failed to get cleanup policy: %w", err)
	}

	if policy == nil {
		return nil, ErrPolicyNotFound
	}

	if err := policy.Validate(); err != nil {
		return nil, err
	}

	return policy, nil
}

// previewRepository evaluates policy (with RepositoryID set) on one repository.
func (w *CleanupWorker) previewRepository(ctx context.Context, policy *models.CleanupPolicy) (*CleanupPreview, error) {
	repo, err := w.db.GetRepositoryByID(ctx, policy.RepositoryID)
	if err != nil {
		return nil, fmt.Errorf("failed to get repository: %w", err)
	}

	if repo == nil {
		return nil, ErrRepositoryNotFound
	}

	t, ok := cleanupTableFor(repo.Format)
	if !ok {
		return nil, fmt.Errorf("%w: %s", errUnsupportedCleanupFormat, repo.Format)
	}

	if err := requireDownloads(policy, repo); err != nil {
		return nil, err
	}

	eligible, err := w.planCandidates(ctx, policy, repo, t)
	if err != nil {
		return nil, err
	}

	prev := &CleanupPreview{Repository: repo.Name, Format: repo.Format, Rows: len(eligible)}
	for _, c := range eligible {
		prev.Bytes += c.bytes
	}

	for _, c := range eligible[:min(len(eligible), CleanupPreviewLimit)] {
		prev.Items = append(prev.Items, CleanupPreviewItem{ID: c.id, Name: c.name, Version: c.version})
	}

	prev.Truncated = len(eligible) > len(prev.Items)

	return prev, nil
}

// planCandidates is the selection of a run without its deletion: the rows the
// policy selects minus the ones a protection keeps.
func (w *CleanupWorker) planCandidates(
	ctx context.Context,
	policy *models.CleanupPolicy,
	repo *models.Repository,
	t cleanupTable,
) ([]cleanupCandidate, error) {
	selected, err := w.selectCandidates(ctx, policy, t)
	if err != nil {
		return nil, err
	}

	eligible, err := w.eligibleInChunks(ctx, repo, selected)
	if err != nil || !t.docker {
		return eligible, err
	}

	// The dependent tags the run would take along with the images it removes.
	orphans, err := w.previewOrphanDependents(ctx, policy, eligible)
	if err != nil {
		return nil, err
	}

	more, err := w.eligibleInChunks(ctx, repo, orphans)
	if err != nil {
		return nil, err
	}

	return append(eligible, more...), nil
}

// eligibleInChunks applies the protections of a run to selected, chunk by chunk.
func (w *CleanupWorker) eligibleInChunks(
	ctx context.Context,
	repo *models.Repository,
	selected []cleanupCandidate,
) ([]cleanupCandidate, error) {
	var eligible []cleanupCandidate

	for chunk := range slices.Chunk(selected, cleanupChunkSize) {
		facts, err := w.loadBlobFacts(ctx, chunk)
		if err != nil {
			return nil, fmt.Errorf("failed to look up blobs for cleanup: %w", err)
		}

		rows, err := w.eligibleCandidates(ctx, repo, chunk, facts)
		if err != nil {
			return nil, fmt.Errorf("failed to check the selected rows for cleanup: %w", err)
		}

		eligible = append(eligible, rows...)
	}

	return eligible, nil
}
