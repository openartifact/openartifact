// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/repotype"
)

const (
	errUpstreamURLsRaw   = "upstream_urls is only valid for raw proxy repositories"
	errUpstreamURLsBoth  = "upstream_url and upstream_urls cannot be combined"
	errUpstreamURLsCreds = "upstream_urls cannot be combined with upstream credentials: they would be sent to every upstream; " +
		"clear upstream_username and upstream_password"
	errUpstreamURLsEmpty = "upstream_urls cannot be empty for a proxy repository without an upstream_url"
)

// upstreamURLsError says why urls cannot be the upstreams of a repository, or
// returns "". Host names are not resolved here, only when a file is fetched: one
// upstream that is gone for good must not block every later edit of the list.
func upstreamURLsError(repoType, format string, urls []string) string {
	if len(urls) == 0 {
		return ""
	}

	if repoType != repotype.Proxy || format != "raw" {
		return errUpstreamURLsRaw
	}

	if len(urls) > repotype.MaxUpstreamURLs {
		return fmt.Sprintf("upstream_urls holds at most %d entries", repotype.MaxUpstreamURLs)
	}

	seen := make(map[string]bool, len(urls))

	for _, raw := range urls {
		if err := netutil.ValidateOutboundURLLiteral(raw); err != nil {
			return fmt.Sprintf("upstream_urls entry %q is not allowed: %v", raw, err)
		}

		u, err := url.Parse(raw)
		if err != nil || u.User != nil || strings.Trim(u.Path, "/") != "" || strings.ContainsAny(raw, "?#") {
			return fmt.Sprintf("upstream_urls entry %q must be scheme and host only, like https://example.org", raw)
		}

		host := strings.ToLower(u.Host)
		if seen[host] {
			return fmt.Sprintf("upstream_urls lists the host %q twice", u.Host)
		}

		seen[host] = true
	}

	return ""
}

// sortedUpstreamURLs is urls in the order they are stored. The order has no
// meaning, so sending the same list in another one must not count as a change of
// upstream, which clears the cache.
func sortedUpstreamURLs(urls []string) []string {
	return slices.Sorted(slices.Values(urls))
}

// applyUpstreamURLs moves repo between one upstream_url and a list of
// upstream_urls as the request asks, and returns the validation error or "".
// Setting one of them replaces the other.
func applyUpstreamURLs(repo *models.Repository, body *updateRepositoryBody) string {
	hasURL := body.UpstreamURL != nil && *body.UpstreamURL != ""

	if body.UpstreamURLs == nil {
		if hasURL {
			repo.UpstreamURLs = nil
		}

		return ""
	}

	urls := *body.UpstreamURLs
	if msg := upstreamURLsError(repo.RepoType, repo.Format, urls); msg != "" {
		return msg
	}

	if len(urls) == 0 {
		if !hasURL && repo.UpstreamURL == "" {
			return errUpstreamURLsEmpty
		}

		repo.UpstreamURLs = nil

		return ""
	}

	if hasURL {
		return errUpstreamURLsBoth
	}

	repo.UpstreamURLs = sortedUpstreamURLs(urls)
	repo.UpstreamURL = ""
	body.UpstreamURL = nil

	return ""
}

// upstreamURLsWithCreds reports whether repo would send credentials to a list
// of upstreams.
func upstreamURLsWithCreds(repo *models.Repository) bool {
	return len(repo.UpstreamURLs) > 0 && (repo.UpstreamUsername != "" || repo.UpstreamPasswordEnc != "")
}
