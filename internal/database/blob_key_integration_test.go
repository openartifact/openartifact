// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/openartifact/openartifact/migrations"
)

// Migration 065 repairs stored blobs rows and keeps later writes keyed by the
// digest, whatever key the writer passes.
func TestBlobKeyIsTheDigest(t *testing.T) {
	db := scratchDB(t)
	ctx := context.Background()

	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	before := fstest.MapFS{}

	for _, e := range entries {
		if e.Name() >= "065" || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}

		data, err := fs.ReadFile(migrations.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}

		before[e.Name()] = &fstest.MapFile{Data: data}
	}

	if err := newMigratorWithFS(db, before).Apply(ctx); err != nil {
		t.Fatalf("Apply up to 064: %v", err)
	}

	stored, written, other := strings.Repeat("a", 64), strings.Repeat("b", 64), "not-a-digest"
	insert := `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES ($1, 1, 'some/path')`

	mustExec(t, db, insert, stored)
	// A row older than the digest check constraint: the repair leaves it alone.
	mustExec(t, db, `ALTER TABLE blobs DROP CONSTRAINT blobs_sha256_hex`)
	mustExec(t, db, insert, other)
	mustExec(t, db, `ALTER TABLE blobs ADD CONSTRAINT blobs_sha256_hex CHECK (sha256 ~ '^[0-9a-f]{64}$') NOT VALID`)

	if err := NewMigrator(db).Apply(ctx); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	mustExec(t, db, insert, written)

	key := func(sha string) string {
		return mustScan[string](t, db, `SELECT blob_key FROM blobs WHERE sha256 = $1`, sha)
	}

	for sha, want := range map[string]string{stored: stored, written: written, other: "some/path"} {
		if got := key(sha); got != want {
			t.Errorf("blob_key of %s = %q, want %q", sha, got, want)
		}
	}

	mustExec(t, db, `UPDATE blobs SET blob_key = 'some/path' WHERE sha256 = $1`, stored)

	if got := key(stored); got != stored {
		t.Errorf("blob_key after an update = %q, want %q", got, stored)
	}
}
