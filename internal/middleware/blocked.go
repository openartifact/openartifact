// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/httpx"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/pkg/logger"
)

// A blocked repository refuses every request for its content, reads and writes,
// whatever its type. RBACMiddleware applies that here, after authorization (a
// caller without access learns nothing about the repository), to the client
// protocol routes and to the web API routes that move content. The management
// API (settings, listings, deletes) keeps working, so the repository can be
// inspected, cleaned up and unblocked. Content served outside this middleware
// (signed downloads, federation, copy and promotion targets) checks
// models.Repository.Blocked where it resolves the repository.

const blockedMessage = "repository is blocked"

// serveUnlessBlocked passes r to next, unless it asks for the content of the
// blocked repository repoName, which it refuses itself.
func serveUnlessBlocked(
	next http.Handler,
	w http.ResponseWriter,
	r *http.Request,
	db RBACMiddlewareStore,
	log *logger.Logger,
	repoName string,
) {
	if repoName == "" || !isContentRequest(r) {
		next.ServeHTTP(w, r)
		return
	}

	repo, err := db.GetRepositoryByName(r.Context(), repoName)
	if err != nil {
		writeAuthUnavailable(w, r, log, "blocked repository lookup error", err)

		return
	}

	if repo == nil || !repo.Blocked {
		next.ServeHTTP(w, r)
		return
	}

	switch {
	case strings.HasPrefix(r.URL.Path, "/v2/"):
		ocipath.WriteError(w, http.StatusForbidden, "DENIED", blockedMessage)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "message": blockedMessage})
	default:
		http.Error(w, blockedMessage, http.StatusForbidden)
	}
}

// isContentRequest reports whether r reads or writes artifact content: any
// client protocol route, or a web API upload, download or delta route.
func isContentRequest(r *http.Request) bool {
	p := r.URL.Path
	if strings.HasPrefix(p, "/repos/") || strings.HasPrefix(p, "/v2/") {
		return true
	}

	rest, ok := strings.CutPrefix(p, "/api/v1/repositories/")
	if !ok {
		return false
	}

	_, sub, _ := strings.Cut(rest, "/")
	first, tail, _ := strings.Cut(sub, "/")

	switch first {
	case "uploads", "debs", "apks", "comps":
		// Deleting stays possible, to clean the repository up.
		return r.Method != http.MethodDelete
	case "packages":
		if tail == "" {
			return r.Method == http.MethodPost
		}

		_, action, _ := strings.Cut(tail, "/")

		return action == "download" || action == "delta"
	}

	return false
}
