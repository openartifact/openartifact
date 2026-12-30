// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	formatmaven "github.com/openartifact/openartifact/internal/format/maven"
	"github.com/openartifact/openartifact/internal/group"
)

func pulledReferences(t *testing.T, pg *database.PostgresDB, repo string) []string {
	t.Helper()

	if err := pg.FlushDownloadCounts(t.Context()); err != nil {
		t.Fatal(err)
	}

	rows, err := pg.GetDB().QueryContext(t.Context(),
		`SELECT d.image || ':' || d.reference FROM docker_downloads d
		 JOIN repositories r ON r.id = d.repository_id WHERE r.name = $1 ORDER BY 1`, repo)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatal(err)
		}

		out = append(out, ref)
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// A manifest GET counts for the tag or digest it asked for, also through a
// group (for the hosted member that served it); a HEAD does not count.
func TestDockerPullsAreRecorded(t *testing.T) {
	f := newDockerGroupFixture(t)

	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","annotations":{"from":"hosted"}}`
	digest := ociDigest([]byte(manifest))

	for _, tag := range []string{"direct", "grouped", "headed"} {
		if rec := f.reg.putManifest("dhosted/team/app", tag, manifest); rec.Code != http.StatusCreated {
			t.Fatalf("push %s = %d; %s", tag, rec.Code, rec.Body.String())
		}
	}

	if rec := f.reg.do(http.MethodHead, "/v2/dhosted/team/app/manifests/headed", ""); rec.Code != http.StatusOK {
		t.Fatalf("head = %d", rec.Code)
	}

	for _, ref := range []string{"direct", digest} {
		if rec := f.reg.do(http.MethodGet, "/v2/dhosted/team/app/manifests/"+ref, ""); rec.Code != http.StatusOK {
			t.Fatalf("get %s = %d", ref, rec.Code)
		}
	}

	if rec := f.get("team/app/manifests/grouped"); rec.Code != http.StatusOK {
		t.Fatalf("group get = %d; %s", rec.Code, rec.Body.String())
	}

	// The proxy member's answers are not the hosted repository's downloads.
	if rec := f.get("proxied/app/manifests/1"); rec.Code != http.StatusOK {
		t.Fatalf("group get from the proxy = %d", rec.Code)
	}

	want := []string{"team/app:direct", "team/app:grouped", "team/app:" + digest}
	slices.Sort(want)

	got := pulledReferences(t, f.reg.pg, "dhosted")
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Errorf("recorded pulls = %v, want %v", got, want)
	}
}

// A file read through a maven group counts for the hosted member that served it.
func TestMavenGroupDownloadCountsForTheMember(t *testing.T) {
	pg := freshPostgres(t, 10)
	e := newQREnv(t, pg, "maven", qrMountMaven)

	const path = "com/example/app/1.0.0/app-1.0.0.jar"

	e.wantStatus("put", e.mavenPut(path, []byte("jar bytes")), http.StatusCreated)

	org := models.SystemProjectID
	grp := &models.Repository{Name: "mvn-group", Format: "maven", RepoType: "group", ProjectID: &org}
	if err := pg.CreateRepository(context.Background(), grp); err != nil {
		t.Fatal(err)
	}

	if err := pg.AddGroupMember(context.Background(), grp.ID, e.repoID, 0); err != nil {
		t.Fatal(err)
	}

	member := chi.NewRouter()
	member.Route("/repos/{name}", formatmaven.NewHTTPHandler(newTestLogger(t), pg, e.bs).RegisterRepoRoutes)

	h := group.NewHandler(newTestLogger(t), pg)

	for _, method := range []string{http.MethodHead, http.MethodGet} {
		rec := httptest.NewRecorder()
		h.Serve(rec, httptest.NewRequestWithContext(context.Background(), method, "/repos/mvn-group/"+path, nil), grp, path,
			group.Backend{
				Authorize: func(*http.Request, *models.Repository, string) (bool, error) { return true, nil },
				ServeMember: func(w http.ResponseWriter, r *http.Request, m *models.Repository, relPath string) {
					r = r.Clone(r.Context())
					r.URL.Path = "/repos/" + m.Name + "/" + relPath
					member.ServeHTTP(w, r)
				},
			})

		if rec.Code != http.StatusOK {
			t.Fatalf("%s through the group = %d: %s", method, rec.Code, rec.Body.String())
		}
	}

	if err := pg.FlushDownloadCounts(t.Context()); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := pg.GetDB().QueryRowContext(t.Context(),
		`SELECT download_count FROM package_files WHERE repository_id = $1 AND deleted_at IS NULL`, e.repoID).Scan(&count); err != nil {
		t.Fatal(err)
	}

	if count != 1 {
		t.Errorf("download_count = %d, want 1 (the GET, not the HEAD)", count)
	}
}
