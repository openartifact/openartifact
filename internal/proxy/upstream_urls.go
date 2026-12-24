// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"net/url"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
)

// upstreamFor returns the upstream base URL that serves key and the path to ask
// it for. A repository with a list of upstreams takes both from the key, whose
// first segment is the upstream's host; it returns false when no upstream has it.
func upstreamFor(repo *models.Repository, key string) (string, string, bool) {
	if len(repo.UpstreamURLs) == 0 {
		return repo.UpstreamURL, key, true
	}

	host, path, found := strings.Cut(key, "/")
	if !found {
		return "", "", false
	}

	for _, raw := range repo.UpstreamURLs {
		if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Host, host) {
			return raw, path, true
		}
	}

	return "", "", false
}
