// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// The local store retains all bytes even if this bounded notification queue is
// full. Flush enumerates the local store, so an overflow cannot lose a retry.
const githubPublicationQueueSize = 1024

type githubCachePublisher struct {
	store      *GitHubActionsBlobStore
	mu         sync.Mutex
	pending    map[string]struct{}
	closing    bool
	wake       chan struct{}
	stop       chan struct{}
	done       chan struct{}
	uploadGate chan struct{}
	startOnce  sync.Once
	stopOnce   sync.Once
	cancel     context.CancelFunc
}

func newGitHubCachePublisher(store *GitHubActionsBlobStore) *githubCachePublisher {
	return &githubCachePublisher{
		store: store, pending: make(map[string]struct{}),
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
		done: make(chan struct{}), uploadGate: make(chan struct{}, 1),
	}
}

func (p *githubCachePublisher) enqueue(id string) {
	p.mu.Lock()
	if p.closing || len(p.pending) >= githubPublicationQueueSize {
		p.mu.Unlock()
		slog.Warn("GitHub cache notification deferred until flush; local blob retained")
		return
	}
	p.pending[id] = struct{}{}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *githubCachePublisher) remove(id string) {
	p.mu.Lock()
	delete(p.pending, id)
	p.mu.Unlock()
}

func (p *githubCachePublisher) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]string, 0, len(p.pending))
	for id := range p.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// StartPublisher starts at most one bounded worker. The caller must pair it
// with ClosePublisher after clients and metadata workers have stopped.
func (s *GitHubActionsBlobStore) StartPublisher() {
	if s.publisher == nil {
		return
	}
	p := s.publisher
	p.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		p.cancel = cancel
		go p.run(ctx)
	})
}

func (p *githubCachePublisher) run(ctx context.Context) {
	defer close(p.done)
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-timer.C:
		}
		for _, id := range p.snapshot() {
			select {
			case <-p.stop:
				return
			case <-ctx.Done():
				return
			default:
			}
			attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err := p.store.Publish(attemptCtx, id)
			cancel()
			if err != nil {
				slog.WarnContext(ctx, "GitHub cache publication deferred; local blob retained", "error", err)
			}
		}
	}
}

// Flush retries every local blob, including queue overflows and leftovers from
// a prior process. It reports incomplete publication rather than dropping it.
func (s *GitHubActionsBlobStore) Flush(ctx context.Context) error {
	if !s.publish {
		return nil
	}
	var token string
	var firstError error
	failures := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids, next, err := s.local.List(ctx, token, 1000)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.Publish(ctx, id); err != nil {
				if firstError == nil {
					firstError = err
				}
				failures++
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if next == "" {
			break
		}
		token = next
	}
	if failures > 0 {
		return fmt.Errorf("github-actions: %d local blobs remain unpublished: %w", failures, firstError)
	}
	return nil
}

// ClosePublisher stops the worker between uploads, then retries remaining
// local content within the caller's deadline. It is safe without StartPublisher.
func (s *GitHubActionsBlobStore) ClosePublisher(ctx context.Context) error {
	if s.publisher == nil {
		return nil
	}
	s.StartPublisher()
	p := s.publisher
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.stopOnce.Do(func() { close(p.stop) })
	select {
	case <-p.done:
		defer p.cancel()
		return s.Flush(ctx)
	case <-ctx.Done():
		p.cancel()
		<-p.done
		return ctx.Err()
	}
}
