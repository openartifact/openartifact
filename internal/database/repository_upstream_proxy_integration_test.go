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

	if err := pg.UpdateRepositorySettings(ctx, got, RepositorySettingsChange{}); err != nil {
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
	if err := pg.UpdateRepositorySettings(ctx, again, RepositorySettingsChange{}); err == nil {
		t.Error("an unknown upstream proxy mode was stored")
	}
}
