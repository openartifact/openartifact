// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"strings"
	"testing"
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
