// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
)

// maxBundleBOMBytes bounds the CycloneDX document attached to a bundle.
const maxBundleBOMBytes = 32 << 20

const bundleBOMMediaType = "application/vnd.cyclonedx+json"

// BundleSupplyStore is the part of the database the bundle BOM and
// Dependency-Track endpoints need.
type BundleSupplyStore interface {
	dtrack.SettingsStore
	storage.SafeDeleteBlobStore
	UpsertBlob(ctx context.Context, sha256, blobKey string, sizeBytes int64) (string, error)
	SetReleaseBundleBOM(ctx context.Context, bom *models.BundleBOM) (string, error)
	DeleteReleaseBundleBOM(ctx context.Context, bundleID string) (string, error)
	GetBundleDependencyTrackPush(ctx context.Context, bundleID string) (*models.BundleDependencyTrackPush, error)
	UpsertBundleDependencyTrackPush(ctx context.Context, s *models.BundleDependencyTrackPush) error
}

// WithSupplyChain enables attaching a BOM to a draft bundle and pushing sealed
// bundles to Dependency-Track; pusher may be nil (pushes then answer 501).
func (h *BundlesHandler) WithSupplyChain(db BundleSupplyStore, blobs storage.BlobStore, pusher DTrackPusher) *BundlesHandler {
	h.supply, h.blobs, h.pusher = db, blobs, pusher
	return h
}

// registerSupplyChain registers the BOM and Dependency-Track routes.
func (h *BundlesHandler) registerSupplyChain(r chi.Router) {
	if h.supply == nil {
		return
	}

	const bundle = "/api/v1/bundles/{name}/{version}"

	r.Get(bundle+"/bom", h.handleGetBOM)
	r.Put(bundle+"/bom", h.handlePutBOM)
	r.Delete(bundle+"/bom", h.handleDeleteBOM)
	r.Get(bundle+"/dependency-track", h.handleGetBundlePush)
	r.Post(bundle+"/dependency-track/push", h.handleBundlePush)
}

// ---- attached BOM ------------------------------------------------------------

// draftBundle loads a draft bundle the caller may change.
func (h *BundlesHandler) draftBundle(w http.ResponseWriter, r *http.Request) (*models.ReleaseBundle, bool) {
	bundle, _, ok := h.loadBundle(w, r, bundleNeedOwn)
	if !ok {
		return nil, false
	}

	if bundle.State != models.BundleStateDraft {
		writeError(w, http.StatusConflict, "conflict", "the BOM of a sealed bundle cannot be changed")
		return nil, false
	}

	return bundle, true
}

// writeBOMStoreError answers a failed BOM write: the bundle may have been
// sealed or deleted since it was loaded.
func (h *BundlesHandler) writeBOMStoreError(w http.ResponseWriter, msg string, err error) {
	switch {
	case errors.Is(err, database.ErrBundleNotDraft):
		writeError(w, http.StatusConflict, "conflict", "the BOM of a sealed bundle cannot be changed")
	case errors.Is(err, database.ErrBundleNotFound):
		writeError(w, http.StatusNotFound, "not_found", "bundle not found")
	default:
		h.dbError(w, msg, err)
	}
}

func (h *BundlesHandler) releaseBOMBlob(ctx context.Context, sha string) {
	if sha == "" {
		return
	}

	if err := storage.SafeDeleteBlob(context.WithoutCancel(ctx), h.supply, h.blobs, sha); err != nil {
		h.log.Warnw("bundle BOM: releasing the blob failed", "sha256", sha, "error", err)
	}
}

func (h *BundlesHandler) handlePutBOM(w http.ResponseWriter, r *http.Request) {
	bundle, ok := h.draftBundle(w, r)
	if !ok {
		return
	}

	doc, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBundleBOMBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large",
				"the BOM must be at most "+strconv.Itoa(maxBundleBOMBytes>>20)+" MiB")

			return
		}

		writeError(w, http.StatusBadRequest, "invalid_request", "reading the request body failed")

		return
	}

	spec, components, err := sbom.ValidateCycloneDX(doc)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	sum := sha256.Sum256(doc)
	bom := &models.BundleBOM{
		BundleID: bundle.ID, SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(doc)),
		SpecVersion: spec, Components: components, UploadedBy: currentPrincipal(r).Username,
	}

	var previous string

	ctx := r.Context()
	blob := storage.SeekerBlob(bom.SHA256, bytes.NewReader(doc), map[string]string{"sha256": bom.SHA256})

	err = storage.CommitBlob(ctx, h.supply, h.blobs, blob, func(ctx context.Context, key string) error {
		if _, err := h.supply.UpsertBlob(ctx, bom.SHA256, key, bom.SizeBytes); err != nil {
			return err //nolint:wrapcheck // logged below
		}

		previous, err = h.supply.SetReleaseBundleBOM(ctx, bom)

		return err //nolint:wrapcheck // logged below
	})
	if err != nil {
		h.releaseBOMBlob(ctx, bom.SHA256)
		h.writeBOMStoreError(w, "attach bundle BOM", err)

		return
	}

	if previous != bom.SHA256 {
		h.releaseBOMBlob(ctx, previous)
	}

	auditAdmin(r, audit.ActionBundleBOMAttached, "bundle", bundle.ID,
		"BOM sha256:"+bom.SHA256+" attached to bundle "+bundle.Name+" "+bundle.Version)
	writeJSON(w, http.StatusOK, bomResponse(bom))
}

func (h *BundlesHandler) handleGetBOM(w http.ResponseWriter, r *http.Request) {
	bundle, access, ok := h.loadBundle(w, r, bundleNeedView)
	if !ok || !requireSourceReads(w, access) {
		return
	}

	if bundle.BOM == nil {
		writeError(w, http.StatusNotFound, "not_found", "the bundle has no BOM attached")
		return
	}

	doc, err := readBundleBOM(r.Context(), h.blobs, bundle.BOM)
	if err != nil {
		h.log.Errorw("bundle BOM: reading failed", "bundle_id", bundle.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "reading the BOM failed")

		return
	}

	w.Header().Set("Content-Type", bundleBOMMediaType)
	w.Header().Set("Content-Disposition", `attachment; filename="bom.cdx.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(doc)))
	_, _ = w.Write(doc)
}

func (h *BundlesHandler) handleDeleteBOM(w http.ResponseWriter, r *http.Request) {
	bundle, ok := h.draftBundle(w, r)
	if !ok {
		return
	}

	previous, err := h.supply.DeleteReleaseBundleBOM(r.Context(), bundle.ID)
	if err != nil {
		h.writeBOMStoreError(w, "remove bundle BOM", err)
		return
	}

	if previous == "" {
		writeError(w, http.StatusNotFound, "not_found", "the bundle has no BOM attached")
		return
	}

	h.releaseBOMBlob(r.Context(), previous)
	auditAdmin(r, audit.ActionBundleBOMRemoved, "bundle", bundle.ID,
		"BOM sha256:"+previous+" removed from bundle "+bundle.Name+" "+bundle.Version)
	writeNoContent(w)
}

func bomResponse(b *models.BundleBOM) *responses.BundleBOMResponse {
	if b == nil {
		return nil
	}

	return &responses.BundleBOMResponse{
		SHA256: b.SHA256, SizeBytes: b.SizeBytes, SpecVersion: b.SpecVersion, Components: b.Components,
		UploadedBy: b.UploadedBy, UploadedAt: formatTime(b.UploadedAt),
	}
}

// ---- Dependency-Track ----------------------------------------------------------

func bundlePushResponse(p *models.BundleDependencyTrackPush) *responses.BundleDependencyTrackPushResponse {
	if p == nil {
		return nil
	}

	var pushedAt *string

	if p.BOMPushedAt != nil {
		s := formatTime(*p.BOMPushedAt)
		pushedAt = &s
	}

	return &responses.BundleDependencyTrackPushResponse{
		State: p.State, Detail: p.Detail, ProjectUUID: p.ProjectUUID, ProjectName: p.ProjectName,
		ProjectVersion: p.ProjectVersion, Components: p.Components, Latest: p.Latest,
		BOMPushedAt: pushedAt, UpdatedAt: formatTime(p.UpdatedAt),
	}
}

func (h *BundlesHandler) handleGetBundlePush(w http.ResponseWriter, r *http.Request) {
	bundle, _, ok := h.loadBundle(w, r, bundleNeedView)
	if !ok {
		return
	}

	ctx := r.Context()

	settings, err := dtrack.LoadGlobal(ctx, h.supply)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	push, err := h.supply.GetBundleDependencyTrackPush(ctx, bundle.ID)
	if err != nil {
		h.dbError(w, "bundle Dependency-Track push: db error", err)
		return
	}

	writeJSON(w, http.StatusOK, responses.BundleDependencyTrackResponse{
		Configured: h.pusher != nil && settings.Ready(), Push: bundlePushResponse(abandonedPush(push, time.Now())),
	})
}

// bundlePushAbandonedAfter is how long a push may stay queued or running
// without news: far beyond the longest wait for Dependency-Track.
const bundlePushAbandonedAfter = time.Hour

// abandonedPush reports a push no worker will finish (the process running it
// stopped) as failed. The stored record is left to whoever pushes next.
func abandonedPush(rec *models.BundleDependencyTrackPush, now time.Time) *models.BundleDependencyTrackPush {
	if rec == nil || now.Sub(rec.UpdatedAt) < bundlePushAbandonedAfter ||
		(rec.State != models.DTrackPushQueued && rec.State != models.DTrackPushRunning) {
		return rec
	}

	out := *rec
	out.State, out.Detail = models.DTrackPushFailed, "the push was interrupted; push the bundle again"

	return &out
}

func (h *BundlesHandler) handleBundlePush(w http.ResponseWriter, r *http.Request) {
	bundle, access, ok := h.loadBundle(w, r, bundleNeedOwn)
	if !ok || !requireSourceReads(w, access) {
		return
	}

	if bundle.State != models.BundleStateSealed {
		writeError(w, http.StatusConflict, "conflict", "only sealed bundles can be pushed")
		return
	}

	if h.pusher == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "Dependency-Track pushes are not enabled")
		return
	}

	settings, err := dtrack.LoadGlobal(r.Context(), h.supply)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	if !settings.Ready() {
		writeError(w, http.StatusConflict, "conflict", "Dependency-Track is not enabled or not fully configured")
		return
	}

	rec, queued, err := h.queueBundlePush(r.Context(), bundle, dtrack.TriggerManual)
	if err != nil {
		h.dbError(w, "queue bundle Dependency-Track push: db error", err)
		return
	}

	if !queued {
		writeError(w, http.StatusConflict, "conflict", "the push queue is full; try again shortly")
		return
	}

	auditAdmin(r, audit.ActionBundleDependencyTrackPush, "bundle", bundle.ID,
		"push of bundle "+bundle.Name+" "+bundle.Version+" to Dependency-Track requested")
	writeJSON(w, http.StatusAccepted, bundlePushResponse(rec))
}

// queueBundlePush records a queued push of bundle and hands it to the pusher;
// queued is false, and the push recorded as failed, when the queue is full.
func (h *BundlesHandler) queueBundlePush(
	ctx context.Context, bundle *models.ReleaseBundle, trigger dtrack.Trigger,
) (*models.BundleDependencyTrackPush, bool, error) {
	rec, err := h.supply.GetBundleDependencyTrackPush(ctx, bundle.ID)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // logged by the callers
	}

	if rec == nil {
		rec = &models.BundleDependencyTrackPush{BundleID: bundle.ID}
	}

	rec.State, rec.Detail = models.DTrackPushQueued, ""
	rec.ProjectName, rec.ProjectVersion = bundle.Name, bundle.Version
	rec.UpdatedAt = time.Now()

	if err := h.supply.UpsertBundleDependencyTrackPush(ctx, rec); err != nil {
		return nil, false, err //nolint:wrapcheck // logged by the callers
	}

	if h.pusher.Enqueue(dtrack.Job{BundleID: bundle.ID, Trigger: trigger}) {
		return rec, true, nil
	}

	rec.State, rec.Detail = models.DTrackPushFailed, "the push queue was full; push the bundle again"

	return rec, false, h.supply.UpsertBundleDependencyTrackPush(ctx, rec) //nolint:wrapcheck // logged by the callers
}

// pushSealedBundle queues the push of a just sealed bundle when the settings
// ask for it, and reports whether it did. Sealing never fails over it.
func (h *BundlesHandler) pushSealedBundle(ctx context.Context, bundle *models.ReleaseBundle) bool {
	if h.supply == nil || h.pusher == nil {
		return false
	}

	// The bundle is sealed whatever becomes of the request.
	ctx = context.WithoutCancel(ctx)

	settings, err := dtrack.LoadGlobal(ctx, h.supply)
	if err == nil && (!settings.BundlePush || !settings.Ready()) {
		return false
	}

	queued := false
	if err == nil {
		_, queued, err = h.queueBundlePush(ctx, bundle, dtrack.TriggerSeal)
	}

	if err != nil || !queued {
		h.log.Warnw("dependency-track: queueing the push of a sealed bundle failed", "bundle_id", bundle.ID, "error", err)
	}

	return queued
}
