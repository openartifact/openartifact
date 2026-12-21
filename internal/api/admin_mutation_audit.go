// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/pkg/logger"
)

// auditAdmin records an explicit admin-plane audit event that names the target
// (resource type and id) and the change. The generic http.request row of the
// audit middleware only carries the route template, which cannot reconstruct
// who was changed. details must never contain secrets.
func auditAdmin(r *http.Request, action, resourceType, resourceID, details string) {
	auditAdminIn(r, "", action, resourceType, resourceID, details)
}

// auditRepository is auditAdmin for a change made inside a repository: the
// event also carries the repository, so it shows in the repository's audit view.
func auditRepository(r *http.Request, repo *models.Repository, action, resourceType, resourceID, details string) {
	auditAdminIn(r, repo.ID, action, resourceType, resourceID, details)
}

func auditAdminIn(r *http.Request, repositoryID, action, resourceType, resourceID, details string) {
	logAdminAudit(r, adminAuditEvent{
		repositoryID: repositoryID, action: action, resourceType: resourceType, resourceID: resourceID, details: details,
	})
}

// auditQuarantine records that an administrator quarantined or released an
// artifact from the review of one of its scans (kind: "vulnerability", "license"
// or "secret"). artifactID is the scan result's artifact id; pkg and version name
// the package version when the scan result carries them.
func auditQuarantine(r *http.Request, repo *models.Repository, quarantined bool, kind, artifactID, pkg, version string) {
	// A scan result records the artifact by a name@version id or by the row id
	// of the package; a row id is never shown as a name.
	subject := artifactID
	if isUUIDString(artifactID) {
		subject = strings.TrimSpace(pkg + " " + version)
	}

	if subject == "" {
		subject = "an artifact"
	}

	action, msg := audit.ActionArtifactReleased, "released from quarantine"
	if quarantined {
		action, msg = audit.ActionArtifactQuarantined, "quarantined"
	}

	logAdminAudit(r, adminAuditEvent{
		repositoryID: repo.ID, action: action, resourceType: "artifact",
		details: msg + " after " + kind + " review: " + subject,
		pkg:     pkg, version: version, subject: subject,
	})
}

// quarantineDecision is the body of a quarantine request.
type quarantineDecision struct {
	quarantined bool
	// unchangedSince, when set, is the updated_at of the scan the decision is
	// about: the decision is refused when the scan changed since.
	unchangedSince *time.Time
}

// decodeQuarantineBody reads the {"quarantined": bool, "if_updated_at": time}
// body of a quarantine request. quarantined is required: a missing one is a
// 400, never a release.
func decodeQuarantineBody(w http.ResponseWriter, r *http.Request) (quarantineDecision, bool) {
	var body struct {
		Quarantined *bool      `json:"quarantined"`
		IfUpdatedAt *time.Time `json:"if_updated_at"`
	}

	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return quarantineDecision{}, false
	}

	if body.Quarantined == nil {
		writeError(w, http.StatusBadRequest, "bad_request", `"quarantined" is required (true to quarantine, false to release)`)
		return quarantineDecision{}, false
	}

	return quarantineDecision{quarantined: *body.Quarantined, unchangedSince: body.IfUpdatedAt}, true
}

// writeQuarantineError answers a quarantine decision that was not stored;
// notFound is the store's error for an unknown scan of that kind.
func writeQuarantineError(w http.ResponseWriter, log *logger.Logger, err, notFound error, kind string) {
	switch {
	case errors.Is(err, database.ErrScanChanged):
		writeError(w, http.StatusConflict, "scan_changed", "the scan was decided on or scanned again meanwhile; nothing was changed")
	case errors.Is(err, notFound):
		writeError(w, http.StatusNotFound, "not_found", kind+" scan not found")
	default:
		log.Errorw("quarantine "+kind+" scan: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
	}
}

// adminAuditEvent is one audit event of a request's principal. pkg, version and
// subject are optional: the package version the event concerns and the display
// name of what it acted on (see audit.AuditEvent).
type adminAuditEvent struct {
	repositoryID, action, resourceType, resourceID, details string
	pkg, version, subject                                   string
}

func logAdminAudit(r *http.Request, e adminAuditEvent) {
	logAuditEvent(r.Context(), e)
}

// logAuditEvent records e as done by the principal of ctx.
func logAuditEvent(ctx context.Context, e adminAuditEvent) {
	l := audit.Default()
	if l == nil {
		return
	}

	ev := audit.AuditEvent{
		Action:       e.action,
		ActorType:    "system",
		ResourceType: &e.resourceType,
		Details:      e.details,
		Package:      e.pkg,
		Version:      e.version,
		Subject:      e.subject,
	}

	if e.resourceID != "" {
		ev.ResourceID = &e.resourceID
	}

	if e.repositoryID != "" {
		ev.RepositoryID = &e.repositoryID
	}

	if p := middleware.PrincipalFromContext(ctx); p != nil && !p.IsAnonymous {
		ev.ActorType = "user"
		ev.Actor = p.Username
		ev.ActorID = p.UserID

		if p.IsToken() {
			ev.ActorType = "token"
		}
	}

	l.Log(ctx, ev)
}

// requireUUIDParams rejects requests whose named path parameters are not
// UUIDs with 404 before they reach a uuid column (which would surface as a 500).
func requireUUIDParams(names ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, n := range names {
				if !isUUIDString(chi.URLParam(r, n)) {
					writeError(w, http.StatusNotFound, "not_found", "resource not found")
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}
