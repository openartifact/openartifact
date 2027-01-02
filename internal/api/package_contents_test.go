// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

func TestPackageContents(t *testing.T) {
	var archive bytes.Buffer

	zw := zip.NewWriter(&archive)
	if f, err := zw.Create("lib/x.txt"); err != nil {
		t.Fatal(err)
	} else if _, err := f.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	sha := func(c string) string { return strings.Repeat(c, 64) }
	blob := func(id, sha string) *models.ComponentBlob {
		return &models.ComponentBlob{ID: id, Format: "nuget", Filename: id + ".nupkg", SHA256: sha}
	}
	db := &repoLifecycleDB{
		targets: adminTargets(),
		repo:    &models.Repository{ID: "repo-1", Name: "pkgs", Format: "nuget"},
		blobs: map[string]*models.ComponentBlob{
			"zip": blob("zip", sha("a")), "text": blob("text", sha("b")), "damaged": blob("damaged", sha("c")),
			"missing": blob("missing", sha("d")), "held": blob("held", sha("a")),
		},
		quarantined: map[string]bool{"held": true},
	}
	blobs := &memBlobs{content: map[string]string{sha("a"): archive.String(), sha("b"): "text", sha("c"): "PK\x03\x04 cut short"}}
	log := newFixTestLogger(t)
	h := NewRepositoriesHandler(db, log, auth.NewEvaluator(db, log, false)).WithBlobStore(blobs)

	router := chi.NewRouter()
	router.Get("/api/v1/repositories/{name}/packages/{id}/contents", h.handlePackageContents)

	check := func(t *testing.T, id string, status int, body string) {
		t.Helper()

		w := httptest.NewRecorder()
		router.ServeHTTP(w, adminRequest(nil, http.MethodGet, "/api/v1/repositories/pkgs/packages/"+id+"/contents", ""))

		if w.Code != status || !strings.Contains(w.Body.String(), body) {
			t.Errorf("status = %d, body = %s; want %d with %s", w.Code, w.Body, status, body)
		}
	}

	for _, tt := range []struct {
		id, body string
		status   int
	}{
		{"zip", `{"files":[{"path":"lib/x.txt","size":3,"link":""}],"truncated":false,"supported":true}`, http.StatusOK},
		{"text", `{"files":[],"truncated":false,"supported":false}`, http.StatusOK},
		{"damaged", "unreadable_package", http.StatusUnprocessableEntity},
		{"missing", "internal_error", http.StatusInternalServerError},
		{"held", "ARTIFACT_QUARANTINED", http.StatusForbidden},
		{"unknown", "not_found", http.StatusNotFound},
	} {
		t.Run(tt.id, func(t *testing.T) { check(t, tt.id, tt.status, tt.body) })
	}

	t.Run("when too many are being read", func(t *testing.T) {
		for range maxContentsReads {
			h.contentsReads <- struct{}{}
		}

		check(t, "zip", http.StatusServiceUnavailable, "busy")
	})
}
