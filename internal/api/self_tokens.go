// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

// SelfTokensStore is the part of the database SelfTokensHandler needs.
type SelfTokensStore interface {
	issueTokenStore
	GetTokenByID(ctx context.Context, tokenID string) (*models.Token, error)
	ListTokensByUser(ctx context.Context, userID string) ([]*models.Token, error)
	RevokeToken(ctx context.Context, tokenID string) error
}

type SelfTokensHandler struct {
	db        SelfTokensStore
	log       *logger.Logger
	evaluator *auth.Evaluator
}

func NewSelfTokensHandler(db SelfTokensStore, log *logger.Logger, evaluator *auth.Evaluator) *SelfTokensHandler {
	return &SelfTokensHandler{db: db, log: log, evaluator: evaluator}
}

func (h *SelfTokensHandler) Register(r chi.Router) {
	r.Get("/api/v1/auth/tokens", h.handleList)
	r.Post("/api/v1/auth/tokens", h.handleCreate)
	r.Delete("/api/v1/auth/tokens/self", h.handleRevokeSelf)
	r.Delete("/api/v1/auth/tokens/{id}", h.handleRevoke)
}

// handleRevokeSelf revokes the API token that authenticated the request, and
// nothing else: the route names no token, so a token can end its own life (a
// CI job that is done, a token that leaked into a log) but never reach another
// one. Revoking any other token needs a login session (handleRevoke).
func (h *SelfTokensHandler) handleRevokeSelf(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)
	if p == nil || p.IsAnonymous || p.UserID == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	if !p.IsToken() || p.TokenID == "" {
		writeError(
			w,
			http.StatusBadRequest,
			"bad_request",
			"this request is not authenticated with an API token; revoke a token by id with DELETE /api/v1/auth/tokens/{id}",
		)
		return
	}

	ctx := r.Context()

	token, err := h.db.GetTokenByID(ctx, p.TokenID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	// The token authenticated this request, so it exists and is its owner's.
	if token == nil || token.UserID != *p.UserID {
		writeError(w, http.StatusNotFound, "not_found", "token not found")
		return
	}

	if err := h.db.RevokeToken(ctx, token.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	auditAdmin(r, audit.ActionAuthTokenRevoked, "token", token.ID,
		"token "+token.Name+" ("+token.Kind+") of "+p.Username+" revoked itself")

	writeNoContent(w)
}

func (h *SelfTokensHandler) handleList(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)
	if p == nil || p.IsAnonymous || p.UserID == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	tokens, err := h.db.ListTokensByUser(r.Context(), *p.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	now := time.Now()
	data := make([]any, 0, len(tokens))

	for _, t := range tokens {
		if t.RevokedAt == nil && !expiredOIDCExchangeToken(t, now) {
			data = append(data, tokenToResponse(t))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (h *SelfTokensHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)
	if p == nil || p.IsAnonymous || p.UserID == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	issueToken(w, r, h.db, h.log, h.evaluator, *p.UserID, p.Username)
}

func (h *SelfTokensHandler) handleRevoke(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)
	if p == nil || p.IsAnonymous || p.UserID == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	if p.IsToken() {
		writeError(w, http.StatusForbidden, "forbidden", "API tokens cannot revoke tokens")
		return
	}

	tokenID := urlparams.Vars(r)["id"]
	if !requireUUID(w, tokenID, "token") {
		return
	}

	ctx := r.Context()

	token, err := h.db.GetTokenByID(ctx, tokenID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	if token == nil {
		writeError(w, http.StatusNotFound, "not_found", "token not found")
		return
	}

	if token.UserID != *p.UserID {
		writeError(w, http.StatusForbidden, "forbidden", "token does not belong to current user")
		return
	}

	if err := h.db.RevokeToken(ctx, tokenID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	auditToken(r, audit.ActionAuthTokenRevoked, token, p.Username, "revoked")

	writeNoContent(w)
}
