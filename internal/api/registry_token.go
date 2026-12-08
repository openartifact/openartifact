// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/httpx"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/ocipath"
)

// RegistryTokenHandler is the token service of the registry: the realm of its
// Bearer challenge (Docker Registry v2 token authentication). docker, podman
// and the other registry clients fetch a token here and send it to /v2/.
type RegistryTokenHandler struct {
	tokens *auth.RegistryTokens
}

// NewRegistryTokenHandler returns the token service signing with tokens.
func NewRegistryTokenHandler(tokens *auth.RegistryTokens) *RegistryTokenHandler {
	return &RegistryTokenHandler{tokens: tokens}
}

// Register mounts GET /v2/token on the authenticated router, where RBAC has
// already resolved the credentials of the request and lets every caller through.
func (h *RegistryTokenHandler) Register(r chi.Router) {
	r.Get(middleware.RegistryTokenPath, h.handleToken)
}

type registryTokenResponse struct {
	Token       string `json:"token"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	IssuedAt    string `json:"issued_at"`
}

// handleToken issues a token for the identity the request authenticated as: an
// anonymous one when it sent no credentials, the holder of an access or deploy
// token for Basic credentials (any username, the token as password) or a Bearer
// token. Credentials that do not authenticate are refused, so that `docker
// login` fails on a wrong secret. The `scope` parameters are not evaluated: the
// token carries an identity and no permissions, which every request to /v2/
// checks again.
func (h *RegistryTokenHandler) handleToken(w http.ResponseWriter, r *http.Request) {
	if service := r.URL.Query().Get("service"); service != "" && service != auth.RegistryService {
		ocipath.WriteError(w, http.StatusBadRequest, "UNSUPPORTED", "unknown service")

		return
	}

	kind, digest := auth.RegistryKindAnonymous, ""

	if r.Header.Get("Authorization") != "" {
		p := currentPrincipal(r)

		switch {
		case p == nil || p.IsAnonymous:
			ocipath.WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "incorrect username or password")

			return
		case p.IsLegacy:
			kind = auth.RegistryKindLegacy
		default:
			kind, digest = auth.RegistryKindToken, p.TokenDigest
		}
	}

	now := time.Now()
	token, expires := h.tokens.Issue(kind, digest, now)

	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, registryTokenResponse{
		Token:       token,
		AccessToken: token,
		ExpiresIn:   int(expires.Sub(now).Seconds()),
		IssuedAt:    now.UTC().Format(time.RFC3339),
	})
}
