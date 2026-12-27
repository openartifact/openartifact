// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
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

	// A settings change that does not name it keeps the stored value, even from
	// a snapshot read before another request changed it, and reads it back.
	stale := get("n-plain")
	stale.AllowFullUnpublish = true
	stale.Description = "changed"

	if err := db.UpdateRepositorySettings(ctx, stale, RepositorySettingsChange{}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	if got := get("n-plain"); got.AllowFullUnpublish || got.Description != "changed" || stale.AllowFullUnpublish {
		t.Fatalf("stale settings update: stored %v, returned %v, description %q",
			got.AllowFullUnpublish, stale.AllowFullUnpublish, got.Description)
	}

	stale.AllowFullUnpublish = true
	if err := db.UpdateRepositorySettings(ctx, stale, RepositorySettingsChange{WriteAllowFullUnpublish: true}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	if !get("n-plain").AllowFullUnpublish {
		t.Fatal("settings update did not persist allow_full_unpublish")
	}

	// A repository trashed since it was read is not reported as updated.
	mustExec(t, db.db, `UPDATE repositories SET deleted_at = now() WHERE id = $1`, stale.ID)

	if err := db.UpdateRepositorySettings(ctx, stale, RepositorySettingsChange{}); !errors.Is(err, ErrRepositoryNotFound) {
		t.Fatalf("settings update of a trashed repository: %v, want ErrRepositoryNotFound", err)
	}

	api := &models.Repository{Name: "n-api", Format: "npm", RepoType: "hosted", ProjectID: &sys, AllowFullUnpublish: true}
	if err := db.CreateRepositoryWithMembers(ctx, api, nil); err != nil {
		t.Fatalf("create with members: %v", err)
	}

	if !get("n-api").AllowFullUnpublish {
		t.Fatal("create with members did not persist allow_full_unpublish")
	}
}
