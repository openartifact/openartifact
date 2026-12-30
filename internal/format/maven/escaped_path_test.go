// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

// mavenPathDB looks files and metadata up by path.
type mavenPathDB struct {
	mavenMockDB

	path string // of the only artifact
	meta string // path of the only metadata document
}

func (m *mavenPathDB) GetMavenArtifactByPath(_ context.Context, _, path string) (*models.MavenArtifact, error) {
	if path != m.path {
		return nil, nil
	}

	return &models.MavenArtifact{ID: "a", SHA1: "51", SHA256: "f1", RepoPath: path}, nil
}

func (m *mavenPathDB) GetRepoMetadataByPath(_ context.Context, _, path string) (*models.RepoMetadata, error) {
	if path != m.meta {
		return nil, nil
	}

	return &models.RepoMetadata{BlobSHA256: "f2"}, nil
}

func (m *mavenPathDB) GetLatestSnapshotFile(
	context.Context, string, string, string, string, string, string,
) (*models.MavenArtifact, error) {
	return nil, nil
}

// "%2B" reaches a file stored under "+", and one an older release stored under
// the path as sent.
func TestHandleGet_EscapedPath(t *testing.T) {
	for _, version := range []string{"1.0+2", "1.0%2B2"} {
		dir := "com/acme/app/" + version + "/"
		db := &mavenPathDB{path: dir + "app-" + version + ".jar", meta: dir + "maven-metadata.xml"}
		db.repo = &models.Repository{ID: "repo-1", Name: "myrepo", Format: "maven"}
		bs := &mavenMockBlobStore{blobs: map[string][]byte{"f1": []byte("jar"), "f2": []byte("<metadata/>")}}

		router := chi.NewRouter()
		NewHTTPHandler(formattest.NewLogger(t), db, bs).RegisterRoutes(router, "/repos/{name}")

		for _, file := range []string{"app-1.0%2B2.jar", "app-1.0%2B2.jar.sha1", "maven-metadata.xml", "maven-metadata.xml.sha1"} {
			t.Run("stored as "+version+"/"+file, func(t *testing.T) {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, formattest.Request(http.MethodGet, "/repos/myrepo/com/acme/app/1.0%2B2/"+file, nil))

				if w.Code != http.StatusOK {
					t.Errorf("GET = %d", w.Code)
				}
			})
		}
	}
}
