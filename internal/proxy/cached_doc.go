// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"

	"github.com/openartifact/openartifact/internal/database/models"
)

// cachedDocBody is the body of the metadata document d as it sits in the cache,
// read without ever fetching: the publish-time lookups of Hooks.Published use
// it, so asking for an explanation never reaches the upstream. A copy past its
// TTL still dates a version (publish times do not change). ok is false when the
// document is not cached, is a cached 404, or cannot be read.
func (s *Service) cachedDocBody(ctx context.Context, repo *models.Repository, d metaDoc) ([]byte, bool) {
	entry, err := s.db.GetProxyCacheEntry(ctx, repo.ID, d.key)
	if err != nil || entry == nil || entry.StatusCode == http.StatusNotFound || entry.BlobKey == "" {
		return nil, false
	}

	return s.cachedBlobBody(ctx, entry.BlobKey, d)
}

// cachedBlobBody reads the stored blob blobKey as the body of d, without
// looking its cache row up again: a caller that judged that row reads exactly
// the document it judged, even when the row has been refreshed since.
func (s *Service) cachedBlobBody(ctx context.Context, blobKey string, d metaDoc) ([]byte, bool) {
	if s.packuments.Acquire(ctx) != nil {
		return nil, false
	}
	defer s.packuments.Release()

	body, err := s.readBlobCapped(ctx, blobKey, d.what, d.limit)
	if err != nil {
		return nil, false
	}

	return body, true
}
