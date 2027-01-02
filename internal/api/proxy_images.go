// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// maxProxyImageTags is how many tags the image list names of each image.
	maxProxyImageTags = 10
	// maxProxyIndexBytes, maxProxyIndexPlatforms and proxyIndexReaders bound the
	// reading of the multi-platform indexes of one page.
	maxProxyIndexBytes     = 4 << 20
	maxProxyIndexPlatforms = 100
	proxyIndexReaders      = 8

	proxyImageSortName   = "name"
	proxyImageSortPulled = "last_pulled"
)

// ProxyImageStore is the part of the database ProxyImagesHandler needs.
type ProxyImageStore interface {
	repoAccessStore
	ListProxyImages(ctx context.Context, opts models.ProxyImageOptions) ([]models.ProxyImage, int64, error)
	ArtifactSecurity(ctx context.Context, repoID string, artifactIDs []string) (map[string]models.ArtifactSecurity, error)
}

// ProxyImagesHandler lists the images a docker proxy repository has cached.
type ProxyImagesHandler struct {
	repoAccess

	db    ProxyImageStore
	blobs storage.BlobStore
}

// NewProxyImagesHandler creates a ProxyImagesHandler.
func NewProxyImagesHandler(
	db ProxyImageStore, log *logger.Logger, evaluator *auth.Evaluator, blobs storage.BlobStore,
) *ProxyImagesHandler {
	return &ProxyImagesHandler{repoAccess: newRepoAccess(db, log, evaluator), db: db, blobs: blobs}
}

// RegisterAuthed registers the route on an authenticated router.
func (h *ProxyImagesHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories/{name}/proxy-images", h.handleList)
}

// proxyImageOptions reads the query of the image list; the message says what is
// wrong with it.
func proxyImageOptions(r *http.Request) (models.ProxyImageOptions, string) {
	q := r.URL.Query()
	opts := models.ProxyImageOptions{
		Query:        q.Get("q"),
		Page:         min(parseIntMin(q.Get("page"), 1, 1), maxListPage),
		Limit:        parseIntClamp(q.Get("limit"), 25, 1, 100),
		MaxManifests: maxProxyImageTags,
	}

	if len(opts.Query) > maxPackageQueryLen {
		return opts, "q is too long"
	}

	switch q.Get("sort") {
	case "", proxyImageSortName:
	case proxyImageSortPulled:
		opts.ByPulled = true
	default:
		return opts, "sort must be name or last_pulled"
	}

	switch q.Get("order") {
	case "", "asc":
	case "desc":
		opts.Descending = true
	default:
		return opts, "order must be asc or desc"
	}

	return opts, ""
}

// handleList serves one row per cached image, with the scan state of the tag
// pulled last.
func (h *ProxyImagesHandler) handleList(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.loadRepo(w, r, "list proxy images")
	if !ok {
		return
	}

	if repo.Format != dockerRepoFormat || repo.RepoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", "only docker proxy repositories list cached images")
		return
	}

	opts, msg := proxyImageOptions(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	opts.RepoID = repo.ID

	images, total, err := h.db.ListProxyImages(r.Context(), opts)
	if err != nil {
		h.dbError(w, "list proxy images: db error", err)
		return
	}

	scans := h.scannedAs(r.Context(), repo, images)

	var ids []string
	for _, s := range scans {
		ids = append(ids, s...)
	}

	security, err := h.db.ArtifactSecurity(r.Context(), repo.ID, ids)
	if err != nil {
		h.dbError(w, "list proxy images: db error reading the scans", err)
		return
	}

	resp := responses.ProxyImageListResponse{
		Total: total, Page: opts.Page, Limit: opts.Limit, Images: make([]responses.ProxyImageResponse, len(images)),
	}
	for i, img := range images {
		resp.Images[i] = proxyImageResponse(img, worstArtifactSecurity(scans[i], security))
	}

	writeJSON(w, http.StatusOK, resp)
}

func proxyImageResponse(img models.ProxyImage, sec models.ArtifactSecurity) responses.ProxyImageResponse {
	out := responses.ProxyImageResponse{
		Name:         img.Name,
		Tags:         []responses.ProxyImageTag{},
		TagCount:     img.TagCount,
		SizeBytes:    img.SizeBytes,
		LastPulledAt: formatTime(img.LastPulledAt),
		Security:     packageSecurityResponse(sec.SecurityCounts),
		Flagged:      artifactFlagged(sec),
		ScannedAt:    formatTimePtr(sec.ScannedAt),
	}

	if len(img.Manifests) > 0 {
		out.Digest = img.Manifests[0].Digest
	}

	for _, m := range img.Manifests {
		if m.IsTag {
			out.Tags = append(out.Tags, responses.ProxyImageTag{Name: m.Ref, Digest: m.Digest, LastPulledAt: formatTime(m.LastPulledAt)})
		}
	}

	return out
}

// scannedAs returns, per image, what a scan of its first manifest can be
// recorded under: the cached file, its digest, and the digests of its platforms.
func (h *ProxyImagesHandler) scannedAs(ctx context.Context, repo *models.Repository, images []models.ProxyImage) [][]string {
	out := make([][]string, len(images))

	var group errgroup.Group

	group.SetLimit(proxyIndexReaders)

	for i, img := range images {
		if len(img.Manifests) == 0 {
			continue
		}

		m := img.Manifests[0]
		out[i] = []string{m.ID, m.Digest}

		if !isImageIndex(m.MediaType) {
			continue
		}

		group.Go(func() error {
			platforms, err := h.indexPlatforms(ctx, m.Digest)
			if err != nil {
				// The image is listed all the same, without the scans of its platforms.
				h.log.Warnw("list proxy images: reading an image index", "repository", repo.Name, "digest", m.Digest, "error", err)
			}

			out[i] = append(out[i], platforms...)

			return nil
		})
	}

	_ = group.Wait() // no reader returns an error

	return out
}

func isImageIndex(mediaType string) bool {
	return strings.Contains(mediaType, ".index.") || strings.Contains(mediaType, ".list.")
}

// indexPlatforms returns the digests of the manifests in a cached index.
func (h *ProxyImagesHandler) indexPlatforms(ctx context.Context, digest string) ([]string, error) {
	rc, err := h.blobs.Get(ctx, strings.TrimPrefix(digest, "sha256:"))
	if errors.Is(err, storage.ErrBlobNotFound) {
		return nil, nil // evicted since it was listed
	}

	if err != nil {
		return nil, fmt.Errorf("open index: %w", err)
	}

	defer func() { _ = rc.Close() }()

	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.NewDecoder(io.LimitReader(rc, maxProxyIndexBytes)).Decode(&index); err != nil {
		return nil, fmt.Errorf("decode index: %w", err)
	}

	digests := make([]string, 0, min(len(index.Manifests), maxProxyIndexPlatforms))
	for _, m := range index.Manifests[:cap(digests)] {
		digests = append(digests, m.Digest)
	}

	return digests, nil
}

// worstArtifactSecurity combines scans of the same image. The platforms of an
// image mostly share their findings, so each count is the highest of them, not
// the sum.
func worstArtifactSecurity(ids []string, security map[string]models.ArtifactSecurity) models.ArtifactSecurity {
	var worst models.ArtifactSecurity

	for _, id := range ids {
		s := security[id]
		worst.Critical = max(worst.Critical, s.Critical)
		worst.High = max(worst.High, s.High)
		worst.Medium = max(worst.Medium, s.Medium)
		worst.Low = max(worst.Low, s.Low)
		worst.Secrets = max(worst.Secrets, s.Secrets)
		worst.Quarantined = worst.Quarantined || s.Quarantined

		if s.ScannedAt != nil && (worst.ScannedAt == nil || s.ScannedAt.After(*worst.ScannedAt)) {
			worst.ScannedAt = s.ScannedAt
		}
	}

	return worst
}
