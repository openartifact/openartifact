// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package base

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// ServeRendered revalidates a stamp-validated metadata document and serves it:
// a matching If-None-Match is answered 304 from etag alone, otherwise the
// document is rendered once per etag-derived key (see Handler.Rendered) and
// written. failMsg and fields describe the document in the error log written
// when rendering fails (the error itself is appended), and the client gets 500.
func (h *Handler) ServeRendered(
	w http.ResponseWriter,
	r *http.Request,
	repoPublic bool,
	etag, key string,
	maxAge int,
	render func(ctx context.Context) (*Rendered, error),
	failMsg string,
	fields ...any,
) {
	if Revalidate(w, r, repoPublic, etag, maxAge) {
		return
	}

	rendered, err := h.Rendered(r.Context(), key, render)
	if err != nil {
		h.Log.Errorw(failMsg, append(fields, "error", err)...)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	rendered.Serve(w, r)
}

// BlobOptions shapes the response of ServeRepoMetadata.
type BlobOptions struct {
	ContentType string

	// MaxAge is the shared-cache lifetime of a public repository's response.
	MaxAge int

	// ContentLength sends the blob size as Content-Length.
	ContentLength bool

	// LastModified sends the generation time as Last-Modified and answers an
	// If-Modified-Since that is not older with 304 when the request carries no
	// If-None-Match (what pacman asks).
	LastModified bool
}

// ServeRepoMetadataStore is the part of the database ServeRepoMetadata needs.
type ServeRepoMetadataStore interface {
	GetRepoMetadataByPath(ctx context.Context, repositoryID string, path string) (*models.RepoMetadata, error)
}

// ServeRepoMetadata serves the pre-generated metadata blob stored under path.
// The blob digest is the ETag, so a matching If-None-Match is answered without
// reading the blob. It returns true when a response was written (the blob, a
// 304 or a 500) and false, with nothing written, when no blob exists at path.
func ServeRepoMetadata(
	w http.ResponseWriter,
	r *http.Request,
	log *logger.Logger,
	db ServeRepoMetadataStore,
	store storage.BlobStore,
	repo *models.Repository,
	path string,
	opts BlobOptions,
) bool {
	meta, err := db.GetRepoMetadataByPath(r.Context(), repo.ID, path)
	if err != nil {
		log.Errorw("failed to query repo metadata", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return true
	}

	if meta == nil {
		return false
	}

	if opts.LastModified {
		w.Header().Set("Last-Modified", meta.LastGenerated.UTC().Format(http.TimeFormat))
	}

	if Revalidate(w, r, repo.Public, `"`+meta.BlobSHA256+`"`, opts.MaxAge) {
		return true
	}

	// The date is asked after Revalidate, so its 304 carries the headers too.
	if opts.LastModified && r.Header.Get("If-None-Match") == "" && notModifiedSince(r, meta.LastGenerated) {
		w.WriteHeader(http.StatusNotModified)

		return true
	}

	reader, err := store.Get(r.Context(), meta.BlobSHA256)
	if err != nil {
		log.Errorw("failed to read blob", "sha256", meta.BlobSHA256, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return true
	}
	defer CloseLog(reader, log)

	w.Header().Set("Content-Type", opts.ContentType)

	if opts.ContentLength {
		w.Header().Set("Content-Length", strconv.FormatInt(meta.BlobSize, 10))
		w.WriteHeader(http.StatusOK)
	}

	if r.Method == http.MethodHead {
		return true
	}

	if _, err := iocopy.Copy(w, reader); err != nil {
		log.Warnw("failed to write response", "path", path, "error", err)
	}

	return true
}

// notModifiedSince reports whether the client's If-Modified-Since is not older
// than modified (HTTP dates have one-second resolution).
func notModifiedSince(r *http.Request, modified time.Time) bool {
	since, err := http.ParseTime(r.Header.Get("If-Modified-Since"))
	if err != nil {
		return false
	}

	return !modified.Truncate(time.Second).After(since)
}

// ServeBlobOptions shapes the response of ServeBlob.
type ServeBlobOptions struct {
	// ContentType is the Content-Type of the response.
	ContentType string

	// Size is the blob size in bytes.
	Size int64

	// ETag is the quoted strong entity-tag, empty for none. A matching
	// If-None-Match is answered 304 and If-Range is evaluated against it.
	ETag string

	// ModTime is the Last-Modified time, zero for none.
	ModTime time.Time
}

// ServeBlob serves a stored blob the way http.ServeContent serves a file:
// single and multiple byte Range requests (206 with Content-Range, 416 when
// unsatisfiable), If-Range, If-None-Match and If-Modified-Since, Accept-Ranges,
// Content-Length, and no body for HEAD. Headers the caller set on w beforehand
// (Docker-Content-Digest, X-Checksum-Sha256...) are kept.
//
// The blob is opened up front when the request cannot be answered without its
// bytes from the start, so an unreadable blob is returned as an error before
// anything is written and the caller answers it in its own error format; with
// a Range or a validator the open is deferred to the first read, and a blob
// that disappears in between aborts the response.
func ServeBlob(w http.ResponseWriter, r *http.Request, store storage.BlobStore, id string, o ServeBlobOptions) error {
	seeker := storage.NewBlobSeeker(r.Context(), store, id, o.Size)
	defer func() { _ = seeker.Close() }()

	if r.Method != http.MethodHead && r.Header.Get("Range") == "" && r.Header.Get("If-None-Match") == "" &&
		r.Header.Get("If-Modified-Since") == "" {
		if err := seeker.Open(); err != nil {
			return fmt.Errorf("open blob %s: %w", id, err)
		}
	}

	h := w.Header()
	h.Set("Content-Type", o.ContentType)

	if o.ETag != "" {
		h.Set("ETag", o.ETag)
	}

	http.ServeContent(w, r, "", o.ModTime, seeker)

	return nil
}
