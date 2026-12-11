// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

// Bounds on the client-supplied strings of an origin, so that a hostile
// User-Agent cannot grow the cache table.
const (
	maxOriginIPLen        = 64
	maxOriginUserAgentLen = 512
)

// downloadRefreshInterval is how stale a cache entry's last_downloaded_at may
// get before a serve from the cache refreshes it: the column answers "is this
// file still used", not "how often", and a write per download would turn every
// cache hit into a database write.
const downloadRefreshInterval = time.Hour

// requestOrigin is the request behind a cache fill, recorded with the cache
// entry the fill creates.
type requestOrigin struct {
	// actorType is models.ProxyActorUser, ProxyActorToken or ProxyActorAnonymous.
	actorType string
	// username is the user, or the owner of the token.
	username string
	// tokenID is the id of the token, for ProxyActorToken.
	tokenID string
	// ip is the client address; userAgent the request's User-Agent.
	ip        string
	userAgent string
}

type originKey struct{}

// WithTrustedProxies sets the proxies whose X-Forwarded-For the client address
// of a cache fill is read from (the server's trusted proxies setting). Without
// it the address of the TCP peer is recorded.
func (s *Service) WithTrustedProxies(t *middleware.TrustedProxies) *Service {
	s.trusted = t

	return s
}

// withRequestOrigin returns r with its origin in the context, for the cache
// fills it causes: the fill runs on a context detached from the request's
// cancellation but keeping its values. A request without a principal did not
// come through the authentication middleware (an internal caller): it carries
// no origin, and the fill is recorded as a system one.
func (s *Service) withRequestOrigin(r *http.Request) *http.Request {
	if _, ok := r.Context().Value(originKey{}).(requestOrigin); ok {
		return r
	}

	p := middleware.PrincipalFromContext(r.Context())
	if p == nil {
		return r
	}

	o := requestOrigin{
		actorType: models.ProxyActorUser,
		username:  p.Username,
		ip:        truncateUTF8(middleware.ClientIP(r, s.trusted), maxOriginIPLen),
		userAgent: truncateUTF8(r.UserAgent(), maxOriginUserAgentLen),
	}

	switch {
	case p.IsAnonymous:
		o.actorType, o.username = models.ProxyActorAnonymous, ""
	case p.IsToken():
		o.actorType, o.tokenID = models.ProxyActorToken, p.TokenID
	}

	return r.WithContext(context.WithValue(r.Context(), originKey{}, o))
}

// truncateUTF8 cuts s to at most n bytes without splitting a character, and
// drops the control characters a client could smuggle into a log or a table.
func truncateUTF8(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}

		return r
	}, s)

	if len(s) <= n {
		return s
	}

	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n]
}

// originFor is the origin to record for a fill happening at now: the one in ctx,
// or a system fill when the context carries none (no request behind it).
func originFor(ctx context.Context, now time.Time) *models.ProxyCacheOrigin {
	o, ok := ctx.Value(originKey{}).(requestOrigin)
	if !ok {
		return &models.ProxyCacheOrigin{FilledAt: now, ActorType: models.ProxyActorSystem}
	}

	return &models.ProxyCacheOrigin{
		FilledAt: now, ActorType: o.actorType, Username: o.username, TokenID: o.tokenID, IP: o.ip, UserAgent: o.userAgent,
	}
}

// noteDownload records that a request was served from the cache entry, at most
// once per downloadRefreshInterval. It is best effort: a failure is logged and
// the download goes on.
func (s *Service) noteDownload(ctx context.Context, entry *models.ProxyCacheEntry) {
	if entry.ID == "" || (entry.LastDownloadedAt != nil && time.Since(*entry.LastDownloadedAt) < downloadRefreshInterval) {
		return
	}

	if err := s.db.TouchProxyCacheDownload(ctx, entry.ID, downloadRefreshInterval); err != nil {
		s.log.Warnw("failed to record proxy cache download", "entry", entry.ID, "error", err)
	}
}
