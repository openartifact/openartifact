// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package deb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	pkgdeb "github.com/M0Rf30/pkgformat/deb"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

// HTTPStore is the part of the database HTTPHandler needs.
type HTTPStore interface {
	quarantine.Checker
	StreamPackagesStore
	StreamReleaseStore
	GetComponentByPath(ctx context.Context, repoID string, path string) (*models.Component, error)
	GetRepoMetadataByPath(ctx context.Context, repositoryID string, path string) (*models.RepoMetadata, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
}

type HTTPHandler struct {
	log       *logger.Logger
	db        HTTPStore
	blobStore storage.BlobStore
}

func NewHTTPHandler(log *logger.Logger, database HTTPStore, blobStore storage.BlobStore) *HTTPHandler {
	return &HTTPHandler{
		log:       log,
		db:        database,
		blobStore: blobStore,
	}
}

// RegisterRepoRoutes registers Debian-specific routes on the provided sub-router.
// It does NOT wrap in r.Route() — callers are responsible for the path prefix.
func (h *HTTPHandler) RegisterRepoRoutes(r chi.Router) {
	r.Get("/dists/{dist}/Release", h.handleRelease)
	r.Get("/dists/{dist}/InRelease", h.handleInRelease)
	r.Get("/dists/{dist}/Release.gpg", h.handleReleaseGPG)
	r.Get("/dists/{dist}/{comp}/binary-{arch}/Packages", h.handlePackages)
	r.Get("/dists/{dist}/{comp}/binary-{arch}/Packages.gz", h.handlePackagesGz)
	r.Get("/pool/{comp}/{prefix}/{pkg}/{filename}", h.handlePoolFile)
	r.Get("/public.key", h.handlePublicKey)
}

func (h *HTTPHandler) resolveRepo(ctx context.Context, name string) (*models.Repository, error) {
	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		return nil, err
	}

	if repo == nil {
		return nil, fmt.Errorf("repository not found: %s", name) //nolint:err113 // dynamic error with runtime context
	}

	return repo, nil
}

func (h *HTTPHandler) resolveRepoID(ctx context.Context, name string) (string, error) {
	repo, err := h.resolveRepo(ctx, name)
	if err != nil {
		return "", err
	}

	return repo.ID, nil
}

// metadataMaxAge is how long shared caches may reuse a public repository's
// metadata before revalidating.
const metadataMaxAge = 300

// tryServeRepoBlob attempts to serve a pre-generated metadata blob. Returns
// true if served (or an error was written), false if the blob does not exist
// yet and the caller should fall back to streaming.
func (h *HTTPHandler) tryServeRepoBlob(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	path string,
	contentType string,
) bool {
	return base.ServeRepoMetadata(w, r, h.log, h.db, h.blobStore, repo, path,
		base.BlobOptions{ContentType: contentType, MaxAge: metadataMaxAge})
}

func (h *HTTPHandler) handleRelease(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	dist := vars["dist"]
	name := vars["name"]

	repo, err := h.resolveRepo(r.Context(), name)
	if err != nil {
		h.log.Warnw("failed to resolve repository", "name", name, "error", err)
		http.NotFound(w, r)

		return
	}

	// Fast path: serve pre-generated blob.
	path := GetReleasePath(dist)
	if h.tryServeRepoBlob(w, r, repo, path, "text/plain") {
		return
	}

	// Streaming fallback: generate on-the-fly from DB.
	var body bytes.Buffer

	switch err := StreamRelease(r.Context(), h.db, repo.ID, dist, &body); {
	case errors.Is(err, errUnknownDistribution):
		http.NotFound(w, r)
		return
	case err != nil:
		h.log.Errorw("failed to stream Release", "dist", dist, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "no-cache")

	_, _ = w.Write(body.Bytes())
}

func (h *HTTPHandler) handleInRelease(w http.ResponseWriter, r *http.Request) {
	h.serveDistBlob(w, r, GetInReleasePath, "text/plain")
}

func (h *HTTPHandler) handleReleaseGPG(w http.ResponseWriter, r *http.Request) {
	h.serveDistBlob(w, r, GetReleaseGPGPath, "application/pgp-signature")
}

// serveDistBlob serves the pre-generated blob blobPath names for the request's
// distribution, or answers 404 when the repository or the blob is missing.
func (h *HTTPHandler) serveDistBlob(w http.ResponseWriter, r *http.Request, blobPath func(dist string) string, contentType string) {
	vars := urlparams.Vars(r)
	name := vars["name"]

	repo, err := h.resolveRepo(r.Context(), name)
	if err != nil {
		h.log.Warnw("failed to resolve repository", "name", name, "error", err)
		http.NotFound(w, r)

		return
	}

	if !h.tryServeRepoBlob(w, r, repo, blobPath(vars["dist"]), contentType) {
		http.NotFound(w, r)
	}
}

func (h *HTTPHandler) handlePackages(w http.ResponseWriter, r *http.Request) {
	h.servePackages(w, r, "text/plain", "Packages", pkgdeb.CompressionNone, "")
}

func (h *HTTPHandler) handlePackagesGz(w http.ResponseWriter, r *http.Request) {
	h.servePackages(w, r, "application/gzip", "Packages.gz", pkgdeb.CompressionGzip, ".gz")
}

// servePackages serves a binary-<arch> Packages index in one compression: the
// stored blob when the repository has one, otherwise streamed from the database.
func (h *HTTPHandler) servePackages(
	w http.ResponseWriter,
	r *http.Request,
	contentType, label string,
	compression pkgdeb.Compression,
	ext string,
) {
	vars := urlparams.Vars(r)
	dist := vars["dist"]
	comp := vars["comp"]
	arch := vars["arch"]
	name := vars["name"]

	repo, err := h.resolveRepo(r.Context(), name)
	if err != nil {
		h.log.Warnw("failed to resolve repository", "name", name, "error", err)
		http.NotFound(w, r)

		return
	}

	if h.tryServeRepoBlob(w, r, repo, pkgdeb.PackagesPath(dist, comp, arch, ext), contentType) {
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")

	if n, err := StreamPackages(r.Context(), h.db, repo.ID, dist, comp, arch, compression, w); err != nil {
		h.log.Errorw("failed to stream "+label, "dist", dist, "comp", comp, "arch", arch, "error", err)

		if n == 0 {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	}
}

func (h *HTTPHandler) handlePoolFile(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Decoded(r)
	name := vars["name"]

	filename := vars["filename"]
	if !pathseg.Name(filename) {
		http.NotFound(w, r)
		return
	}

	segments := []string{vars["comp"], vars["prefix"], vars["pkg"]}
	for _, seg := range segments {
		if !pathseg.Name(seg) {
			http.NotFound(w, r)
			return
		}
	}

	// The whole pool path names the file: access rules are written on it.
	poolPath := "pool/" + strings.Join(segments, "/") + "/" + filename

	repoID, err := h.resolveRepoID(r.Context(), name)
	if err != nil {
		h.log.Warnw("failed to resolve repository", "name", name, "error", err)
		http.NotFound(w, r)

		return
	}

	comp, err := h.db.GetComponentByPath(r.Context(), repoID, poolPath)
	if err != nil {
		h.log.Errorw("failed to look up component by path", "path", poolPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if comp == nil {
		http.NotFound(w, r)
		return
	}

	if quarantine.Enforce(w, r, h.db, repoID, quarantine.PathKeys(comp.ID, poolPath, filename, r.URL.Path)...) {
		return
	}

	if presign.Try(
		h.blobStore,
		w,
		r,
		presign.Blob{
			SHA256:      comp.SHA256,
			Size:        comp.PackageSize,
			Filename:    filename,
			ContentType: "application/vnd.debian.binary-package",
			Repo:        name,
		},
	) {
		return
	}

	// The blob is stored by SHA256 key (set via "sha256" metadata on Put)
	reader, err := h.blobStore.Get(r.Context(), comp.SHA256)
	if err != nil {
		h.log.Errorw("failed to read blob", "sha256", comp.SHA256, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}
	defer func() { _ = reader.Close() }()

	w.Header().Set("Content-Type", "application/vnd.debian.binary-package")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(comp.PackageSize, 10))

	if _, err := iocopy.Copy(w, reader); err != nil {
		h.log.Errorw("failed to write pool file response", "filename", filename, "error", err)
	}
}

func (h *HTTPHandler) handlePublicKey(w http.ResponseWriter, r *http.Request) {
	name := urlparams.Vars(r)["name"]

	repo, err := h.resolveRepo(r.Context(), name)
	if err != nil {
		h.log.Warnw("failed to resolve repository", "name", name, "error", err)
		http.NotFound(w, r)

		return
	}

	path := "public.key"
	if !h.tryServeRepoBlob(w, r, repo, path, "application/pgp-keys") {
		http.NotFound(w, r)
	}
}

// GetPoolPath renders the pool location of a package file (see pkgdeb.PoolPath).
// The version is not part of the path; it is kept for the callers' symmetry.
func GetPoolPath(component, packageName, _, filename string) string {
	return pkgdeb.PoolPath(component, packageName, filename)
}

func GetReleasePath(distribution string) string {
	return "dists/" + distribution + "/Release"
}

func GetInReleasePath(distribution string) string {
	return "dists/" + distribution + "/InRelease"
}

func GetReleaseGPGPath(distribution string) string {
	return "dists/" + distribution + "/Release.gpg"
}
