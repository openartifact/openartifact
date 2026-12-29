// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// bundleDTUpload is one BOM upload the fake Dependency-Track received.
type bundleDTUpload struct {
	form map[string]string
	bom  []byte
}

// components are the component names of the uploaded document.
func (u bundleDTUpload) components(t *testing.T) []string {
	t.Helper()

	var doc struct {
		Components []struct {
			Name string `json:"name"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(u.bom, &doc))

	out := make([]string, 0, len(doc.Components))
	for _, c := range doc.Components {
		out = append(out, c.Name)
	}

	return out
}

type bundleDT struct {
	srv *httptest.Server

	mu      sync.Mutex
	uploads []bundleDTUpload
	status  int // answered to uploads when set
}

func newBundleDT(t *testing.T) *bundleDT {
	t.Helper()

	f := &bundleDT{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/bom":
			if err := r.ParseMultipartForm(8 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}

			u := bundleDTUpload{form: map[string]string{}}
			for k, v := range r.MultipartForm.Value {
				u.form[k] = v[0]
			}

			if file, _, err := r.FormFile("bom"); err == nil {
				u.bom, _ = io.ReadAll(file)
			}

			f.mu.Lock()
			f.uploads = append(f.uploads, u)
			status := f.status
			f.mu.Unlock()

			if status != 0 {
				w.WriteHeader(status)
				return
			}

			_, _ = w.Write([]byte(`{"token":"tok"}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/event/token/"):
			_, _ = w.Write([]byte(`{"processing":false}`))
		case r.URL.Path == "/api/v1/project/lookup":
			_, _ = w.Write([]byte(`{"uuid":"project-uuid"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)

	return f
}

func (f *bundleDT) received() []bundleDTUpload {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]bundleDTUpload(nil), f.uploads...)
}

// fakeImageSBOMs lists the packages of an image by manifest digest.
type fakeImageSBOMs map[string][]sbom.Component

func (f fakeImageSBOMs) HasSBOM(_ context.Context, _, digest string) (bool, error) {
	return len(f[digest]) > 0, nil
}

func (f fakeImageSBOMs) Components(_ context.Context, _, digest string) ([]sbom.Component, error) {
	if len(f[digest]) == 0 {
		return nil, imagesbom.ErrNoSBOM
	}

	return f[digest], nil
}

func bundleTestDB(t *testing.T) *database.PostgresDB {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL not set in CI; integration services are required")
		}

		t.Skip("TEST_DATABASE_URL not set")
	}

	admin, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })

	name := "oa_bundle_dt_" + strings.ToLower(rand.Text())
	_, err = admin.ExecContext(context.Background(), `CREATE DATABASE `+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})

	u, err := url.Parse(dsn)
	require.NoError(t, err)

	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)

	password, _ := u.User.Password()
	log, err := logger.New("error", "json", "stderr")
	require.NoError(t, err)

	pg, err := database.NewPostgresDB(database.DatabaseConfig{
		Host: u.Hostname(), Port: port, User: u.User.Username(), Password: password,
		Database: name, SSLMode: "disable", MaxOpenConns: 8, MaxIdleConns: 2,
	}, log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pg.Close() })
	require.NoError(t, pg.Migrate(context.Background()))

	return pg
}

type bundleDTEnv struct {
	t      *testing.T
	pg     *database.PostgresDB
	blobs  *storage.FilesystemStore
	images fakeImageSBOMs
	dt     *bundleDT
	router chi.Router
	repo   *models.Repository
}

func newBundleDTEnv(t *testing.T, edit func(*dtrack.Settings)) *bundleDTEnv {
	t.Helper()

	require.NoError(t, crypto.Init("0123456789abcdef0123456789abcdef0123456789"))
	t.Cleanup(func() { _ = crypto.Init("") })
	t.Setenv(netutil.EnvAllowPrivate, "true")

	ctx := context.Background()
	pg := bundleTestDB(t)
	log, err := logger.New("error", "console", "stderr")
	require.NoError(t, err)

	blobs, err := storage.NewFilesystemStore(t.TempDir())
	require.NoError(t, err)

	env := &bundleDTEnv{t: t, pg: pg, blobs: blobs, images: fakeImageSBOMs{}, dt: newBundleDT(t)}
	project := "00000000-0000-0000-0000-000000000001" // the default project
	env.repo = &models.Repository{Name: "images", Format: "docker", RepoType: "hosted", ProjectID: &project}
	require.NoError(t, pg.CreateRepository(ctx, env.repo))

	settings := dtrack.Settings{Enabled: true, BaseURL: env.dt.srv.URL, APIKey: "odt_key", BundlePush: true, BundleLatest: true}
	if edit != nil {
		edit(&settings)
	}

	require.NoError(t, dtrack.SaveGlobal(ctx, pg, settings))

	sources := NewDTrackSources(pg, sbom.NewGenerator(pg, log).WithBlobStore(blobs), env.images).WithBundles(pg, blobs)
	pusher := dtrack.NewPusher(pg, sources, log).WithBundles(pg, sources).WithTimings(time.Millisecond, 10*time.Second)
	pusher.Start(ctx)
	t.Cleanup(pusher.Stop)

	env.router = chi.NewRouter()
	NewBundlesHandler(pg, log, auth.NewEvaluator(pg, log, false)).WithSupplyChain(pg, blobs, pusher).RegisterAuthed(env.router)

	return env
}

// hasBlob reports whether the blob is still registered; the bytes of a released
// one are removed later by the sweeper.
func (e *bundleDTEnv) hasBlob(sha string) bool {
	e.t.Helper()

	var n int
	require.NoError(e.t, e.pg.GetDB().QueryRowContext(context.Background(),
		`SELECT count(*) FROM blobs WHERE sha256 = $1`, sha).Scan(&n))

	return n == 1
}

func (e *bundleDTEnv) do(method, target, body string) *httptest.ResponseRecorder {
	e.t.Helper()

	return e.doAs(&auth.Principal{Username: "admin", IsLegacy: true}, method, target, body)
}

func (e *bundleDTEnv) doAs(p *auth.Principal, method, target, body string) *httptest.ResponseRecorder {
	e.t.Helper()

	req := httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body))
	req = req.WithContext(middleware.WithPrincipal(req.Context(), p))
	rw := httptest.NewRecorder()
	e.router.ServeHTTP(rw, req)

	return rw
}

func (e *bundleDTEnv) create(version string) {
	e.t.Helper()

	rw := e.do(http.MethodPost, "/api/v1/bundles", `{"name":"my-product","version":"`+version+`"}`)
	require.Equal(e.t, http.StatusCreated, rw.Code, rw.Body.String())
}

// image stores an image manifest named name and adds it to the bundle version;
// packages are those its SBOM lists.
func (e *bundleDTEnv) image(version, name string, packages ...string) {
	e.t.Helper()

	ctx := context.Background()
	content := name + " " + version
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	digest := "sha256:" + sha

	_, err := e.blobs.Put(ctx, strings.NewReader(content), nil)
	require.NoError(e.t, err)
	blobID, err := e.pg.EnsureBlob(ctx, sha, "application/vnd.oci.image.manifest.v1+json", int64(len(content)))
	require.NoError(e.t, err)
	require.NoError(e.t, e.pg.CreateDockerManifest(ctx, &models.DockerManifest{
		RepositoryID: e.repo.ID, Image: name, Digest: digest, BlobID: blobID,
		MediaType: "application/vnd.oci.image.manifest.v1+json", Size: int64(len(content)),
	}))

	for _, p := range packages {
		e.images[digest] = append(e.images[digest], sbom.Component{Name: p, Version: "1.0.0", PURL: "pkg:npm/" + p + "@1.0.0"})
	}

	rw := e.do(http.MethodPost, "/api/v1/bundles/my-product/"+version+"/items",
		`{"items":[{"source_repo_id":"`+e.repo.ID+`","sha256":"`+sha+`","artifact_path":"`+digest+`","format":"docker"}]}`)
	require.Equal(e.t, http.StatusCreated, rw.Code, rw.Body.String())
}

// index stores an image index named name listing a manifest per platform and
// an attestation of each, and adds it to the bundle version. platforms maps an
// architecture to the packages its SBOM lists; none means it has no SBOM.
func (e *bundleDTEnv) index(version, name string, platforms map[string][]string) {
	e.t.Helper()

	ctx := context.Background()
	digestOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	var entries []string

	for _, arch := range slices.Sorted(maps.Keys(platforms)) {
		child := digestOf(name + arch)
		for _, p := range platforms[arch] {
			e.images[child] = append(e.images[child], sbom.Component{Name: p, Version: "1.0.0", PURL: "pkg:npm/" + p + "@1.0.0"})
		}

		entries = append(entries,
			`{"digest":"`+child+`","platform":{"os":"linux","architecture":"`+arch+`"}}`,
			`{"digest":"`+digestOf(child)+`","platform":{"os":"unknown","architecture":"unknown"},`+
				`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}}`)
	}

	const mediaType = "application/vnd.oci.image.index.v1+json"

	content := `{"schemaVersion":2,"mediaType":"` + mediaType + `","manifests":[` + strings.Join(entries, ",") + `]}`
	sha, err := e.blobs.Put(ctx, strings.NewReader(content), nil)
	require.NoError(e.t, err)
	blobID, err := e.pg.EnsureBlob(ctx, sha, mediaType, int64(len(content)))
	require.NoError(e.t, err)
	require.NoError(e.t, e.pg.CreateDockerManifest(ctx, &models.DockerManifest{
		RepositoryID: e.repo.ID, Image: name, Digest: "sha256:" + sha, BlobID: blobID,
		MediaType: mediaType, Size: int64(len(content)),
	}))

	rw := e.do(http.MethodPost, "/api/v1/bundles/my-product/"+version+"/items",
		`{"items":[{"source_repo_id":"`+e.repo.ID+`","sha256":"`+sha+`","artifact_path":"sha256:`+sha+`","format":"docker"}]}`)
	require.Equal(e.t, http.StatusCreated, rw.Code, rw.Body.String())
}

func (e *bundleDTEnv) seal(version string) {
	e.t.Helper()

	rw := e.do(http.MethodPost, "/api/v1/bundles/my-product/"+version+"/seal", "")
	require.Equal(e.t, http.StatusOK, rw.Code, rw.Body.String())
}

type bundlePushState struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
	Latest bool   `json:"latest"`
}

// waitPush waits for the push of a version to end.
func (e *bundleDTEnv) waitPush(version string) bundlePushState {
	e.t.Helper()

	var out struct {
		Push *bundlePushState `json:"push"`
	}

	require.Eventually(e.t, func() bool {
		rw := e.do(http.MethodGet, "/api/v1/bundles/my-product/"+version+"/dependency-track", "")
		require.Equal(e.t, http.StatusOK, rw.Code, rw.Body.String())
		require.NoError(e.t, json.Unmarshal(rw.Body.Bytes(), &out))

		return out.Push != nil && out.Push.State != models.DTrackPushQueued && out.Push.State != models.DTrackPushRunning
	}, 10*time.Second, 10*time.Millisecond)

	return *out.Push
}

func TestBundlePushSealedVersions(t *testing.T) {
	env := newBundleDTEnv(t, func(s *dtrack.Settings) {
		s.BundleParentName, s.BundleTags = "platform", []string{"release", "prod"}
	})

	env.create("2.4.0")
	env.image("2.4.0", "api", "express", "lodash")
	env.image("2.4.0", "web", "vue", "lodash")
	env.image("2.4.0", "worker", "bull")
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.True(t, push.Latest)

	// auto_push is off, so the only project is the bundle's.
	uploads := env.dt.received()
	require.Len(t, uploads, 1)
	first := uploads[0]
	require.Equal(t, "my-product", first.form["projectName"])
	require.Equal(t, "2.4.0", first.form["projectVersion"])
	require.Equal(t, "true", first.form["autoCreate"])
	require.Equal(t, "true", first.form["isLatest"])
	require.Equal(t, "platform", first.form["parentName"])
	require.Equal(t, "release,prod", first.form["projectTags"])

	// Every image and every package, the shared one once.
	require.ElementsMatch(t, []string{"images/api", "images/web", "images/worker", "express", "lodash", "vue", "bull"}, first.components(t))

	env.create("2.5.0")
	env.image("2.5.0", "api", "express")
	env.seal("2.5.0")

	push = env.waitPush("2.5.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.True(t, push.Latest)
	require.Equal(t, "2.5.0", env.dt.received()[1].form["projectVersion"])
	require.Equal(t, "true", env.dt.received()[1].form["isLatest"])

	// A late push of the older version must not take the mark back.
	rw := env.do(http.MethodPost, "/api/v1/bundles/my-product/2.4.0/dependency-track/push", "")
	require.Equal(t, http.StatusAccepted, rw.Code, rw.Body.String())

	push = env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.False(t, push.Latest)

	again := env.dt.received()[2]
	require.Equal(t, "2.4.0", again.form["projectVersion"])
	require.NotEqual(t, "true", again.form["isLatest"])
}

func TestBundlePushSendsTheAttachedBOMUnchanged(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.image("2.4.0", "api") // no SBOM of its own: the attached document stands for it

	doc := `{"bomFormat": "CycloneDX", "specVersion": "1.6",
  "components": [{"type": "library", "name": "zlib", "version": "1.3"}, {"type": "library", "name": "openssl"}]}`
	const bom = "/api/v1/bundles/my-product/2.4.0/bom"

	require.Equal(t, http.StatusBadRequest, env.do(http.MethodPut, bom, `{"bomFormat":"SPDX"}`).Code)
	require.Equal(t, http.StatusNotFound, env.do(http.MethodGet, bom, "").Code)

	// Replacing releases the blob of the previous document.
	rw := env.do(http.MethodPut, bom, `{"bomFormat":"CycloneDX","specVersion":"1.5"}`)
	require.Equal(t, http.StatusOK, rw.Code, rw.Body.String())

	var old struct {
		SHA256 string `json:"sha256"`
	}
	require.NoError(t, json.Unmarshal(rw.Body.Bytes(), &old))

	rw = env.do(http.MethodPut, bom, doc)
	require.Equal(t, http.StatusOK, rw.Code, rw.Body.String())

	require.False(t, env.hasBlob(old.SHA256))

	env.seal("2.4.0")
	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.Equal(t, doc, string(env.dt.received()[0].bom))
	require.Equal(t, doc, env.do(http.MethodGet, bom, "").Body.String())

	// Frozen on seal, and covered by the signed manifest.
	require.Equal(t, http.StatusConflict, env.do(http.MethodPut, bom, doc).Code)
	require.Equal(t, http.StatusConflict, env.do(http.MethodDelete, bom, "").Code)

	sum := sha256.Sum256([]byte(doc))
	manifest := env.do(http.MethodGet, "/api/v1/bundles/my-product/2.4.0/manifest", "")
	require.Contains(t, manifest.Body.String(), hex.EncodeToString(sum[:]))

	// The document is referenced: the blob collectors keep it.
	require.NoError(t, storage.SafeDeleteBlob(context.Background(), env.pg, env.blobs, hex.EncodeToString(sum[:])))
	require.Equal(t, doc, env.do(http.MethodGet, bom, "").Body.String())
}

func TestBundlePushFailsForAnItemWithoutSBOM(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.image("2.4.0", "api", "express")
	env.image("2.4.0", "blind")
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushFailed, push.State)
	require.Contains(t, push.Detail, "has no SBOM")
	require.Contains(t, push.Detail, "item sha256:")
	require.Empty(t, env.dt.received(), "no partial BOM may be sent")
}

func TestBundlePushMergesThePlatformsOfAnImageIndex(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.index("2.4.0", "api", map[string][]string{"amd64": {"express", "vue"}, "arm64": {"express", "bull"}})
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)

	// The image and each package once; the attestations add nothing.
	names := env.dt.received()[0].components(t)
	require.Len(t, names, 4, "%v", names)
	require.Subset(t, names, []string{"express", "vue", "bull"})
}

func TestBundlePushFailsForAnImageIndexMissingAPlatformSBOM(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.index("2.4.0", "api", map[string][]string{"amd64": {"express"}, "arm64": nil})
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushFailed, push.State)
	require.Contains(t, push.Detail, "item sha256:")
	require.Contains(t, push.Detail, "has no SBOM for the platforms linux/arm64")
	require.NotContains(t, push.Detail, "linux/amd64")
	require.Empty(t, env.dt.received(), "no partial BOM may be sent")
}

func TestBundleSealSucceedsWhenDependencyTrackIsDown(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.image("2.4.0", "api", "express")
	env.dt.srv.Close()

	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushFailed, push.State)
	require.NotContains(t, push.Detail, env.dt.srv.URL)
}

func TestBundleSealDoesNotPushByDefault(t *testing.T) {
	env := newBundleDTEnv(t, func(s *dtrack.Settings) { s.BundlePush = false })
	env.create("2.4.0")
	env.image("2.4.0", "api", "express")

	// A draft cannot be pushed.
	const pushURL = "/api/v1/bundles/my-product/2.4.0/dependency-track/push"

	require.Equal(t, http.StatusConflict, env.do(http.MethodPost, pushURL, "").Code)
	env.seal("2.4.0")

	rw := env.do(http.MethodGet, "/api/v1/bundles/my-product/2.4.0/dependency-track", "")
	require.Contains(t, rw.Body.String(), `"push":null`)
	require.Empty(t, env.dt.received())

	require.Equal(t, http.StatusAccepted, env.do(http.MethodPost, pushURL, "").Code)
	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.True(t, push.Latest)
}

func TestDeletingADraftBundleReleasesItsBOM(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")

	doc := `{"bomFormat":"CycloneDX","specVersion":"1.6"}`
	require.Equal(t, http.StatusOK, env.do(http.MethodPut, "/api/v1/bundles/my-product/2.4.0/bom", doc).Code)
	require.Equal(t, http.StatusNoContent, env.do(http.MethodDelete, "/api/v1/bundles/my-product/2.4.0", "").Code)

	sum := sha256.Sum256([]byte(doc))
	require.False(t, env.hasBlob(hex.EncodeToString(sum[:])))
}

// A caller who cannot read the items gets neither the BOM, which describes
// them, nor a way to copy them to Dependency-Track.
func TestBundleSupplyNeedsAccessToTheItems(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")
	env.image("2.4.0", "api", "express")

	const (
		base = "/api/v1/bundles/my-product/2.4.0"
		doc  = `{"bomFormat":"CycloneDX","specVersion":"1.6"}`
	)

	require.Equal(t, http.StatusOK, env.do(http.MethodPut, base+"/bom", doc).Code)

	eve := &auth.Principal{Username: "eve"}
	refused := func(method, target, body string) {
		t.Helper()

		rw := env.doAs(eve, method, target, body)
		require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, rw.Code, "%s %s", method, target)
		require.NotContains(t, rw.Body.String(), "CycloneDX")
	}

	refused(http.MethodGet, base+"/bom", "")
	refused(http.MethodPut, base+"/bom", doc)
	refused(http.MethodDelete, base+"/bom", "")

	env.seal("2.4.0")
	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)

	refused(http.MethodGet, base+"/bom", "")
	refused(http.MethodPost, base+"/dependency-track/push", "")
	require.Len(t, env.dt.received(), 1)
}

func TestBundlePushReportsAMissingParentProject(t *testing.T) {
	env := newBundleDTEnv(t, func(s *dtrack.Settings) { s.BundleParentName = "missing" })
	env.dt.status = http.StatusNotFound
	env.create("2.4.0")
	env.image("2.4.0", "api", "express")
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushFailed, push.State)
	require.Contains(t, push.Detail, "parent project was not found")
}

// A raw file has no version: its "dependencies" property is stored under its
// name alone and must still be found.
func TestBundlePushReadsTheDependenciesOfAnUnversionedFile(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("2.4.0")

	ctx := context.Background()
	repo := &models.Repository{Name: "files", Format: "raw", RepoType: "hosted", ProjectID: env.repo.ProjectID}
	require.NoError(t, env.pg.CreateRepository(ctx, repo))

	sum := sha256.Sum256([]byte("tool"))
	sha := hex.EncodeToString(sum[:])
	blobID, err := env.pg.EnsureBlob(ctx, sha, "application/octet-stream", 4)
	require.NoError(t, err)

	_, err = env.pg.GetDB().ExecContext(ctx, `
WITH p AS (
  INSERT INTO packages (repository_id, format, name, name_key) VALUES ($1, 'raw', 'tool.bin', 'tool.bin') RETURNING id
), v AS (
  INSERT INTO package_versions (package_id, repository_id, version, version_key)
  SELECT id, $1, '', '' FROM p RETURNING id
)
INSERT INTO package_files (version_id, repository_id, path, filename, blob_id, size_bytes, role)
SELECT id, $1, 'tool.bin', 'tool.bin', $2, 4, 'primary' FROM v`, repo.ID, blobID)
	require.NoError(t, err)
	require.NoError(t, env.pg.SetArtifactProperties(ctx, repo.ID, "tool.bin",
		map[string]string{"dependencies": `[{"name":"zlib","version":"1.3","purl":"pkg:generic/zlib@1.3"}]`}, false))

	rw := env.do(http.MethodPost, "/api/v1/bundles/my-product/2.4.0/items",
		`{"items":[{"source_repo_id":"`+repo.ID+`","sha256":"`+sha+`","artifact_path":"tool.bin","format":"raw"}]}`)
	require.Equal(t, http.StatusCreated, rw.Code, rw.Body.String())
	env.seal("2.4.0")

	push := env.waitPush("2.4.0")
	require.Equal(t, models.DTrackPushDone, push.State, push.Detail)
	require.ElementsMatch(t, []string{"tool.bin", "zlib"}, env.dt.received()[0].components(t))
}

func TestBundlePushReportsAnAbandonedPushAsFailed(t *testing.T) {
	env := newBundleDTEnv(t, nil)
	env.create("1.0")

	var id string
	require.NoError(t, env.pg.GetDB().QueryRowContext(context.Background(),
		`SELECT id FROM release_bundles WHERE name = 'my-product' AND version = '1.0'`).Scan(&id))

	state := func(age string) string {
		_, err := env.pg.GetDB().ExecContext(context.Background(),
			`INSERT INTO release_bundle_dependency_track_pushes (bundle_id, state, updated_at)
			 VALUES ($1, 'running', now() - $2::interval)
			 ON CONFLICT (bundle_id) DO UPDATE SET updated_at = EXCLUDED.updated_at`, id, age)
		require.NoError(t, err)

		rec := env.do(http.MethodGet, "/api/v1/bundles/my-product/1.0/dependency-track", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var out struct {
			Push struct {
				State string `json:"state"`
			} `json:"push"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))

		return out.Push.State
	}

	require.Equal(t, "running", state("1 minute"))
	require.Equal(t, "failed", state("2 hours"))
}
