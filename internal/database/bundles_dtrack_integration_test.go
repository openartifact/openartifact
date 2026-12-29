// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openartifact/openartifact/internal/database/models"
)

// With the smallest pool, two pushes holding their locks must still reach the
// database.
func TestBundlePushLockLeavesConnectionsForItsHolder(t *testing.T) {
	pg := newQuotaTestDB(t, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var wg sync.WaitGroup

	for _, name := range []string{"one", "two"} {
		wg.Go(func() {
			assert.NoError(t, pg.WithBundlePushLock(ctx, name, func(ctx context.Context) error {
				time.Sleep(100 * time.Millisecond)

				_, err := pg.HasLaterSealedBundle(ctx, &models.ReleaseBundle{
					ID: "00000000-0000-0000-0000-000000000000", Name: name, CreatedAt: time.Now(),
				})

				return err
			}))
		})
	}

	wg.Wait()
}

func TestBundlePushLockSurvivesTheIdleTransactionTimeout(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()
	ctx := context.Background()

	var name string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name))
	_, err := db.ExecContext(ctx, `ALTER DATABASE `+name+` SET idle_in_transaction_session_timeout = '200ms'`)
	require.NoError(t, err)
	db.SetMaxIdleConns(0) // new sessions take the setting

	err = pg.WithBundlePushLock(ctx, "held", func(ctx context.Context) error {
		time.Sleep(600 * time.Millisecond)

		var free bool
		if err := db.QueryRowContext(ctx,
			`SELECT pg_try_advisory_xact_lock(hashtextextended('bundle-push:' || 'held', 0))`).Scan(&free); err != nil {
			return err
		}

		assert.False(t, free, "the lock was dropped while its holder ran")

		return nil
	})
	require.NoError(t, err)
}

func TestBundleItemArtifactKeepsTheTagTheItemNames(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repo := &models.Repository{ID: seedRepo(t, pg.GetDB(), "imgs", "docker"), Name: "imgs", Format: "docker"}
	digest := "sha256:" + strings.Repeat("a", 64)

	pushDockerManifest(t, pg, repo.ID, "app", digest, "sha256:"+strings.Repeat("b", 64))

	for _, tag := range []string{"1.0", "latest"} {
		require.NoError(t, pg.UpsertDockerTag(ctx, &models.DockerTag{
			RepositoryID: repo.ID, Image: "app", Name: tag, ManifestDigest: digest,
		}))
	}

	for path, want := range map[string]string{
		"imgs/app:latest":    "imgs/app@latest",
		"imgs/app:1.0":       "imgs/app@1.0",
		"imgs/app@" + digest: "imgs/app@1.0",
	} {
		art, err := pg.BundleItemArtifact(ctx, repo, "docker", strings.Repeat("a", 64), path)
		require.NoError(t, err)
		require.NotNil(t, art, path)
		assert.Equal(t, want, art.ArtifactID, path)
	}
}

// The companion files of a snapshot jar are those of its own build.
func TestBundleItemArtifactListsTheFilesOfThePinnedBuild(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repoID := seedRepo(t, pg.GetDB(), "snapshots", "maven")

	for _, build := range []string{"1", "2"} {
		for _, ext := range []string{"jar", "pom"} {
			file := "app-1.0-" + build + "." + ext
			seedPackageFile(t, pg, packageSeed{
				repo: repoID, format: "maven", name: "g:app", version: "1.0-SNAPSHOT",
				versionKey: "1.0-SNAPSHOT/" + build, filename: file, blobSeed: file, blobSize: 1,
			})
		}
	}

	var sha string
	require.NoError(t, pg.GetDB().QueryRowContext(ctx,
		`SELECT b.sha256 FROM package_files f JOIN blobs b ON b.id = f.blob_id
		  WHERE f.repository_id = $1 AND f.filename = 'app-1.0-2.jar'`, repoID).Scan(&sha))

	art, err := pg.BundleItemArtifact(ctx, &models.Repository{ID: repoID, Name: "snapshots", Format: "maven"},
		"maven", sha, "app-1.0-2.jar")
	require.NoError(t, err)
	require.NotNil(t, art)

	var names []string
	for _, f := range art.Files {
		names = append(names, f.Filename)
	}

	assert.Equal(t, []string{"app-1.0-2.jar", "app-1.0-2.pom"}, names)
}
