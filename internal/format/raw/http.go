// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package raw

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"context"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/importmeta"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

// maxRawUploadBytes bounds a single raw upload.
const maxRawUploadBytes = 5 << 30

// HTTPStore is the part of the database HTTPHandler needs.
type HTTPStore interface {
	quarantine.Checker
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	DeleteRawArtifact(ctx context.Context, repoID string, path string) error
	GetOrCreateStorageQuota(ctx context.Context, repoID string) (*models.StorageQuota, error)
	GetRawArtifact(ctx context.Context, repoID string, path string) (*models.RawArtifact, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ListRawArtifacts(ctx context.Context, repoID string, prefix string) ([]*models.RawArtifact, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
	UpsertRawArtifact(ctx context.Context, artifact *models.RawArtifact) error
}

type HTTPHandler struct {
	*base.Handler

	DB HTTPStore
}

func NewHTTPHandler(log *logger.Logger, db HTTPStore, blobStore storage.BlobStore, baseURL string) *HTTPHandler {
	return &HTTPHandler{Handler: base.New("raw", log, db, blobStore, baseURL), DB: db}
}

// RegisterRepoRoutes registers Raw-specific routes on the provided sub-router.
// It does NOT wrap in r.Route() — callers are responsible for the path prefix.
// Routes use a true chi wildcard ("/*"): {name:regexp} params never span "/".
func (h *HTTPHandler) RegisterRepoRoutes(r chi.Router) {
	r.Get("/", h.handleGet)
	r.Put("/*", h.handlePut)
	r.Get("/*", h.handleGet)
	r.Head("/*", h.handleHead)
	r.Delete("/*", h.handleDelete)
}

func (h *HTTPHandler) RegisterRoutes(r chi.Router, prefix string) {
	r.Route(prefix, func(r chi.Router) {
		h.RegisterRepoRoutes(r)
	})
	h.Log.Infow("raw handler registered", "prefix", prefix)
}

// storedPath returns the path the file of the request is stored under: the
// decoded path of the URL. Up to 0.33 a path the client escaped in another way
// than Go does was stored as sent ("my%20file%20(1).txt"); a file that exists
// only under such a path keeps being read, replaced and deleted there.
func (h *HTTPHandler) storedPath(r *http.Request, repoID string) (string, error) {
	path, sent := requestPath(r), strings.TrimPrefix(urlparams.Vars(r)["*"], "/")
	if path == sent {
		return path, nil
	}

	for _, p := range []string{path, sent} {
		artifact, err := h.DB.GetRawArtifact(r.Context(), repoID, p)
		if err != nil {
			return path, fmt.Errorf("get raw artifact: %w", err)
		}

		if artifact != nil {
			return p, nil
		}
	}

	return path, nil
}

// requestPath is the decoded path of the URL below the repository, without a
// leading slash.
func requestPath(r *http.Request) string {
	return strings.TrimPrefix(urlparams.Decoded(r)["*"], "/")
}

func (h *HTTPHandler) handlePut(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]
	path := requestPath(r)

	if path == "" {
		http.Error(w, "path cannot be empty", http.StatusBadRequest)
		return
	}

	// A key with an empty, "." or ".." segment, a trailing slash or a backslash
	// could never be fetched again (GET of "x/" lists) or would alias another key.
	if !pathseg.Path(path) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	repoID := h.ResolveRepoIDOrRespond(w, r, repoName)
	if repoID == "" {
		return
	}

	path, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	// A writer on a full repository must not get to stage the body.
	if err := quota.Precheck(r.Context(), h.DB, repoID, r.ContentLength); err != nil {
		quota.WriteExceeded(w)
		return
	}

	// Spool the body while hashing it, so the per-blob lock is only held for
	// the (fast) store + insert and not while the client streams.
	defer func() { _ = r.Body.Close() }()

	spool, err := base.SpoolLimited(r.Body, maxRawUploadBytes)
	if err != nil {
		if errors.Is(err, base.ErrContentTooLarge) {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
			return
		}

		h.Log.Errorw("failed to read upload", "path", path, "error", err)
		http.Error(w, "failed to read upload", http.StatusBadRequest)

		return
	}

	defer spool.Close()

	size := spool.Size()
	sha256Hex := spool.SHA256Hex()

	// Detect content type
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		buf := make([]byte, 512)

		n, _ := spool.ReadAt(buf, 0)
		if n > 0 {
			contentType = http.DetectContentType(buf[:n])
		} else {
			contentType = "application/octet-stream"
		}
	}

	artifact := &models.RawArtifact{
		ID:           uuid.New().String(),
		RepositoryID: repoID,
		Path:         path,
		ContentType:  contentType,
		SizeBytes:    size,
		SHA256:       sha256Hex,
		Metadata:     make(map[string]any),
		// Zero unless an administrator supplied an origin timestamp; the
		// database then stamps "now".
		CreatedAt: importmeta.CreatedAt(r.Context()),
	}

	previous, err := Commit(r, h.Handler, repoName, artifact, storage.ReaderBlob(sha256Hex, map[string]string{
		"sha256": sha256Hex,
		"format": "raw",
		"path":   path,
	}, func() io.Reader { return spool.Reader() }))
	if err != nil {
		if errors.Is(err, trash.ErrImmutableRelease) {
			h.writeGuardError(w, err, "overwrite", path)
			return
		}

		if errors.Is(err, quota.ErrExceeded) {
			quota.WriteExceeded(w)
			return
		}

		h.Log.Errorw("failed to store raw artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	if encErr := json.NewEncoder(w).Encode(map[string]any{
		"id":     StoredID(artifact, previous),
		"path":   path,
		"sha256": sha256Hex,
		"size":   size,
	}); encErr != nil {
		_ = encErr // response header already written
	}
}

func (h *HTTPHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]
	path := requestPath(r)

	repoID := h.ResolveRepoIDOrRespond(w, r, repoName)
	if repoID == "" {
		return
	}

	// If path is empty or ends with /, list files
	if path == "" || strings.HasSuffix(path, "/") {
		h.handleList(w, r, repoID, path)
		return
	}

	path, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	artifact, err := h.DB.GetRawArtifact(r.Context(), repoID, path)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifact == nil {
		http.NotFound(w, r)
		return
	}

	if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(artifact.ID, path, r.URL.Path)...) {
		return
	}

	if h.TryPresign(
		w,
		r,
		presign.Blob{
			SHA256:      artifact.BlobKey,
			Size:        artifact.SizeBytes,
			Filename:    path[strings.LastIndexByte(path, '/')+1:],
			ContentType: artifact.ContentType,
		},
	) {
		return
	}

	// The path is mutable (a PUT replaces the content), so the validator is the
	// content digest: an unchanged file revalidates to a 304.
	w.Header().Set("X-Checksum-Sha256", artifact.SHA256)

	err = base.ServeBlob(w, r, h.BlobStore, artifact.BlobKey, base.ServeBlobOptions{
		ContentType: artifact.ContentType,
		Size:        artifact.SizeBytes,
		ETag:        `"` + artifact.SHA256 + `"`,
		ModTime:     artifact.UpdatedAt,
	})
	if err != nil {
		h.Log.Errorw("failed to get blob", "key", artifact.BlobKey, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func (h *HTTPHandler) handleList(w http.ResponseWriter, r *http.Request, repoID, prefix string) {
	// A directory listing matches whole path segments: "docs/" must not list
	// "docs-old/x". The store matches a plain string prefix, so keep the slash.
	if prefix = strings.TrimSuffix(prefix, "/"); prefix != "" {
		prefix += "/"
	}

	artifacts, err := h.DB.ListRawArtifacts(r.Context(), repoID, prefix)
	if err != nil {
		h.Log.Errorw("failed to list artifacts", "prefix", prefix, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifacts == nil {
		artifacts = []*models.RawArtifact{}
	}

	// Build response. A nil slice encodes as JSON null; an empty listing is [].
	items := make([]map[string]any, 0, len(artifacts))
	for _, a := range artifacts {
		items = append(items, map[string]any{
			"path":         a.Path,
			"size":         a.SizeBytes,
			"content_type": a.ContentType,
			"sha256":       a.SHA256,
			"created_at":   a.CreatedAt,
			"updated_at":   a.UpdatedAt,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if encErr := json.NewEncoder(w).Encode(items); encErr != nil {
		_ = encErr // response header already written
	}
}

func (h *HTTPHandler) handleHead(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]
	path := requestPath(r)

	if path == "" {
		http.Error(w, "path cannot be empty", http.StatusBadRequest)
		return
	}

	repoID := h.ResolveRepoIDOrRespond(w, r, repoName)
	if repoID == "" {
		return
	}

	path, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	artifact, err := h.DB.GetRawArtifact(r.Context(), repoID, path)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifact == nil {
		http.NotFound(w, r)
		return
	}

	if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(artifact.ID, path, r.URL.Path)...) {
		return
	}

	w.Header().Set("Content-Type", artifact.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(artifact.SizeBytes, 10))

	w.Header().Set("X-Checksum-Sha256", artifact.SHA256)
	w.Header().Set("ETag", `"`+artifact.SHA256+`"`)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Last-Modified", artifact.UpdatedAt.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
}

func (h *HTTPHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]
	path := requestPath(r)

	if path == "" {
		http.Error(w, "path cannot be empty", http.StatusBadRequest)
		return
	}

	repoID := h.ResolveRepoIDOrRespond(w, r, repoName)
	if repoID == "" {
		return
	}

	path, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	artifact, err := h.DB.GetRawArtifact(r.Context(), repoID, path)
	if err != nil {
		h.Log.Errorw("failed to get artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifact == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if gErr := trash.GuardReleaseByName(r, h.DB, repoName, "raw", ""); gErr != nil {
		h.writeGuardError(w, gErr, "delete", path)
		return
	}

	err = trash.Delete(r.Context(), h.DB, trash.Request{
		RepoID:   repoID,
		Kind:     models.TrashKindRaw,
		IDs:      []string{artifact.ID},
		Resource: path,
	}, func() error {
		if delErr := h.DB.DeleteRawArtifact(r.Context(), repoID, path); delErr != nil {
			return fmt.Errorf("delete raw artifact: %w", delErr)
		}

		h.ReleaseQuota(r.Context(), repoID, repoName, artifact.SizeBytes)

		// The blob is content-addressed and may be shared; remove it only once
		// no row references it any more.
		if delErr := storage.SafeDeleteBlob(r.Context(), h.DB, h.BlobStore, artifact.SHA256); delErr != nil {
			h.Log.Warnw("failed to clean up blob after raw delete", "sha256", artifact.SHA256, "error", delErr)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, database.ErrTrashNotFound) {
			http.NotFound(w, r)
			return
		}

		h.Log.Errorw("failed to delete artifact", "path", path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	h.Emit(r.Context(), repoID, webhook.EventArtifactDeleted, webhook.ArtifactPayload(webhook.EventArtifactDeleted, webhook.Artifact{
		Repository: repoName,
		Format:     "raw",
		Name:       path,
		Path:       path,
		SHA256:     artifact.SHA256,
		Size:       artifact.SizeBytes,
	}))

	w.WriteHeader(http.StatusNoContent)
}

// writeGuardError answers a failed immutable-release guard.
func (h *HTTPHandler) writeGuardError(w http.ResponseWriter, err error, action, path string) {
	if errors.Is(err, trash.ErrImmutableRelease) {
		http.Error(w, "repository has immutable releases: cannot "+action+" "+path, http.StatusConflict)
		return
	}

	h.Log.Errorw("failed to check release immutability", "path", path, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
