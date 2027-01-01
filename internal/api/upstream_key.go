// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/pkg/logger"
)

// UpstreamKeyChecker checks the signing key of a deb proxy repository's
// upstream. It is satisfied by *proxy.Service.
type UpstreamKeyChecker interface {
	CheckUpstreamKey(ctx context.Context, repo *models.Repository) (proxy.UpstreamKeyCheck, error)
}

// UpstreamKeyHandler reports whether the signing key a deb proxy repository
// hands its clients is good.
type UpstreamKeyHandler struct {
	repoAccess

	checker UpstreamKeyChecker
}

// NewUpstreamKeyHandler creates an UpstreamKeyHandler.
func NewUpstreamKeyHandler(
	db repoAccessStore, log *logger.Logger, evaluator *auth.Evaluator, checker UpstreamKeyChecker,
) *UpstreamKeyHandler {
	return &UpstreamKeyHandler{repoAccess: newRepoAccess(db, log, evaluator), checker: checker}
}

// RegisterAuthed registers the route on an authenticated router.
func (h *UpstreamKeyHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories/{name}/upstream-key", h.handleCheck)
}

// handleCheck answers GET /api/v1/repositories/{name}/upstream-key. A bad key is
// a 200 that says so: the request to check it worked. The route needs read on
// the repository (middleware.isRepoAvailabilityRoute), as public.key does.
func (h *UpstreamKeyHandler) handleCheck(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.loadRepo(w, r, "check upstream key")
	if !ok {
		return
	}

	if p := currentPrincipal(r); p != nil && !p.IsAnonymous {
		if allowed, err := h.evaluator.Evaluate(r.Context(), *p, repo.Name, "", "read"); err != nil || !allowed {
			writeError(w, http.StatusForbidden, "forbidden", "access denied")
			return
		}
	}

	if !servesUpstreamKey(repo.RepoType, repo.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", "only deb proxy repositories have an upstream signing key")
		return
	}

	if repo.Blocked {
		writeError(w, http.StatusForbidden, "forbidden", "repository is blocked")
		return
	}

	check, err := h.checker.CheckUpstreamKey(r.Context(), repo)
	if err != nil {
		h.log.Errorw("check upstream key", "repo", repo.Name, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to check the signing key")

		return
	}

	writeJSON(w, http.StatusOK, upstreamKeyResponse(check))
}

func upstreamKeyResponse(check proxy.UpstreamKeyCheck) responses.UpstreamKeyResponse {
	resp := responses.UpstreamKeyResponse{
		Status: string(check.Status),
		Keys:   make([]responses.UpstreamKeyInfo, 0, len(check.Keys)),
		Suites: make([]responses.UpstreamKeySuite, 0, len(check.Suites)),
	}

	for _, k := range check.Keys {
		info := responses.UpstreamKeyInfo{Fingerprint: k.Fingerprint, UserID: k.UserID, Status: string(k.Status)}
		if !k.ExpiresAt.IsZero() {
			info.ExpiresAt = formatTime(k.ExpiresAt.UTC())
		}

		resp.Keys = append(resp.Keys, info)
	}

	for _, s := range check.Suites {
		resp.Suites = append(resp.Suites, responses.UpstreamKeySuite{Suite: s.Suite, Status: string(s.Status)})
	}

	return resp
}
