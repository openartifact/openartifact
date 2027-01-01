// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

const errUpstreamKeyURLDeb = "upstream_key_url is only valid for deb proxy repositories"

var errUpstreamKeyURLShape = errors.New("upstream_key_url must not contain credentials or a fragment")

// servesUpstreamKey reports whether a repository can take upstream_key_url.
func servesUpstreamKey(repoType, format string) bool {
	return repoType == repotype.Proxy && format == "deb"
}

// validateUpstreamKeyURL checks the URL of an upstream's signing key; "" is
// unset. Unlike upstream_url it is fetched as it is, so a query is fine: a
// keyserver lookup has one.
func (h *RepositoriesHandler) validateUpstreamKeyURL(ctx context.Context, raw, proxyMode string) error {
	if raw == "" {
		return nil
	}

	if err := h.checkUpstreamOutbound(ctx, raw, proxyMode); err != nil {
		return fmt.Errorf("upstream_key_url is not allowed: %w", err)
	}

	if u, err := url.Parse(raw); err != nil || u.User != nil || u.Fragment != "" {
		return errUpstreamKeyURLShape
	}

	return nil
}

// applyUpstreamKeyURL sets the key URL of repo from an update request. A
// response was written when it returns false.
func (h *RepositoriesHandler) applyUpstreamKeyURL(
	ctx context.Context, w http.ResponseWriter, repo *models.Repository, raw string,
) bool {
	if raw != "" && !servesUpstreamKey(repo.RepoType, repo.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamKeyURLDeb)
		return false
	}

	if err := h.validateUpstreamKeyURL(ctx, raw, repo.UpstreamProxyMode); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return false
	}

	repo.UpstreamKeyURL = raw

	return true
}
