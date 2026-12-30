// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A blocked repository refuses uploads and downloads but can be cleaned up.
func TestBlockedContentRequests(t *testing.T) {
	const repo = "/api/v1/repositories/r/"

	for _, tc := range []struct {
		method, path string
		refused      bool
	}{
		{http.MethodPost, repo + "debs", true},
		{http.MethodDelete, repo + "debs/1", false},
		{http.MethodDelete, repo + "apks/1", false},
		{http.MethodDelete, repo + "packages/1", false},
		{http.MethodGet, repo + "packages/1/download", true},
	} {
		r := httptest.NewRequestWithContext(context.Background(), tc.method, tc.path, nil)
		if got := isContentRequest(r); got != tc.refused {
			t.Errorf("%s %s refused = %v, want %v", tc.method, tc.path, got, tc.refused)
		}
	}
}
