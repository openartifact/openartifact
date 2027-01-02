// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/imageinfo"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
)

// imageContent holds the manifests and blobs of one repository, by digest.
type imageContent struct {
	attRepoDB
	storage.BlobStore

	data map[string]string
	gets map[string]int // counts the reads, when set
	// indexes replaces the index "d", and broken is a blob the storage fails to read.
	indexes []string
	broken  string
	// bases are the stored images with the digest of the base, repos their repositories.
	bases []models.StoredImage
	repos map[string]*models.Repository
}

func (c imageContent) DockerImagesByDigest(_ context.Context, repoID, digest, name, tag string) ([]models.StoredImage, error) {
	if repoID != "r" || digest != testDigest("f") || name != "reg:5000/debian" || tag != "13" {
		return nil, fmt.Errorf("looked up %s %s:%s", digest, name, tag)
	}

	return c.bases, nil
}

func (c imageContent) GetRepositoriesByIDs(context.Context, []string) (map[string]*models.Repository, error) {
	return c.repos, nil
}

func (c imageContent) DockerContentHeld(_ context.Context, _, digest string) (bool, error) {
	_, ok := c.data[digest]

	return ok, nil
}

// DockerIndexesOfManifest: the index "d" lists the image "a".
func (c imageContent) DockerIndexesOfManifest(_ context.Context, _, digest string) ([]string, error) {
	if digest != testDigest("a") {
		return nil, nil
	}

	if c.indexes != nil {
		return c.indexes, nil
	}

	return []string{testDigest("d")}, nil
}

func (c imageContent) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if c.broken == "sha256:"+key {
		return nil, io.ErrUnexpectedEOF
	}

	body, ok := c.data["sha256:"+key]
	if !ok {
		return nil, fmt.Errorf("%w: %s", storage.ErrBlobNotFound, key)
	}

	if c.gets != nil {
		c.gets["sha256:"+key]++
	}

	return io.NopCloser(bytes.NewReader([]byte(body))), nil
}

type imagePackages struct {
	comps  []sbom.Component
	layers map[string][]string
	err    error
}

func (p imagePackages) Components(context.Context, string, string) ([]sbom.Component, error) {
	return p.comps, p.err
}

func (p imagePackages) Layers(context.Context, string, string) (map[string][]string, error) {
	return p.layers, nil
}

func testDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// getImage answers a GET below images/{digest} of the repository "images".
func getImage(t *testing.T, repo *models.Repository, pkgs imagePackages, admin bool, path string) *httptest.ResponseRecorder {
	t.Helper()

	layer := func(c string) string {
		return `{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"` + testDigest(c) + `","size":10}`
	}
	db := imageContent{repo: repo, data: map[string]string{
		testDigest("a"): `{"config":{"digest":"` + testDigest("c") + `"},"layers":[` + layer("1") + `,` + layer("2") + `]}`,
		testDigest("b"): `{"config":{"digest":"` + testDigest("9") + `"},"layers":[` + layer("1") + `]}`, // its config is not cached
		testDigest("c"): `{"os":"linux","architecture":"amd64","rootfs":{"diff_ids":["` + testDigest(
			"3",
		) + `","` + testDigest(
			"4",
		) + `"]},
			"history":[{"created_by":"base"},{"created_by":"USER nobody","empty_layer":true},{"created_by":"RUN x"}]}`,
		testDigest("d"): `{"manifests":[{"digest":"` + testDigest("a") + `","platform":{"os":"linux","architecture":"amd64"}},
			{"digest":"` + testDigest("e") + `","annotations":{"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` +
			testDigest("a") + `"}}]}`,
		testDigest("e"): `{"layers":[{"digest":"` + testDigest(
			"5",
		) + `","annotations":{"in-toto.io/predicate-type":"https://slsa.dev/provenance/v1"}}]}`,
		testDigest("5"): `{"predicate":{"buildDefinition":{"internalParameters":{"buildConfig":{"llbDefinition":[
			{"id":"step0","op":{"Op":{"source":{"identifier":"docker-image://debian:13@sha256:dd"}}}},
			{"id":"step1","inputs":["step0:0"],"op":{"Op":{}}}]}}},
			"runDetails":{"metadata":{"buildkit_metadata":{"layers":{"step0:0":[[{"digest":"` + testDigest("1") + `"}]]}}}}}}`,
	}}

	log := newServerTestLogger(t)
	r := chi.NewRouter()
	NewImagesHandler(db, log, auth.NewEvaluator(nil, log, false), db, pkgs).RegisterAuthed(r)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/repositories/images/images/"+path, nil)
	if admin {
		req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	return w
}

func TestGetImage(t *testing.T) {
	repo := &models.Repository{ID: "r", Name: "images", Format: "docker", RepoType: "hosted"}

	type image struct {
		Digest    string              `json:"digest"`
		Platform  string              `json:"platform"`
		Size      int64               `json:"size"`
		History   bool                `json:"history"`
		Platforms []map[string]string `json:"platforms"`
		Steps     []struct {
			Digest    string `json:"digest"`
			CreatedBy string `json:"created_by"`
		} `json:"steps"`
	}

	get := func(t *testing.T, digest string) image {
		t.Helper()

		w := getImage(t, repo, imagePackages{}, false, digest)

		var img image
		if err := json.Unmarshal(w.Body.Bytes(), &img); err != nil || w.Code != http.StatusOK || img.Digest != digest {
			t.Fatalf("status = %d, body = %s (%v)", w.Code, w.Body, err)
		}

		return img
	}

	t.Run("steps and layers", func(t *testing.T) {
		img := get(t, testDigest("a"))
		if img.Platform != "linux/amd64" || img.Size != 20 || !img.History || len(img.Steps) != 3 ||
			img.Steps[1].Digest != "" || img.Steps[2].Digest != testDigest("2") || img.Steps[2].CreatedBy != "RUN x" {
			t.Errorf("image = %+v", img)
		}
	})

	t.Run("an escaped colon", func(t *testing.T) {
		if w := getImage(t, repo, imagePackages{}, false, strings.Replace(testDigest("a"), ":", "%3A", 1)); w.Code != http.StatusOK {
			t.Errorf("status = %d: %s", w.Code, w.Body)
		}
	})

	t.Run("a config that is not cached leaves the layers", func(t *testing.T) {
		if img := get(t, testDigest("b")); img.History || len(img.Steps) != 1 || img.Steps[0].Digest != testDigest("1") {
			t.Errorf("image = %+v", img)
		}
	})

	t.Run("an index lists its platforms", func(t *testing.T) {
		if img := get(
			t,
			testDigest("d"),
		); len(img.Platforms) != 1 || img.Platforms[0]["digest"] != testDigest("a") ||
			len(img.Steps) != 0 {
			t.Errorf("image = %+v", img)
		}
	})
}

// TestGetImageBase: the base comes from the provenance the index lists beside
// the image, and is null for an image no index lists.
func TestGetImageBase(t *testing.T) {
	repo := &models.Repository{ID: "r", Name: "images", Format: "docker", RepoType: "hosted"}

	for _, tt := range []struct{ name, digest, want string }{
		{"from the provenance", testDigest("a"), `"base":{"name":"debian:13","digest":"sha256:dd","steps":1,"stored":null}`},
		{"in no index", testDigest("b"), `"base":null`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := getImage(t, repo, imagePackages{}, false, tt.digest)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("status = %d, body = %s; want %s", w.Code, w.Body, tt.want)
			}
		})
	}
}

// publicRepos are the grants of a server where anyone may read these repositories and nothing else.
type publicRepos struct {
	auth.EvaluatorStore

	names []string
}

func (p publicRepos) ListPublicRepositoryNames(context.Context) ([]string, error) {
	return p.names, nil
}

// TestStoredBase: the link goes to the first image the caller may read, and says
// nothing of the others.
func TestStoredBase(t *testing.T) {
	db := imageContent{
		bases: []models.StoredImage{
			{RepositoryID: "gone", Package: "gone/debian", Version: "13"},
			{RepositoryID: "s", Package: "secret/debian", Version: "13"},
			{RepositoryID: "h", Package: "library/debian/manifests/13"},
		},
		repos: map[string]*models.Repository{"s": {ID: "s", Name: "secret"}, "h": {ID: "h", Name: "hub"}},
	}
	log := newServerTestLogger(t)

	for _, tt := range []struct {
		name      string
		principal *auth.Principal
		public    []string
		digest    string
		want      *storedImage
	}{
		{"a caller who may read all", &auth.Principal{IsLegacy: true}, nil, testDigest("f"), &storedImage{"secret", "secret/debian", "13"}},
		{"only the readable one", &auth.Principal{IsAnonymous: true}, []string{"hub"}, testDigest("f"), &storedImage{"hub", "library/debian/manifests/13", ""}},
		{"none that is readable", &auth.Principal{IsAnonymous: true}, nil, testDigest("f"), nil},
		{"a base without a digest", &auth.Principal{IsLegacy: true}, nil, "", nil},
		{"no principal", nil, nil, testDigest("f"), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewImagesHandler(db, log, auth.NewEvaluator(publicRepos{names: tt.public}, log, false), db, imagePackages{})
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)

			if tt.principal != nil {
				r = r.WithContext(middleware.WithPrincipal(r.Context(), tt.principal))
			}

			got, err := h.storedBase(r, "r", &imageinfo.Base{Name: "reg:5000/debian:13", Digest: tt.digest})
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("stored = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

// TestAddBaseBoundsItsReads: a pushed manifest can list any number of documents.
func TestAddBaseBoundsItsReads(t *testing.T) {
	image, index := testDigest("a"), testDigest("d")
	numbered := func(n int) string { return fmt.Sprintf("sha256:%064d", n) }
	attestation := func(digest string) string {
		return `{"digest":"` + digest + `","annotations":{"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` + image + `"}}`
	}
	statement := func(digest string) string {
		return `{"digest":"` + digest + `","annotations":{"in-toto.io/predicate-type":"https://slsa.dev/provenance/v1"}}`
	}

	addBase := func(t *testing.T, data map[string]string) (map[string]int, error) {
		t.Helper()

		db := imageContent{data: data, gets: map[string]int{}}
		h := &ImagesHandler{images: db, blobs: db}

		return db.gets, h.addBase(t.Context(), "r", image, &imageinfo.Image{Steps: []imageinfo.Step{{Digest: "l1"}}})
	}

	t.Run("a repeated document is read once", func(t *testing.T) {
		gets, err := addBase(t, map[string]string{
			index:       `{"manifests":[` + strings.Repeat(attestation(numbered(1))+",", 50) + attestation(numbered(2)) + `]}`,
			numbered(1): `{"layers":[` + strings.Repeat(statement(numbered(3))+",", 50) + statement(numbered(3)) + `]}`,
			numbered(2): `{"layers":[` + statement(numbered(3)) + `]}`,
			numbered(3): `{}`,
		})
		if want := map[string]int{index: 1, numbered(1): 1, numbered(2): 1, numbered(3): 1}; err != nil || !maps.Equal(gets, want) {
			t.Errorf("reads = %v, %v; want %v", gets, err, want)
		}
	})

	for _, tt := range []struct {
		name string
		size int
		want int // reads
	}{
		{"many documents", 2, maxBaseLookupReads},
		{"large documents", maxProvenanceBytes / 2, 2 + maxBaseLookupBytes/(maxProvenanceBytes/2)},
		{"documents above the limit", maxProvenanceBytes + 1, 2 + maxBaseLookupBytes/maxProvenanceBytes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := "{" + strings.Repeat(" ", tt.size-2) + "}"
			data := map[string]string{index: `{"manifests":[` + attestation(numbered(0)) + `]}`}

			var statements []string

			for n := 1; n <= 2*maxBaseLookupReads; n++ {
				data[numbered(n)] = body
				statements = append(statements, statement(numbered(n)))
			}

			data[numbered(0)] = `{"layers":[` + strings.Join(statements, ",") + `]}`

			if gets, err := addBase(t, data); err == nil || len(gets) != tt.want {
				t.Errorf("read %d documents, %v; want %d and an error", len(gets), err, tt.want)
			}
		})
	}
}

// TestAddBaseSkipsMissingContent: a repository need not hold all an index lists,
// such as a proxy that only cached what a client pulled.
func TestAddBaseSkipsMissingContent(t *testing.T) {
	image, newer, older, att, doc := testDigest("a"), testDigest("1"), testDigest("2"), testDigest("3"), testDigest("4")
	listing := func(digest string) string {
		return `{"manifests":[{"digest":"` + digest + `","annotations":{
			"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` + image + `"}}]}`
	}
	manifest := func(digest string) string {
		return `{"layers":[{"digest":"` + digest + `","annotations":{"in-toto.io/predicate-type":"https://slsa.dev/provenance/v1"}}]}`
	}
	data := map[string]string{
		older: listing(att), att: manifest(doc),
		doc: `{"predicate":{"buildConfig":{"llbDefinition":[
			{"id":"step0","op":{"Op":{"source":{"identifier":"docker-image://debian:13"}}}},{"id":"step1","inputs":["step0:0"]}]},
			"metadata":{"https://mobyproject.org/buildkit@v1#metadata":{"layers":{"step0:0":[[{"digest":"l1"}]]}}}}}`,
	}
	other, missing := testDigest("5"), testDigest("6")

	for _, tt := range []struct {
		name   string
		newer  map[string]string
		broken string
		found  bool
	}{
		{"the newer index", nil, "", true},
		{"its attestation manifest", map[string]string{newer: listing(missing)}, "", true},
		{"its statement", map[string]string{newer: listing(other), other: manifest(missing)}, "", true},
		{"a storage failure is no missing content", nil, newer, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := imageContent{data: maps.Clone(data), indexes: []string{newer, older}, broken: tt.broken}
			maps.Copy(db.data, tt.newer)

			if tt.broken != "" {
				db.data[tt.broken] = "{}"
			}

			img := &imageinfo.Image{Steps: []imageinfo.Step{{Digest: "l1"}}}
			h := &ImagesHandler{images: db, blobs: db}

			if err := h.addBase(t.Context(), "r", image, img); (err == nil) != tt.found || (img.Base != nil) != tt.found {
				t.Errorf("base = %+v, %v; want one: %v", img.Base, err, tt.found)
			}
		})
	}
}

func TestGetImageRefuses(t *testing.T) {
	docker := &models.Repository{ID: "r", Name: "images", Format: "docker", RepoType: "hosted"}

	for _, tt := range []struct {
		name   string
		repo   *models.Repository
		digest string
		want   int
	}{
		{"an unknown digest", docker, testDigest("f"), http.StatusNotFound},
		{"a config blob", docker, testDigest("c"), http.StatusNotFound},
		{"a tag", docker, "latest", http.StatusBadRequest},
		{"another format", &models.Repository{Name: "images", Format: "npm"}, testDigest("a"), http.StatusBadRequest},
		{"a group", &models.Repository{Name: "images", Format: "docker", RepoType: "group"}, testDigest("a"), http.StatusBadRequest},
		{"an unknown repository", &models.Repository{Name: "other", Format: "docker"}, testDigest("a"), http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if w := getImage(t, tt.repo, imagePackages{}, false, tt.digest); w.Code != tt.want {
				t.Errorf("status = %d, want %d: %s", w.Code, tt.want, w.Body)
			}
		})
	}
}

func TestGetImagePackages(t *testing.T) {
	repo := &models.Repository{ID: "r", Name: "images", Format: "docker", RepoType: "proxy"}
	path := testDigest("a") + "/packages"
	pkgs := imagePackages{
		comps: []sbom.Component{
			{Name: "bash", Version: "5"},
			{Name: "curl", Version: "8", PURL: "pkg:deb/debian/curl@8"},
			{Name: "x", Version: "1"},
			{Name: "log4j-core", Version: "2.14.1", PURL: "pkg:maven/org.apache.logging.log4j/log4j-core@2.14.1"},
		},
		// bash is also proven by the package database a later layer wrote.
		layers: map[string][]string{"bash@5": {testDigest("2"), testDigest("1")}, "pkg:deb/debian/curl@8": {testDigest("4")}},
	}

	t.Run("each with its layer", func(t *testing.T) {
		w := getImage(t, repo, pkgs, true, path)

		var got imagePackagesResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.SBOM || len(got.Packages) != 4 {
			t.Fatalf("status = %d, body = %s (%v)", w.Code, w.Body, err)
		}

		for n, want := range []string{testDigest("1"), testDigest("2"), ""} {
			if p := got.Packages[n]; p.Layer != want {
				t.Errorf("layer of %s = %q, want %q", p.Name, p.Layer, want)
			}
		}

		for n, want := range []string{"", "curl@8", "", "org.apache.logging.log4j:log4j-core@2.14.1"} {
			if p := got.Packages[n]; p.ScanPackage != want {
				t.Errorf("scan package of %s = %q, want %q", p.Name, p.ScanPackage, want)
			}
		}
	})

	for _, tt := range []struct {
		name  string
		err   error
		admin bool
		want  int
		body  string
	}{
		{"without an SBOM", imagesbom.ErrNoSBOM, true, http.StatusOK, `{"sbom":false,"packages":[]}`},
		{"with a damaged SBOM", sbom.ErrUnreadable, true, http.StatusUnprocessableEntity, "invalid_sbom"},
		{"when storage fails", io.ErrUnexpectedEOF, true, http.StatusInternalServerError, "internal_error"},
		{"for a caller without security access", nil, false, http.StatusForbidden, "forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := getImage(t, repo, imagePackages{err: tt.err}, tt.admin, path)
			if w.Code != tt.want || !strings.Contains(w.Body.String(), tt.body) {
				t.Errorf("status = %d, body = %s; want %d %s", w.Code, w.Body, tt.want, tt.body)
			}
		})
	}
}
