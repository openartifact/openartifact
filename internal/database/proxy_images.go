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

// ListProxyImages returns a page of the images a docker proxy repository has
// cached, and the number of images that match.
func (p *ProxyCacheStore) ListProxyImages(ctx context.Context, opts models.ProxyImageOptions) ([]models.ProxyImage, int64, error) {
	params := dbsqlc.ListProxyImagesParams{
		RepoID: opts.RepoID, ByPulled: opts.ByPulled, Descending: opts.Descending,
		PageLimit: int32(opts.Limit), PageOffset: int32((opts.Page - 1) * opts.Limit), //nolint:gosec // G115: the handler bounds both
	}
	if opts.Query != "" {
		params.QPattern = containsPattern(opts.Query)
	}

	rows, err := p.q.ListProxyImages(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("list proxy images: %w", err)
	}

	if len(rows) == 0 {
		return p.noProxyImages(ctx, params)
	}

	images := make([]models.ProxyImage, len(rows))
	names := make([]string, len(rows))
	byName := make(map[string]*models.ProxyImage, len(rows))

	for i, row := range rows {
		images[i] = models.ProxyImage{Name: row.Image, TagCount: row.TagCount, SizeBytes: row.SizeBytes, LastPulledAt: row.PulledAt}
		names[i] = row.Image
		byName[row.Image] = &images[i]
	}

	manifests, err := p.q.ListProxyImageManifests(ctx, dbsqlc.ListProxyImageManifestsParams{
		RepoID: opts.RepoID, Images: names, PerImage: int32(opts.MaxManifests), //nolint:gosec // G115: a small constant
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list manifests of proxy images: %w", err)
	}

	for _, m := range manifests {
		img := byName[m.Image]
		img.Manifests = append(img.Manifests, models.ProxyImageManifest{
			ID: m.ID, Ref: m.Ref, IsTag: m.IsTag, Digest: "sha256:" + m.BlobKey, MediaType: m.MediaType, LastPulledAt: m.PulledAt,
		})
	}

	return images, rows[0].Total, nil
}

// noProxyImages is the answer for a page without rows: the total comes with the
// rows, so a page past the end reads it from the first one.
func (p *ProxyCacheStore) noProxyImages(ctx context.Context, params dbsqlc.ListProxyImagesParams) ([]models.ProxyImage, int64, error) {
	if params.PageOffset == 0 {
		return nil, 0, nil
	}

	params.PageLimit, params.PageOffset = 1, 0

	rows, err := p.q.ListProxyImages(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("count proxy images: %w", err)
	}

	if len(rows) == 0 {
		return nil, 0, nil
	}

	return nil, rows[0].Total, nil
}
