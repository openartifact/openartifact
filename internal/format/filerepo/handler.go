// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package filerepo is the HTTP handler shared by the hosted formats that store
// plain files addressed by a Maven-style group/module/version/filename path
// (ivy and sbt). A format supplies a Spec naming its table accessors and
// labels; routes, responses, the immutability guard, quota, trash and webhook
// behaviour are identical for all of them.
package filerepo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/artifactpath"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/importmeta"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

const maxUploadBytes = 500 << 20

// Row is the format-independent view of a stored file row.
type Row struct {
	ID        string
	SHA256    string
	BlobKey   string
	SizeBytes int64
	UpdatedAt time.Time
}

// Spec holds what differs between the formats served by Handler. A is the
// format's row model and S the database the format's row queries need (it
// must satisfy HandlerStore too).
type Spec[A, S any] struct {
	// Format is the format name used in logs, webhook payloads and the
	// immutability guard.
	Format string
	// TrashKind is the trash kind of the format's table.
	TrashKind models.TrashKind
	// GroupKey is the blob metadata key that carries the group coordinate.
	GroupKey string

	// Get returns the live row at the coordinates, or nil.
	Get func(ctx context.Context, db S, repoID string, c artifactpath.Path) (*A, error)
	// New builds the row an upload of the file at c stores.
	New func(repoID string, c artifactpath.Path, size int64, sha256Hex string) *A
	// Create stores the row (upserting an existing coordinate).
	Create func(ctx context.Context, db S, a *A) error
	// Delete removes the row.
	Delete func(ctx context.Context, db S, id string) error
	// View exposes the shared fields of a row.
	View func(a *A) Row
	// Stamp records the blob key and creation time on a row about to be stored.
	Stamp func(a *A, blobKey string, createdAt time.Time, keepExisting bool)
}

// HandlerStore is the part of the database every Handler needs.
type HandlerStore interface {
	quarantine.Checker
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	GetRawArtifact(ctx context.Context, repoID string, path string) (*models.RawArtifact, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ListLicensePolicies(ctx context.Context, repoID string) ([]*models.LicensePolicy, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
	UpsertRawArtifact(ctx context.Context, artifact *models.RawArtifact) error
}

// Handler serves one file-repository format.
type Handler[A any, S HandlerStore] struct {
	*base.Handler

	spec Spec[A, S]
	DB   S
}

// New creates the handler of the format described by spec.
func New[A any, S HandlerStore](spec Spec[A, S], log *logger.Logger, db S, blobStore storage.BlobStore, baseURL string) *Handler[A, S] {
	return &Handler[A, S]{Handler: base.New(spec.Format, log, db, blobStore, baseURL), spec: spec, DB: db}
}

// RegisterRepoRoutes registers the format's routes on the provided sub-router.
// It does NOT wrap in r.Route() — callers are responsible for the path prefix.
// Routes use a true chi wildcard ("/*"): {name:regexp} params never span "/".
// chi does not answer HEAD from a GET route, so it is registered explicitly:
// resolvers probe for a file with HEAD before fetching it.
func (h *Handler[A, S]) RegisterRepoRoutes(r chi.Router) {
	r.Get("/*", h.handleRequest)
	r.Head("/*", h.handleRequest)
	r.Put("/*", h.handleRequest)
	r.Delete("/*", h.handleRequest)
}

// RegisterRoutes registers the routes under prefix.
func (h *Handler[A, S]) RegisterRoutes(r chi.Router, prefix string) {
	r.Route(prefix, func(r chi.Router) {
		h.RegisterRepoRoutes(r)
	})
	h.Log.Infow(h.spec.Format+" handler registered", "prefix", prefix)
}

func (h *Handler[A, S]) handleRequest(w http.ResponseWriter, r *http.Request) {
	repoID := h.ResolveRepoIDOrRespond(w, r, repoNameOf(r))
	if repoID == "" {
		return
	}

	filePath, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to get "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		h.handleDownload(w, r, repoID, filePath)
	case http.MethodPut:
		h.handleUpload(w, r, repoID, filePath)
	case http.MethodDelete:
		h.handleDelete(w, r, repoID, filePath)
	}
}

// storedPath returns the path the file of the request is stored under: the
// decoded path of the URL. Up to 0.33 a path the client escaped in another way
// than Go does ("%2B" for "+") was stored as sent; a file that exists only
// under such a path keeps being read, replaced and deleted there.
func (h *Handler[A, S]) storedPath(r *http.Request, repoID string) (string, error) {
	filePath, sent := urlparams.Decoded(r)["*"], urlparams.Vars(r)["*"]
	if filePath == sent {
		return filePath, nil
	}

	for _, p := range []string{filePath, sent} {
		cur, legacy, ok := artifactpath.Split(p)
		if !ok {
			continue
		}

		artifact, err := h.lookup(r.Context(), repoID, cur, legacy)
		if err != nil {
			return "", err
		}

		if artifact != nil {
			return p, nil
		}
	}

	return filePath, nil
}

func repoNameOf(r *http.Request) string { return urlparams.Vars(r)["name"] }

func (h *Handler[A, S]) get(ctx context.Context, repoID string, c artifactpath.Path) (*A, error) {
	return h.spec.Get(ctx, h.DB, repoID, c)
}

// lookup finds the artifact at cur, else the one an older release stored under
// the legacy reading of the same path.
func (h *Handler[A, S]) lookup(ctx context.Context, repoID string, cur, legacy artifactpath.Path) (*A, error) {
	artifact, err := h.get(ctx, repoID, cur)
	if err != nil || artifact != nil || cur == legacy {
		return artifact, err
	}

	return h.get(ctx, repoID, legacy)
}

// handleDownload serves a file (GET) or just its headers (HEAD).
func (h *Handler[A, S]) handleDownload(w http.ResponseWriter, r *http.Request, repoID, filePath string) {
	cur, legacy, ok := artifactpath.Split(filePath)
	if !ok {
		http.NotFound(w, r)
		return
	}

	artifact, err := h.lookup(r.Context(), repoID, cur, legacy)
	if err != nil {
		h.Log.Errorw("failed to get "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifact == nil {
		http.NotFound(w, r)
		return
	}

	row := h.spec.View(artifact)

	if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(row.ID, filePath, cur.Filename, r.URL.Path)...) {
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(row.SizeBytes, 10))

	if !row.UpdatedAt.IsZero() {
		w.Header().Set("Last-Modified", row.UpdatedAt.UTC().Format(http.TimeFormat))
	}

	if r.Method != http.MethodHead &&
		h.TryPresign(
			w,
			r,
			presign.Blob{
				SHA256:      row.BlobKey,
				Size:        row.SizeBytes,
				Filename:    path.Base(cur.Filename),
				ContentType: "application/octet-stream",
			},
		) {
		return
	}

	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	blob, err := h.BlobStore.Get(r.Context(), row.BlobKey)
	if err != nil {
		h.Log.Errorw("failed to get blob", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}
	defer func() { _ = blob.Close() }()

	w.WriteHeader(http.StatusOK)
	_, _ = iocopy.Copy(w, blob)
}

// lookupForUpload returns the row an upload replaces (previous: current
// coordinates only) and the row it collides with (existing: previous, else one
// stored under the legacy reading of the path), so the immutability guard
// cannot be sidestepped by shadowing a legacy row.
func (h *Handler[A, S]) lookupForUpload(ctx context.Context, repoID string, cur, legacy artifactpath.Path) (*A, *A, error) {
	previous, err := h.get(ctx, repoID, cur)
	if err != nil || previous != nil || cur == legacy {
		return previous, previous, err
	}

	existing, err := h.get(ctx, repoID, legacy)

	return nil, existing, err
}

// handleUpload stores a file. Publishing the same bytes again is a no-op;
// different bytes replace the file unless the repository has immutable releases
// and the version is a release.
func (h *Handler[A, S]) handleUpload(w http.ResponseWriter, r *http.Request, repoID, filePath string) {
	cur, legacy, ok := artifactpath.Split(filePath)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	spool, err := base.SpoolLimited(r.Body, maxUploadBytes)
	if err != nil {
		if errors.Is(err, base.ErrContentTooLarge) {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
			return
		}

		http.Error(w, "failed to read upload", http.StatusBadRequest)

		return
	}
	defer func() { _ = r.Body.Close() }()
	defer spool.Close()

	if licensepolicy.Enforce(w, r, h.DB, h.Log, repoID, base.SpoolDescriptorLicenses(cur.Filename, spool)...) {
		return
	}

	sha256Hex := spool.SHA256Hex()
	size := spool.Size()

	artifact := h.spec.New(repoID, cur, size, sha256Hex)

	previous, existing, err := h.lookupForUpload(r.Context(), repoID, cur, legacy)
	if err != nil {
		h.Log.Errorw("failed to look up "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if existing != nil && h.spec.View(existing).SHA256 == sha256Hex {
		h.writeStored(w, existing)
		return
	}

	guardVersion := cur.Version
	if previous == nil && existing != nil {
		guardVersion = legacy.Version
	}

	keepExisting, ok := h.guardUpload(w, r, filePath, guardVersion, existing != nil)
	if !ok {
		return
	}

	// Reserve quota before anything is persisted; every failure path below
	// returns the reservation.
	if err := quota.Enforce(r.Context(), h.DB, repoID, size); err != nil {
		if errors.Is(err, quota.ErrExceeded) {
			quota.WriteExceeded(w)
			return
		}

		h.Log.Errorw("failed to reserve quota", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	// The blob is stored first; its existence is re-checked and the
	// referencing row inserted under the per-blob lock (DB work only) so a
	// concurrent unpublish cannot delete the blob in between.
	blob := storage.SeekerBlob(sha256Hex, spool.Reader(), map[string]string{
		"sha256":        sha256Hex,
		"filename":      cur.Filename,
		h.spec.GroupKey: cur.Group,
	})

	if err := storage.CommitBlob(r.Context(), h.DB, h.BlobStore, blob, func(ctx context.Context, blobKey string) error {
		// The lookup above only fails fast: with keepExisting set the write itself
		// refuses to replace a file that appeared since.
		h.spec.Stamp(artifact, blobKey, importmeta.CreatedAt(ctx), keepExisting)

		if err := h.spec.Create(ctx, h.DB, artifact); err != nil {
			return fmt.Errorf("create %s artifact: %w", h.spec.Format, err)
		}

		return nil
	}); err != nil {
		if relErr := quota.Release(r.Context(), h.DB, repoID, size); relErr != nil {
			h.Log.Warnw("failed to release quota", "error", relErr)
		}

		if errors.Is(err, database.ErrDuplicate) {
			h.answerRace(w, r, repoID, filePath, cur, sha256Hex)
			return
		}

		h.Log.Errorw("failed to store "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if previous != nil {
		prev := h.spec.View(previous)

		// The replaced row's usage is gone once the new content is in place.
		if relErr := quota.Release(r.Context(), h.DB, repoID, prev.SizeBytes); relErr != nil {
			h.Log.Warnw("failed to release quota", "error", relErr)
		}

		// The replaced bytes are content-addressed and may be shared; drop them only
		// once nothing references them.
		if delErr := storage.SafeDeleteBlob(r.Context(), h.DB, h.BlobStore, prev.SHA256); delErr != nil {
			h.Log.Warnw("failed to clean up replaced "+h.spec.Format+" blob", "sha256", prev.SHA256, "error", delErr)
		}
	}

	h.Emit(r.Context(), repoID, webhook.EventArtifactUploaded, webhook.ArtifactPayload(webhook.EventArtifactUploaded, webhook.Artifact{
		Repository: repoNameOf(r),
		Format:     h.spec.Format,
		Name:       cur.Group + "/" + cur.Module,
		Version:    cur.Version,
		Path:       filePath,
		SHA256:     sha256Hex,
		Size:       size,
	}))

	h.writeStored(w, artifact)
}

// guardUpload applies the immutable-release rule to an upload of version, over
// a stored file when exists. The first result is what the write must be told when
// nothing is stored yet; the second result is false when the upload was
// answered.
func (h *Handler[A, S]) guardUpload(
	w http.ResponseWriter,
	r *http.Request,
	filePath, version string,
	exists bool,
) (bool, bool) {
	err := trash.GuardReleaseByName(r, h.DB, repoNameOf(r), h.spec.Format, version)
	if err != nil && (exists || !errors.Is(err, trash.ErrImmutableRelease)) {
		h.rejectImmutable(w, filePath, err)
		return false, false
	}

	return err != nil, true
}

// answerRace answers an upload that lost the path to a concurrent one: a
// success when that one stored the same content, else the immutable refusal.
func (h *Handler[A, S]) answerRace(
	w http.ResponseWriter,
	r *http.Request,
	repoID, filePath string,
	cur artifactpath.Path,
	sha256Hex string,
) {
	// The content this upload stored is unreferenced unless the winner shares it.
	if delErr := storage.SafeDeleteBlob(r.Context(), h.DB, h.BlobStore, sha256Hex); delErr != nil {
		h.Log.Warnw("failed to clean up "+h.spec.Format+" blob", "sha256", sha256Hex, "error", delErr)
	}

	winner, err := h.get(r.Context(), repoID, cur)
	if err != nil {
		h.Log.Errorw("failed to look up "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if winner == nil || h.spec.View(winner).SHA256 != sha256Hex {
		h.rejectImmutable(w, filePath, trash.ErrImmutableRelease)
		return
	}

	h.writeStored(w, winner)
}

func (h *Handler[A, S]) writeStored(w http.ResponseWriter, a *A) {
	row := h.spec.View(a)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	if encErr := json.NewEncoder(w).Encode(map[string]any{
		"id":     row.ID,
		"sha256": row.SHA256,
	}); encErr != nil {
		_ = encErr // response header already written
	}
}

// rejectImmutable answers a refused overwrite or delete: 409 when the
// repository has immutable releases.
func (h *Handler[A, S]) rejectImmutable(w http.ResponseWriter, filePath string, err error) {
	if errors.Is(err, trash.ErrImmutableRelease) {
		http.Error(w, "released versions are immutable in this repository", http.StatusConflict)
		return
	}

	h.Log.Errorw("failed to check release immutability", "path", filePath, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (h *Handler[A, S]) handleDelete(w http.ResponseWriter, r *http.Request, repoID, filePath string) {
	cur, legacy, ok := artifactpath.Split(filePath)
	if !ok {
		http.NotFound(w, r)
		return
	}

	artifact, err := h.lookup(r.Context(), repoID, cur, legacy)
	if err != nil {
		h.Log.Errorw("failed to get "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if artifact == nil {
		http.NotFound(w, r)
		return
	}

	row := h.spec.View(artifact)

	if guardErr := trash.GuardReleaseByName(r, h.DB, repoNameOf(r), h.spec.Format, cur.Version); guardErr != nil {
		h.rejectImmutable(w, filePath, guardErr)
		return
	}

	err = trash.Delete(r.Context(), h.DB, trash.Request{
		RepoID: repoID, Kind: h.spec.TrashKind, IDs: []string{row.ID}, Resource: filePath,
	}, func() error {
		if delErr := h.spec.Delete(r.Context(), h.DB, row.ID); delErr != nil {
			return delErr
		}

		if relErr := quota.Release(r.Context(), h.DB, repoID, row.SizeBytes); relErr != nil {
			h.Log.Warnw("failed to release quota", "error", relErr)
		}

		// The blob is content-addressed and may be shared; remove it only once no
		// row references it any more.
		if delErr := storage.SafeDeleteBlob(r.Context(), h.DB, h.BlobStore, row.SHA256); delErr != nil {
			h.Log.Warnw("failed to clean up blob after "+h.spec.Format+" delete", "sha256", row.SHA256, "error", delErr)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, database.ErrTrashNotFound) {
			http.NotFound(w, r)
			return
		}

		h.Log.Errorw("failed to delete "+h.spec.Format+" artifact", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	h.Emit(r.Context(), repoID, webhook.EventArtifactDeleted, webhook.ArtifactPayload(webhook.EventArtifactDeleted, webhook.Artifact{
		Repository: repoNameOf(r),
		Format:     h.spec.Format,
		Name:       cur.Group + "/" + cur.Module,
		Version:    cur.Version,
		Path:       filePath,
		SHA256:     row.SHA256,
		Size:       row.SizeBytes,
	}))

	w.WriteHeader(http.StatusNoContent)
}
