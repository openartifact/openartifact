// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/storage"
)

type proxyImagesDB struct {
	*repoCreateMockDB

	repo     *models.Repository
	images   []models.ProxyImage
	security map[string]models.ArtifactSecurity
	opts     models.ProxyImageOptions
	asked    []string
}

func (db *proxyImagesDB) GetRepositoryByName(_ context.Context, name string) (*models.Repository, error) {
	if name != db.repo.Name {
		return nil, nil
	}

	return db.repo, nil
}

func (db *proxyImagesDB) ListProxyImages(_ context.Context, opts models.ProxyImageOptions) ([]models.ProxyImage, int64, error) {
	db.opts = opts
	return db.images, 42, nil
}

func (db *proxyImagesDB) ArtifactSecurity(_ context.Context, _ string, ids []string) (map[string]models.ArtifactSecurity, error) {
	db.asked = ids
	return db.security, nil
}

type indexBlobs struct {
	storage.BlobStore

	data map[string]string
}

func (b indexBlobs) Get(_ context.Context, id string) (io.ReadCloser, error) {
	body, ok := b.data[id]
	if !ok {
		return nil, storage.ErrBlobNotFound
	}

	return io.NopCloser(strings.NewReader(body)), nil
}

func serveProxyImages(t *testing.T, db *proxyImagesDB, blobs storage.BlobStore, target string) *httptest.ResponseRecorder {
	t.Helper()

	log := newServerTestLogger(t)
	r := chi.NewRouter()
	NewProxyImagesHandler(db, log, auth.NewEvaluator(nil, log, false), blobs).RegisterAuthed(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/repositories/"+target, nil))

	return w
}

func TestProxyImages(t *testing.T) {
	const indexType = "application/vnd.oci.image.index.v1+json"

	pulled := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	older, newer := pulled.Add(time.Hour), pulled.Add(2*time.Hour)
	hex := func(c string) string { return strings.Repeat(c, 64) }
	db := &proxyImagesDB{
		repo: &models.Repository{ID: "r", Name: "hub", Format: "docker", RepoType: "proxy"},
		images: []models.ProxyImage{
			{Name: "library/alpine", TagCount: 12, SizeBytes: 7, LastPulledAt: pulled, Manifests: []models.ProxyImageManifest{
				{ID: "f1", Ref: "3.20", IsTag: true, Digest: "sha256:" + hex("a"), MediaType: indexType, LastPulledAt: pulled},
				{ID: "f2", Ref: "3.19", IsTag: true, Digest: "sha256:" + hex("b"), LastPulledAt: pulled},
			}},
			{Name: "gone", LastPulledAt: pulled, Manifests: []models.ProxyImageManifest{
				{ID: "f3", Ref: "sha256:" + hex("c"), Digest: "sha256:" + hex("c"), MediaType: indexType, LastPulledAt: pulled},
			}},
		},
		security: map[string]models.ArtifactSecurity{
			"amd": {SecurityCounts: models.SecurityCounts{Critical: 1, High: 5}, ScannedAt: &newer},
			"arm": {SecurityCounts: models.SecurityCounts{Critical: 2, High: 3}, ScannedAt: &older},
		},
	}
	blobs := indexBlobs{data: map[string]string{hex("a"): `{"manifests":[{"digest":"amd"},{"digest":"arm"}]}`}}

	w := serveProxyImages(t, db, blobs, "hub/proxy-images?q=alp&sort=last_pulled&order=desc&page=3&limit=7")

	var got responses.ProxyImageListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || len(got.Images) != 2 {
		t.Fatalf("status = %d, body = %s (%v)", w.Code, w.Body, err)
	}

	wantOpts := models.ProxyImageOptions{
		RepoID: "r", Query: "alp", ByPulled: true, Descending: true, Page: 3, Limit: 7, MaxManifests: maxProxyImageTags,
	}
	if db.opts != wantOpts || got.Total != 42 || got.Page != 3 || got.Limit != 7 {
		t.Errorf("options = %+v, page = %+v", db.opts, got)
	}

	alpine := got.Images[0]
	if len(alpine.Tags) != 2 || alpine.Tags[0].Name != "3.20" || alpine.TagCount != 12 || alpine.Digest != "sha256:"+hex("a") {
		t.Errorf("alpine = %+v", alpine)
	}

	// The platforms share their findings: the highest count, not the sum.
	if want := (responses.PackageSecurity{Critical: 2, High: 5}); alpine.Security != want || !alpine.Flagged ||
		!reflect.DeepEqual(alpine.ScannedAt, formatTimePtr(&newer)) {
		t.Errorf("security = %+v flagged %v scanned %v", alpine.Security, alpine.Flagged, alpine.ScannedAt)
	}

	if want := []string{"f1", "sha256:" + hex("a"), "amd", "arm", "f3", "sha256:" + hex("c")}; !slices.Equal(db.asked, want) {
		t.Errorf("scans asked for = %v, want %v", db.asked, want)
	}

	// An index that left the storage does not fail the list.
	if gone := got.Images[1]; gone.Tags == nil || len(gone.Tags) != 0 || gone.Digest != "sha256:"+hex("c") || gone.ScannedAt != nil {
		t.Errorf("image cached by digest = %+v", gone)
	}
}

func TestProxyImagesRejects(t *testing.T) {
	proxy := models.Repository{ID: "r", Name: "hub", Format: "docker", RepoType: "proxy"}
	hosted, npm := proxy, proxy
	hosted.RepoType = "hosted"
	npm.Format = "npm"

	for name, tt := range map[string]struct {
		repo   models.Repository
		target string
		want   int
	}{
		"hosted":       {hosted, "hub/proxy-images", http.StatusBadRequest},
		"npm":          {npm, "hub/proxy-images", http.StatusBadRequest},
		"sort":         {proxy, "hub/proxy-images?sort=size", http.StatusBadRequest},
		"order":        {proxy, "hub/proxy-images?order=up", http.StatusBadRequest},
		"unknown repo": {proxy, "other/proxy-images", http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			if w := serveProxyImages(t, &proxyImagesDB{repo: &tt.repo}, indexBlobs{}, tt.target); w.Code != tt.want {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.want, w.Body)
			}
		})
	}
}
