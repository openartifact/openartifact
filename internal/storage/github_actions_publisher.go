// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// A failing blob gets a bounded number of publication attempts per job.
const githubPublicationAttempts = 3

type githubPublication struct {
	attempts  int
	err       error
	done      bool
	permanent bool
}

type githubCachePublisher struct {
	store      *GitHubActionsBlobStore
	mu         sync.Mutex
	entries    map[string]githubPublication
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
		store: store, entries: make(map[string]githubPublication),
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
		done: make(chan struct{}), uploadGate: make(chan struct{}, 1),
	}
}

func (p *githubCachePublisher) enqueue(id string) {
	p.mu.Lock()
	if state := p.entries[id]; p.closing || state.done || state.permanent {
		p.mu.Unlock()
		return
	}
	if _, exists := p.entries[id]; !exists {
		p.entries[id] = githubPublication{}
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *githubCachePublisher) remove(id string) {
	p.mu.Lock()
	delete(p.entries, id)
	p.mu.Unlock()
}

func (p *githubCachePublisher) markKnown(id string) {
	p.mu.Lock()
	p.entries[id] = githubPublication{done: true}
	p.mu.Unlock()
}

func (p *githubCachePublisher) record(id string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, exists := p.entries[id]
	if !exists {
		return // A concurrent local delete retired this publication.
	}
	state.attempts++
	state.err, state.done = err, err == nil
	state.permanent = errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrGitHubCacheSize)
	p.entries[id] = state
}

func (p *githubCachePublisher) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for id, state := range p.entries {
		if !state.done && !state.permanent && state.attempts < githubPublicationAttempts {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (p *githubCachePublisher) publicationError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var failures githubPublicationErrors
	for _, state := range p.entries {
		if !state.done {
			err := state.err
			if err == nil {
				err = ErrGitHubCacheTransfer
			}
			failures.record(err)
		}
	}
	return failures.err()
}

// StartPublisher starts at most one bounded worker when publishMode is immediate.
// In either mode, callers must invoke ClosePublisher after clients and metadata
// workers have stopped to flush pending publication.
func (s *GitHubActionsBlobStore) StartPublisher() {
	if s.publisher == nil || !s.immediate {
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

// Flush attempts pending publication once and reports every remaining failure.
// Existing local blobs are seeded into the same queue at construction time.
func (s *GitHubActionsBlobStore) Flush(ctx context.Context) error {
	if s.publisher == nil {
		return nil
	}
	for _, id := range s.publisher.snapshot() {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = s.Publish(ctx, id)
	}
	return s.publisher.publicationError()
}

type githubPublicationErrors struct {
	count int
	first error
}

func (e *githubPublicationErrors) record(err error) {
	if err != nil {
		e.count++
		if e.first == nil {
			e.first = err
		}
	}
}

func (e *githubPublicationErrors) err() error {
	if e.count > 0 {
		return fmt.Errorf("github-actions: %d local blobs remain unpublished: %w", e.count, e.first)
	}
	return nil
}

// ClosePublisher stops the worker between uploads, then retries remaining
// local content within the caller's deadline. It is safe without StartPublisher.
func (s *GitHubActionsBlobStore) ClosePublisher(ctx context.Context) error {
	if s.publisher == nil {
		return nil
	}
	p := s.publisher
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.stopOnce.Do(func() { close(p.stop) })
	p.startOnce.Do(func() { close(p.done) })
	select {
	case <-p.done:
		if p.cancel != nil {
			defer p.cancel()
		}
		return s.Flush(ctx)
	case <-ctx.Done():
		if p.cancel != nil {
			p.cancel()
		}
		<-p.done
		return ctx.Err()
	}
}
