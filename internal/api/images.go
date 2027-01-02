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
	DockerImagesByDigest(ctx context.Context, repoID, digest, name, tag string) ([]models.StoredImage, error)
	GetRepositoriesByIDs(ctx context.Context, ids []string) (map[string]*models.Repository, error)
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

	Digest string     `json:"digest"`
	Base   *imageBase `json:"base"`
}

type imageBase struct {
	*imageinfo.Base

	// Stored is where the base image is in this server, nil when it is in no
	// repository the caller may read.
	Stored *storedImage `json:"stored"`
}

// storedImage names the page of an image; Version is empty for one a proxy cached.
type storedImage struct {
	Repository string `json:"repository"`
	Package    string `json:"package"`
	Version    string `json:"version"`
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

	resp := imageResponse{Digest: digest, Image: img}

	if img.Base != nil {
		stored, err := h.storedBase(r, repo.ID, img.Base)
		if err != nil {
			h.log.Warnw("get image: looking up the base image", "repository", repo.Name, "digest", digest, "error", err)
		}

		resp.Base = &imageBase{Base: img.Base, Stored: stored}
	}

	writeJSON(w, http.StatusOK, resp)
}

// storedBase finds the base image in the repositories the caller may read: the
// image with its digest, as a tag can have moved since the build.
func (h *ImagesHandler) storedBase(r *http.Request, repoID string, base *imageinfo.Base) (*storedImage, error) {
	principal := currentPrincipal(r)
	if principal == nil || !imageDigestRe.MatchString(base.Digest) {
		return nil, nil //nolint:nilnil // nothing to look up
	}

	name, tag := base.Name, ""
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		name, tag = name[:i], name[i+1:]
	}

	found, err := h.images.DockerImagesByDigest(r.Context(), repoID, base.Digest, name, tag)
	if err != nil || len(found) == 0 {
		return nil, err //nolint:wrapcheck // the store says what it looked up
	}

	ids := make([]string, len(found))
	for i, img := range found {
		ids[i] = img.RepositoryID
	}

	repos, err := h.images.GetRepositoriesByIDs(r.Context(), ids)
	if err != nil {
		return nil, fmt.Errorf("load the repositories of the base image: %w", err)
	}

	canRead, err := h.evaluator.RepoReadFilter(r.Context(), *principal)
	if err != nil {
		return nil, fmt.Errorf("load read grants: %w", err)
	}

	for _, img := range found {
		repo := repos[img.RepositoryID]
		if repo == nil {
			continue
		}

		if ok, err := canRead(repo); err == nil && ok {
			return &storedImage{Repository: repo.Name, Package: img.Package, Version: img.Version}, nil
		}
	}

	return nil, nil //nolint:nilnil // stored nowhere the caller may see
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
