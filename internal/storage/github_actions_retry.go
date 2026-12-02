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

// retryGitHubCache shares the bounded, cancellation-aware retry policy between
// cache RPCs and signed blob uploads. A zero delay means do not retry.
func retryGitHubCache(ctx context.Context, run func() (time.Duration, error)) error {
	for attempt := range 3 {
		delay, err := run()
		if delay == 0 || attempt == 2 {
			return err
		}
		timer := time.NewTimer(delay + githubRetryJitter())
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
