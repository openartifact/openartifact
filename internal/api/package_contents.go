// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/openartifact/openartifact/internal/ai/manifest"
)

const (
	// contentsTimeout bounds the reading of one package.
	contentsTimeout = time.Minute
	// maxContentsReads bounds the packages read at the same time: each one is
	// decompressed, and may be copied to a temporary file.
	maxContentsReads = 4
)

type packageContentsResponse struct {
	manifest.Listing

	// Supported is false for a file that is no archive.
	Supported bool `json:"supported"`
}

// handlePackageContents lists the files inside a package.
//
//	GET /api/v1/repositories/{name}/packages/{id}/contents
func (h *RepositoriesHandler) handlePackageContents(w http.ResponseWriter, r *http.Request) {
	repo, blob, ok := h.packageFile(w, r)
	if !ok {
		return
	}

	select {
	case h.contentsReads <- struct{}{}:
		defer func() { <-h.contentsReads }()
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "busy", "too many packages are being read, try again shortly")

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), contentsTimeout)
	defer cancel()

	var storeErr error

	listing, err := manifest.List(ctx, manifest.Source{
		Format: blob.Format, Filename: blob.Filename,
		Open: func() (io.ReadCloser, error) {
			rc, err := h.blobStore.Get(ctx, blob.SHA256)
			storeErr = errors.Join(storeErr, err)

			return rc, err //nolint:wrapcheck // List says what it was doing
		},
	})

	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, packageContentsResponse{Supported: true, Listing: *listing})
	case errors.Is(err, manifest.ErrUnsupported):
		writeJSON(w, http.StatusOK, packageContentsResponse{Files: []manifest.File{}})
	case errors.Is(err, context.Canceled):
		// The caller left.
	case storeErr != nil || errors.Is(err, context.DeadlineExceeded):
		h.log.Errorw("package contents: reading the file", "repository", repo.Name, "package_id", blob.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read package")
	case errors.Is(err, manifest.ErrTooLarge):
		writeError(w, http.StatusUnprocessableEntity, "unreadable_package", "the package is too large to list its files")
	default:
		h.log.Infow("package contents: not a readable archive", "repository", repo.Name, "package_id", blob.ID, "error", err)
		writeError(w, http.StatusUnprocessableEntity, "unreadable_package", "the package archive cannot be read")
	}
}
