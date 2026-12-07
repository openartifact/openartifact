// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/clientsetup"
	"github.com/openartifact/openartifact/internal/publicurl"
	"github.com/openartifact/openartifact/pkg/logger"
)

// ClientSetupAuth says how every client authenticates to a repository, so a
// script need not parse the snippets for it.
type ClientSetupAuth struct {
	// Secret is what the client sends as its credential.
	Secret string `json:"secret"`
	// Username is the user name a client that asks for one is given.
	Username string `json:"username"`
}

// ClientSetupClient is the setup of one client tool: the same snippets the web
// UI and the MCP repository tool render, and where the client keeps its credential.
type ClientSetupClient struct {
	Client    string `json:"client"`
	Configure string `json:"configure"`
	Publish   string `json:"publish,omitempty"`
	// Credentials is absent for a client that needs none.
	Credentials *clientsetup.Credential `json:"credentials,omitempty"`
}

// ClientSetupResponse is the answer of GET /api/v1/repositories/{name}/client-setup.
type ClientSetupResponse struct {
	Repository string              `json:"repository"`
	Format     string              `json:"format"`
	Type       string              `json:"type"`
	BaseURL    string              `json:"base_url"`
	Auth       ClientSetupAuth     `json:"auth"`
	Clients    []ClientSetupClient `json:"clients"`
}

// What every client sends, as the answer describes it.
const (
	clientSetupAuthHow  = "an API token (Settings > Tokens, or POST /api/v1/auth/tokens); a client that asks for a password takes the token"
	clientSetupAuthName = "any non-empty name, for example oa"
)

// ClientSetupHandler serves how to point package clients at a repository.
type ClientSetupHandler struct {
	repoAccess

	baseURL string
}

// NewClientSetupHandler builds the handler. baseURL is BASE_URL as the
// operator's explicit override, "" when unset (the origin then comes from the
// request, see internal/publicurl).
func NewClientSetupHandler(db repoAccessStore, log *logger.Logger, evaluator *auth.Evaluator, baseURL string) *ClientSetupHandler {
	return &ClientSetupHandler{repoAccess: newRepoAccess(db, log, evaluator), baseURL: baseURL}
}

// RegisterAuthed mounts the route on the authenticated API router.
func (h *ClientSetupHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories/{name}/client-setup", h.handleGet)
}

// handleGet renders the client setup of a repository:
//
//	GET /api/v1/repositories/{name}/client-setup[?client=npm]
//
// The caller needs read access to the repository. The answer holds no secret:
// credentials are the literal <USERNAME> and <TOKEN> placeholders in the
// snippets, and each client names the environment variables and files its
// credential belongs in.
func (h *ClientSetupHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.loadRepo(w, r, "client setup")
	if !ok {
		return
	}

	if p := currentPrincipal(r); p != nil && !p.IsAnonymous {
		allowed, err := h.evaluator.Evaluate(r.Context(), *p, repo.Name, "", "read")
		if err != nil || !allowed {
			writeError(w, http.StatusForbidden, "forbidden", "access denied")
			return
		}
	}

	origin := publicurl.Resolve(w, r, h.baseURL)
	snippets := clientsetup.Snippets(repo.Format, origin, repo.Name, repo.RepoType)

	want := r.URL.Query().Get("client")
	clients := make([]ClientSetupClient, 0, len(snippets))

	for _, s := range snippets {
		if want != "" && !strings.EqualFold(s.Client, want) {
			continue
		}

		c := ClientSetupClient{Client: s.Client, Configure: s.Configure, Publish: s.Publish}
		if cred, ok := clientsetup.Credentials(repo.Format, s.Client); ok {
			c.Credentials = &cred
		}

		clients = append(clients, c)
	}

	if len(clients) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no such client for this repository format")
		return
	}

	writeJSON(w, http.StatusOK, ClientSetupResponse{
		Repository: repo.Name,
		Format:     repo.Format,
		Type:       repo.RepoType,
		BaseURL:    clientsetup.RepoBaseURL(repo.Format, origin, repo.Name),
		Auth: ClientSetupAuth{
			Secret:   clientSetupAuthHow,
			Username: clientSetupAuthName,
		},
		Clients: clients,
	})
}
