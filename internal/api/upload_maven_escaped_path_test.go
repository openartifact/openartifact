// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// A Maven file is stored under its decoded path. A release an older version
// stored under the path as sent is still found: other content is refused, not
// stored as a second file beside it.
func TestMavenUploadEscapedPath(t *testing.T) {
	const (
		decoded = "repo-1|com/acme/app/1.0+2/app-1.0+2.jar"
		sent    = "repo-1|com/acme/app/1.0%2B2/app-1.0%2B2.jar"
	)

	for name, tc := range map[string]struct {
		stored, want string
		code         int
	}{
		"new file":              {"", decoded, http.StatusCreated},
		"stored decoded":        {decoded, decoded, http.StatusConflict},
		"stored by old release": {sent, sent, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMavenParentEnv(t)

			if tc.stored != "" {
				e.db.arts[tc.stored] = &models.MavenArtifact{
					ID: "old", RepositoryID: "repo-1", RepoPath: strings.TrimPrefix(tc.stored, "repo-1|"),
				}
			}

			rec := httptest.NewRecorder()
			e.router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPut,
				"/repos/maven/r/com/acme/app/1.0%2B2/app-1.0%2B2.jar", strings.NewReader("jar")))

			if rec.Code != tc.code {
				t.Fatalf("PUT = %d, want %d: %s", rec.Code, tc.code, rec.Body)
			}

			if got := slices.Collect(maps.Keys(e.db.arts)); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("stored %q, want %q", got, tc.want)
			}
		})
	}
}
