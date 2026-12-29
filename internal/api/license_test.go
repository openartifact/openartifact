// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func (d *licensePageDB) ListLicenseScanResultsPage(_ context.Context, _ string, _, offset int) ([]*models.LicenseScanResult, int, error) {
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
