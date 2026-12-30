// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"errors"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

type tokenFixture struct {
	db      *database.PostgresDB
	project *models.Project
	owner   *models.User
	dev     *models.User
}

func newTokenFixture(t *testing.T) tokenFixture {
	t.Helper()

	ctx := context.Background()
	db := freshPostgres(t, 5)

	mk := func(name string) *models.User {
		u, err := db.CreateUser(ctx, &models.User{Username: name})
		if err != nil {
			t.Fatal(err)
		}

		return u
	}

	f := tokenFixture{db: db, owner: mk("tk-owner"), dev: mk("tk-dev")}
	f.project = &models.Project{Name: "tk-acme", OwnerID: &f.owner.ID}

	if err := db.CreateProject(ctx, f.project); err != nil {
		t.Fatal(err)
	}

	if err := db.AddProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleDeveloper); err != nil {
		t.Fatal(err)
	}

	return f
}

func (f tokenFixture) mint(t *testing.T, createdBy, name string, maxActive int) (string, *models.Token, error) {
	t.Helper()

	return f.mintContext(context.Background(), createdBy, name, maxActive)
}

// mintContext is mint bounded by ctx.
func (f tokenFixture) mintContext(ctx context.Context, createdBy, name string, maxActive int) (string, *models.Token, error) {
	return auth.CreateProjectToken(ctx, f.db, database.ProjectTokenSpec{
		ProjectID: f.project.ID, ProjectSlug: f.project.Slug, Name: name, Role: models.ProjectRoleDeveloper,
		CreatedBy: createdBy, MaxActive: maxActive,
	})
}

// alive reports whether the raw token still authenticates: not revoked and its
// service user not disabled.
func (f tokenFixture) alive(t *testing.T, secret string) bool {
	t.Helper()

	tok, user, err := auth.ValidateToken(context.Background(), f.db, secret)
	if err != nil {
		return false
	}

	return tok != nil && user != nil && !user.Disabled
}

func TestProjectTokenLifecycle(t *testing.T) {
	f := newTokenFixture(t)
	ctx := context.Background()

	secret, tok, err := f.mint(t, f.owner.ID, "ci", 0)
	if err != nil {
		t.Fatal(err)
	}

	if !f.alive(t, secret) || tok.ProjectID == nil || *tok.ProjectID != f.project.ID {
		t.Fatal("fresh project token is not usable")
	}

	svc, err := f.db.GetUserByID(ctx, tok.UserID)
	if err != nil || svc == nil || !svc.IsService() || svc.ProjectID == nil || *svc.ProjectID != f.project.ID {
		t.Fatalf("service user = %+v, %v", svc, err)
	}

	if grants, err := f.db.ListProjectGrantsByUser(
		ctx,
		svc.ID,
	); err != nil || len(grants) != 1 ||
		grants[0].Role != models.ProjectRoleDeveloper {
		t.Fatalf("service grants = %v, %v", grants, err)
	}

	assertServiceUserHidden(t, f, svc)

	// Revoke is immediate, auth cache included.
	if ok, err := f.db.RevokeProjectToken(ctx, f.project.ID, tok.ID); err != nil || !ok {
		t.Fatalf("revoke = %v, %v", ok, err)
	}

	if f.alive(t, secret) {
		t.Fatal("revoked token still authenticates")
	}

	if ok, _ := f.db.RevokeProjectToken(ctx, f.project.ID, tok.ID); ok {
		t.Fatal("second revoke reported success")
	}
}

func assertServiceUserHidden(t *testing.T, f tokenFixture, svc *models.User) {
	t.Helper()

	ctx := context.Background()

	users, _, err := f.db.ListUsers(ctx, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}

	for _, u := range users {
		if u.IsService() {
			t.Fatalf("ListUsers returned service user %s", u.Username)
		}
	}

	members, err := f.db.ListProjectMembers(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range members {
		if m.UserID == svc.ID {
			t.Fatal("ListProjectMembers returned the service user")
		}
	}
}

func TestProjectTokenLimitsAndNames(t *testing.T) {
	f := newTokenFixture(t)

	if _, _, err := f.mint(t, f.owner.ID, "a", 2); err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.mint(t, f.owner.ID, "a", 2); !errors.Is(err, database.ErrProjectTokenName) {
		t.Fatalf("duplicate name err = %v", err)
	}

	if _, tok, err := f.mint(t, f.owner.ID, "b", 2); err != nil {
		t.Fatal(err)
	} else if _, _, err := f.mint(t, f.owner.ID, "c", 2); !errors.Is(err, database.ErrProjectTokenLimit) {
		t.Fatalf("limit err = %v", err)
	} else if ok, err := f.db.RevokeProjectToken(context.Background(), f.project.ID, tok.ID); err != nil || !ok {
		t.Fatal("revoke")
	}

	// Revoking frees both the slot and the name.
	if _, _, err := f.mint(t, f.owner.ID, "b", 2); err != nil {
		t.Fatalf("reuse of a revoked token's name: %v", err)
	}
}

// TestProjectTokenCreatorLeaves: decision 5, the creator's tokens die with
// their membership, in every way a creator can go.
func TestProjectTokenCreatorLeaves(t *testing.T) {
	ctx := context.Background()

	remove := func(t *testing.T, f tokenFixture) {
		t.Helper()

		if err := f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, "", nil); err != nil {
			t.Fatal(err)
		}
	}

	disable := func(t *testing.T, f tokenFixture) {
		t.Helper()

		disabled := true
		if _, err := f.db.PatchUser(ctx, f.dev.ID, database.UserPatch{Disabled: &disabled}); err != nil {
			t.Fatal(err)
		}
	}

	hardDelete := func(t *testing.T, f tokenFixture) {
		t.Helper()

		if _, err := f.db.GetDB().ExecContext(ctx, `DELETE FROM auth_users WHERE id = $1`, f.dev.ID); err != nil {
			t.Fatal(err)
		}
	}

	for name, leave := range map[string]func(*testing.T, tokenFixture){"removed": remove, "disabled": disable, "deleted": hardDelete} {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)

			devSecret, _, err := f.mint(t, f.dev.ID, "dev-ci", 0)
			if err != nil {
				t.Fatal(err)
			}

			ownerSecret, _, err := f.mint(t, f.owner.ID, "owner-ci", 0)
			if err != nil {
				t.Fatal(err)
			}

			leave(t, f)

			if f.alive(t, devSecret) {
				t.Fatal("the leaving creator's token survived")
			}

			if !f.alive(t, ownerSecret) {
				t.Fatal("another creator's token was revoked")
			}
		})
	}
}

func TestProjectTokenCreatorDemotedOrDetached(t *testing.T) {
	ctx := context.Background()

	t.Run("demotion below the token role revokes", func(t *testing.T) {
		f := newTokenFixture(t)

		secret, _, err := f.mint(t, f.dev.ID, "dev-ci", 0)
		if err != nil {
			t.Fatal(err)
		}

		if err := f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleViewer, nil); err != nil {
			t.Fatal(err)
		}

		if f.alive(t, secret) {
			t.Fatal("developer token survived its creator's demotion to viewer")
		}
	})

	t.Run("demotion keeping the token role keeps it", func(t *testing.T) {
		f := newTokenFixture(t)

		if err := f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleMaintainer, nil); err != nil {
			t.Fatal(err)
		}

		secret, _, err := f.mint(t, f.dev.ID, "dev-ci", 0)
		if err != nil {
			t.Fatal(err)
		}

		if err := f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleDeveloper, nil); err != nil {
			t.Fatal(err)
		}

		if !f.alive(t, secret) {
			t.Fatal("token revoked although the creator still holds its role")
		}
	})

	t.Run("group detachment revokes", func(t *testing.T) {
		f := newTokenFixture(t)

		grp, err := f.db.GetOrCreateGroup(ctx, "tk-devs")
		if err != nil {
			t.Fatal(err)
		}

		if err := f.db.AddUserToGroup(ctx, f.dev.ID, grp.ID); err != nil {
			t.Fatal(err)
		}

		// The direct membership goes away: only the group grants access now.
		if err := f.db.ChangeProjectGroup(ctx, f.project.ID, grp.ID, models.ProjectRoleDeveloper, nil, nil); err != nil {
			t.Fatal(err)
		}

		secret, _, err := f.mint(t, f.dev.ID, "dev-ci", 0)
		if err != nil {
			t.Fatal(err)
		}

		if err := f.db.RemoveUserFromGroup(ctx, f.dev.ID, grp.ID); err != nil {
			t.Fatal(err)
		}

		// Direct developer membership still covers the token.
		if !f.alive(t, secret) {
			t.Fatal("token revoked although a direct membership still grants its role")
		}

		if err := f.db.ChangeProjectMember(ctx, f.project.ID, f.dev.ID, models.ProjectRoleViewer, nil); err != nil {
			t.Fatal(err)
		}

		if f.alive(t, secret) {
			t.Fatal("token survived once no grant covers its role")
		}
	})
}

func TestProjectTokenAdminList(t *testing.T) {
	f := newTokenFixture(t)

	if _, _, err := f.mint(t, f.dev.ID, "listed", 0); err != nil {
		t.Fatal(err)
	}

	all, _, err := f.db.ListAllTokens(context.Background(), 1, 1000)
	if err != nil {
		t.Fatal(err)
	}

	for _, tok := range all {
		if tok.Name == "listed" {
			if tok.ProjectName != f.project.Name || tok.CreatedByName != f.dev.Username ||
				deref(tok.ProjectRole) != models.ProjectRoleDeveloper {
				t.Fatalf("admin row = %+v", tok)
			}

			return
		}
	}

	t.Fatal("project token missing from the admin list")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}
