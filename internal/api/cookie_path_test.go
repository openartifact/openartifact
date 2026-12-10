// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openartifact/openartifact/internal/publicurl"
)

// Under a BASE_URL path prefix every site-wide cookie is scoped to the prefix,
// so the browser never sends the session to other applications on the host.
func TestSiteCookiesFollowThePathPrefix(t *testing.T) {
	h := publicurl.PrefixMiddleware("/artifacts")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSessionCookie(w, r, false, "s")
		setCSRFCookie(w, r, false, "s")
		setSSOStateCookie(w, r, "", "oa_sso_state", "x")
		clearSessionCookie(w, r, false)
		clearCSRFCookie(w, r, false)
		clearSSOStateCookie(w, r, "", "oa_sso_state")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/artifacts/api/v1/auth/login", nil))

	cookies := rec.Result().Cookies()
	if len(cookies) != 6 {
		t.Fatalf("got %d cookies, want 6", len(cookies))
	}

	for _, c := range cookies {
		if c.Path != "/artifacts" {
			t.Errorf("%s (max-age %d) path = %q, want /artifacts", c.Name, c.MaxAge, c.Path)
		}
	}
}
