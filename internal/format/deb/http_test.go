// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package deb

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

type poolDB struct {
	*formattest.DB
}

func (d *poolDB) GetComponentByPath(_ context.Context, _, path string) (*models.Component, error) {
	if path != "pool/main/h/hello/hello_1.0_amd64.deb" {
		return nil, nil
	}

	return &models.Component{ID: "pkg-1", SHA256: "abc"}, nil
}

func poolRequest() *http.Request {
	return formattest.Request(http.MethodGet, "/repos/myrepo/pool/main/h/hello/hello_1.0_amd64.deb", nil)
}

func TestPoolFileQuarantine(t *testing.T) {
	for _, key := range []string{"pkg-1", "pool/main/h/hello/hello_1.0_amd64.deb", "hello_1.0_amd64.deb"} {
		db := &poolDB{DB: formattest.NewDB("deb")}
		bs := formattest.NewBlobStore()
		bs.Blobs["abc"] = []byte("deb-bytes")
		db.Keys[key] = true

		h := NewHTTPHandler(formattest.NewLogger(t), db, bs)

		w := formattest.Do(func(r chi.Router) { h.RegisterRepoRoutes(r) }, poolRequest())
		if w.Code != http.StatusForbidden {
			t.Errorf("key %q: status = %d, want 403", key, w.Code)
		}
	}
}

func TestPoolFileNotQuarantined(t *testing.T) {
	db := &poolDB{DB: formattest.NewDB("deb")}
	bs := formattest.NewBlobStore()
	bs.Blobs["abc"] = []byte("deb-bytes")

	h := NewHTTPHandler(formattest.NewLogger(t), db, bs)

	w := formattest.Do(func(r chi.Router) { h.RegisterRepoRoutes(r) }, poolRequest())
	if w.Code != http.StatusOK || w.Body.String() != "deb-bytes" {
		t.Fatalf("status = %d body = %q", w.Code, w.Body.String())
	}
}

// TestPoolFileServedAtItsPathOnly: the component, prefix and package of a pool
// request are part of the file's name, not decoration.
func TestPoolFileServedAtItsPathOnly(t *testing.T) {
	db := &poolDB{DB: formattest.NewDB("deb")}
	bs := formattest.NewBlobStore()
	bs.Blobs["abc"] = []byte("deb-bytes")
	h := NewHTTPHandler(formattest.NewLogger(t), db, bs)

	for _, tc := range []struct{ name, dir string }{
		{"other component", "contrib/h/hello"},
		{"other prefix", "main/x/hello"},
		{"other package", "main/h/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := formattest.Request(http.MethodGet, "/repos/myrepo/pool/"+tc.dir+"/hello_1.0_amd64.deb", nil)

			w := formattest.Do(func(r chi.Router) { h.RegisterRepoRoutes(r) }, req)
			if w.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404", w.Code)
			}
		})
	}
}
