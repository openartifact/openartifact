// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// refreshInterval is how long a document fetched from the upstream is trusted to
// be complete: refreshDoc does not fetch it again before, so requests for files
// that do not exist cost at most one upstream request per document and interval.
const refreshInterval = time.Minute

// maxRefreshMemo is the number of failed refreshes remembered before the ones
// that no longer matter are dropped.
const maxRefreshMemo = 1024

// refreshLookupTimeout bounds the database work after a failed refresh.
const refreshLookupTimeout = 10 * time.Second

// refreshDoc fetches d before its TTL ends, for a request that names a file the
// cached copy seen does not list. It reports whether another copy is cached now,
// which the caller reads like any other; when it is not, seen is the answer.
//
// newest is when the proxy last served a document that can name files d does not
// list (zero if there is none). A copy older than that is fetched again whatever
// its age, any other only once refreshInterval has passed since it was fetched or
// since a refresh failed. A failed refresh leaves seen cached; one answered 404
// leaves it until it expires, never to be served stale.
func (s *Service) refreshDoc(ctx context.Context, repo *models.Repository, d metaDoc, seen *resolution, newest time.Time) bool {
	// A copy fetched for this request is current, and one served stale means
	// that the upstream was asked just now and is down.
	if !seen.fromCache || seen.stale {
		return false
	}

	flight := flightKey(repo, d.key)

	res, err := s.flights.do(ctx, flight, func() (*resolution, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()

		current, _, err := s.lookup(fctx, repo, d.key)
		if err != nil {
			return nil, err
		}

		// Fetched by another request in the meantime. The new expiry can be the
		// earlier one, when the repository's TTL was shortened.
		if current != nil && !current.ExpiresAt.Equal(seen.entry.ExpiresAt) {
			return &resolution{entry: current, fromCache: true}, nil
		}

		last := fetchedAt(repo, seen.entry)
		if failed := s.refreshes.failedAt(flight); failed.After(last) {
			last = failed
		}

		if time.Since(last) < refreshInterval && !newest.After(last) {
			return seen, nil
		}

		entry, err := s.fetchDoc(repo, keepingCached(d))(fctx)
		if err != nil {
			s.refreshes.fail(flight)
			s.log.Warnw("proxy could not refresh a cached document that does not list a requested file",
				"repo", repo.Name, "path", d.key, "error", err)

			return s.unrefreshed(ctx, repo, d, seen.entry, err)
		}

		return &resolution{entry: entry}, nil
	})

	// The same bytes list the same files.
	return err == nil && res != nil && res.entry.BlobKey != seen.entry.BlobKey
}

// keepingCached is d fetched without giving up its cached copy when the
// upstream answers 404.
func keepingCached(d metaDoc) metaDoc {
	opts := d.opts
	d.opts = func(fctx context.Context, target string) fetchOpts {
		var o fetchOpts
		if opts != nil {
			o = opts(fctx, target)
		}

		o.keepCached = true

		return o
	}

	return d
}

// unrefreshed is the outcome of a refresh of d, cached as seen, that failed
// with ferr. Requests for d itself wait for the same flight when the cached copy
// expired meanwhile: they get the copy resolveEntry would answer with.
func (s *Service) unrefreshed(
	ctx context.Context, repo *models.Repository, d metaDoc, seen *models.ProxyCacheEntry, ferr error,
) (*resolution, error) {
	// Its own deadline: the one of the fetch may be what failed it.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshLookupTimeout)
	defer cancel()

	if errors.Is(ferr, errNotFound) {
		if err := s.db.MarkProxyCacheEntryGone(lctx, repo.ID, d.key, seen.BlobKey, seen.ExpiresAt); err != nil {
			s.log.Errorw("failed to mark a proxy cache entry removed upstream", "repo", repo.Name, "path", d.key, "error", err)
		}
	}

	fresh, stale, err := s.lookup(lctx, repo, d.key)

	switch {
	case err != nil:
		return nil, err
	case fresh != nil:
		return &resolution{entry: fresh, fromCache: true}, nil
	case errors.Is(ferr, errUpstreamDown) && s.staleUsable(repo, stale):
		return &resolution{entry: stale, fromCache: true, stale: true}, nil
	default:
		return nil, fmt.Errorf("refresh %s: %w", d.what, ferr)
	}
}

// fetchedAt is when the document of entry was fetched, from its expiry: the row's
// updated_at moves with every recorded download too. When the repository's TTL
// was shortened since, the time is unknown, and the zero time stands for it.
func fetchedAt(repo *models.Repository, entry *models.ProxyCacheEntry) time.Time {
	at := entry.ExpiresAt.Add(-time.Duration(repo.CacheTTLSeconds) * time.Second)
	if at.After(time.Now()) {
		return time.Time{}
	}

	return at
}

// refreshMemo remembers when the refresh of a document (or another upstream
// fetch) failed last. A refresh that succeeds needs no memo: it moves the expiry
// of the cache entry.
type refreshMemo struct {
	mu     sync.Mutex
	failed map[string]time.Time
	// swept is when the old entries were dropped last: at most once per
	// refreshInterval, as a sweep reads them all under mu.
	swept time.Time
	// limit caps the entries, dropping any one for a new one; 0 caps nothing.
	limit int
}

func (m *refreshMemo) failedAt(key string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.failed[key]
}

func (m *refreshMemo) fail(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.failed == nil {
		m.failed = make(map[string]time.Time)
	}

	if len(m.failed) >= maxRefreshMemo && time.Since(m.swept) >= refreshInterval {
		m.swept = time.Now()
		maps.DeleteFunc(m.failed, func(_ string, at time.Time) bool { return time.Since(at) >= refreshInterval })
	}

	if _, known := m.failed[key]; !known && m.limit > 0 && len(m.failed) >= m.limit {
		for old := range m.failed {
			delete(m.failed, old)
			break
		}
	}

	m.failed[key] = time.Now()
}
