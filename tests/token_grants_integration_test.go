// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/migrations"
)

// adminGrant makes userID a global admin through a target of its own.
func (f tokenFixture) adminGrant(t *testing.T, name, principalType, principalID string) *models.PermissionTarget {
	t.Helper()

	ctx := context.Background()

	target, err := f.db.CreatePermissionTarget(ctx, &models.PermissionTarget{
		Name: name, RepositoryFilter: ".*", PathPattern: ".*", Actions: []string{"manage"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := f.db.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
		PermissionTargetID: target.ID, PrincipalType: principalType, PrincipalID: principalID,
	}); err != nil {
		t.Fatal(err)
	}

	return target
}

func TestProjectTokenAdminGrantWithdrawn(t *testing.T) {
	ctx := context.Background()
	narrow := "libs/.*"

	tests := map[string]func(f tokenFixture, target, admin string) error{
		"assignment deleted": func(f tokenFixture, target, admin string) error {
			return f.db.DeletePermissionAssignment(ctx, target, "user", admin)
		},
		"target narrowed": func(f tokenFixture, target, _ string) error {
			_, err := f.db.PatchPermissionTarget(ctx, target, database.PermissionTargetPatch{PathPattern: &narrow})

			return err
		},
		"target deleted": func(f tokenFixture, target, _ string) error {
			return f.db.DeletePermissionTarget(ctx, target)
		},
	}

	for name, withdraw := range tests {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)

			// A second admin, so the first one is not the last.
			f.adminGrant(t, "other-admins", "user", f.owner.ID)

			admin, err := f.db.CreateUser(ctx, &models.User{Username: "tk-admin"})
			if err != nil {
				t.Fatal(err)
			}

			target := f.adminGrant(t, "admins", "user", admin.ID)

			secret, _, err := f.mint(t, admin.ID, "admin-ci", 0)
			if err != nil {
				t.Fatal(err)
			}

			if !f.alive(t, secret) {
				t.Fatal("fresh token is not usable")
			}

			if err := withdraw(f, target.ID, admin.ID); err != nil {
				t.Fatal(err)
			}

			if f.alive(t, secret) {
				t.Fatal("token survived its creator's admin grant")
			}
		})
	}
}

// Who counts as a global admin is what the permission evaluator says, however
// the patterns are spelled.
func TestProjectTokenAdminPatternSpellings(t *testing.T) {
	ctx := context.Background()

	for _, tt := range []struct {
		name, repo, path string
		admin            bool
	}{
		{"dot star", ".*", ".*", true},
		{"asterisk", "*", "*", true},
		{"anchored", "^.*$", "^.*$", true},
		{"grouped", "(.*)", "(?:.*)", true},
		{"lazy", ".*?", "(?s).*", true},
		{"optional", "(.+)?", "a*|.*", true},
		{"non-empty only", ".+", ".+", false},
		{"one repository", "libs", ".*", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newTokenFixture(t)

			// A second admin, so the first one is not the last.
			f.adminGrant(t, "other-admins", "user", f.owner.ID)

			admin, err := f.db.CreateUser(ctx, &models.User{Username: "tk-admin"})
			if err != nil {
				t.Fatal(err)
			}

			target, err := f.db.CreatePermissionTarget(ctx, &models.PermissionTarget{
				Name: "admins", RepositoryFilter: tt.repo, PathPattern: tt.path, Actions: []string{"manage"},
			})
			if err != nil {
				t.Fatal(err)
			}

			if err := f.db.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
				PermissionTargetID: target.ID, PrincipalType: "user", PrincipalID: admin.ID,
			}); err != nil {
				t.Fatal(err)
			}

			live, err := auth.NewEvaluator(f.db, nil, false).Evaluate(ctx, auth.Principal{UserID: &admin.ID}, "", "", "manage")
			if err != nil || live != tt.admin {
				t.Fatalf("evaluator says admin = %v, %v", live, err)
			}

			// The token is minted while a membership covers it, and the
			// membership then ends without this replica noticing.
			if err := f.db.AddProjectMember(ctx, f.project.ID, admin.ID, models.ProjectRoleDeveloper); err != nil {
				t.Fatal(err)
			}

			secret, _, err := f.mint(t, admin.ID, "admin-ci", 0)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := f.db.GetDB().ExecContext(ctx, `DELETE FROM project_members WHERE user_id = $1`, admin.ID); err != nil {
				t.Fatal(err)
			}

			// What a start of the server checks.
			if err := f.db.Migrate(ctx); err != nil {
				t.Fatal(err)
			}

			if got := f.alive(t, secret); got != tt.admin {
				t.Fatalf("token alive = %v, want %v", got, tt.admin)
			}

			if err := f.db.DeletePermissionAssignment(ctx, target.ID, "user", admin.ID); err != nil {
				t.Fatal(err)
			}

			if f.alive(t, secret) {
				t.Fatal("token survived its creator's admin grant")
			}
		})
	}
}

// A Quay repository's targets are ordinary permission targets, so every Quay
// write that takes an assignment away checks the tokens too.
func TestProjectTokenQuayGrantWithdrawn(t *testing.T) {
	ctx := context.Background()

	tests := map[string]func(f tokenFixture, q *models.QuayRepository, admin string) error{
		"permission replaced": func(f tokenFixture, q *models.QuayRepository, admin string) error {
			return f.db.SetQuayPermission(ctx, q, "user", admin, false)
		},
		"permission removed": func(f tokenFixture, q *models.QuayRepository, admin string) error {
			_, err := f.db.RemoveQuayPermission(ctx, q, "user", admin)

			return err
		},
		"repository deleted": func(f tokenFixture, q *models.QuayRepository, _ string) error {
			return f.db.DeleteQuayRepository(ctx, q)
		},
	}

	for name, withdraw := range tests {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)
			repo := scanPolicyRepo(t, f.db, "quay-org")

			admin, err := f.db.CreateUser(ctx, &models.User{Username: "tk-admin"})
			if err != nil {
				t.Fatal(err)
			}

			q, err := f.db.CreateQuayRepository(ctx, database.QuayRepositorySpec{
				ID:           "0b6f6f0e-1111-4222-8333-444455556666",
				RepositoryID: repo.ID,
				Name:         "app",
				ReadTarget:   models.PermissionTarget{Name: "q-read", RepositoryFilter: "x", PathPattern: "x", Actions: []string{"read"}},
				WriteTarget: models.PermissionTarget{
					Name:             "q-write",
					RepositoryFilter: ".*",
					PathPattern:      ".*",
					Actions:          []string{"manage"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			if err := f.db.SetQuayPermission(ctx, q, "user", admin.ID, true); err != nil {
				t.Fatal(err)
			}

			secret, _, err := f.mint(t, admin.ID, "admin-ci", 0)
			if err != nil {
				t.Fatal(err)
			}

			if err := withdraw(f, q, admin.ID); err != nil {
				t.Fatal(err)
			}

			if f.alive(t, secret) {
				t.Fatal("token survived its creator's admin grant")
			}
		})
	}
}

// Upgrading revokes tokens already above their creator's role and drops the
// stored line hints; reading drops a hint written after it, too.
func TestMigrationRevokesStaleTokensAndScrubsSecretHints(t *testing.T) {
	ctx := context.Background()
	f := newTokenFixture(t)

	_, _, err := f.mint(t, f.dev.ID, "stale", 0)
	if err != nil {
		t.Fatal(err)
	}

	kept, _, err := f.mint(t, f.owner.ID, "kept", 0)
	if err != nil {
		t.Fatal(err)
	}

	repo := scanPolicyRepo(t, f.db, "hints")
	scan := &models.SecretScanResult{
		RepositoryID: repo.ID, ArtifactID: ".env", ScanStatus: "flagged", FindingCount: 1,
		Findings: []models.SecretFinding{{Type: "private_key", LineHint: "****\\nAAAA"}},
	}

	if err := f.db.CreateSecretScanResult(ctx, scan); err != nil {
		t.Fatal(err)
	}

	read := func() string {
		results, err := f.db.ListSecretScanResults(ctx, repo.ID, false)
		if err != nil || len(results) != 1 || len(results[0].Findings) != 1 {
			t.Fatalf("list = %v, %v", results, err)
		}

		return results[0].Findings[0].LineHint
	}

	if got := read(); got != "" {
		t.Fatalf("unsafe stored hint returned: %q", got)
	}

	if _, err := f.db.GetDB().ExecContext(ctx, `DELETE FROM project_members WHERE user_id = $1`, f.dev.ID); err != nil {
		t.Fatal(err)
	}

	script, err := migrations.FS.ReadFile("071_token_grants_and_secret_hints.sql")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.db.GetDB().ExecContext(ctx, string(script)); err != nil {
		t.Fatal(err)
	}

	if err := f.db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var stored string
	if err := f.db.GetDB().QueryRowContext(ctx, `SELECT findings::text FROM secret_results`).Scan(&stored); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(stored, "AAAA") || !strings.Contains(stored, "private_key") {
		t.Fatalf("stored findings = %s", stored)
	}

	var revoked int
	if err := f.db.GetDB().QueryRowContext(ctx,
		`SELECT count(*) FROM auth_tokens WHERE name = 'stale' AND revoked_at IS NOT NULL`).Scan(&revoked); err != nil {
		t.Fatal(err)
	}

	if revoked != 1 || !f.alive(t, kept) {
		t.Fatalf("revoked = %d, owner token alive = %v", revoked, f.alive(t, kept))
	}
}

// The creator's role is judged when the token is written, not when the request
// arrived.
func TestProjectTokenNeedsTheCreatorsCurrentRole(t *testing.T) {
	ctx := context.Background()

	for name, lower := range map[string]func(f tokenFixture) error{
		"removed": func(f tokenFixture) error {
			return f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, "", nil)
		},
		"demoted": func(f tokenFixture) error {
			return f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleViewer, nil)
		},
		"disabled": func(f tokenFixture) error {
			disabled := true
			_, err := f.db.PatchUser(ctx, f.dev.ID, database.UserPatch{Disabled: &disabled})

			return err
		},
		"deleted": func(f tokenFixture) error {
			_, err := f.db.DeleteUser(ctx, f.dev.ID)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)

			if err := lower(f); err != nil {
				t.Fatal(err)
			}

			if _, _, err := f.mint(t, f.dev.ID, "late", 0); !errors.Is(err, database.ErrProjectTokenRole) {
				t.Fatalf("mint = %v, want ErrProjectTokenRole", err)
			}
		})
	}
}

// A role change that is still committing is waited for.
func TestProjectTokenWaitsForGroupRemoval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	f := newTokenFixture(t)

	group, err := f.db.CreateGroup(ctx, &models.Group{Name: "tk-group"})
	if err != nil {
		t.Fatal(err)
	}

	user, err := f.db.CreateUser(ctx, &models.User{Username: "tk-member"})
	if err != nil {
		t.Fatal(err)
	}

	if err := f.db.AddUserToGroup(ctx, user.ID, group.ID); err != nil {
		t.Fatal(err)
	}

	if err := f.db.ChangeProjectGroup(ctx, f.project.ID, group.ID, models.ProjectRoleDeveloper, nil, nil); err != nil {
		t.Fatal(err)
	}

	tx, err := f.db.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = tx.Rollback() }()

	// What a membership removal does, up to its commit.
	for _, query := range []string{
		`DELETE FROM auth_user_groups WHERE group_id = '` + group.ID + `'`,
		`SELECT pg_advisory_xact_lock(hashtext('openartifact.project-token-revocation'))`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}

	minted := make(chan error, 1)

	go func() {
		_, _, err := f.mintContext(ctx, user.ID, "racing", 0)
		minted <- err
	}()

	for waiting := false; !waiting; {
		select {
		case err := <-minted:
			t.Fatalf("mint did not wait for the removal: %v", err)
		case <-ctx.Done():
			t.Fatal("mint never waited on the revocation lock")
		case <-time.After(10 * time.Millisecond):
		}

		if err := f.db.GetDB().QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND locktype = 'advisory'
			   AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`,
		).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-minted:
		if !errors.Is(err, database.ErrProjectTokenRole) {
			t.Fatalf("mint = %v, want ErrProjectTokenRole", err)
		}
	case <-ctx.Done():
		t.Fatal("mint did not return after the removal committed")
	}
}
