// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The bulk advisory request is a read although it is a POST; no other POST,
// and none on another mount, becomes one.
func TestClassifyNPMAudit(t *testing.T) {
	for _, tc := range []struct {
		method, path, action string
	}{
		{http.MethodPost, "/repos/r/-/npm/v1/security/advisories/bulk", "read"},
		{http.MethodPost, "/repos/r/-/npm/v1/security/audits", "write"},
		{http.MethodPost, "/repos/r/x/-/npm/v1/security/advisories/bulk", "write"},
		{http.MethodPost, "/repos/r/-/npm/v1/security/advisories/bulk/", "write"},
		{http.MethodPost, "/repos/maven/r/-/npm/v1/security/advisories/bulk", "write"},
		{http.MethodPut, "/repos/r/-/npm/v1/security/advisories/bulk", "write"},
	} {
		scope := classifyRoute(httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
		if scope.action != tc.action {
			t.Errorf("%s %s: action %q, want %q", tc.method, tc.path, scope.action, tc.action)
		}
	}
}
