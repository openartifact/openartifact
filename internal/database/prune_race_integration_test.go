// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// settleAgainstUpload returns once the operation running in the background has
// either finished (it did not wait for the uploader, so it decided on a
// snapshot that cannot see the upload) or is waiting for a lock of the test
// database (it waits for the uploader to commit). It returns whether the
// operation finished, and its result when it did.
func settleAgainstUpload(t *testing.T, pg *PostgresDB, done <-chan error) (bool, error) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return true, err
		default:
		}

		if countRows(t, pg, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			return false, nil
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatal("the operation neither finished nor waited for the uploader's lock")

	return false, nil
}

// startUpload writes file b into the live version of the package a was written
// to, in a transaction left open: the uploader's rows are uncommitted, which is
// all a concurrent delete can see of them.
func startUpload(t *testing.T, pg *PostgresDB, repo, b string) func() {
	t.Helper()

	ctx := context.Background()

	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin upload: %v", err)
	}

	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	_, err = pg.writePackageTx(ctx, pg.q.WithTx(tx), &PackageWrite{
		RepoID: repo, Format: "maven", Name: "org.acme:lib", NameKey: "org.acme:lib",
		Version: "1.0", VersionKey: "1.0",
		Files: []FileWrite{{Path: b, Filename: b}},
	}, []*string{nil}, []byte(`{}`), []byte(`{}`))
	if err != nil {
		t.Fatalf("write upload: %v", err)
	}

	return func() {
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit upload: %v", err)
		}
	}
}

func seedFirstFile(t *testing.T, pg *PostgresDB, repo, filename string) string {
	t.Helper()

	return seedPackageFile(t, pg, packageSeed{
		repo: repo, format: "maven", name: "org.acme:lib", version: "1.0", filename: filename,
	})
}

// TestDeleteDoesNotPruneVersionOfConcurrentUpload: deleting the last committed
// file of a version while another upload adds a file to the same version must
// leave the version and the uploaded file alone. The emptiness check cannot see
// the uncommitted file; the prune has to wait for the uploader and then look.
func TestDeleteDoesNotPruneVersionOfConcurrentUpload(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	repo := seedRepo(t, pg.GetDB(), "prune-race", "maven")
	a := seedFirstFile(t, pg, repo, "lib-1.0.jar")
	commit := startUpload(t, pg, repo, "lib-1.0-sources.jar")

	done := make(chan error, 1)

	go func() {
		_, err := pg.deleteFiles(context.Background(), repo, []string{a})
		done <- err
	}()

	finished, opErr := settleAgainstUpload(t, pg, done)

	commit()

	if !finished {
		opErr = <-done
	}

	if opErr != nil {
		t.Fatalf("deleteFiles: %v", opErr)
	}

	if n := countRows(t, pg, `SELECT count(*) FROM package_files WHERE repository_id = $1 AND path = 'lib-1.0-sources.jar'`, repo); n != 1 {
		t.Errorf("uploaded file rows = %d, want 1: the prune cascaded it away", n)
	}

	if n := countRows(t, pg, `SELECT count(*) FROM package_versions WHERE repository_id = $1`, repo); n != 1 {
		t.Errorf("version rows = %d, want 1", n)
	}

	if n := countRows(t, pg, `SELECT count(*) FROM packages WHERE repository_id = $1`, repo); n != 1 {
		t.Errorf("package rows = %d, want 1", n)
	}
}

// TestTrashDoesNotStampVersionOfConcurrentUpload is the soft-delete variant:
// the version must not be trashed under a live file the uploader commits.
func TestTrashDoesNotStampVersionOfConcurrentUpload(t *testing.T) {
	registerFixtures(t)

	pg := newQuotaTestDB(t, 8)
	repo := seedRepo(t, pg.GetDB(), "trash-race", "maven")
	a := seedFirstFile(t, pg, repo, "lib-1.0.jar")
	commit := startUpload(t, pg, repo, "lib-1.0-sources.jar")

	done := make(chan error, 1)

	go func() {
		ctx := context.Background()

		tx, err := pg.GetDB().BeginTx(ctx, nil)
		if err != nil {
			done <- err
			return
		}

		defer func() { _ = tx.Rollback() }()

		if err := TrashFilesInTx(ctx, tx, repo, []string{a}, "admin"); err != nil {
			done <- err
			return
		}

		done <- tx.Commit()
	}()

	finished, opErr := settleAgainstUpload(t, pg, done)

	commit()

	if !finished {
		opErr = <-done
	}

	if opErr != nil {
		t.Fatalf("TrashFilesInTx: %v", opErr)
	}

	if n := countRows(t, pg, `SELECT count(*) FROM package_versions WHERE repository_id = $1 AND deleted_at IS NOT NULL`, repo); n != 0 {
		t.Errorf("trashed versions = %d, want 0: the version was stamped under the uploaded live file", n)
	}

	if n := countRows(
		t,
		pg,
		`SELECT count(*) FROM package_files WHERE repository_id = $1 AND path = 'lib-1.0-sources.jar' AND deleted_at IS NULL`,
		repo,
	); n != 1 {
		t.Errorf("live uploaded files = %d, want 1", n)
	}
}

// TestTrashWaitsForRestoreOfSameVersion: trashing the last live file of a
// version while another file of it is being restored must not trash the version
// under the restored file.
func TestTrashWaitsForRestoreOfSameVersion(t *testing.T) {
	registerFixtures(t)

	pg := newQuotaTestDB(t, 8)
	ctx := context.Background()
	repo := seedRepo(t, pg.GetDB(), "restore-race", "maven")
	live := seedFirstFile(t, pg, repo, "lib-1.0.jar")
	trashed := seedFirstFile(t, pg, repo, "lib-1.0-sources.jar")

	trash := func(id string) error {
		tx, err := pg.GetDB().BeginTx(ctx, nil)
		if err != nil {
			return err
		}

		defer func() { _ = tx.Rollback() }()

		if err := TrashFilesInTx(ctx, tx, repo, []string{id}, "admin"); err != nil {
			return err
		}

		return tx.Commit()
	}

	if err := trash(trashed); err != nil {
		t.Fatalf("trash the first file: %v", err)
	}

	restore, err := pg.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin restore: %v", err)
	}

	t.Cleanup(func() { _ = restore.Rollback() })

	if err := restoreFilesExec(ctx, restore, &models.TrashItem{
		Kind: models.TrashKindMaven, ID: trashed, RepositoryID: repo, Format: "maven",
	}); err != nil {
		t.Fatalf("restoreFilesExec: %v", err)
	}

	done := make(chan error, 1)

	go func() { done <- trash(live) }()

	finished, opErr := settleAgainstUpload(t, pg, done)

	if err := restore.Commit(); err != nil {
		t.Fatalf("commit restore: %v", err)
	}

	if !finished {
		opErr = <-done
	}

	if opErr != nil {
		t.Fatalf("trash during the restore: %v", opErr)
	}

	if n := countRows(t, pg, `SELECT count(*) FROM package_files f JOIN package_versions v ON v.id = f.version_id
		WHERE f.repository_id = $1 AND f.deleted_at IS NULL AND v.deleted_at IS NOT NULL`, repo); n != 0 {
		t.Errorf("live files in a trashed version = %d, want 0", n)
	}
}

// TestDeleteRacesUploadOfSamePath: deletes and uploads of one path take their
// locks in the same order, so PostgreSQL never has to abort one of them.
func TestDeleteRacesUploadOfSamePath(t *testing.T) {
	registerFixtures(t)

	pg := newQuotaTestDB(t, 16)
	ctx := context.Background()

	const path = "lib-1.0.jar"

	upload := func(repo string) error {
		tx, err := pg.pool.Begin(ctx)
		if err != nil {
			return err
		}

		defer func() { _ = tx.Rollback(ctx) }()

		_, err = pg.writePackageTx(ctx, pg.q.WithTx(tx), &PackageWrite{
			RepoID: repo, Format: "maven", Name: "org.acme:lib", NameKey: "org.acme:lib",
			Version: "1.0", VersionKey: "1.0",
			Files: []FileWrite{{Path: path, Filename: path}},
		}, []*string{nil}, []byte(`{}`), []byte(`{}`))
		if errors.Is(err, ErrDuplicate) {
			return nil
		}

		if err != nil {
			return err
		}

		return tx.Commit(ctx)
	}

	deletes := map[string]func(repo, id string) error{
		"delete files": func(repo, id string) error {
			_, err := pg.deleteFiles(ctx, repo, []string{id})
			return err
		},
		"delete live files": func(repo, id string) error {
			_, err := pg.deleteLiveFiles(ctx, repo, nil, []string{id})
			return err
		},
		"delete live file": func(_, id string) error { return pg.deleteLiveFile(ctx, id) },
		"hard delete": func(repo, id string) error {
			_, err := pg.HardDeleteFiles(ctx, repo, []string{id})
			return err
		},
		"trash": func(repo, id string) error {
			_, err := pg.TrashRows(ctx, repo, models.TrashKindMaven, []string{id}, "admin")
			return err
		},
	}

	for name, remove := range deletes {
		t.Run(name, func(t *testing.T) {
			repo := seedRepo(t, pg.GetDB(), "race-"+strings.ReplaceAll(name, " ", "-"), "maven")

			for round := range 60 {
				if err := upload(repo); err != nil {
					t.Fatalf("round %d: seed: %v", round, err)
				}

				var id string
				if err := pg.GetDB().QueryRowContext(ctx,
					`SELECT id FROM package_files WHERE repository_id = $1 AND path = $2 AND deleted_at IS NULL`,
					repo, path).Scan(&id); err != nil {
					t.Fatalf("round %d: find file: %v", round, err)
				}

				var (
					wg             sync.WaitGroup
					upErr, downErr error
				)

				wg.Go(func() { upErr = upload(repo) })
				wg.Go(func() { downErr = remove(repo, id) })
				wg.Wait()

				if upErr != nil || downErr != nil {
					t.Fatalf("round %d: upload: %v, delete: %v", round, upErr, downErr)
				}
			}
		})
	}
}
