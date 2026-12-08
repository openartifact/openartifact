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

// A failing blob gets a bounded number of failed publication attempts per job:
// the first one when it is queued, the others on the worker's retry interval.
const githubPublicationAttempts = 3

// githubPublicationDeferrals bounds how often a blob whose entry another upload
// has reserved is tried again. Such a try costs no failed attempt: the
// reservation may be an interrupted upload of an earlier job, which GitHub
// frees on its own schedule. At the retry interval this is about ten minutes.
const githubPublicationDeferrals = 20

// githubDefaultFlushTimeout is the window ClosePublisher has to upload what is
// pending when the flushTimeout option is not set.
const githubDefaultFlushTimeout = 2 * time.Minute

// githubFlushGrace is how long an upload that started inside the flush window
// may run past its end. Cutting one off would leave its reservation
// unfinished, and the next job's attempt to publish that key would conflict
// until GitHub drops the reservation.
const githubFlushGrace = 30 * time.Second

// githubPublicationSample is how many digests an incomplete flush names.
const githubPublicationSample = 10

// githubPublicationRetryInterval spaces the retries of failed entries.
const githubPublicationRetryInterval = 30 * time.Second

// githubFlushPause is the wait between the passes of a flush that still has
// entries to retry: failed ones, or ones another upload holds.
const githubFlushPause = 30 * time.Second

// githubPublishConcurrency is how many uploads run at once. The write pace
// still bounds the request rate; this only hides the latency of one upload.
const githubPublishConcurrency = 4

// githubPublicationAttemptTimeout bounds one upload by the background worker.
const githubPublicationAttemptTimeout = 2 * time.Minute

// errGitHubPublicationTimeout is the cause of an upload that ran out of time. It
// counts as a failed attempt, unlike a cancellation by the caller.
var errGitHubPublicationTimeout = errors.New("github-actions: publication attempt timed out")

type githubPublication struct {
	attempts int
	// deferrals counts the tries that found the entry reserved by another upload.
	deferrals int
	err       error
	done      bool
	permanent bool
}

type githubCachePublisher struct {
	store   *GitHubActionsBlobStore
	mu      sync.Mutex
	entries map[string]githubPublication
	closing bool
	// pending is the number of entries that are not done; guarded by mu.
	pending    int
	wake       chan struct{}
	stop       chan struct{}
	done       chan struct{}
	uploadGate chan struct{}
	startOnce  sync.Once
	stopOnce   sync.Once
	cancel     context.CancelFunc
	// tick paces the retries of failed entries; nil means a ticker of
	// githubPublicationRetryInterval started by run.
	tick <-chan time.Time
	// flushPause overrides githubFlushPause when positive.
	flushPause time.Duration
}

func newGitHubCachePublisher(store *GitHubActionsBlobStore) *githubCachePublisher {
	return &githubCachePublisher{
		store: store, entries: make(map[string]githubPublication),
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
		done: make(chan struct{}), uploadGate: make(chan struct{}, githubPublishConcurrency),
	}
}

func (p *githubCachePublisher) enqueue(id string) {
	p.mu.Lock()
	if state := p.entries[id]; p.closing || state.done || state.permanent {
		p.mu.Unlock()
		return
	}
	if _, exists := p.entries[id]; !exists {
		p.setLocked(id, githubPublication{})
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *githubCachePublisher) remove(id string) {
	p.mu.Lock()
	if state, exists := p.entries[id]; exists {
		if !state.done {
			p.pending--
		}
		delete(p.entries, id)
		p.exportPendingLocked()
	}
	p.mu.Unlock()
}

func (p *githubCachePublisher) markKnown(id string) {
	p.mu.Lock()
	p.setLocked(id, githubPublication{done: true})
	p.mu.Unlock()
}

// setLocked stores an entry and keeps the pending count in step.
func (p *githubCachePublisher) setLocked(id string, state githubPublication) {
	if old, exists := p.entries[id]; exists && !old.done {
		p.pending--
	}
	if !state.done {
		p.pending++
	}
	p.entries[id] = state
	p.exportPendingLocked()
}

func (p *githubCachePublisher) exportPending() {
	p.mu.Lock()
	p.exportPendingLocked()
	p.mu.Unlock()
}

func (p *githubCachePublisher) exportPendingLocked() {
	p.store.metrics.PublicationsPending.Set(float64(p.pending))
}

func (p *githubCachePublisher) record(id string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, exists := p.entries[id]
	if !exists {
		return // A concurrent local delete retired this publication.
	}
	if errors.Is(err, ErrGitHubCacheReserved) {
		state.deferrals++
		p.store.metrics.Publications.WithLabelValues("deferred").Inc()
	} else {
		state.attempts++
		result := "success"
		if err != nil {
			result = "failure"
		}
		p.store.metrics.Publications.WithLabelValues(result).Inc()
	}
	state.err, state.done = err, err == nil
	state.permanent = errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrGitHubCacheSize)
	p.setLocked(id, state)
}

// snapshot lists the entries still eligible for publication: never attempted,
// or failed with attempts left, or waiting for another upload's reservation.
func (p *githubCachePublisher) snapshot() []string { return p.eligible(false) }

// fresh lists the eligible entries that were never attempted. A woken worker
// publishes only these, so a burst of writes during an outage does not use up
// the attempts of an entry that already failed.
func (p *githubCachePublisher) fresh() []string { return p.eligible(true) }

func (p *githubCachePublisher) eligible(freshOnly bool) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for id, state := range p.entries {
		if state.done || state.permanent || state.attempts >= githubPublicationAttempts ||
			state.deferrals >= githubPublicationDeferrals {
			continue
		}
		if freshOnly && (state.attempts > 0 || state.deferrals > 0) {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// reserved lists the entries whose last attempt found them held by another
// upload and that have deferrals left.
func (p *githubCachePublisher) reserved() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for id, state := range p.entries {
		if !state.done && !state.permanent && state.deferrals < githubPublicationDeferrals &&
			errors.Is(state.err, ErrGitHubCacheReserved) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// incomplete describes the entries that are not published: how many never got
// an attempt, how many failed and how many wait for another upload's
// reservation, plus a sample of their digests. cause says why the flush
// stopped; without one, the first recorded failure stands for all.
func (p *githubCachePublisher) incomplete(cause error) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var untried, failed, reserved int
	var ids []string
	for id, state := range p.entries {
		if state.done {
			continue
		}
		switch {
		case state.attempts > 0 || state.permanent:
			failed++
		case state.deferrals > 0:
			reserved++
		default:
			untried++
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	sort.Strings(ids)
	if cause == nil {
		for _, id := range ids {
			if cause = p.entries[id].err; cause != nil {
				break
			}
		}
		if cause == nil {
			cause = ErrGitHubCacheTransfer
		}
	}
	err := fmt.Errorf("github-actions: %d local blobs remain unpublished (%d not attempted, %d failed, %d reserved by another upload): %w",
		len(ids), untried, failed, reserved, cause)
	return ids[:min(len(ids), githubPublicationSample)], err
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

// run publishes new entries as soon as they are queued and retries failed ones
// on every tick of the retry interval.
func (p *githubCachePublisher) run(ctx context.Context) {
	defer close(p.done)
	ticks := p.tick
	if ticks == nil {
		timer := time.NewTicker(githubPublicationRetryInterval)
		defer timer.Stop()
		ticks = timer.C
	}
	for {
		var ids []string
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		case <-p.wake:
			ids = p.fresh()
		case <-ticks:
			ids = p.snapshot()
		}
		publishConcurrently(ctx, ids, func(id string) {
			select {
			case <-p.stop:
				return
			case <-ctx.Done():
				return
			default:
			}
			attemptCtx, cancel := context.WithTimeoutCause(ctx, githubPublicationAttemptTimeout, errGitHubPublicationTimeout)
			err := p.store.Publish(attemptCtx, id)
			cancel()
			if err != nil {
				slog.WarnContext(ctx, "GitHub cache publication deferred; local blob retained", "error", err)
			}
		})
	}
}

// publishConcurrently runs publish for every id, at most githubPublishConcurrency
// at a time, and returns when they are done. No new one starts once ctx ends.
func publishConcurrently(ctx context.Context, ids []string, publish func(id string)) {
	slots := make(chan struct{}, githubPublishConcurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, id := range ids {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			publish(id)
		})
	}
}

// Flush attempts pending publication and reports every remaining failure.
// Existing local blobs are seeded into the same queue at construction time.
// Entries another upload holds are tried again after a pause until ctx ends.
// When ctx ends first, the error says how many blobs were left. The context
// decides which uploads start; one already running may finish within
// githubFlushGrace of the deadline.
func (s *GitHubActionsBlobStore) Flush(ctx context.Context) error {
	if s.publisher == nil {
		return nil
	}
	p := s.publisher
	ids := p.snapshot()
	for len(ids) > 0 {
		publishConcurrently(ctx, ids, func(id string) {
			attempt, cancel := flushAttemptContext(ctx)
			_ = s.Publish(attempt, id)
			cancel()
		})
		if err := ctx.Err(); err != nil {
			return s.publicationError(err)
		}
		// An entry another upload holds is tried again after a pause, until
		// the window ends: that upload may finalize meanwhile. Other failures
		// already had their retries inside the request and wait for the next
		// job or Flush.
		if ids = p.reserved(); len(ids) == 0 {
			break
		}
		pause := githubFlushPause
		if p.flushPause > 0 {
			pause = p.flushPause
		}
		select {
		case <-ctx.Done():
			return s.publicationError(ctx.Err())
		case <-time.After(pause):
		}
	}
	return s.publicationError(nil)
}

// publicationError is the error of an incomplete flush, nil when everything is
// published. The first digests go to the log, which the error message omits.
func (s *GitHubActionsBlobStore) publicationError(cause error) error {
	sample, err := s.publisher.incomplete(cause)
	if err != nil {
		slog.Warn("GitHub cache entries not published", "sample", sample, "error", err)
	}
	return err
}

// flushAttemptContext derives the context of one upload from the flush
// window: canceling the window cancels the upload, but its deadline only
// starts a grace period.
func flushAttemptContext(window context.Context) (context.Context, context.CancelFunc) {
	attempt, cancel := context.WithCancelCause(context.WithoutCancel(window))
	stop := context.AfterFunc(window, func() {
		if !errors.Is(window.Err(), context.DeadlineExceeded) {
			cancel(window.Err())
			return
		}
		timer := time.AfterFunc(githubFlushGrace, func() { cancel(context.DeadlineExceeded) })
		context.AfterFunc(attempt, func() { timer.Stop() })
	})
	return attempt, func() { stop(); cancel(context.Canceled) }
}

// ClosePublisher stops the worker between uploads, then retries remaining
// local content within the flush window (the flushTimeout option, and the
// caller's deadline if sooner). It is safe without StartPublisher. On deadline
// the error says how many blobs remain unpublished; see Flush.
func (s *GitHubActionsBlobStore) ClosePublisher(ctx context.Context) error {
	if s.publisher == nil {
		return nil
	}
	ctx, cancelWindow := context.WithTimeout(ctx, s.flushTimeout)
	defer cancelWindow()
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
		// The worker is between uploads or inside one; let that one finish.
		grace := time.NewTimer(githubFlushGrace)
		defer grace.Stop()
		select {
		case <-p.done:
		case <-grace.C:
		}
		if p.cancel != nil {
			p.cancel()
		}
		<-p.done
		return s.publicationError(ctx.Err())
	}
}
