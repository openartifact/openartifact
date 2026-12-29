// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package dtrack

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// BundleStore is the database part pushing release bundles needs.
type BundleStore interface {
	GetReleaseBundleByID(ctx context.Context, id string) (*models.ReleaseBundle, error)
	GetBundleDependencyTrackPush(ctx context.Context, bundleID string) (*models.BundleDependencyTrackPush, error)
	UpsertBundleDependencyTrackPush(ctx context.Context, s *models.BundleDependencyTrackPush) error
	HasLaterSealedBundle(ctx context.Context, b *models.ReleaseBundle) (bool, error)
	WithBundlePushLock(ctx context.Context, name string, fn func(ctx context.Context) error) error
}

// BundleSources builds the BOM of a sealed release bundle. A FailError says why
// no complete BOM exists.
type BundleSources interface {
	BundleBOM(ctx context.Context, b *models.ReleaseBundle) (doc []byte, components int, err error)
}

// FailError fails a push for a reason safe to show to the operator.
type FailError string

func (e FailError) Error() string { return string(e) }

// WithBundles lets the pusher push release bundles.
func (p *Pusher) WithBundles(db BundleStore, src BundleSources) *Pusher {
	p.bundles, p.bundleSrc = db, src
	return p
}

// processBundle pushes the bundle j names and records how it went. A bundle
// that was deleted meanwhile, or is still a draft, is ignored.
func (p *Pusher) processBundle(ctx context.Context, j Job) {
	if p.bundles == nil {
		return
	}

	warn := func(msg string, err error) {
		p.log.Warnw(msg, "bundle_id", j.BundleID, "error", err)
	}

	b, err := p.bundles.GetReleaseBundleByID(ctx, j.BundleID)
	if err != nil {
		warn("dependency-track: reading the bundle failed", err)
		return
	}

	if b == nil || b.State == models.BundleStateDraft {
		return
	}

	rec, err := p.bundles.GetBundleDependencyTrackPush(ctx, b.ID)
	if err != nil {
		warn("dependency-track: reading the previous push failed", err)
		return
	}

	if rec == nil {
		rec = &models.BundleDependencyTrackPush{BundleID: b.ID}
	}

	rec.State, rec.Detail = models.DTrackPushRunning, ""

	if err := p.bundles.UpsertBundleDependencyTrackPush(ctx, rec); err != nil {
		warn("dependency-track: recording push start failed", err)
		return
	}

	err = p.runBundle(ctx, b, rec)

	var skip SkipError

	switch {
	case err == nil:
		rec.State = models.DTrackPushDone
	case errors.As(err, &skip):
		rec.State, rec.Detail = models.DTrackPushSkipped, string(skip)
	default:
		warn("dependency-track: bundle push failed", err)
		rec.State, rec.Detail = models.DTrackPushFailed, failureDetail(err)
	}

	// The run's context may be the reason it failed (shutdown): record regardless.
	if err := p.bundles.UpsertBundleDependencyTrackPush(context.WithoutCancel(ctx), rec); err != nil {
		warn("dependency-track: recording push result failed", err)
	}
}

func (p *Pusher) runBundle(ctx context.Context, b *models.ReleaseBundle, rec *models.BundleDependencyTrackPush) error {
	settings, err := LoadGlobal(ctx, p.db)
	if err != nil {
		return err
	}

	if !settings.Ready() {
		return SkipError("Dependency-Track is not enabled or not fully configured")
	}

	cl, err := NewClient(settings.BaseURL, settings.APIKey)
	if err != nil {
		return err
	}

	rec.ProjectName, rec.ProjectVersion = b.Name, b.Version

	bom, components, err := p.bundleSrc.BundleBOM(ctx, b)
	if err != nil {
		return fmt.Errorf("build bundle BOM: %w", err)
	}

	project := Project{
		Name: b.Name, Version: b.Version,
		ParentName: settings.BundleParentName, ParentVersion: settings.BundleParentVersion,
		Tags: settings.BundleTags,
	}

	var token string

	// Deciding which version is the latest and creating its project must not
	// interleave with another version of the bundle doing the same.
	err = p.bundles.WithBundlePushLock(ctx, b.Name, func(ctx context.Context) error {
		if settings.BundleLatest {
			later, err := p.bundles.HasLaterSealedBundle(ctx, b)
			if err != nil {
				return err //nolint:wrapcheck // wrapped below
			}

			project.Latest = !later
		}

		token, err = cl.UploadProjectBOM(ctx, project, bom)

		return err
	})
	if errors.Is(err, ErrNotFound) && project.ParentName != "" {
		return FailError("the parent project was not found in dependency-track")
	}

	if err != nil {
		return fmt.Errorf("push bundle: %w", err)
	}

	rec.Latest = project.Latest

	if err := p.await(ctx, cl, token); err != nil {
		return err
	}

	now := time.Now()
	rec.Components, rec.BOMPushedAt = components, &now

	rec.ProjectUUID, err = cl.ProjectUUID(ctx, rec.ProjectName, rec.ProjectVersion)

	return err
}
