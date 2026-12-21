// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// upstreamRepo creates a proxy repository with stored credentials and returns
// it with the upstream a fetch from it records.
func upstreamRepo(t *testing.T, pg *PostgresDB, name string) (*models.Repository, models.ProxyUpstream) {
	t.Helper()

	project := mustScan[string](t, pg.GetDB(), `INSERT INTO projects (name, slug) VALUES ($1, $1) RETURNING id`, "p-"+name)
	up := models.ProxyUpstream{URL: "https://old.example/maven2", Username: "svc", PasswordEnc: "enc-old"}
	repo := &models.Repository{
		Name: name, Format: "maven", RepoType: "proxy", ProjectID: &project,
		UpstreamURL: up.URL, UpstreamUsername: up.Username, UpstreamPasswordEnc: up.PasswordEnc,
	}

	if err := pg.CreateRepository(context.Background(), repo); err != nil {
		t.Fatalf("CreateRepository: %v", err)
	}

	return repo, up
}

// cachedFrom is a cached file, or a cached 404 when blob is empty, from up.
func cachedFrom(repoID, key, blob string, up models.ProxyUpstream) *models.ProxyCacheEntry {
	e := &models.ProxyCacheEntry{
		RepositoryID: repoID, CacheKey: key, BlobKey: blob, StatusCode: http.StatusOK,
		ExpiresAt: time.Now().Add(time.Hour), Upstream: up,
	}
	if blob == "" {
		e.StatusCode = http.StatusNotFound
	}

	return e
}

func proxyRows(t *testing.T, pg *PostgresDB, repoID string) int {
	t.Helper()

	return countRows(t, pg, `SELECT count(*) FROM proxy_cache_entries WHERE repository_id = $1`, repoID)
}

// Whatever part of the upstream changed, a file or 404 from before the change
// is not recorded, and one from the current upstream is.
func TestAProxyCacheWriteFromAFormerUpstreamIsDropped(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()

	for name, change := range map[string]func(*models.Repository){
		"url":                 func(r *models.Repository) { r.UpstreamURL = "https://new.example/maven2" },
		"username":            func(r *models.Repository) { r.UpstreamUsername = "svc2" },
		"password":            func(r *models.Repository) { r.UpstreamPasswordEnc = "enc-new" },
		"credentials-removed": func(r *models.Repository) { r.UpstreamUsername, r.UpstreamPasswordEnc = "", "" },
	} {
		t.Run(name, func(t *testing.T) {
			repo, former := upstreamRepo(t, pg, "upstream-"+name)
			change(repo)

			if err := pg.UpdateRepository(ctx, repo); err != nil {
				t.Fatalf("UpdateRepository: %v", err)
			}

			for _, blob := range []string{"blob", ""} {
				late := cachedFrom(repo.ID, "late"+blob, blob, former)
				if err := pg.UpsertProxyCacheEntry(ctx, late); err != nil || late.ID != "" {
					t.Errorf("late write (blob %q): id %q, error %v, want neither", blob, late.ID, err)
				}
			}

			if n := proxyRows(t, pg, repo.ID); n != 0 {
				t.Errorf("%d entries of the former upstream recorded, want 0", n)
			}

			current := models.ProxyUpstream{URL: repo.UpstreamURL, Username: repo.UpstreamUsername, PasswordEnc: repo.UpstreamPasswordEnc}
			for _, blob := range []string{"blob", ""} {
				if err := pg.UpsertProxyCacheEntry(ctx, cachedFrom(repo.ID, "now"+blob, blob, current)); err != nil {
					t.Fatalf("UpsertProxyCacheEntry: %v", err)
				}
			}

			if n := proxyRows(t, pg, repo.ID); n != 2 {
				t.Errorf("%d entries of the current upstream recorded, want 2", n)
			}
		})
	}
}

// A cache write and an upstream change that run at the same time wait for each
// other, and no entry of the former upstream is left whichever comes first.
func TestAProxyCacheWriteRacingAnUpstreamChange(t *testing.T) {
	pg := newQuotaTestDB(t, 6)
	ctx := context.Background()

	// settle starts the second operation while the first holds an uncommitted
	// transaction, checks that it waits, commits and returns the entries left.
	settle := func(t *testing.T, repo *models.Repository, commit, second func() error) int {
		t.Helper()

		done := make(chan error, 1)

		go func() { done <- second() }()

		if finished, err := settleAgainstUpload(t, pg, done); finished {
			t.Fatalf("the second operation did not wait for the first (error %v)", err)
		}

		if err := commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}

		if err := <-done; err != nil {
			t.Fatalf("second operation: %v", err)
		}

		return proxyRows(t, pg, repo.ID)
	}

	t.Run("write first", func(t *testing.T) {
		repo, former := upstreamRepo(t, pg, "write-first")
		repo.UpstreamURL = "https://new.example/maven2"

		tx, err := pg.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		defer func() { _ = tx.Rollback(ctx) }()

		writer := &ProxyCacheStore{&core{q: pg.q.WithTx(tx)}}
		if err := writer.UpsertProxyCacheEntry(ctx, cachedFrom(repo.ID, "a.jar", "blob", former)); err != nil {
			t.Fatalf("UpsertProxyCacheEntry: %v", err)
		}

		n := settle(t, repo, func() error { return tx.Commit(ctx) }, func() error { return pg.UpdateRepository(ctx, repo) })
		if n != 0 {
			t.Errorf("%d entries of the former upstream left, want 0", n)
		}
	})

	t.Run("change first", func(t *testing.T) {
		repo, former := upstreamRepo(t, pg, "change-first")
		repo.UpstreamURL = "https://new.example/maven2"

		tx, err := pg.GetDB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		defer func() { _ = tx.Rollback() }()

		if err := updateRepositoryRow(ctx, tx, repo, rowWrites{project: true, upstreamProxy: true}); err != nil {
			t.Fatalf("updateRepositoryRow: %v", err)
		}

		n := settle(t, repo, tx.Commit, func() error {
			return pg.UpsertProxyCacheEntry(ctx, cachedFrom(repo.ID, "a.jar", "blob", former))
		})
		if n != 0 {
			t.Errorf("%d entries of the former upstream left, want 0", n)
		}
	})
}

// Deleting a cache row by its ID leaves the row alone that took its key after
// an upstream change.
func TestDeleteProxyCacheEntryByIDKeepsALaterRow(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repo, former := upstreamRepo(t, pg, "delete-by-id")

	old := cachedFrom(repo.ID, "key", "blob", former)
	if err := pg.UpsertProxyCacheEntry(ctx, old); err != nil {
		t.Fatalf("UpsertProxyCacheEntry: %v", err)
	}

	repo.UpstreamURL = "https://new.example/maven2"
	if err := pg.UpdateRepository(ctx, repo); err != nil {
		t.Fatalf("UpdateRepository: %v", err)
	}

	current := models.ProxyUpstream{URL: repo.UpstreamURL, Username: repo.UpstreamUsername, PasswordEnc: repo.UpstreamPasswordEnc}

	later := cachedFrom(repo.ID, "key", "blob", current)
	if err := pg.UpsertProxyCacheEntry(ctx, later); err != nil {
		t.Fatalf("UpsertProxyCacheEntry: %v", err)
	}

	for _, step := range []struct {
		id   string
		left int
	}{{old.ID, 1}, {later.ID, 0}} {
		if err := pg.DeleteProxyCacheEntryByID(ctx, step.id); err != nil {
			t.Fatalf("DeleteProxyCacheEntryByID: %v", err)
		}

		if n := proxyRows(t, pg, repo.ID); n != step.left {
			t.Errorf("%d rows left after deleting %s, want %d", n, step.id, step.left)
		}
	}
}
