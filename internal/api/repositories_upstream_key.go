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
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

const errUpstreamKeyURLsDeb = "upstream_key_urls is only valid for deb proxy repositories"

var (
	errUpstreamKeyURLShape = errors.New("must not contain credentials or a fragment")
	errUpstreamKeyURLTwice = errors.New("is listed twice")
	errUpstreamKeyURLCount = errors.New("upstream_key_urls holds too many entries")
)

// servesUpstreamKey reports whether a repository can take upstream_key_urls.
func servesUpstreamKey(repoType, format string) bool {
	return repoType == repotype.Proxy && format == "deb"
}

// validateUpstreamKeyURLs checks the URLs of an upstream's signing keys. Unlike
// upstream_url they are fetched as they are, so a query is fine: a keyserver
// lookup has one.
func (h *RepositoriesHandler) validateUpstreamKeyURLs(ctx context.Context, urls []string, proxyMode string) error {
	if len(urls) > repotype.MaxUpstreamKeyURLs {
		return fmt.Errorf("%w: at most %d", errUpstreamKeyURLCount, repotype.MaxUpstreamKeyURLs)
	}

	for i, raw := range urls {
		if slices.Contains(urls[:i], raw) {
			return fmt.Errorf("upstream_key_urls[%d] %w", i, errUpstreamKeyURLTwice)
		}

		// The shape first: an entry with credentials must not be echoed.
		if u, err := url.Parse(raw); err != nil || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("upstream_key_urls[%d] %w", i, errUpstreamKeyURLShape)
		}

		if err := h.checkUpstreamOutbound(ctx, raw, proxyMode); err != nil {
			return fmt.Errorf("upstream_key_urls entry %q is not allowed: %w", raw, err)
		}
	}

	return nil
}

// applyUpstreamKeyURLs sets the key URLs of repo from an update request. A
// response was written when it returns false.
func (h *RepositoriesHandler) applyUpstreamKeyURLs(
	ctx context.Context, w http.ResponseWriter, repo *models.Repository, urls []string,
) bool {
	if len(urls) > 0 && !servesUpstreamKey(repo.RepoType, repo.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamKeyURLsDeb)
		return false
	}

	if err := h.validateUpstreamKeyURLs(ctx, urls, repo.UpstreamProxyMode); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return false
	}

	repo.UpstreamKeyURLs = urls

	return true
}
