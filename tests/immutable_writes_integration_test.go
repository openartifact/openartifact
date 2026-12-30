// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/format/conan"
	formatdocker "github.com/openartifact/openartifact/internal/format/docker"
	"github.com/openartifact/openartifact/internal/format/ivy"
	"github.com/openartifact/openartifact/internal/format/sbt"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/quayapi"
	"github.com/openartifact/openartifact/internal/storage"
)

// gateStore holds every Put until gate's parties have all reached it, so the
// uploads under test have all passed their lookups before any of them writes.
type gateStore struct {
	storage.BlobStore

	gate *sync.WaitGroup
}

func (s gateStore) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	s.gate.Done()
	s.gate.Wait()

	return s.BlobStore.Put(ctx, data, metadata)
}

type raceCase struct {
	format string
	router func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler
	// put is the path both uploads write, get the path reading it back.
	put, get string
	// body returns the content of upload i.
	body func(i int) string
}

func repoRoutes(register func(chi.Router)) http.Handler {
	r := chi.NewRouter()
	r.Route("/repos/{name}", register)

	return r
}

func plainBody(i int) string { return strings.Repeat("x", i+1) }

func indexManifest(i int) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[],` +
		`"annotations":{"n":"` + plainBody(i) + `"}}`
}

func raceCases(t *testing.T) []raceCase {
	t.Helper()

	mavenRouter := func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler {
		t.Helper()

		r := chi.NewRouter()
		api.NewMavenUploadHandler(newTestLogger(t), pg, store, nil).Register(r)
		r.Get("/repos/maven/{name}/*", func(w http.ResponseWriter, req *http.Request) {
			a, err := pg.GetMavenArtifactByPath(req.Context(), mustRepoID(t, pg, "maven"), chi.URLParam(req, "*"))
			if err != nil || a == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}

			_, _ = w.Write([]byte(a.SHA256))
		})

		return r
	}
	ivyRouter := func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler {
		t.Helper()

		return repoRoutes(ivy.NewHTTPHandler(newTestLogger(t), pg, store, "http://localhost").RegisterRepoRoutes)
	}
	sbtRouter := func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler {
		t.Helper()

		return repoRoutes(sbt.NewHTTPHandler(newTestLogger(t), pg, store, "http://localhost").RegisterRepoRoutes)
	}
	conanRouter := func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler {
		t.Helper()

		return repoRoutes(conan.NewHTTPHandler(newTestLogger(t), pg, store, "http://localhost").RegisterRepoRoutes)
	}
	dockerRouter := func(t *testing.T, pg *database.PostgresDB, store storage.BlobStore) http.Handler {
		t.Helper()

		r := chi.NewRouter()
		formatdocker.NewHTTPHandler(newTestLogger(t), pg, store).RegisterRoutes(r)

		return r
	}

	jar := "com/acme/app/1.0/app-1.0.jar"
	snapshotJar := "com/acme/app/1.1-SNAPSHOT/app-1.1-SNAPSHOT.jar"
	lib := "/com/example/lib/1.0/lib-1.0.jar"
	conanFile := conanRecipeFile("conanfile.py")
	manifest := "/v2/docker/app/manifests/v1"

	return []raceCase{
		{"maven", mavenRouter, "/repos/maven/maven/" + jar, "/repos/maven/maven/" + jar, plainBody},
		{"maven-snapshot", mavenRouter, "/repos/maven/maven/" + snapshotJar, "/repos/maven/maven/" + snapshotJar, plainBody},
		{"ivy", ivyRouter, "/repos/ivy" + lib, "/repos/ivy" + lib, plainBody},
		{"sbt", sbtRouter, "/repos/sbt" + lib, "/repos/sbt" + lib, plainBody},
		{"conan", conanRouter, conanFile, conanFile, plainBody},
		{"docker", dockerRouter, manifest, manifest, indexManifest},
	}
}

func mustRepoID(t *testing.T, pg *database.PostgresDB, name string) string {
	t.Helper()

	repo, err := pg.GetRepositoryByName(context.Background(), name)
	if err != nil || repo == nil {
		t.Errorf("GetRepositoryByName(%s): %v", name, err)
		return ""
	}

	return repo.ID
}

func sendBody(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body))
	if strings.HasPrefix(target, "/v2/") && method == http.MethodPut {
		req.Header.Set("Content-Type", "application/vnd.oci.image.index.v1+json")
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	return w
}

// raceUploads sends two different contents to one path at the same time and
// returns the two statuses and what the path serves afterwards.
func raceUploads(t *testing.T, pg *database.PostgresDB, c raceCase) ([2]int, string) {
	t.Helper()

	fs, err := storage.NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystemStore: %v", err)
	}

	var gate, done sync.WaitGroup

	gate.Add(2)

	h := c.router(t, pg, gateStore{BlobStore: fs, gate: &gate})

	var status [2]int

	for i := range status {
		done.Go(func() { status[i] = sendBody(h, http.MethodPut, c.put, c.body(i)).Code })
	}

	done.Wait()

	got := sendBody(h, http.MethodGet, c.get, "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", c.get, got.Code, got.Body.String())
	}

	return status, got.Body.String()
}

func TestConcurrentUploadsOfOneRelease(t *testing.T) {
	for _, c := range raceCases(t) {
		for _, immutable := range []bool{true, false} {
			name := c.format
			if !immutable {
				name += "/mutable"
			}

			// Maven never overwrites a release and always overwrites a
			// snapshot, whatever the repository flag says.
			exclusive := c.format == "maven" || (immutable && c.format != "maven-snapshot")

			t.Run(name, func(t *testing.T) {
				pg := freshPostgres(t, 10)
				repoID := newRepo(t, pg, strings.TrimSuffix(c.format, "-snapshot"), strings.TrimSuffix(c.format, "-snapshot"))

				if _, err := pg.GetDB().ExecContext(context.Background(),
					`UPDATE repositories SET immutable_releases = $2 WHERE id = $1`, repoID, immutable); err != nil {
					t.Fatalf("set immutable_releases: %v", err)
				}

				status, served := raceUploads(t, pg, c)
				checkRace(t, c, status, served, exclusive)
			})
		}
	}
}

func checkRace(t *testing.T, c raceCase, status [2]int, served string, exclusive bool) {
	t.Helper()

	var winners []int

	for i, code := range status {
		switch code {
		case http.StatusCreated, http.StatusOK:
			winners = append(winners, i)
		case http.StatusConflict:
		default:
			t.Errorf("upload %d = %d, want success or 409", i, code)
		}
	}

	if !exclusive {
		if len(winners) != 2 {
			t.Errorf("statuses = %v, want both uploads accepted", status)
		}

		return
	}

	if len(winners) != 1 {
		t.Fatalf("statuses = %v, want exactly one upload accepted", status)
	}

	want := c.body(winners[0])
	if strings.HasPrefix(c.format, "maven") {
		sum := sha256.Sum256([]byte(want))
		want = hex.EncodeToString(sum[:])
	}

	if served != want {
		t.Errorf("served %q, want the accepted upload %q", served, want)
	}
}

func TestQuayRepositoryDeleteKeepsTagRules(t *testing.T) {
	cases := []struct {
		name      string
		immutable bool
		retention int
		status    int
		live      int
		trashed   int
	}{
		{name: "trash on", retention: 7, status: http.StatusNoContent, trashed: 2},
		{name: "trash off", retention: 0, status: http.StatusNoContent},
		{name: "immutable releases", immutable: true, retention: 7, status: http.StatusConflict, live: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pg := freshPostgres(t, 5)
			ctx := context.Background()
			repoID := newRepo(t, pg, "konflux", "docker")

			if _, err := pg.GetDB().ExecContext(ctx,
				`UPDATE repositories SET immutable_releases = $2, trash_retention_days = $3 WHERE id = $1`,
				repoID, tc.immutable, tc.retention); err != nil {
				t.Fatalf("configure repository: %v", err)
			}

			quay := quayapi.New(pg, quayAllowAll{}, newTestLogger(t), []string{"konflux"})
			do := func(method, path, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(ctx, method, quayapi.Prefix+path, strings.NewReader(body))
				req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin"}))
				rec := httptest.NewRecorder()
				quay.ServeHTTP(rec, req)

				return rec
			}

			if rec := do(http.MethodPost, "/repository",
				`{"namespace":"konflux","visibility":"private","repository":"tenant/comp"}`); rec.Code >= http.StatusMultipleChoices {
				t.Fatalf("create repository = %d: %s", rec.Code, rec.Body.String())
			}

			pushQuayTags(t, pg, "v1", "v2")

			rec := do(http.MethodDelete, "/repository/konflux/tenant/comp", "")
			if rec.Code != tc.status {
				t.Fatalf("DELETE = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}

			var live, trashed int

			if err := pg.GetDB().QueryRowContext(ctx,
				`SELECT count(*) FILTER (WHERE deleted_at IS NULL), count(*) FILTER (WHERE deleted_at IS NOT NULL)
				 FROM docker_tags WHERE repository_id = $1`, repoID).Scan(&live, &trashed); err != nil {
				t.Fatalf("count tags: %v", err)
			}

			if live != tc.live || trashed != tc.trashed {
				t.Errorf("tags live=%d trashed=%d, want %d and %d", live, trashed, tc.live, tc.trashed)
			}

			q, err := pg.GetQuayRepository(ctx, repoID, "tenant/comp")
			if err != nil {
				t.Fatalf("GetQuayRepository: %v", err)
			}

			if kept := q != nil; kept != (tc.status == http.StatusConflict) {
				t.Errorf("repository record kept = %v after %d", kept, rec.Code)
			}
		})
	}
}

func pushQuayTags(t *testing.T, pg *database.PostgresDB, tags ...string) {
	t.Helper()

	store, err := storage.NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFilesystemStore: %v", err)
	}

	r := chi.NewRouter()
	formatdocker.NewHTTPHandler(newTestLogger(t), pg, store).RegisterRoutes(r)

	for _, tag := range tags {
		if w := sendBody(r, http.MethodPut, "/v2/konflux/tenant/comp/manifests/"+tag, indexManifest(0)); w.Code != http.StatusCreated {
			t.Fatalf("push %s = %d: %s", tag, w.Code, w.Body.String())
		}
	}
}

type quayAllowAll struct{}

func (quayAllowAll) Evaluate(context.Context, auth.Principal, string, string, string) (bool, error) {
	return true, nil
}
