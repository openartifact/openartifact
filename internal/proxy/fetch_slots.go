// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
)

const (
	// DefaultMaxConcurrentFetches bounds the upstream downloads in flight at
	// once across every repository; one repository may use half of them. Each
	// holds an upstream connection and a spool file of up to maxBody bytes;
	// singleflight only collapses requests for the same key, so a burst of
	// distinct keys (a cold CI cache, a crawler) would otherwise open one
	// connection and one temp file per key.
	DefaultMaxConcurrentFetches = 32

	// staleSlotWait is how long a fetch waits for a slot when an expired copy
	// can be served instead.
	staleSlotWait = 2 * time.Second
)

// fetchSlots bounds how many upstream fetches run at once, in total and for
// each repository, so that one slow upstream cannot take every slot.
type fetchSlots struct {
	total   base.Gate
	perRepo int

	mu    sync.Mutex
	repos map[string]*repoSlots // by repository ID; only those with a user
}

// repoSlots is the share of one repository.
type repoSlots struct {
	gate base.Gate
	// users counts the fetches that hold or wait for a slot.
	users int
}

func newFetchSlots(total, perRepo int) *fetchSlots {
	return &fetchSlots{total: base.NewGate(total), perRepo: perRepo, repos: make(map[string]*repoSlots)}
}

// acquire waits for a slot and returns the function that frees it, or ctx's
// error if that ends first. The share of the repository comes first: a fetch
// that waits for it holds nothing the others could use.
func (f *fetchSlots) acquire(ctx context.Context, repoID string) (func(), error) {
	repo := f.join(repoID)

	if err := repo.gate.Acquire(ctx); err != nil {
		f.leave(repoID, repo)
		return nil, err //nolint:wrapcheck // plain cancellation
	}

	if err := f.total.Acquire(ctx); err != nil {
		repo.gate.Release()
		f.leave(repoID, repo)

		return nil, err //nolint:wrapcheck // plain cancellation
	}

	return func() {
		f.total.Release()
		repo.gate.Release()
		f.leave(repoID, repo)
	}, nil
}

func (f *fetchSlots) join(repoID string) *repoSlots {
	f.mu.Lock()
	defer f.mu.Unlock()

	repo := f.repos[repoID]
	if repo == nil {
		repo = &repoSlots{gate: base.NewGate(f.perRepo)}
		f.repos[repoID] = repo
	}

	repo.users++

	return repo
}

func (f *fetchSlots) leave(repoID string, repo *repoSlots) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if repo.users--; repo.users == 0 {
		delete(f.repos, repoID)
	}
}

// WithMaxConcurrentFetches sets how many upstream downloads of files may run at
// once (DefaultMaxConcurrentFetches by default). One repository may use half of
// them, and metadata has as many slots of its own. It must be called before the
// service serves requests.
func (s *Service) WithMaxConcurrentFetches(n int) *Service {
	s.fileSlots = newFetchSlots(n, n/2)
	s.metaSlots = newFetchSlots(n, n/2)

	return s
}

// staleFallbackKey marks the context of a fetch whose key has an expired copy
// that may be served in place of the upstream's.
type staleFallbackKey struct{}

// withStaleFallback tells acquireFetch whether a usable stale copy exists. It is
// set for every flight, so a nested one does not inherit the answer.
func withStaleFallback(ctx context.Context, usable bool) context.Context {
	return context.WithValue(ctx, staleFallbackKey{}, usable)
}

// acquireFetch takes a slot of the upstream downloads and returns the function
// that frees it, to be called when the body has been spooled and stored.
// Metadata has slots of its own: it is small, and clients wait for it first.
// Only the flight leader of a key gets here (waiters of the same key wait on
// the flight, holding nothing), and callers invoke it right before the network
// request and after any nested resolve, so no holder ever waits for another
// slot.
//
// A wait that ends with the context (the flight's fetchTimeout), or after
// staleSlotWait when a stale copy can stand in, is reported like any other
// transport failure of the upstream, errUpstreamDown: the upstream could not be
// served in time, a stale copy may stand in, and the client gets the 502 it
// gets for an unreachable upstream rather than a silent empty answer.
func (s *Service) acquireFetch(ctx context.Context, repo *models.Repository, key string, metadata bool) (func(), error) {
	slots := s.fileSlots
	if metadata {
		slots = s.metaSlots
	}

	if usable, _ := ctx.Value(staleFallbackKey{}).(bool); usable {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, staleSlotWait)
		defer cancel()
	}

	release, err := slots.acquire(ctx, repo.ID)
	if err != nil {
		s.log.Warnw("proxy upstream fetch queue wait ended", "repo", repo.Name, "path", key, "error", err)
		return nil, errUpstreamDown
	}

	return release, nil
}
