// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"os"
	"testing"
)

// The migration narrows the image targets of the Quay API to their own image and
// leaves other targets alone.
func TestQuayImageTargetMigration(t *testing.T) {
	pg := newQuotaTestDB(t, 5)
	ctx := context.Background()

	script, err := os.ReadFile("../../migrations/076_quay_image_targets.sql")
	if err != nil {
		t.Fatal(err)
	}

	repo := newQuotaRepo(t, pg, "quay-images", 0, 0)
	ids := map[string]string{}

	// "quay-reports-read" is an administrator's own target with a name like the
	// API's: no Quay repository links it.
	for _, name := range []string{"linked-read", "linked-write", "quay-reports-read"} {
		var id string
		if err := pg.GetDB().QueryRowContext(ctx, `INSERT INTO permission_targets (name, repository_filter, path_pattern, actions)
			VALUES ($1, 'r', $2, '{read}') RETURNING id`, name, `a\.b/c/.*`).Scan(&id); err != nil {
			t.Fatal(err)
		}

		ids[name] = id
	}

	if _, err := pg.GetDB().ExecContext(ctx, `INSERT INTO quay_repositories (repository_id, name, read_target_id, write_target_id)
		SELECT $1, 'c', $2, $3`, repo, ids["linked-read"], ids["linked-write"]); err != nil {
		t.Fatal(err)
	}

	if _, err := pg.GetDB().ExecContext(ctx, string(script)); err != nil {
		t.Fatal(err)
	}

	const narrowed = `a\.b/c/((manifests|blobs|tags|referrers)(/[^/]*)?|blobs/uploads/[^/]*)`

	for name, want := range map[string]string{
		"linked-read":       narrowed,
		"linked-write":      narrowed,
		"quay-reports-read": `a\.b/c/.*`,
	} {
		var got string
		if err := pg.GetDB().
			QueryRowContext(ctx, `SELECT path_pattern FROM permission_targets WHERE name = $1`, name).
			Scan(&got); err != nil {
			t.Fatal(err)
		}

		if got != want {
			t.Errorf("%s: pattern = %q, want %q", name, got, want)
		}
	}
}
