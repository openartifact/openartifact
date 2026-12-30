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

	for name, pattern := range map[string]string{"quay-abc-read": `a\.b/c/.*`, "mine": `a\.b/c/.*`} {
		if _, err := pg.GetDB().ExecContext(ctx, `INSERT INTO permission_targets (name, repository_filter, path_pattern, actions)
			VALUES ($1, 'r', $2, '{read}')`, name, pattern); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := pg.GetDB().ExecContext(ctx, string(script)); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]string{
		"quay-abc-read": `a\.b/c/(manifests|blobs|tags|referrers)(/.*)?`,
		"mine":          `a\.b/c/.*`,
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
