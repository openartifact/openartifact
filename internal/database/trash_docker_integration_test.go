// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// seedDockerImage inserts a manifest and a tag pointing at it, returning both ids.
func seedDockerImage(s *quotaSeeder, digest, tag string) (string, string) {
	s.tb.Helper()

	manifestID := s.queryID(`INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
	        VALUES ($1, 'app', $2, 'application/vnd.oci.image.manifest.v1+json', $3) RETURNING id`,
		s.repo, digest, s.blob(10))
	tagID := s.queryID(`INSERT INTO docker_tags (repository_id, image, name, manifest_digest)
	        VALUES ($1, 'app', $2, $3) RETURNING id`, s.repo, tag, digest)

	return manifestID, tagID
}

func TestTrashDockerTagRestoreNeedsLiveManifest(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	pg.SetTrashRetentionDays(7)

	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "trash-dtag", "docker")
	manifestID, tagID := seedDockerImage(s, "sha256:aaaa", "v1")

	// Trashing the manifest takes its tag along (same deleted_at).
	if soft, err := pg.TrashRows(ctx, s.repo, models.TrashKindDockerManifest, []string{manifestID}, "bob"); err != nil || !soft {
		t.Fatalf("TrashRows manifest = %v, %v", soft, err)
	}

	// The cascaded tag cannot come back alone.
	if _, err := pg.RestoreTrash(ctx, models.TrashKindDockerTag, tagID); !errors.Is(err, ErrTrashManifestInTrash) {
		t.Fatalf("restore tag of trashed manifest = %v, want ErrTrashManifestInTrash", err)
	}

	// Restoring the manifest revives the tag.
	if _, err := pg.RestoreTrash(ctx, models.TrashKindDockerManifest, manifestID); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := pg.GetDB().
		QueryRowContext(ctx, `SELECT COUNT(*) FROM docker_tags WHERE id = $1 AND deleted_at IS NULL`, tagID).
		Scan(&n); err != nil ||
		n != 1 {
		t.Fatalf("tag live after manifest restore: %d, %v", n, err)
	}

	// A tag trashed on its own restores while its manifest is live.
	if soft, err := pg.TrashRows(ctx, s.repo, models.TrashKindDockerTag, []string{tagID}, "bob"); err != nil || !soft {
		t.Fatalf("TrashRows tag = %v, %v", soft, err)
	}

	if _, err := pg.RestoreTrash(ctx, models.TrashKindDockerTag, tagID); err != nil {
		t.Fatalf("restore tag with live manifest = %v", err)
	}
}

// A layer shared with another image can be deleted from an image whose manifest
// is in the trash. Restoring the manifest gives the image its layer back.
func TestRestoreDockerManifestRelinksBlobs(t *testing.T) {
	const imageA, imageB = "team-a/app", "team-b/app"

	pg := newQuotaTestDB(t, 8)
	pg.SetTrashRetentionDays(7)

	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "trash-dlayer", "docker")
	shared := "sha256:" + strings.Repeat("aa", 32)
	unlinked := "sha256:" + strings.Repeat("bb", 32)

	pushDockerBlob(t, pg, s.repo, shared, imageA)
	linkDockerBlob(t, pg, s.repo, shared, imageB)
	pushDockerBlob(t, pg, s.repo, unlinked, imageA)
	pushDockerManifest(t, pg, s.repo, imageA, "sha256:"+strings.Repeat("11", 32), shared)
	pushDockerManifest(t, pg, s.repo, imageA, "sha256:"+strings.Repeat("22", 32), unlinked)
	deleteDockerBlobLinks(t, pg, s.repo, unlinked) // predates docker_blob_images

	ids := []string{
		s.queryID(`SELECT id FROM docker_manifests WHERE repository_id = $1 ORDER BY digest LIMIT 1`, s.repo),
		s.queryID(`SELECT id FROM docker_manifests WHERE repository_id = $1 ORDER BY digest DESC LIMIT 1`, s.repo),
	}
	if soft, err := pg.TrashRows(ctx, s.repo, models.TrashKindDockerManifest, ids, "bob"); err != nil || !soft {
		t.Fatalf("TrashRows = %v, %v", soft, err)
	}

	if got, err := pg.DeleteDockerBlobFromImage(ctx, s.repo, imageA, shared); err != nil || got != DockerBlobUnlinked {
		t.Fatalf("DeleteDockerBlobFromImage = %d, %v; want %d", got, err, DockerBlobUnlinked)
	}

	for _, id := range ids {
		if _, err := pg.RestoreTrash(ctx, models.TrashKindDockerManifest, id); err != nil {
			t.Fatalf("RestoreTrash: %v", err)
		}
	}

	for _, tt := range []struct{ name, image, digest string }{
		{"shared layer in the restored image", imageA, shared},
		{"shared layer in the other image", imageB, shared},
		{"layer without links in the restored image", imageA, unlinked},
		{"layer without links in the other image", imageB, unlinked},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if ok, err := pg.DockerBlobVisible(ctx, s.repo, tt.image, tt.digest); err != nil || !ok {
				t.Errorf("visible = %v, %v; want true", ok, err)
			}
		})
	}
}

// A blob delete that found no live manifest and a restore of that manifest at
// the same time: the restore waits, so the link the delete removes comes back.
func TestRestoreDockerManifestWaitsForBlobDelete(t *testing.T) {
	const imageA, imageB = "team-a/app", "team-b/app"

	pg := newQuotaTestDB(t, 8)
	pg.SetTrashRetentionDays(7)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s := newQuotaSeeder(t, pg, "trash-drace", "docker")
	layer := "sha256:" + strings.Repeat("aa", 32)

	pushDockerBlob(t, pg, s.repo, layer, imageA)
	linkDockerBlob(t, pg, s.repo, layer, imageB)
	pushDockerManifest(t, pg, s.repo, imageA, "sha256:"+strings.Repeat("11", 32), layer)

	id := s.queryID(`SELECT id FROM docker_manifests WHERE repository_id = $1`, s.repo)
	if soft, err := pg.TrashRows(ctx, s.repo, models.TrashKindDockerManifest, []string{id}, "bob"); err != nil || !soft {
		t.Fatalf("TrashRows = %v, %v", soft, err)
	}

	// The delete holds the repository's lock and has checked the references.
	tx, err := pg.beginDockerGCTx(ctx, s.repo)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	restored := make(chan error, 1)
	go func() {
		_, err := pg.RestoreTrash(ctx, models.TrashKindDockerManifest, id)
		restored <- err
	}()

	for waiting := false; !waiting; {
		select {
		case err := <-restored:
			t.Fatalf("the restore did not wait for the blob delete: %v", err)
		case <-time.After(10 * time.Millisecond):
		}

		if err := pg.GetDB().QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			   AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := tx.Exec(ctx,
		`DELETE FROM docker_blob_images WHERE repository_id = $1 AND image = $2 AND digest = $3`, s.repo, imageA, layer); err != nil {
		t.Fatal(err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-restored; err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}

	if ok, err := pg.DockerBlobVisible(ctx, s.repo, imageA, layer); err != nil || !ok {
		t.Errorf("layer visible to the restored image = %v, %v; want true", ok, err)
	}
}
