// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/promote"
	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/webhook"
)

// promoteBundle copies the sealed bundle's items into targetRepo and moves the
// bundle to toStage. The request is already authorized and the stage
// transition validated; the promote engine does the copy atomically. A dry run
// reports what the copy would do and changes, audits and announces nothing.
func (h *BundlesHandler) promoteBundle(
	w http.ResponseWriter,
	r *http.Request,
	bundle *models.ReleaseBundle,
	targetRepo *models.Repository,
	toStage, notes string,
	dryRun bool,
) {
	ctx := r.Context()

	items, err := h.db.ListBundleItems(ctx, bundle.ID)
	if err != nil {
		h.log.Errorw("promote bundle: db error listing items", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	var promoter string
	if p := currentPrincipal(r); p != nil {
		promoter = p.Username
	}

	report, err := h.promoter.Promote(ctx, promote.Params{
		Bundle:   bundle,
		Items:    items,
		Target:   targetRepo,
		ToStage:  toStage,
		Notes:    notes,
		Promoter: promoter,
		Force:    trash.ForceRequested(r) && trash.IsAdmin(ctx),
		DryRun:   dryRun,
	})
	if err != nil {
		h.writePromoteError(w, bundle, err)
		return
	}

	if dryRun {
		writeJSON(w, http.StatusOK, promotePreview(report, bundle, targetRepo, toStage, len(items)))
		return
	}

	h.announcePromotion(r, bundle, targetRepo, items, report)

	writeJSON(w, http.StatusOK, promoteResponse(report))
}

// promoteResponse renders a promotion report for the API.
func promoteResponse(report *promote.Report) map[string]any {
	return map[string]any{
		"promotion": promotionToMap(report.Promotion),
		"copied":    report.Copied,
		"existing":  report.Existing,
		"replaced":  report.Replaced,
		"items":     report.Items,
	}
}

// promotePreview renders the report of a dry run: the shape of a promotion
// response, with the promotion that would be recorded (no id, status or times)
// and dry_run set.
func promotePreview(
	report *promote.Report,
	bundle *models.ReleaseBundle,
	target *models.Repository,
	toStage string,
	items int,
) map[string]any {
	return map[string]any{
		"dry_run": true,
		"promotion": map[string]any{
			"bundle_id":      bundle.ID,
			"from_stage":     bundle.CurrentStage,
			"to_stage":       toStage,
			"target_repo_id": target.ID,
			"item_count":     items,
		},
		"copied":   report.Copied,
		"existing": report.Existing,
		"replaced": report.Replaced,
		"items":    report.Items,
	}
}

// announcePromotion audits a committed promotion and emits bundle.promoted.
func (h *BundlesHandler) announcePromotion(
	r *http.Request,
	bundle *models.ReleaseBundle,
	target *models.Repository,
	items []*models.ReleaseBundleItem,
	report *promote.Report,
) {
	from := ""
	if report.Promotion.FromStage != nil {
		from = *report.Promotion.FromStage
	}

	details := fmt.Sprintf(
		"bundle %s %s promoted to stage %s (%s): %d items, %d artifacts copied, %d already present, %d replaced",
		bundle.Name,
		bundle.Version,
		report.Promotion.ToStage,
		target.Name,
		report.Promotion.ItemCount,
		report.Copied,
		report.Existing,
		report.Replaced,
	)
	auditPromotion(r, bundle.ID, target.ID, details)
	auditPromotedOut(r, bundle, target, items, report.Promotion.ToStage)

	webhook.Emit(r.Context(), h.publisher, target.ID, webhook.EventBundlePromoted, webhook.BundlePromotedPayload(webhook.BundlePromotion{
		Repository: target.Name,
		Format:     target.Format,
		Bundle:     bundle.Name,
		Version:    bundle.Version,
		FromStage:  from,
		ToStage:    report.Promotion.ToStage,
		Items:      report.Promotion.ItemCount,
		Copied:     report.Copied,
		Existing:   report.Existing,
		Replaced:   report.Replaced,
	}))
}

// auditPromotedOut records an artifact.promoted event against every repository
// the bundle's items were copied out of, so a source repository's activity shows
// what left it, as the target's shows what arrived (bundle.promoted).
func auditPromotedOut(
	r *http.Request,
	bundle *models.ReleaseBundle,
	target *models.Repository,
	items []*models.ReleaseBundleItem,
	toStage string,
) {
	perSource := map[string]int{}

	for _, it := range items {
		if it.SourceRepoID != target.ID {
			perSource[it.SourceRepoID]++
		}
	}

	for _, src := range slices.Sorted(maps.Keys(perSource)) {
		logAdminAudit(r, adminAuditEvent{
			repositoryID: src, action: audit.ActionArtifactPromoted, resourceType: "bundle", resourceID: bundle.ID,
			details: fmt.Sprintf("%d items of bundle %s %s promoted out to stage %s (%s)",
				perSource[src], bundle.Name, bundle.Version, toStage, target.Name),
			subject: bundle.Name + " " + bundle.Version,
		})
	}
}

// auditPromotion records the bundle.promoted audit event against the target repository.
func auditPromotion(r *http.Request, bundleID, repoID, details string) {
	l := audit.Default()
	if l == nil {
		return
	}

	resourceType := "bundle"
	ev := audit.AuditEvent{
		Action:       audit.ActionBundlePromoted,
		ActorType:    "system",
		ResourceType: &resourceType,
		ResourceID:   &bundleID,
		RepositoryID: &repoID,
		Details:      details,
	}

	if p := currentPrincipal(r); p != nil && !p.IsAnonymous {
		ev.ActorType = "user"
		ev.Actor = p.Username
		ev.ActorID = p.UserID

		if p.IsToken() {
			ev.ActorType = "token"
		}
	}

	l.Log(r.Context(), ev)
}

// writePromoteError maps a promotion failure to its HTTP answer. The database
// is unchanged whenever it fires: the promotion is one transaction.
func (h *BundlesHandler) writePromoteError(w http.ResponseWriter, bundle *models.ReleaseBundle, err error) {
	which := promoteItemLabelOf(err)

	switch {
	case writePromoteFailure(w, err, which, "the target repository changed concurrently; retry the promotion"):
	case errors.Is(err, promote.ErrItemNotFound):
		writeError(w, http.StatusConflict, "artifact_missing", "a bundle item no longer exists in its source repository"+which)
	case errors.Is(err, promote.ErrBundleState), errors.Is(err, promote.ErrStageChanged):
		writeError(w, http.StatusConflict, "conflict", "bundle was changed by a concurrent request; reload it and retry")
	case errors.Is(err, promote.ErrEmpty):
		writeError(w, http.StatusConflict, "conflict", "bundle has no items")
	case errors.Is(err, promote.ErrFormatMismatch), errors.Is(err, promote.ErrNotHosted),
		errors.Is(err, promote.ErrSameRepository), errors.Is(err, promote.ErrUnsupportedFormat):
		writeError(w, http.StatusBadRequest, "validation_failed", promoteInvalidMessage(err)+which)
	default:
		h.log.Errorw("promote bundle failed", "bundle", bundle.Name, "version", bundle.Version, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "promotion failed")
	}
}

// promoteItemLabelOf is the label of the item a failure belongs to, or "".
func promoteItemLabelOf(err error) string {
	if item, ok := errors.AsType[*promote.ItemError](err); ok {
		return promoteItemLabel(item)
	}

	return ""
}

// writePromoteFailure answers the failures a bundle promotion and a copy or move
// share, and reports whether err was one of them.
func writePromoteFailure(w http.ResponseWriter, err error, which, retry string) bool {
	f := promoteFailure(err, which, retry)
	if f == nil {
		return false
	}

	writeError(w, f.Status, f.Code, f.Message)

	return true
}

// promoteFailure maps the failures a bundle promotion and a copy or move share,
// or returns nil. retry is the 409 message of a unique violation (a concurrent
// write to the target).
func promoteFailure(err error, which, retry string) *TransferError {
	var (
		conflict *promote.ConflictError
		blocked  *promote.LicenseBlockedError
	)

	switch {
	case errors.As(err, &conflict):
		code := "artifact_conflict"
		if conflict.Immutable {
			code = "immutable_release"
		}

		return transferError(http.StatusConflict, code, conflict.Error()+which)
	case errors.Is(err, quota.ErrExceeded):
		return transferError(http.StatusInsufficientStorage, "quota_exceeded", quota.Message)
	case errors.Is(err, promote.ErrRepoBlocked):
		return transferError(http.StatusForbidden, "forbidden", "a blocked repository cannot be copied from or into"+which)
	case errors.Is(err, promote.ErrQuarantined):
		return transferError(http.StatusForbidden, "ARTIFACT_QUARANTINED", "an item is quarantined in its source repository"+which)
	case errors.As(err, &blocked):
		return transferError(http.StatusForbidden, "LICENSE_BLOCKED",
			"a license policy of the target repository blocks "+strings.Join(blocked.Licenses, ", ")+which)
	case errors.Is(err, promote.ErrLicenseUnreadable):
		return transferError(http.StatusUnprocessableEntity, licensepolicy.CodeMetadataUnreadable,
			"the target repository has a blocking license policy and the license of an item cannot be read from its package file"+which)
	case errors.Is(err, promote.ErrDockerNotIndexed), errors.Is(err, promote.ErrDockerTagChanged):
		return transferError(
			http.StatusConflict,
			"conflict",
			"a docker image is not ready to be promoted (its references are not indexed yet, or a tag changed concurrently); retry later"+which,
		)
	case database.IsUniqueViolation(err):
		return transferError(http.StatusConflict, "artifact_conflict", retry)
	default:
		return nil
	}
}

func promoteItemLabel(item *promote.ItemError) string {
	if item.Package != "" {
		return " (item " + item.Package + " " + item.Version + ")"
	}

	label := " (item sha256 " + item.SHA256
	if item.Path != "" {
		label += ", path " + strconv.Quote(item.Path)
	}

	return label + ")"
}

// promoteInvalidMessage is the fixed client message of a promotion request the
// repositories cannot satisfy.
func promoteInvalidMessage(err error) string {
	switch {
	case errors.Is(err, promote.ErrFormatMismatch):
		return "an item's repository and the target repository have different formats"
	case errors.Is(err, promote.ErrSameRepository):
		return "the target repository is the source repository of an item"
	case errors.Is(err, promote.ErrUnsupportedFormat):
		return "promotion is not supported for an item's format"
	default:
		return "bundle promotion needs hosted source and target repositories"
	}
}
