// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
)

type fakeKeyChecker struct {
	check proxy.UpstreamKeyCheck
	err   error
}

func (f fakeKeyChecker) CheckUpstreamKeys(context.Context, *models.Repository) (proxy.UpstreamKeyCheck, error) {
	return f.check, f.err
}

func TestUpstreamKeyCheck(t *testing.T) {
	expires := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	expired := proxy.UpstreamKeyCheck{
		Status: proxy.KeyExpired,
		Files: []proxy.KeyFileCheck{{
			URL: "https://example.org/gpg", Status: proxy.KeyExpired,
			Keys: []proxy.UpstreamKey{{Fingerprint: "ABCD", UserID: "Vendor", Status: proxy.KeyExpired, ExpiresAt: expires}},
		}},
		Suites:     []proxy.SuiteCheck{{Suite: "stable", Status: proxy.KeyExpired, Missing: []string{"EF01"}}},
		Incomplete: true,
	}

	for _, tc := range []struct {
		name     string
		repo     models.Repository
		checker  fakeKeyChecker
		wantCode int
	}{
		{"deb proxy", models.Repository{Format: "deb", RepoType: "proxy"}, fakeKeyChecker{check: expired}, http.StatusOK},
		{"hosted deb", models.Repository{Format: "deb", RepoType: "hosted"}, fakeKeyChecker{}, http.StatusBadRequest},
		{"rpm proxy", models.Repository{Format: "rpm", RepoType: "proxy"}, fakeKeyChecker{}, http.StatusBadRequest},
		{"blocked", models.Repository{Format: "deb", RepoType: "proxy", Blocked: true}, fakeKeyChecker{}, http.StatusForbidden},
		{
			"server failure", models.Repository{Format: "deb", RepoType: "proxy"},
			fakeKeyChecker{err: errors.New("pq: password=hunter2")}, http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.repo.ID, tc.repo.Name = "9", "r"
			db := &updateCapturingDB{repo: &tc.repo}
			db.targets = adminTargets()

			log := newFixTestLogger(t)
			router := chi.NewRouter()
			NewUpstreamKeyHandler(db, log, auth.NewEvaluator(db, log, false), tc.checker).RegisterAuthed(router)

			rw := httptest.NewRecorder()
			router.ServeHTTP(rw, adminRequest(&db.repoCreateMockDB, http.MethodGet, "/api/v1/repositories/r/upstream-key", ""))

			if rw.Code != tc.wantCode {
				t.Fatalf("status %d, want %d: %s", rw.Code, tc.wantCode, rw.Body.String())
			}

			if tc.wantCode != http.StatusOK {
				return
			}

			got := decodeResp[responses.UpstreamKeyResponse](t, rw)
			if got.Status != "expired" || !got.Incomplete || len(got.Files) != 1 ||
				got.Files[0].Keys[0].ExpiresAt != "2026-03-04T05:06:07Z" ||
				len(got.Suites) != 1 ||
				got.Suites[0].MissingKeys[0] != "EF01" {
				t.Errorf("response = %+v", got)
			}
		})
	}
}
