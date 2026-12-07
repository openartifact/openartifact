// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"crypto/rand"
	"net/http"
	"strconv"
	"time"
)

// githubRetryAttempts bounds one operation: the first try and two retries.
const githubRetryAttempts = 3

// githubConnectionRetryDelay is the first wait after a failed connection.
const githubConnectionRetryDelay = 250 * time.Millisecond

// retryGitHubCache shares the bounded, cancellation-aware retry policy between
// cache RPCs, signed downloads and signed blob uploads. A zero delay means do
// not retry; otherwise the delay is the shortest wait (a Retry-After is
// honored) and every further retry doubles it, up to a minute. onRetry, when
// not nil, is called before each wait.
func retryGitHubCache(ctx context.Context, onRetry func(), run func() (time.Duration, error)) error {
	for attempt := range githubRetryAttempts {
		delay, err := run()
		if delay == 0 || attempt == githubRetryAttempts-1 {
			return err
		}
		if onRetry != nil {
			onRetry()
		}
		timer := time.NewTimer(min(delay<<attempt, time.Minute) + githubRetryJitter())
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func githubRetryDelay(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
		return 0
	}
	value := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
		// Clamp before multiplying: an untrusted header must not overflow Duration.
		return time.Duration(min(seconds, 60)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		if delay := time.Until(at); delay > 0 {
			return min(delay, time.Minute)
		}
	}
	return time.Second
}

func githubRetryJitter() time.Duration {
	var value [1]byte
	if _, err := rand.Read(value[:]); err != nil {
		return 0
	}
	return time.Duration(value[0]) * time.Millisecond
}
