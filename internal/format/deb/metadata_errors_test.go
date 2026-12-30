// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package deb

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

var errDown = errors.New("database is down")

// distsDB has the distribution "stable" and no generated metadata.
type distsDB struct {
	*formattest.DB

	err error
}

func (*distsDB) GetRepoMetadataByPath(context.Context, string, string) (*models.RepoMetadata, error) {
	return nil, nil
}

func (d *distsDB) GetDebianDistributionsByRepo(context.Context, string) ([]models.DebianDistribution, error) {
	return []models.DebianDistribution{{ID: "dist-1", Name: "stable"}}, d.err
}

func (d *distsDB) GetDebianComponentsByDist(context.Context, string) ([]models.DebianComponent, error) {
	return []models.DebianComponent{{Name: "main"}}, d.err
}

func (d *distsDB) GetDebianArchitecturesByDist(context.Context, string) ([]models.DebianArchitecture, error) {
	return []models.DebianArchitecture{{Name: "amd64"}}, d.err
}

func (d *distsDB) ListDebPackageEntries(context.Context, string, string, string, string) ([]models.DebPackageEntry, error) {
	return nil, d.err
}

func TestGeneratedMetadataStatus(t *testing.T) {
	tests := []struct {
		name, path string
		err        error
		want       int
	}{
		{"Release", "stable/Release", nil, http.StatusOK},
		{"Release of an unknown distribution", "nosuch/Release", nil, http.StatusNotFound},
		{"Release with a database error", "stable/Release", errDown, http.StatusInternalServerError},
		{"Packages", "stable/main/binary-amd64/Packages", nil, http.StatusOK},
		{"Packages with a database error", "stable/main/binary-amd64/Packages", errDown, http.StatusInternalServerError},
		{"Packages.gz with a database error", "stable/main/binary-amd64/Packages.gz", errDown, http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &distsDB{DB: formattest.NewDB("deb"), err: tt.err}
			h := NewHTTPHandler(formattest.NewLogger(t), db, formattest.NewBlobStore())

			w := formattest.Do(func(r chi.Router) { h.RegisterRepoRoutes(r) },
				formattest.Request(http.MethodGet, "/repos/myrepo/dists/"+tt.path, nil))
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}
