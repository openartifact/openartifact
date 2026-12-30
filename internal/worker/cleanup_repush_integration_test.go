// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// A tag pushed again after a run selected it is a new image: the run keeps it,
// whether it trashes or deletes.
func TestCleanupKeepsATagPushedSinceItWasSelected(t *testing.T) {
	for name, trashDays := range map[string]int{"trash": 7, "delete": 0} {
		t.Run(name, func(t *testing.T) {
			s := newCleanupSeed(t)
			s.pg.SetTrashRetentionDays(trashDays)

			ctx := context.Background()
			repo := s.formatRepo("repushed", "docker")

			for _, tag := range []string{"moved", "old"} {
				s.exec(`INSERT INTO docker_tags (repository_id, image, name, manifest_digest, created_at, updated_at)
					VALUES ($1, 'app', $2, 'sha256:' || $2, now() - interval '40 days', now() - interval '40 days')`, repo.ID, tag)
			}

			p := s.policy(repo.ID, nil, new(30), "")
			tbl, _ := cleanupTableFor(repo.Format)

			selected, err := s.w.selectCandidates(ctx, p, tbl)
			if err != nil || len(selected) != 2 {
				t.Fatalf("selected %d tags, %v; want 2", len(selected), err)
			}

			if err := s.pg.UpsertDockerTag(
				ctx,
				&models.DockerTag{RepositoryID: repo.ID, Image: "app", Name: "moved", ManifestDigest: "sha256:new"},
			); err != nil {
				t.Fatal(err)
			}

			n, err := s.w.deleteInChunks(ctx, p, repo, tbl, selected, newCleanupRun())
			if err != nil || n != 1 {
				t.Fatalf("deleteInChunks = %d, %v; want only the untouched tag", n, err)
			}

			for tag, want := range map[string]int{"moved": 1, "old": 0} {
				if got := s.count(
					`SELECT COUNT(*) FROM docker_tags WHERE repository_id = $1 AND name = $2 AND deleted_at IS NULL`,
					repo.ID,
					tag,
				); got != want {
					t.Errorf("live %q tags = %d, want %d", tag, got, want)
				}
			}
		})
	}
}
