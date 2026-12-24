// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The list survives a write and a read, a change of it drops the cached
// upstream responses, and the cache of such a repository can be written.
func TestUpstreamURLsRoundTrip(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	project := mustScan[string](t, pg.GetDB(), `INSERT INTO projects (name, slug) VALUES ('p-urls', 'p-urls') RETURNING id`)

	create := map[string]func(*models.Repository) error{
		"urls-a": func(r *models.Repository) error { return pg.CreateRepository(ctx, r) },
		"urls-b": func(r *models.Repository) error { return pg.CreateRepositoryWithMembers(ctx, r, nil) },
	}

	for name, insert := range create {
		t.Run(name, func(t *testing.T) {
			repo := &models.Repository{
				Name: name, Format: "raw", RepoType: "proxy", ProjectID: &project,
				UpstreamURLs: []string{"https://a.example", "https://b.example"},
			}
			if err := insert(repo); err != nil {
				t.Fatalf("create: %v", err)
			}

			check := func(want []string) {
				t.Helper()

				got, err := pg.GetRepositoryByName(ctx, name)
				if err != nil || !slices.Equal(got.UpstreamURLs, want) {
					t.Fatalf("read back %+v, error %v, want %v", got, err, want)
				}
			}
			check(repo.UpstreamURLs)

			former := models.ProxyUpstream{URL: strings.Join(repo.UpstreamURLs, "\n") + "\n"}
			fill := func(key string) {
				t.Helper()

				for _, blob := range []string{"blob", ""} {
					if err := pg.UpsertProxyCacheEntry(ctx, cachedFrom(repo.ID, key+blob, blob, former)); err != nil {
						t.Fatalf("UpsertProxyCacheEntry: %v", err)
					}
				}
			}

			fill("a.example/x")

			for _, step := range []struct {
				urls []string
				rows int
			}{{repo.UpstreamURLs, 2}, {[]string{"https://a.example"}, 0}} {
				repo.UpstreamURLs = step.urls
				if err := pg.UpdateRepository(ctx, repo); err != nil {
					t.Fatalf("UpdateRepository: %v", err)
				}

				check(step.urls)

				if n := proxyRows(t, pg, repo.ID); n != step.rows {
					t.Errorf("%d cache entries with %v, want %d", n, step.urls, step.rows)
				}
			}

			fill("a.example/late")

			if n := proxyRows(t, pg, repo.ID); n != 0 {
				t.Errorf("%d late entries of the former list recorded, want 0", n)
			}

			repo.UpstreamURL, repo.UpstreamURLs = "https://c.example", nil
			if err := pg.UpdateRepository(ctx, repo); err != nil {
				t.Fatalf("UpdateRepository to one upstream: %v", err)
			}

			check(nil)

			former.URL = repo.UpstreamURL
			repo.UpstreamURL, repo.UpstreamURLs = "", []string{"https://c.example"}
			if err := pg.UpdateRepository(ctx, repo); err != nil {
				t.Fatalf("UpdateRepository to a list of the same upstream: %v", err)
			}

			fill("c.example/late")

			if n := proxyRows(t, pg, repo.ID); n != 0 {
				t.Errorf("%d late entries of the former single upstream recorded, want 0", n)
			}
		})
	}
}
