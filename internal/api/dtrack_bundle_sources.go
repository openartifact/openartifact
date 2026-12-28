// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/ocimanifest"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
)

// DTrackBundleStore is the part of the database BundleBOM needs.
type DTrackBundleStore interface {
	ListBundleItems(ctx context.Context, bundleID string) ([]*models.ReleaseBundleItem, error)
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	BundleItemArtifact(
		ctx context.Context, repo *models.Repository, format, sha256, path string,
	) (*models.BundleItemArtifact, error)
}

// WithBundles lets the sources build the BOM of release bundles from their
// items (db) and attached documents (blobs).
func (s *DTrackSources) WithBundles(db DTrackBundleStore, blobs storage.BlobStore) *DTrackSources {
	s.bundles, s.blobs = db, blobs
	return s
}

// BundleBOM implements dtrack.BundleSources: the attached BOM, unchanged, else
// the merged SBOMs of every item. An item without an SBOM fails the whole
// document: a partial one would hide what it contains.
func (s *DTrackSources) BundleBOM(ctx context.Context, b *models.ReleaseBundle) ([]byte, int, error) {
	if b.BOM != nil {
		doc, err := readBundleBOM(ctx, s.blobs, b.BOM)
		if err != nil {
			return nil, 0, err
		}

		return doc, b.BOM.Components, nil
	}

	items, err := s.bundles.ListBundleItems(ctx, b.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("list bundle items: %w", err)
	}

	slices.SortFunc(items, func(a, b *models.ReleaseBundleItem) int {
		return cmp.Or(cmp.Compare(a.SHA256, b.SHA256), cmp.Compare(a.ArtifactPath, b.ArtifactPath))
	})

	parts := make([]sbom.ReleasePart, 0, len(items))
	repos := map[string]*models.Repository{}

	for _, item := range items {
		repo, seen := repos[item.SourceRepoID]
		if !seen {
			if repo, err = s.bundles.GetRepositoryByID(ctx, item.SourceRepoID); err != nil {
				return nil, 0, fmt.Errorf("read source repository: %w", err)
			}

			repos[item.SourceRepoID] = repo
		}

		part, err := s.bundlePart(ctx, repo, item)
		if err != nil {
			return nil, 0, err
		}

		parts = append(parts, part)
	}

	res, err := s.gen.ReleaseCycloneDX(b.Name, b.Version, parts)
	if errors.Is(err, sbom.ErrReleaseTooLarge) {
		return nil, 0, dtrack.FailError("the merged SBOM of the bundle is too large")
	}

	if err != nil {
		return nil, 0, err //nolint:wrapcheck // wrapped by the pusher
	}

	return res.Body, res.Components, nil
}

func (s *DTrackSources) bundlePart(
	ctx context.Context, repo *models.Repository, item *models.ReleaseBundleItem,
) (sbom.ReleasePart, error) {
	var none sbom.ReleasePart

	fail := func(reason string) error {
		return dtrack.FailError(fmt.Sprintf("item %s %s", item.ArtifactPath, reason))
	}

	if repo == nil {
		return none, fail("is no longer stored")
	}

	art, err := s.bundles.BundleItemArtifact(ctx, repo, item.Format, item.SHA256, item.ArtifactPath)
	if err != nil {
		return none, err //nolint:wrapcheck // wrapped by the pusher
	}

	if art == nil {
		return none, fail("is no longer stored")
	}

	metadata, err := storedArtifactMetadata(ctx, s.db, repo.ID, art.ArtifactID)
	if err != nil {
		return none, err
	}

	a := sbom.ReleaseArtifact{
		Format: repo.Format, ArtifactID: art.ArtifactID, Name: art.Name, Version: art.Version, SHA256: item.SHA256,
		Files: art.Files,
	}

	var part sbom.ReleasePart

	if art.Digest != "" {
		comps, scanned, cerr := s.imageComponents(ctx, repo.ID, art.Digest, item.SHA256)

		var reason dtrack.FailError

		switch {
		case errors.As(cerr, &reason):
			return none, fail(string(reason))
		case errors.Is(cerr, imagesbom.ErrTooLarge), errors.Is(cerr, sbom.ErrUnreadable):
			return none, fail("has an SBOM that cannot be read")
		case cerr != nil:
			return none, fmt.Errorf("image SBOM: %w", cerr)
		}

		part, err = s.gen.ImagePart(ctx, repo.ID, a, metadata, comps, scanned)
	} else {
		part, err = s.gen.PackagePart(ctx, repo.ID, a, metadata)
	}

	switch {
	case errors.Is(err, sbom.ErrNoSBOM):
		return none, fail("has no SBOM")
	case errors.Is(err, sbom.ErrUnsafeArtifact):
		return none, fail("cannot be read safely")
	}

	return part, err //nolint:wrapcheck // wrapped by the pusher
}

const (
	// maxIndexBytes bounds the manifest body read to find the platforms of an
	// image, maxIndexPlatforms the platforms merged.
	maxIndexBytes     = 4 << 20
	maxIndexPlatforms = 100
)

// imageComponents lists the packages of the image the item pins; scanned tells
// whether it has an SBOM. An image index without one of its own has those of
// its platform images, all of them: a FailError names the platforms missing
// when only some have one. The platforms are read from the pinned manifest.
func (s *DTrackSources) imageComponents(
	ctx context.Context, repoID, digest, sha string,
) ([]sbom.Component, bool, error) {
	comps, err := s.images.Components(ctx, repoID, digest)
	if err == nil {
		return comps, true, nil
	}

	if !errors.Is(err, imagesbom.ErrNoSBOM) {
		return nil, false, err //nolint:wrapcheck // wrapped by the caller
	}

	children, err := s.indexPlatforms(ctx, sha)
	if err != nil {
		return nil, false, err
	}

	var (
		missing []string
		scanned int
	)

	seen := map[string]bool{}

	for _, child := range children {
		list, err := s.images.Components(ctx, repoID, child.Digest)
		if errors.Is(err, imagesbom.ErrNoSBOM) {
			missing = append(missing, child.Platform)
			continue
		}

		if err != nil {
			return nil, false, err //nolint:wrapcheck // wrapped by the caller
		}

		scanned++

		for _, c := range list {
			key := cmp.Or(c.PURL, c.Name+"@"+c.Version)
			if !seen[key] {
				seen[key] = true

				comps = append(comps, c)
			}
		}

		if len(comps) > imagesbom.MaxComponents {
			return nil, false, imagesbom.ErrTooLarge
		}
	}

	if scanned > 0 && len(missing) > 0 {
		return nil, false, dtrack.FailError("has no SBOM for the platforms " + strings.Join(missing, ", "))
	}

	return comps, scanned > 0, nil
}

// indexPlatforms reads the platform images of the manifest stored under sha; an
// image manifest has none.
func (s *DTrackSources) indexPlatforms(ctx context.Context, sha string) ([]ocimanifest.Child, error) {
	rc, err := s.blobs.Get(ctx, sha)
	if errors.Is(err, storage.ErrBlobNotFound) {
		return nil, dtrack.FailError("is no longer stored")
	}

	if err != nil {
		return nil, fmt.Errorf("open image manifest: %w", err)
	}

	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(io.LimitReader(rc, maxIndexBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image manifest: %w", err)
	}

	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != sha {
		return nil, fmt.Errorf("image manifest %s: stored content does not match its digest", sha) //nolint:err113 // integrity failure
	}

	children := ocimanifest.PlatformChildren(body)
	if len(children) > maxIndexPlatforms {
		return nil, dtrack.FailError("lists too many platforms")
	}

	return children, nil
}

// readBundleBOM reads the attached BOM and checks it is the pinned content.
func readBundleBOM(ctx context.Context, blobs storage.BlobStore, bom *models.BundleBOM) ([]byte, error) {
	rc, err := blobs.Get(ctx, bom.SHA256)
	if err != nil {
		return nil, fmt.Errorf("open bundle BOM: %w", err)
	}

	defer func() { _ = rc.Close() }()

	doc, err := io.ReadAll(io.LimitReader(rc, maxBundleBOMBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read bundle BOM: %w", err)
	}

	if sum := sha256.Sum256(doc); hex.EncodeToString(sum[:]) != bom.SHA256 {
		return nil, fmt.Errorf("bundle BOM %s: stored content does not match its digest", bom.SHA256) //nolint:err113 // integrity failure
	}

	return doc, nil
}
