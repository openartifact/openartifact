// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// TestDockerContentHeld: a repository holds its live manifests, its blobs and
// what it cached, and nothing of another repository.
func TestDockerContentHeld(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	s := newQuotaSeeder(t, pg, "content", "docker")
	other := newQuotaSeeder(t, pg, "content-other", "docker")
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	seedManifest(s, "app", digest("a"), false)
	s.exec(`UPDATE docker_manifests SET deleted_at = now() WHERE id = $1`, seedManifest(s, "app", digest("b"), false))
	s.exec(`INSERT INTO docker_blobs (repository_id, digest, blob_id) VALUES ($1, $2, $3)`, s.repo, digest("c"), s.blob(10))

	for c, status := range map[string]int{"d": 200, "e": 404} {
		s.exec(`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, expires_at)
			VALUES ($1, $2, $3, $4, now())`, s.repo, "app/manifests/"+c, strings.Repeat(c, 64), status)
	}

	for _, tt := range []struct {
		name, repo, digest string
		want               bool
	}{
		{"live manifest", s.repo, digest("a"), true},
		{"manifest in the trash", s.repo, digest("b"), false},
		{"blob", s.repo, digest("c"), true},
		{"cached file", s.repo, digest("d"), true},
		{"cached absence", s.repo, digest("e"), false},
		{"manifest of another repository", other.repo, digest("a"), false},
		{"cached file of another repository", other.repo, digest("d"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pg.DockerContentHeld(t.Context(), tt.repo, tt.digest)
			if err != nil || got != tt.want {
				t.Errorf("DockerContentHeld = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// TestDockerIndexesOfManifest: an index counts once for all its images, and not
// from the trash or another repository.
func TestDockerIndexesOfManifest(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	s := newQuotaSeeder(t, pg, "indexes", "docker")
	other := newQuotaSeeder(t, pg, "indexes-other", "docker")
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	index := func(s *quotaSeeder, image, c string) string {
		id := seedManifest(s, image, digest(c), false)
		s.exec(`INSERT INTO docker_manifest_refs (manifest_id, repository_id, image, kind, digest) VALUES ($1, $2, $3, 'manifest', $4)`,
			id, s.repo, image, digest("a"))

		return id
	}

	index(s, "app", "b")
	index(s, "copy", "b")
	index(other, "app", "c")
	s.exec(`UPDATE docker_manifests SET deleted_at = now() WHERE id = $1`, index(s, "app", "d"))

	got, err := pg.DockerIndexesOfManifest(t.Context(), s.repo, digest("a"))
	if err != nil || !slices.Equal(got, []string{digest("b")}) {
		t.Errorf("DockerIndexesOfManifest = %v, %v", got, err)
	}

	if got, err := pg.DockerIndexesOfManifest(t.Context(), s.repo, digest("e")); err != nil || len(got) != 0 {
		t.Errorf("indexes of an unlisted manifest = %v, %v", got, err)
	}
}

// TestDockerImagesByDigest: one row per image, hosted by its tag and cached by
// its key, the image the reference names first.
func TestDockerImagesByDigest(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	own := newQuotaSeeder(t, pg, "own", "docker")
	other := newQuotaSeeder(t, pg, "other", "docker")
	hub := newQuotaSeeder(t, pg, "hub", "docker")
	gone := newQuotaSeeder(t, pg, "gone", "docker")
	hex := strings.Repeat("a", 64)
	digest := "sha256:" + hex

	push := func(s *quotaSeeder, image, digest string, tags ...string) {
		seedManifest(s, image, digest, false)

		for _, tag := range tags {
			s.exec(
				`INSERT INTO docker_tags (repository_id, image, name, manifest_digest) VALUES ($1, $2, $3, $4)`,
				s.repo,
				image,
				tag,
				digest,
			)
		}
	}

	push(own, "", digest, "latest", "13")
	push(own, "untagged", digest)
	push(own, "moved", "sha256:"+strings.Repeat("b", 64), "13")
	push(other, "team/debian", digest, "13", "trixie")
	push(gone, "debian", digest, "13")
	gone.exec(`UPDATE repositories SET deleted_at = now() WHERE id = $1`, gone.repo)

	for key, status := range map[string]int{
		"library/debian/manifests/" + digest: 200, "library/debian/manifests/trixie": 200, "library/debian/manifests/13": 200,
		"mirror/debian/manifests/" + digest: 200, "library/debian/blobs/" + digest: 200, "stale/debian/manifests/13": 500,
	} {
		hub.exec(`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, status_code, expires_at)
			VALUES ($1, $2, $3, $4, now() + interval '1 day')`, hub.repo, key, hex, status)
	}

	var (
		ownImage   = models.StoredImage{RepositoryID: own.repo, Package: "own", Version: "13"}
		otherImage = models.StoredImage{RepositoryID: other.repo, Package: "other/team/debian", Version: "13"}
		tagged     = models.StoredImage{RepositoryID: hub.repo, Package: "library/debian/manifests/13"}
		untagged   = models.StoredImage{RepositoryID: hub.repo, Package: "mirror/debian/manifests/" + digest}
	)

	for name, want := range map[string][]models.StoredImage{
		"docker.io/library/debian":     {ownImage, tagged, untagged, otherImage},
		"reg:5000/other/team/debian":   {otherImage, ownImage, tagged, untagged},
		"reg:5000/hub/mirror/debian":   {untagged, ownImage, tagged, otherImage},
		"reg:5000/another/team/debian": {ownImage, tagged, untagged, otherImage},
	} {
		got, err := pg.DockerImagesByDigest(t.Context(), own.repo, digest, name, "13")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("images for %s = %v, %v; want %v", name, got, err, want)
		}
	}
}
