// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// allow_full_unpublish is stored by both create paths and by update.
func TestRepositoryAllowFullUnpublishRoundTrip(t *testing.T) {
	db := newQuotaTestDB(t, 4)
	ctx := context.Background()
	sys := models.SystemProjectID

	get := func(name string) *models.Repository {
		t.Helper()

		got, err := db.GetRepositoryByNameUncached(ctx, name)
		if err != nil || got == nil {
			t.Fatalf("get %s: %v %v", name, got, err)
		}

		return got
	}

	repo := &models.Repository{Name: "n-plain", Format: "npm", RepoType: "hosted", ProjectID: &sys, AllowFullUnpublish: true}
	if err := db.CreateRepository(ctx, repo); err != nil {
		t.Fatalf("create: %v", err)
	}

	got := get("n-plain")
	if !got.AllowFullUnpublish {
		t.Fatal("create did not persist allow_full_unpublish")
	}

	got.AllowFullUnpublish = false
	if err := db.UpdateRepository(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}

	if get("n-plain").AllowFullUnpublish {
		t.Fatal("update did not persist allow_full_unpublish")
	}

	api := &models.Repository{Name: "n-api", Format: "npm", RepoType: "hosted", ProjectID: &sys, AllowFullUnpublish: true}
	if err := db.CreateRepositoryWithMembers(ctx, api, nil); err != nil {
		t.Fatalf("create with members: %v", err)
	}

	if !get("n-api").AllowFullUnpublish {
		t.Fatal("create with members did not persist allow_full_unpublish")
	}
}
