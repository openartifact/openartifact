// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

// seedAdmins creates n human users, each holding admin-all directly, and
// returns their ids and the admin-all target id.
func seedAdmins(t *testing.T, pg *PostgresDB, n int) ([]string, string) {
	t.Helper()

	ctx := context.Background()

	target, err := pg.GetPermissionTargetByName(ctx, "admin-all")
	if err != nil || target == nil {
		t.Fatalf("admin-all target: %v %v", target, err)
	}

	hash := "x"
	ids := make([]string, 0, n)

	for _, name := range []string{"admin-a", "admin-b", "admin-c"}[:n] {
		email := name + "@example.test"

		u, err := pg.CreateUser(ctx, &models.User{Username: name, Email: &email, PasswordHash: &hash})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}

		if err := pg.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
			PermissionTargetID: target.ID, PrincipalType: "user", PrincipalID: u.ID,
		}); err != nil {
			t.Fatalf("assign admin-all: %v", err)
		}

		ids = append(ids, u.ID)
	}

	return ids, target.ID
}

func TestLastAdminSurvivesDisableAndUnassign(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	disabled := true

	ids, target := seedAdmins(t, pg, 2)

	// With two admins one may be disabled; the other is then the last.
	if _, err := pg.PatchUser(ctx, ids[0], UserPatch{Disabled: &disabled}); err != nil {
		t.Fatalf("disable first admin: %v", err)
	}

	if _, err := pg.PatchUser(ctx, ids[1], UserPatch{Disabled: &disabled}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disable last admin = %v, want ErrLastAdmin", err)
	}

	if err := pg.DeletePermissionAssignment(ctx, target, "user", ids[1]); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("unassign last admin = %v, want ErrLastAdmin", err)
	}

	got, err := pg.GetUserByID(ctx, ids[1])
	if err != nil || got == nil || got.Disabled {
		t.Fatalf("last admin was disabled: %+v %v", got, err)
	}

	// Removing the grant of an already-disabled admin is fine.
	if err := pg.DeletePermissionAssignment(ctx, target, "user", ids[0]); err != nil {
		t.Fatalf("unassign disabled admin: %v", err)
	}
}

func TestConcurrentDisableKeepsOneAdmin(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	disabled := true

	ids, _ := seedAdmins(t, pg, 2)
	errs := make(chan error, len(ids))

	for _, id := range ids {
		go func() {
			_, err := pg.PatchUser(ctx, id, UserPatch{Disabled: &disabled})
			errs <- err
		}()
	}

	var refused int

	for range ids {
		if err := <-errs; errors.Is(err, ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatalf("PatchUser: %v", err)
		}
	}

	if refused != 1 {
		t.Fatalf("refused = %d, want exactly 1 of two concurrent disables", refused)
	}
}

// Group changes that would leave no enabled admin are refused and change
// nothing; a sync from the identity provider is not refused.
func TestLastAdminSurvivesGroupChanges(t *testing.T) {
	ctx := context.Background()

	for name, tc := range map[string]struct {
		change func(pg *PostgresDB, group, admin, other string) error
		want   error
	}{
		"delete the group": {func(pg *PostgresDB, group, _, _ string) error { return pg.DeleteGroup(ctx, group) }, ErrLastAdmin},
		"remove the member": {func(pg *PostgresDB, group, admin, _ string) error {
			return pg.RemoveUserFromGroup(ctx, admin, group)
		}, ErrLastAdmin},
		"empty the group": {func(pg *PostgresDB, group, _, _ string) error {
			return pg.SetGroupMembers(ctx, group, nil)
		}, ErrLastAdmin},
		"replace the admin": {func(pg *PostgresDB, group, _, other string) error {
			return pg.SetGroupMembers(ctx, group, []string{other})
		}, nil},
		"SSO sync": {func(pg *PostgresDB, _, admin, _ string) error { return pg.SyncSSOGroups(ctx, admin, nil) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			pg := newQuotaTestDB(t, 4)
			ids, target := seedAdmins(t, pg, 2)

			group, err := pg.CreateGroup(ctx, &models.Group{Name: "admins"})
			if err != nil {
				t.Fatalf("CreateGroup: %v", err)
			}

			// The first user is an admin through the group only, the second none.
			if err := pg.SyncSSOGroups(ctx, ids[0], []string{group.ID}); err != nil {
				t.Fatalf("SyncSSOGroups: %v", err)
			}

			if err := pg.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
				PermissionTargetID: target, PrincipalType: "group", PrincipalID: group.ID,
			}); err != nil {
				t.Fatalf("assign admin-all: %v", err)
			}

			for _, id := range ids {
				if err := pg.DeletePermissionAssignment(ctx, target, "user", id); err != nil {
					t.Fatalf("unassign: %v", err)
				}
			}

			if err := tc.change(pg, group.ID, ids[0], ids[1]); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}

			if tc.want == nil {
				return
			}

			members, err := pg.ListUsersByGroup(ctx, group.ID)
			if err != nil || len(members) != 1 || members[0].ID != ids[0] {
				t.Fatalf("members after the refused change = %+v, %v, want the admin", members, err)
			}
		})
	}
}

// A sync that runs while another change removes an admin waits for it, so the
// loss of the last admin is seen and logged.
func TestSSOSyncWaitsForAConcurrentAdminChange(t *testing.T) {
	ctx := context.Background()
	pg := newQuotaTestDB(t, 4)
	ids, target := seedAdmins(t, pg, 2)

	core, logs := observer.New(zapcore.WarnLevel)
	pg.UserGroupStore.log = &logger.Logger{SugaredLogger: zap.New(core).Sugar()}

	group, err := pg.CreateGroup(ctx, &models.Group{Name: "admins"})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	if err := pg.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
		PermissionTargetID: target, PrincipalType: "group", PrincipalID: group.ID,
	}); err != nil {
		t.Fatalf("assign admin-all: %v", err)
	}

	// The second user is an admin through the group only.
	if err := pg.SyncSSOGroups(ctx, ids[1], []string{group.ID}); err != nil {
		t.Fatalf("SyncSSOGroups: %v", err)
	}

	if err := pg.DeletePermissionAssignment(ctx, target, "user", ids[1]); err != nil {
		t.Fatalf("unassign: %v", err)
	}

	tx, err := pg.UserGroupStore.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := lockAndCountAdmins(ctx, tx); err != nil {
		t.Fatalf("lock: %v", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE auth_users SET disabled = TRUE WHERE id = $1`, ids[0]); err != nil {
		t.Fatalf("disable: %v", err)
	}

	done := make(chan error, 1)

	go func() { done <- pg.SyncSSOGroups(ctx, ids[1], nil) }()

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := pg.UserGroupStore.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event = 'advisory')`).Scan(&waiting); err != nil {
			t.Fatalf("read activity: %v", err)
		}

		if waiting {
			break
		}

		if len(done) > 0 || time.Now().After(deadline) {
			t.Fatal("the sync did not wait for the other admin change")
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("SyncSSOGroups: %v", err)
	}

	if logs.Len() != 1 {
		t.Fatalf("warnings = %d, want 1 for the lost last admin", logs.Len())
	}
}
