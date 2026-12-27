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

// login_challenge defaults to false and round-trips through create, update and
// the group-member-creating transaction.
func TestRepositoryLoginChallengeRoundTrip(t *testing.T) {
	db := newQuotaTestDB(t, 4)
	ctx := context.Background()
	sys := models.SystemProjectID

	stored := func(name string) bool {
		t.Helper()

		got, err := db.GetRepositoryByNameUncached(ctx, name)
		if err != nil || got == nil {
			t.Fatalf("get %s: %v %v", name, got, err)
		}

		return got.LoginChallenge
	}

	plain := &models.Repository{Name: "c-default", Format: "npm", RepoType: "group", ProjectID: &sys}
	if err := db.CreateRepository(ctx, plain); err != nil {
		t.Fatalf("create: %v", err)
	}

	if stored("c-default") {
		t.Fatal("login_challenge must default to false")
	}

	plain.LoginChallenge = true
	if err := db.UpdateRepository(ctx, plain); err != nil {
		t.Fatalf("update: %v", err)
	}

	if !stored("c-default") {
		t.Fatal("update did not persist login_challenge")
	}

	// A settings update that does not carry the field keeps the stored value, and
	// reads it back.
	stale := *plain
	stale.LoginChallenge = false

	if err := db.UpdateRepositorySettings(ctx, &stale, RepositorySettingsChange{}); err != nil {
		t.Fatalf("settings update: %v", err)
	}

	if !stored("c-default") || !stale.LoginChallenge {
		t.Fatal("a stale settings update reverted login_challenge")
	}

	stale.LoginChallenge = false
	if err := db.UpdateRepositorySettings(ctx, &stale, RepositorySettingsChange{WriteLoginChallenge: true}); err != nil {
		t.Fatalf("settings update: %v", err)
	}

	if stored("c-default") {
		t.Fatal("settings update did not persist login_challenge")
	}

	for name, create := range map[string]func(*models.Repository) error{
		"c-plain":   func(r *models.Repository) error { return db.CreateRepository(ctx, r) },
		"c-members": func(r *models.Repository) error { return db.CreateRepositoryWithMembers(ctx, r, nil) },
	} {
		repo := &models.Repository{Name: name, Format: "npm", RepoType: "group", ProjectID: &sys, LoginChallenge: true}
		if err := create(repo); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if !stored(name) {
			t.Fatalf("%s: create did not persist login_challenge", name)
		}
	}
}
