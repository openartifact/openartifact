// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestChallengeWriter(t *testing.T) {
	be := Backend{
		Authorize: func(*http.Request, *models.Repository, string) (bool, error) { return false, nil },
		Challenge: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "log in")
		},
	}

	tests := []struct {
		name       string
		status     int
		wantStatus int
		wantBody   string
		wantETag   string
		wantCache  string
	}{
		{"404 keeps nothing of the answer", http.StatusNotFound, http.StatusUnauthorized, "log in", "", "no-store"},
		{"other answers pass through", http.StatusOK, http.StatusOK, "member answer", `"v1"`, "public, max-age=60"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header().Set("X-Outer", "kept")

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			w, err := challengeHidden(rec, r, []*models.Repository{{Name: "private"}}, be)
			if err != nil {
				t.Fatal(err)
			}

			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(tt.status)

			if _, err := io.Copy(w, strings.NewReader("member answer")); err != nil {
				t.Fatal(err)
			}

			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Errorf("= %d %q", rec.Code, rec.Body.String())
			}

			h := rec.Header()
			if h.Get("ETag") != tt.wantETag || h.Get("Cache-Control") != tt.wantCache || h.Get("X-Outer") != "kept" {
				t.Errorf("headers = %v", h)
			}
		})
	}
}
