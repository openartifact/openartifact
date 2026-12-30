// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

type licensePageDB struct {
	emptyListsDB

	offset int
}

func (d *licensePageDB) ListLicenseScanResultsPage(
	_ context.Context, _ string, _ []string, _, offset int,
) ([]*models.LicenseScanResult, int, error) {
	d.offset = offset

	return nil, 0, nil
}

func TestLicenseScanList_PageAbove10000(t *testing.T) {
	db := &licensePageDB{}
	log := newFixTestLogger(t)
	r := chi.NewRouter()
	r.Get("/repos/{name}/license", NewLicenseHandler(db, log, auth.NewEvaluator(db, log, false), nil, nil).handleListScans)

	ctx := middleware.WithPrincipal(t.Context(), &auth.Principal{Username: "admin", IsLegacy: true})
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, httptest.NewRequestWithContext(ctx, http.MethodGet, "/repos/r/license?page=10001&per_page=100", nil))

	if rw.Code != http.StatusOK || db.offset != 1_000_000 {
		t.Errorf("status = %d, offset = %d; want 200 at offset 1000000", rw.Code, db.offset)
	}
}

// The lists of license scans, secret scans and SBOMs take the artifact_id filter
// of the vulnerability scans, with its limit.
func TestScanListsRejectTooManyArtifacts(t *testing.T) {
	db := &emptyListsDB{}
	log := newFixTestLogger(t)
	eval := auth.NewEvaluator(db, log, false)
	r := chi.NewRouter()
	r.Get("/repos/{name}/license", NewLicenseHandler(db, log, eval, nil, nil).handleListScans)
	ctx := middleware.WithPrincipal(t.Context(), &auth.Principal{Username: "admin", IsLegacy: true})

	for name, tc := range map[string]struct {
		query string
		want  int
	}{
		"two ids":  {"artifact_id=a&artifact_id=b", http.StatusOK},
		"101 ids":  {strings.Repeat("artifact_id=a&", 101), http.StatusBadRequest},
		"empty id": {"artifact_id=", http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, httptest.NewRequestWithContext(ctx, http.MethodGet, "/repos/r/license?"+tc.query, nil))

			if rw.Code != tc.want {
				t.Errorf("status = %d, want %d: %s", rw.Code, tc.want, rw.Body.String())
			}
		})
	}
}
