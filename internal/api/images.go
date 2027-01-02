// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/imageinfo"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// maxImageManifestBytes and maxImageConfigBytes bound what is read of an image.
	maxImageManifestBytes = 8 << 20
	maxImageConfigBytes   = 8 << 20
	// maxProvenanceBytes bounds a provenance statement, which holds the whole
	// build definition.
	maxProvenanceBytes = 16 << 20
	// maxBaseLookupReads and maxBaseLookupBytes bound all that is read to find the
	// base of one image: whoever pushed the manifests decides what they list.
	maxBaseLookupReads = 32
	maxBaseLookupBytes = 32 << 20
)

// errNoImage is returned for a digest that names no image of the repository.
var errNoImage = errors.New("the repository has no image with this digest")

// errTooLarge is the errNoImage of a document above the limit, which was read up to it.
var errTooLarge = fmt.Errorf("%w: it is too large", errNoImage)

// errBaseLookup is returned when finding the base of an image takes too much reading.
var errBaseLookup = errors.New("the image lists too many or too large attestations")

type imageStore interface {
	repoAccessStore
	DockerContentHeld(ctx context.Context, repoID, digest string) (bool, error)
	DockerIndexesOfManifest(ctx context.Context, repoID, digest string) ([]string, error)
}

type imagePackageReader interface {
	Components(ctx context.Context, repoID, digest string) ([]sbom.Component, error)
	Layers(ctx context.Context, repoID, digest string) (map[string][]string, error)
}

// ImagesHandler describes the images of a hosted or proxy docker repository:
// their layers, and the packages in them.
type ImagesHandler struct {
	repoAccess

	images   imageStore
	blobs    storage.BlobStore
	packages imagePackageReader
}

// NewImagesHandler builds the handler.
func NewImagesHandler(
	db imageStore, log *logger.Logger, evaluator *auth.Evaluator, blobs storage.BlobStore, packages imagePackageReader,
) *ImagesHandler {
	return &ImagesHandler{repoAccess: newRepoAccess(db, log, evaluator), images: db, blobs: blobs, packages: packages}
}

// RegisterAuthed registers the routes.
func (h *ImagesHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories/{name}/images/{digest}", h.handleGet)
	r.Get("/api/v1/repositories/{name}/images/{digest}/packages", h.handlePackages)
}

type imageResponse struct {
	*imageinfo.Image

	Digest string `json:"digest"`
}

// handleGet serves the layers and build steps of an image, or the platforms of
// a multi-platform one.
func (h *ImagesHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.loadRepo(w, r, "get image")
	if !ok {
		return
	}

	digest, img, ok := h.image(w, r, repo)
	if !ok {
		return
	}

	// The base is an extra: an image is shown without it rather than not at all.
	if err := h.addBase(r.Context(), repo.ID, digest, img); err != nil {
		h.log.Warnw("get image: reading the provenance", "repository", repo.Name, "digest", digest, "error", err)
	}

	writeJSON(w, http.StatusOK, imageResponse{Digest: digest, Image: img})
}

type imagePackage struct {
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	PURL     string   `json:"purl"`
	Licenses []string `json:"licenses"`
	// ScanPackage is what the findings of an image scan call the package, ""
	// when no scanner covers it.
	ScanPackage string `json:"scan_package"`
	// Layer is the digest of the layer that brought the package in, "" when the
	// SBOM does not say.
	Layer string `json:"layer"`
}

type imagePackagesResponse struct {
	// SBOM is false for an image nobody stored an SBOM of: its packages are unknown.
	SBOM     bool           `json:"sbom"`
	Packages []imagePackage `json:"packages"`
}

// handlePackages serves the packages the SBOMs of an image list, each with the
// layer it came from.
func (h *ImagesHandler) handlePackages(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.securityRepo(w, r, "list image packages")
	if !ok {
		return
	}

	digest, img, ok := h.image(w, r, repo)
	if !ok {
		return
	}

	resp := imagePackagesResponse{Packages: []imagePackage{}}

	comps, err := h.packages.Components(r.Context(), repo.ID, digest)
	if errors.Is(err, imagesbom.ErrNoSBOM) {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	var layers map[string][]string
	if err == nil {
		layers, err = h.packages.Layers(r.Context(), repo.ID, digest)
	}

	switch {
	case errors.Is(err, imagesbom.ErrTooLarge), errors.Is(err, sbom.ErrUnreadable):
		h.log.Warnw("list image packages: unusable SBOM", "repository", repo.Name, "digest", digest, "error", err)
		writeError(w, http.StatusUnprocessableEntity, "invalid_sbom", "an SBOM of the image is damaged, missing or too large")

		return
	case err != nil:
		h.dbError(w, "list image packages: reading the SBOM", err)
		return
	}

	resp.SBOM = true

	for _, c := range comps {
		p := imagePackage{
			Name: c.Name, Version: c.Version, PURL: c.PURL, Licenses: c.Licenses, Layer: img.FirstLayer(layers[c.Key()]),
		}
		if p.Licenses == nil {
			p.Licenses = []string{}
		}

		if scanned, ok := vuln.PackageFromPURL(c.PURL); ok {
			p.ScanPackage = scanned.Label()
		}

		resp.Packages = append(resp.Packages, p)
	}

	writeJSON(w, http.StatusOK, resp)
}

// image reads the image the URL names, or writes the error and reports false.
func (h *ImagesHandler) image(w http.ResponseWriter, r *http.Request, repo *models.Repository) (string, *imageinfo.Image, bool) {
	// A client may escape the colon, and the router hands out the raw segment.
	digest, err := url.PathUnescape(urlparams.Vars(r)["digest"])

	switch {
	case err != nil || !imageDigestRe.MatchString(digest):
		writeError(w, http.StatusBadRequest, "validation_failed", "digest must be a manifest digest (sha256:<hex>)")
		return "", nil, false
	case repo.Format != dockerRepoFormat || repo.RepoType == "group":
		writeError(w, http.StatusBadRequest, "validation_failed", "images are in hosted and proxy docker repositories")
		return "", nil, false
	}

	img, err := h.describe(r.Context(), repo.ID, digest)
	if errors.Is(err, errNoImage) {
		writeError(w, http.StatusNotFound, "not_found", errNoImage.Error())
		return "", nil, false
	}

	if err != nil {
		h.dbError(w, "read image", err)
		return "", nil, false
	}

	return digest, img, true
}

func (h *ImagesHandler) describe(ctx context.Context, repoID, digest string) (*imageinfo.Image, error) {
	body, err := h.content(ctx, repoID, digest, maxImageManifestBytes)
	if err != nil {
		return nil, err
	}

	img, err := imageinfo.ParseManifest(body)
	if err != nil {
		return nil, errNoImage // a blob, not a manifest
	}

	if !imageDigestRe.MatchString(img.ConfigDigest) {
		return img, nil
	}

	// A proxy that served only the manifest so far has no config: the layers
	// are shown without their build steps.
	config, err := h.content(ctx, repoID, img.ConfigDigest, maxImageConfigBytes)
	if err != nil && !errors.Is(err, errNoImage) {
		return nil, err
	}

	img.AddConfig(config)

	return img, nil
}

// addBase sets the base image from the provenance BuildKit listed beside the
// image in an index of the repository.
func (h *ImagesHandler) addBase(ctx context.Context, repoID, digest string, img *imageinfo.Image) error {
	if len(img.Steps) == 0 {
		return nil
	}

	indexes, err := h.images.DockerIndexesOfManifest(ctx, repoID, digest)
	if err != nil {
		return err //nolint:wrapcheck // the store says what it looked up
	}

	lookup := baseLookup{h: h, repoID: repoID, seen: map[string]struct{}{}}

	for _, index := range indexes {
		body, err := lookup.read(ctx, index, maxImageManifestBytes)
		if err != nil {
			return err
		}

		for _, att := range imageinfo.Attestations(body, digest) {
			manifest, err := lookup.read(ctx, att, maxImageManifestBytes)
			if err != nil {
				return err
			}

			for _, statement := range imageinfo.Provenance(manifest) {
				provenance, err := lookup.read(ctx, statement, maxProvenanceBytes)
				if err != nil {
					return err
				}

				if img.AddBase(provenance); img.Base != nil {
					return nil
				}
			}
		}
	}

	return nil
}

// baseLookup reads the documents that lead to the base of one image, each once
// and within a budget.
type baseLookup struct {
	h      *ImagesHandler
	repoID string
	seen   map[string]struct{}
	bytes  int64
}

// read is content, empty for a document that was read before, as it held no base,
// and for one the repository does not hold: another may still lead to the base.
func (l *baseLookup) read(ctx context.Context, digest string, limit int64) ([]byte, error) {
	if _, ok := l.seen[digest]; ok {
		return nil, nil
	}

	left := maxBaseLookupBytes - l.bytes
	if len(l.seen) == maxBaseLookupReads || left <= 0 {
		return nil, errBaseLookup
	}

	l.seen[digest] = struct{}{}

	body, err := l.h.content(ctx, l.repoID, digest, min(limit, left))
	l.bytes += int64(len(body))

	if errors.Is(err, errTooLarge) {
		l.bytes += min(limit, left)
	}

	if errors.Is(err, errNoImage) {
		return nil, nil
	}

	return body, err
}

// content reads a manifest or blob the repository holds; errNoImage when it
// holds none, or one larger than limit.
func (h *ImagesHandler) content(ctx context.Context, repoID, digest string, limit int64) ([]byte, error) {
	held, err := h.images.DockerContentHeld(ctx, repoID, digest)
	if err != nil {
		return nil, fmt.Errorf("look up %s: %w", digest, err)
	}

	if !held {
		return nil, errNoImage
	}

	rc, err := h.blobs.Get(ctx, strings.TrimPrefix(digest, "sha256:"))
	if errors.Is(err, storage.ErrBlobNotFound) {
		return nil, errNoImage
	}

	if err != nil {
		return nil, fmt.Errorf("read %s: %w", digest, err)
	}

	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", digest, err)
	}

	if int64(len(body)) > limit {
		return nil, errTooLarge
	}

	return body, nil
}
