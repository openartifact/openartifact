// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// errGitHubCacheThrottled reports that the request budget of this process is
// used up for longer than the caller is willing to wait.
var errGitHubCacheThrottled = fmt.Errorf("%w: request budget exhausted", ErrGitHubCacheTransfer)

// githubCachePace keeps one class of cache RPCs within its share of GitHub's
// per-minute limit. At most limit requests are granted in any window, however
// they are spread: a burst up to the limit proceeds at once, then requests wait
// for the oldest grant to leave the window. A limit of one is strict spacing.
// The zero value does not pace.
type githubCachePace struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	// grants are the times of the granted requests still inside the window,
	// and of the reserved ones still in the future, in ascending order.
	grants []time.Time
}

func newGitHubCachePace(limit int, window time.Duration) githubCachePace {
	return githubCachePace{limit: limit, window: window}
}

// wait blocks until the request may be sent. It fails at once with
// errGitHubCacheThrottled when its slot is more than maxWait away, so a spent
// budget costs the caller no time, and with the context's error when canceled.
func (p *githubCachePace) wait(ctx context.Context, maxWait time.Duration) error {
	if p.limit <= 0 {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	at, err := p.reserve(maxWait)
	if err != nil {
		return err
	}
	delay := time.Until(at)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		// An abandoned request must not push later ones back.
		p.release(at)
		return ctx.Err()
	}
}

func (p *githubCachePace) reserve(maxWait time.Duration) (time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	expired := 0
	for expired < len(p.grants) && !p.grants[expired].Add(p.window).After(now) {
		expired++
	}
	p.grants = slices.Delete(p.grants, 0, expired)
	at := now
	if n := len(p.grants); n >= p.limit {
		at = p.grants[n-p.limit].Add(p.window)
	}
	if n := len(p.grants); n > 0 && p.grants[n-1].After(at) {
		at = p.grants[n-1]
	}
	if at.Sub(now) > maxWait {
		return time.Time{}, errGitHubCacheThrottled
	}
	p.grants = append(p.grants, at)
	return at, nil
}

func (p *githubCachePace) release(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i, ok := slices.BinarySearchFunc(p.grants, at, time.Time.Compare); ok {
		p.grants = slices.Delete(p.grants, i, i+1)
	}
}
