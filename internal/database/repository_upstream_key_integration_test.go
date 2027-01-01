// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The key URL of a deb proxy survives a create, a read and an update; the
// database refuses it on any other format.
func TestRepositoryUpstreamKeyURLRoundTrip(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()

	project := mustScan[string](t, pg.GetDB(), `INSERT INTO projects (name, slug) VALUES ('keys', 'keys') RETURNING id`)

	repo := &models.Repository{
		Name: "deb-key", Format: "deb", RepoType: "proxy", ProjectID: &project,
		UpstreamURL: "https://deb.example", UpstreamKeyURL: "https://deb.example/gpg",
	}
	if err := pg.CreateRepository(ctx, repo); err != nil {
		t.Fatalf("CreateRepository: %v", err)
	}

	for _, next := range []string{"https://keys.example/new.asc", ""} {
		got, err := pg.GetRepositoryByName(ctx, repo.Name)
		if err != nil || got == nil {
			t.Fatalf("GetRepositoryByName: %v, %v", got, err)
		}

		if got.UpstreamKeyURL != repo.UpstreamKeyURL {
			t.Fatalf("UpstreamKeyURL = %q, want %q", got.UpstreamKeyURL, repo.UpstreamKeyURL)
		}

		got.UpstreamKeyURL = next
		if err := pg.UpdateRepositorySettings(ctx, got, RepositorySettingsChange{}); err != nil {
			t.Fatalf("UpdateRepositorySettings: %v", err)
		}

		repo.UpstreamKeyURL = next
	}

	rpm := &models.Repository{
		Name: "rpm-key", Format: "rpm", RepoType: "proxy", ProjectID: &project,
		UpstreamURL: "https://rpm.example", UpstreamKeyURL: "https://rpm.example/gpg",
	}
	if err := pg.CreateRepository(ctx, rpm); err == nil || !strings.Contains(err.Error(), "repositories_upstream_key_url_check") {
		t.Errorf("an rpm proxy with a key URL: error %v, want the check constraint", err)
	}
}
