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

// A repository's upstream proxy settings survive a create, a read and an
// update; one created without a mode is on inherit.
func TestRepositoryUpstreamProxyRoundTrip(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()

	repo, _ := upstreamRepo(t, pg, "px-proxy-default")

	got, err := pg.GetRepositoryByName(ctx, repo.Name)
	if err != nil || got == nil {
		t.Fatalf("GetRepositoryByName: %v, %v", got, err)
	}

	if got.UpstreamProxyMode != models.UpstreamProxyInherit || got.UpstreamProxyURL != "" ||
		got.UpstreamProxyUsername != "" || got.UpstreamProxyPasswordEnc != "" {
		t.Errorf(
			"default settings = %q %q %q %q",
			got.UpstreamProxyMode,
			got.UpstreamProxyURL,
			got.UpstreamProxyUsername,
			got.UpstreamProxyPasswordEnc,
		)
	}

	got.UpstreamProxyMode = models.UpstreamProxyCustom
	got.UpstreamProxyURL = "http://proxy.corp.example:3128"
	got.UpstreamProxyUsername = "svc"
	got.UpstreamProxyPasswordEnc = "enc-proxy"

	if err := pg.UpdateRepositorySettings(ctx, got, RepositorySettingsChange{WriteUpstreamProxy: true}); err != nil {
		t.Fatalf("UpdateRepositorySettings: %v", err)
	}

	again, err := pg.GetRepositoryByName(ctx, repo.Name)
	if err != nil || again == nil {
		t.Fatalf("GetRepositoryByName: %v, %v", again, err)
	}

	if again.UpstreamProxyMode != "custom" || again.UpstreamProxyURL != "http://proxy.corp.example:3128" ||
		again.UpstreamProxyUsername != "svc" || again.UpstreamProxyPasswordEnc != "enc-proxy" {
		t.Errorf(
			"saved settings = %q %q %q %q",
			again.UpstreamProxyMode,
			again.UpstreamProxyURL,
			again.UpstreamProxyUsername,
			again.UpstreamProxyPasswordEnc,
		)
	}

	again.UpstreamProxyMode = "bogus"
	if err := pg.UpdateRepositorySettings(ctx, again, RepositorySettingsChange{WriteUpstreamProxy: true}); err == nil {
		t.Error("an unknown upstream proxy mode was stored")
	}
}

// A settings update that does not write the upstream proxy keeps the stored
// one, even from a snapshot taken before a concurrent proxy change: a stale
// description-only PATCH must not restore obsolete routing or credentials.
func TestRepositoryUpstreamProxyStaleSnapshotKeepsTheProxy(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()

	repo, _ := upstreamRepo(t, pg, "px-proxy-stale")

	stale, err := pg.GetRepositoryByName(ctx, repo.Name)
	if err != nil || stale == nil {
		t.Fatalf("GetRepositoryByName: %v, %v", stale, err)
	}

	fresh := *stale
	fresh.UpstreamProxyMode, fresh.UpstreamProxyURL = models.UpstreamProxyCustom, "https://proxy.corp.example:3129"
	fresh.UpstreamProxyUsername, fresh.UpstreamProxyPasswordEnc = "svc", "enc-proxy"

	if err := pg.UpdateRepositorySettings(ctx, &fresh, RepositorySettingsChange{WriteUpstreamProxy: true}); err != nil {
		t.Fatalf("UpdateRepositorySettings (proxy): %v", err)
	}

	stale.Description = "changed later"
	if err := pg.UpdateRepositorySettings(ctx, stale, RepositorySettingsChange{}); err != nil {
		t.Fatalf("UpdateRepositorySettings (description): %v", err)
	}

	// The caller answers with its repo: it now holds the preserved settings.
	if stale.UpstreamProxyMode != models.UpstreamProxyCustom || stale.UpstreamProxyURL != fresh.UpstreamProxyURL ||
		stale.UpstreamProxyUsername != "svc" || stale.UpstreamProxyPasswordEnc != "enc-proxy" {
		t.Errorf("updated snapshot = %q %q %q %q, want the preserved settings",
			stale.UpstreamProxyMode, stale.UpstreamProxyURL, stale.UpstreamProxyUsername, stale.UpstreamProxyPasswordEnc)
	}

	got, err := pg.GetRepositoryByName(ctx, repo.Name)
	if err != nil || got == nil {
		t.Fatalf("GetRepositoryByName: %v, %v", got, err)
	}

	if got.Description != "changed later" {
		t.Errorf("description = %q, want the stale update's", got.Description)
	}

	if got.UpstreamProxyMode != models.UpstreamProxyCustom || got.UpstreamProxyURL != fresh.UpstreamProxyURL ||
		got.UpstreamProxyUsername != "svc" || got.UpstreamProxyPasswordEnc != "enc-proxy" {
		t.Errorf("proxy = %q %q %q %q, want the concurrent change kept",
			got.UpstreamProxyMode, got.UpstreamProxyURL, got.UpstreamProxyUsername, got.UpstreamProxyPasswordEnc)
	}
}
