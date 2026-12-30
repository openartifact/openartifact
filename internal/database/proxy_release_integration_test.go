// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The release of a cached file is stored with it, and a later fill replaces it.
func TestProxyCacheEntryRelease(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "cached-releases", "npm")

	const upstream = "https://registry.example"

	s.queryID(`UPDATE repositories SET repo_type = 'proxy', upstream_url = $2 WHERE id = $1 RETURNING id`, s.repo, upstream)

	blob := strings.Repeat("a", 64)
	if _, err := pg.EnsureBlob(ctx, blob, "application/gzip", 1); err != nil {
		t.Fatal(err)
	}

	for _, want := range []*models.ProxyRelease{
		{Blob: blob, Name: "lib", Version: "9.9.9"},
		{Blob: blob, Name: "lib", Version: "9.9.10"},
		nil,
	} {
		entry := &models.ProxyCacheEntry{
			RepositoryID: s.repo, CacheKey: "lib/-/lib-1.0.0.tgz", BlobKey: blob, StatusCode: http.StatusOK,
			ExpiresAt: time.Now().Add(time.Hour), Upstream: models.ProxyUpstream{URL: upstream}, Release: want,
		}
		if err := pg.UpsertProxyCacheEntry(ctx, entry); err != nil {
			t.Fatal(err)
		}

		got, err := pg.GetProxyCacheEntry(ctx, s.repo, entry.CacheKey)
		if err != nil || got == nil {
			t.Fatalf("get = %v, %v", got, err)
		}

		if (got.Release == nil) != (want == nil) || (want != nil && *got.Release != *want) {
			t.Errorf("release = %+v, want %+v", got.Release, want)
		}
	}
}
