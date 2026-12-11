// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
)

// cacheOriginResponse renders the provenance of a cached proxy file; nil for
// nil (the file is no longer cached).
func cacheOriginResponse(p *models.ProxyCacheProvenance) *responses.ProxyCacheOriginResponse {
	if p == nil {
		return nil
	}

	out := &responses.ProxyCacheOriginResponse{
		CachedAt:         formatTime(p.CachedAt),
		LastDownloadedAt: formatTimePtr(p.LastDownloadedAt),
	}

	if o := p.Origin; o != nil {
		filledAt := formatTime(o.FilledAt)
		out.FilledAt = &filledAt
		out.ActorType = &o.ActorType
		out.Username = o.Username
		out.TokenID = o.TokenID
		out.ClientIP = o.IP
		out.UserAgent = o.UserAgent
	}

	return out
}
