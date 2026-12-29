// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

// waitForRow polls until query counts a row, failing if early delivers first.
func waitForRow(t *testing.T, s *dockerSeed, what string, early <-chan error, query string) {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); s.count(query) == 0; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-early:
			t.Fatalf("finished while waiting for %s: %v", what, err)
		default:
		}

		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A pin or a tag written while registry GC is between judging a manifest and
// deleting it waits for the delete.
func TestDockerGCBlocksPinsAndTagsUntilItsDeleteCommits(t *testing.T) {
	ctx := context.Background()
	target := digestFor("target")

	cases := []struct {
		name  string
		write func(s *dockerSeed, sha string) error
		check func(t *testing.T, s *dockerSeed, err error)
	}{
		{
			name: "a release bundle pin is refused once the manifest is gone",
			write: func(s *dockerSeed, sha string) error {
				b := &models.ReleaseBundle{Name: "shop", Version: "1", State: models.BundleStateDraft, CreatedBy: "admin"}
				if err := s.pg.CreateReleaseBundle(ctx, b); err != nil {
					return err
				}

				// Another spelling of the id must wait for the same lock.
				repoID := strings.ToUpper(strings.ReplaceAll(s.repo.ID, "-", ""))

				return s.pg.AddBundleItems(ctx, b.ID, []*models.ReleaseBundleItem{{
					SourceRepoID: repoID, SHA256: sha, ArtifactPath: "app@" + target, Format: "docker",
				}})
			},
			check: func(t *testing.T, s *dockerSeed, err error) {
				t.Helper()

				if !errors.Is(err, database.ErrBundleItemNotStored) {
					t.Errorf("AddBundleItems = %v, want ErrBundleItemNotStored", err)
				}

				if n := s.count(`SELECT COUNT(*) FROM release_bundle_items`); n != 0 {
					t.Errorf("%d items pin a deleted manifest", n)
				}
			},
		},
		{
			name: "a tag lands after the delete",
			write: func(s *dockerSeed, _ string) error {
				return s.pg.UpsertDockerTag(
					ctx,
					&models.DockerTag{RepositoryID: s.repo.ID, Image: "app", Name: "v1", ManifestDigest: target},
				)
			},
			check: func(t *testing.T, s *dockerSeed, err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}

				// GC drops the tags of what it deletes: one written before its
				// commit would be gone.
				if n := s.count(`SELECT COUNT(*) FROM docker_tags WHERE repository_id = $1`, s.repo.ID); n != 1 {
					t.Errorf("tags = %d, want 1", n)
				}
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := newDockerSeed(t, "gc-interleave")
			sha := s.manifest("app", target, "", nil)
			s.exec(`INSERT INTO docker_manifest_refs (manifest_id, repository_id, image, kind, digest)
			        SELECT id, repository_id, image, 'indexed', '' FROM docker_manifests WHERE repository_id = $1`, s.repo.ID)

			var id string
			if err := s.pg.GetDB().
				QueryRowContext(ctx, `SELECT id FROM docker_manifests WHERE repository_id = $1`, s.repo.ID).
				Scan(&id); err != nil {
				t.Fatal(err)
			}

			// A lock on the manifest's ref row stops the delete at its cascade,
			// after the manifest has been judged.
			hold, err := s.pg.GetDB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback() }()

			if _, err := hold.ExecContext(ctx, `SELECT 1 FROM docker_manifest_refs WHERE manifest_id = $1 FOR UPDATE`, id); err != nil {
				t.Fatal(err)
			}

			gcDone := make(chan error, 1)

			go func() {
				deleted, err := s.pg.DeleteDockerManifestsForGC(ctx, s.repo.ID, []string{id}, time.Hour)
				if err == nil && len(deleted) != 1 {
					err = errors.New("manifest was not deleted")
				}
				gcDone <- err
			}()

			waitForRow(t, s, "the delete to block", nil, `SELECT COUNT(*) FROM pg_stat_activity
			  WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%DeleteDockerManifestsForGC%'`)

			written := make(chan error, 1)

			go func() { written <- tt.write(s, sha) }()

			waitForRow(t, s, "the write to block", written, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)

			if err := hold.Rollback(); err != nil {
				t.Fatal(err)
			}

			if err := <-gcDone; err != nil {
				t.Fatal(err)
			}

			tt.check(t, s, <-written)
		})
	}
}
