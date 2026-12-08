// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestGitHubRetryDelay(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		header string
		want   time.Duration
	}{
		{"permanent error", http.StatusForbidden, "60", 0},
		{"default transient", http.StatusServiceUnavailable, "", time.Second},
		{"seconds", http.StatusTooManyRequests, "12", 12 * time.Second},
		{"clamped before overflow", http.StatusTooManyRequests, "9223372036854775807", time.Minute},
		{"future date clamped", http.StatusTooManyRequests, time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), time.Minute},
		{"past date", http.StatusServiceUnavailable, "Mon, 02 Jan 2006 15:04:05 GMT", time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := &http.Response{StatusCode: tt.status, Header: http.Header{"Retry-After": {tt.header}}}
			if got := githubRetryDelay(response); got != tt.want {
				t.Fatalf("delay = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGitHubRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := retryGitHubCache(ctx, nil, func() (time.Duration, error) {
		calls++
		cancel()
		return time.Minute, ErrGitHubCacheTransfer
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancellation: calls=%d error=%v", calls, err)
	}
}
