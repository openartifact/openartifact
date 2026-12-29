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

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// maxCacheRetentionDays bounds cache_max_age_days and cache_max_idle_days.
	maxCacheRetentionDays = 36500
	// proxyCachePage is how many cache keys one query of a version removal reads,
	// maxVersionRemoval how many files one version may hold.
	proxyCachePage    = 5000
	maxVersionRemoval = 20000
	maxCoordinateLen  = 1024

	errCachedFileQuarantined = "a quarantine is recorded against the cached file: " +
		"removing it would lift it, so release the quarantine first"
)

// cacheRetentionError says why the retention settings cannot be set on a
// repository of this type with retain_cached_files as given; empty when they can.
func cacheRetentionError(repoType string, retain bool, maxAge, maxIdle *int) string {
	for _, v := range []*int{maxAge, maxIdle} {
		if v != nil && (*v < 1 || *v > maxCacheRetentionDays) {
			return fmt.Sprintf("cache_max_age_days and cache_max_idle_days must be between 1 and %d (or null for off)",
				maxCacheRetentionDays)
		}
	}

	switch {
	case maxAge == nil && maxIdle == nil:
		return ""
	case repoType != repotype.Proxy:
		return "cache_max_age_days and cache_max_idle_days are only valid for proxy repositories"
	case retain:
		return "cache_max_age_days and cache_max_idle_days cannot be combined with retain_cached_files"
	default:
		return ""
	}
}

// ProxyCacheAdminStore is the part of the database ProxyCacheHandler needs.
type ProxyCacheAdminStore interface {
	repoAccessStore
	storage.SafeDeleteBlobStore
	DeleteProxyCacheFiles(ctx context.Context, repoID string, ids []string) ([]models.RemovedProxyCacheFile, error)
	GetProxyCacheFile(ctx context.Context, repoID, id string) (*models.ProxyCacheKey, error)
	ListProxyCacheFiles(ctx context.Context, repoID, prefix, after string, limit int) ([]models.ProxyCacheKey, error)
	ProxyRetentionUsage(ctx context.Context, repoID string, maxAgeDays, maxIdleDays *int) (int64, int64, error)
	QuarantinedKeys(ctx context.Context, repoID string, keys []string) ([]string, error)
}

// ProxyCacheHandler previews the retention of a proxy repository and removes
// cached files on an administrator's request.
type ProxyCacheHandler struct {
	repoAccess

	db        ProxyCacheAdminStore
	blobStore storage.BlobStore
}

// NewProxyCacheHandler creates a ProxyCacheHandler.
func NewProxyCacheHandler(
	db ProxyCacheAdminStore, log *logger.Logger, evaluator *auth.Evaluator, blobStore storage.BlobStore,
) *ProxyCacheHandler {
	return &ProxyCacheHandler{repoAccess: newRepoAccess(db, log, evaluator), db: db, blobStore: blobStore}
}

// RegisterAuthed registers the routes on an authenticated router.
func (h *ProxyCacheHandler) RegisterAuthed(r chi.Router) {
	r.Post("/api/v1/repositories/{name}/proxy-cache/retention/dry-run", h.handleRetentionDryRun)
	r.Delete("/api/v1/repositories/{name}/proxy-cache", h.handleRemoveVersion)
	r.With(requireUUIDParams("id")).Delete("/api/v1/repositories/{name}/proxy-cache/{id}", h.handleRemoveFile)
}

// proxyRepo is repoAdminFirst limited to proxy repositories.
func (h *ProxyCacheHandler) proxyRepo(w http.ResponseWriter, r *http.Request, op string) (*models.Repository, bool) {
	repo, ok := h.repoAdminFirst(w, r, op)
	if !ok {
		return nil, false
	}

	if repo.RepoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", "only proxy repositories have a cache")
		return nil, false
	}

	return repo, true
}

type retentionDryRunBody struct {
	CacheMaxAgeDays  *int `json:"cache_max_age_days"`
	CacheMaxIdleDays *int `json:"cache_max_idle_days"`
}

// handleRetentionDryRun counts what retention would delete now: with the
// settings of the body, or, when it names neither, with the stored ones.
// Nothing is changed.
func (h *ProxyCacheHandler) handleRetentionDryRun(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.proxyRepo(w, r, "dry-run cache retention")
	if !ok {
		return
	}

	var body retentionDryRunBody
	if err := decodeJSON(r, &body); err != nil && !errors.Is(err, io.EOF) {
		writeBadJSON(w, err)
		return
	}

	if body.CacheMaxAgeDays == nil && body.CacheMaxIdleDays == nil {
		body = retentionDryRunBody{CacheMaxAgeDays: repo.CacheMaxAgeDays, CacheMaxIdleDays: repo.CacheMaxIdleDays}
	}

	if msg := cacheRetentionError(repo.RepoType, repo.RetainCachedFiles, body.CacheMaxAgeDays, body.CacheMaxIdleDays); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	files, bytes, err := h.db.ProxyRetentionUsage(r.Context(), repo.ID, body.CacheMaxAgeDays, body.CacheMaxIdleDays)
	if err != nil {
		h.dbError(w, "dry-run cache retention: db error", err)
		return
	}

	writeJSON(w, http.StatusOK, responses.CacheRemovalResponse{Files: files, Bytes: bytes})
}

// handleRemoveFile removes one cached file; the next request fetches it again.
func (h *ProxyCacheHandler) handleRemoveFile(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.proxyRepo(w, r, "remove cached file")
	if !ok {
		return
	}

	file, err := h.db.GetProxyCacheFile(r.Context(), repo.ID, urlparams.Vars(r)["id"])
	if err != nil {
		h.dbError(w, "remove cached file: db error getting entry", err)
		return
	}

	if file == nil {
		writeError(w, http.StatusNotFound, "not_found", "cached file not found")
		return
	}

	res, ok := h.remove(w, r, repo, []string{file.ID})
	if !ok {
		return
	}

	auditRepository(r, repo, audit.ActionArtifactDeleted, "proxy_cache_file", file.ID,
		"removed cached file "+file.CacheKey+" from the proxy cache")
	writeJSON(w, http.StatusOK, res)
}

// handleRemoveVersion removes every cached file of one package version.
func (h *ProxyCacheHandler) handleRemoveVersion(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.proxyRepo(w, r, "remove cached version")
	if !ok {
		return
	}

	pkg, version := r.URL.Query().Get("package"), r.URL.Query().Get("version")
	if pkg == "" || version == "" || len(pkg) > maxCoordinateLen || len(version) > maxCoordinateLen {
		writeError(w, http.StatusBadRequest, "validation_failed", "package and version are required")
		return
	}

	prefix := proxy.VersionFilePrefix(repo.Format, pkg, version)

	var ids []string

	for after := ""; ; {
		files, err := h.db.ListProxyCacheFiles(r.Context(), repo.ID, prefix, after, proxyCachePage)
		if err != nil {
			h.dbError(w, "remove cached version: db error listing entries", err)
			return
		}

		for _, f := range files {
			if proxy.IsVersionFile(repo.Format, pkg, version, f.CacheKey) {
				ids = append(ids, f.ID)
			}
		}

		if len(ids) > maxVersionRemoval {
			writeError(w, http.StatusBadRequest, "validation_failed", "the version has too many cached files to remove at once")
			return
		}

		if len(files) < proxyCachePage {
			break
		}

		after = files[len(files)-1].CacheKey
	}

	if len(ids) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no cached file of this package version")
		return
	}

	res, ok := h.remove(w, r, repo, ids)
	if !ok {
		return
	}

	auditRepository(r, repo, audit.ActionArtifactDeleted, "proxy_cache_version", "",
		fmt.Sprintf("removed %d cached files of %s %s from the proxy cache", res.Files, pkg, version))
	writeJSON(w, http.StatusOK, res)
}

// remove deletes the cached files ids of repo and reclaims the blobs nothing
// else references. It answers the request itself, and reports false, when a
// quarantine holds one of them or the database fails.
func (h *ProxyCacheHandler) remove(
	w http.ResponseWriter, r *http.Request, repo *models.Repository, ids []string,
) (responses.CacheRemovalResponse, bool) {
	var res responses.CacheRemovalResponse

	held, err := h.db.QuarantinedKeys(r.Context(), repo.ID, ids)
	if err != nil {
		h.dbError(w, "remove cached files: db error checking quarantine", err)
		return res, false
	}

	if len(held) > 0 {
		writeError(w, http.StatusConflict, "conflict", errCachedFileQuarantined)
		return res, false
	}

	removed, err := h.db.DeleteProxyCacheFiles(r.Context(), repo.ID, ids)
	if err != nil {
		h.dbError(w, "remove cached files: db error deleting", err)
		return res, false
	}

	// The rows are gone: reclaim their blobs even if the client has left.
	ctx := context.WithoutCancel(r.Context())
	reclaimed := map[string]struct{}{}

	for _, f := range removed {
		res.Files++
		res.Bytes += f.SizeBytes

		if _, done := reclaimed[f.BlobKey]; done || h.blobStore == nil {
			continue
		}

		reclaimed[f.BlobKey] = struct{}{}

		if err := storage.SafeDeleteBlob(ctx, h.db, h.blobStore, f.BlobKey); err != nil {
			h.log.Warnw("failed to delete removed proxy blob", "blob_key", f.BlobKey, "error", err)
		}
	}

	return res, true
}
