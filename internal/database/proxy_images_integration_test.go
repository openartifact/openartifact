// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// TestListProxyImages: one row per image with a cached manifest, whatever else
// the cache holds.
func TestListProxyImages(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	hub := newQuotaSeeder(t, pg, "images-hub", "docker")
	other := newQuotaSeeder(t, pg, "images-other", "docker")
	hex := func(c string) string { return strings.Repeat(c, 64) }

	const (
		index    = "application/vnd.oci.image.index.v1+json"
		manifest = "application/vnd.oci.image.manifest.v1+json"
	)

	cache := func(s *quotaSeeder, key, blob, mediaType string, size, daysAgo int) {
		s.exec(
			`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, content_type, status_code, size_bytes, expires_at, last_downloaded_at)
			VALUES ($1, $2, NULLIF($3, ''), $4, CASE WHEN $3 = '' THEN 404 ELSE 200 END, $5, now(), now() - make_interval(days => $6))`,
			s.repo,
			key,
			blob,
			mediaType,
			size,
			daysAgo,
		)
	}

	cache(hub, "library/alpine/manifests/3.19", hex("1"), index, 1, 5)
	cache(hub, "library/alpine/manifests/3.20", hex("2"), index, 1, 1)
	cache(hub, "library/alpine/manifests/sha256:"+hex("3"), hex("3"), manifest, 1, 0)
	cache(hub, "library/alpine/manifests/sha256-"+hex("2")+".sig", hex("4"), manifest, 1, 9)
	cache(hub, "library/alpine/manifests/missing", "", "", 0, 0)
	cache(hub, "library/alpine/blobs/sha256:"+hex("5"), hex("5"), "", 100, 1)
	cache(hub, "library/alpine/blobs/sha256:"+hex("6"), hex("6"), "", 20, 1)
	cache(hub, "library/alpine2/blobs/sha256:"+hex("6"), hex("6"), "", 20, 1) // no manifest: no image
	cache(hub, "acme/a_b/manifests/sha256:"+hex("7"), hex("7"), manifest, 1, 2)
	cache(hub, "acme/a_b/manifests/sha256:"+hex("8"), hex("8"), index, 1, 3)
	cache(other, "elsewhere/manifests/1", hex("9"), manifest, 1, 0)

	list := func(opts models.ProxyImageOptions) ([]string, int64) {
		t.Helper()

		opts.RepoID, opts.MaxManifests = hub.repo, 2
		opts.Page, opts.Limit = max(opts.Page, 1), max(opts.Limit, 10)

		images, total, err := pg.ListProxyImages(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}

		rows := make([]string, len(images))

		for i, img := range images {
			rows[i] = fmt.Sprintf("%s tags=%d size=%d", img.Name, img.TagCount, img.SizeBytes)
			for _, m := range img.Manifests {
				rows[i] += fmt.Sprintf(" %.10s/%s", m.Ref, m.Digest[7:8])
			}
		}

		return rows, total
	}

	const (
		// By digest only: the index comes before the platform pulled after it.
		acme   = "acme/a_b tags=0 size=0 sha256:888/8 sha256:777/7"
		alpine = "library/alpine tags=2 size=120 3.20/2 3.19/1"
	)

	for name, tt := range map[string]struct {
		opts  models.ProxyImageOptions
		want  []string
		total int64
	}{
		"by name":             {models.ProxyImageOptions{}, []string{acme, alpine}, 2},
		"by name, descending": {models.ProxyImageOptions{Descending: true}, []string{alpine, acme}, 2},
		"last pulled first":   {models.ProxyImageOptions{ByPulled: true, Descending: true}, []string{alpine, acme}, 2},
		"last pulled last":    {models.ProxyImageOptions{ByPulled: true}, []string{acme, alpine}, 2},
		"image search":        {models.ProxyImageOptions{Query: "ALP"}, []string{alpine}, 1},
		"tag search":          {models.ProxyImageOptions{Query: "3.1"}, []string{alpine}, 1},
		"literal wildcard":    {models.ProxyImageOptions{Query: "a_b"}, []string{acme}, 1},
		"signature tag":       {models.ProxyImageOptions{Query: ".sig"}, []string{}, 0},
		"past the end":        {models.ProxyImageOptions{Page: 9}, []string{}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			if got, total := list(tt.opts); !slices.Equal(got, tt.want) || total != tt.total {
				t.Errorf("images = %q (%d), want %q (%d)", got, total, tt.want, tt.total)
			}
		})
	}
}
