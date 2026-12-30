// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/migrations"
)

// quayFixture creates a repository holding one Quay image, robot and team.
func quayFixture(t *testing.T, db *database.PostgresDB, name string) *models.Repository {
	t.Helper()

	ctx := context.Background()
	repo := scanPolicyRepo(t, db, name)

	if _, err := db.CreateQuayRepository(ctx, database.QuayRepositorySpec{
		ID:           "0b6f6f0e-1111-4222-8333-444455556666",
		RepositoryID: repo.ID,
		Name:         "app",
		ReadTarget: models.PermissionTarget{
			Name: "quay-0b6f6f0e-1111-4222-8333-444455556666-read", RepositoryFilter: name, PathPattern: "app/.*",
			Actions: []string{"read"},
		},
		WriteTarget: models.PermissionTarget{
			Name: "quay-0b6f6f0e-1111-4222-8333-444455556666-write", RepositoryFilter: name, PathPattern: "app/.*",
			Actions: []string{"read", "write"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.CreateQuayRobot(ctx, database.QuayRobotSpec{
		ID: "1b6f6f0e-1111-4222-8333-444455556666", RepositoryID: repo.ID, Name: "ci",
		Username: "quay-robot-0123456789ab", TokenKind: "deploy", TokenName: "quay robot",
		TokenHash: name + "-hash", TokenEnc: "sealed",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.CreateQuayTeam(ctx, repo.ID, "owners", "quay-team-0123456789ab"); err != nil {
		t.Fatal(err)
	}

	return repo
}

// quayLeftovers counts the robot accounts, tokens, team groups and permission
// targets that carry the names of quayFixture.
func quayLeftovers(t *testing.T, db *database.PostgresDB) int {
	t.Helper()

	var n int
	if err := db.GetDB().QueryRowContext(context.Background(), `SELECT
		(SELECT count(*) FROM auth_users WHERE username = 'quay-robot-0123456789ab')
		+ (SELECT count(*) FROM auth_tokens WHERE name = 'quay robot')
		+ (SELECT count(*) FROM auth_groups WHERE name = 'quay-team-0123456789ab')
		+ (SELECT count(*) FROM permission_targets WHERE name LIKE 'quay-0b6f6f0e-%')`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

const quayFixtureObjects = 5

func TestDeletingARepositoryDeletesItsQuayState(t *testing.T) {
	ctx := context.Background()

	for name, remove := range map[string]func(t *testing.T, db *database.PostgresDB, id string){
		"deleted": func(t *testing.T, db *database.PostgresDB, id string) {
			t.Helper()

			if err := db.DeleteRepository(ctx, id); err != nil {
				t.Fatal(err)
			}
		},
		"purged from the trash": func(t *testing.T, db *database.PostgresDB, id string) {
			t.Helper()

			if _, err := db.GetDB().ExecContext(ctx,
				`UPDATE repositories SET trash_retention_days = 7 WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}

			if soft, err := db.TrashRepository(ctx, id, "test"); err != nil || !soft {
				t.Fatalf("trash = %v, %v", soft, err)
			}

			// The trash keeps everything, so that a restore brings it back.
			if got := quayLeftovers(t, db); got != quayFixtureObjects {
				t.Fatalf("objects in the trash = %d, want %d", got, quayFixtureObjects)
			}

			if _, err := db.PurgeTrash(ctx, models.TrashKindRepository, id); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := freshPostgres(t, 5)
			repo := quayFixture(t, db, "quay-org")

			remove(t, db, repo.ID)

			if got := quayLeftovers(t, db); got != 0 {
				t.Fatalf("%d Quay objects left", got)
			}
		})
	}
}

func TestMigrationRemovesOrphanedQuayObjects(t *testing.T) {
	ctx := context.Background()
	db := freshPostgres(t, 5)
	repo := quayFixture(t, db, "quay-org")

	// Objects an administrator made, two of them with look-alike names.
	for _, query := range []string{
		`INSERT INTO auth_users (username, full_name, kind) VALUES ('quay-robot-ba9876543210', 'CI', 'service_account')`,
		`INSERT INTO auth_groups (name, description) VALUES ('quay-team-ba9876543210', 'Release managers')`,
		`INSERT INTO permission_targets (name, repository_filter, path_pattern, actions) VALUES ('quay-mirror-read', 'x', 'x', '{read}')`,
	} {
		if _, err := db.GetDB().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}

	script, err := migrations.FS.ReadFile("077_quay_orphans.sql")
	if err != nil {
		t.Fatal(err)
	}

	run := func() {
		t.Helper()

		if _, err := db.GetDB().ExecContext(ctx, string(script)); err != nil {
			t.Fatal(err)
		}
	}

	run()

	if got := quayLeftovers(t, db); got != quayFixtureObjects {
		t.Fatalf("objects with a Quay record = %d, want %d", got, quayFixtureObjects)
	}

	// The repository goes and leaves them behind.
	if _, err := db.GetDB().ExecContext(ctx, `DELETE FROM repositories WHERE id = $1`, repo.ID); err != nil {
		t.Fatal(err)
	}

	run()

	if got := quayLeftovers(t, db); got != 0 {
		t.Fatalf("%d orphans left", got)
	}

	var kept int
	if err := db.GetDB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM auth_users WHERE username = 'quay-robot-ba9876543210')
		+ (SELECT count(*) FROM auth_groups WHERE name = 'quay-team-ba9876543210')
		+ (SELECT count(*) FROM permission_targets WHERE name = 'quay-mirror-read')`).Scan(&kept); err != nil {
		t.Fatal(err)
	}

	if kept != 3 {
		t.Fatalf("administrator's objects left = %d, want 3", kept)
	}
}
