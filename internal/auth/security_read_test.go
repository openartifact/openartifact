// SPDX-FileCopyrightText: 2026 Gianluca Boiano <morf3089@gmail.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestSecurityReadGrantsNothingElse(t *testing.T) {
	sr := scopeTarget("sr", "docker-.*", "*", ActionSecurityRead)
	admin := scopeTarget("admin", ".*", ".*", "read", "write", "delete", "manage")
	full := scopeTarget("full", "docker-a", ".*", "read", "write", "delete", "annotate", "distribute")
	narrow := scopeTarget("narrow", "docker-a", "team/.*", ActionSecurityRead)

	ev := NewEvaluator(&scopeMockDB{all: []*models.PermissionTarget{sr, admin, full, narrow}}, nil, true)
	uid := "u"
	user := Principal{UserID: &uid, Username: "u", TokenKind: TokenKindAccess}
	evaluate := func(targets []*models.PermissionTarget, p Principal, repo, action string) bool {
		t.Helper()

		ev.db = &scopeMockDB{all: []*models.PermissionTarget{sr, admin, full, narrow}, assigned: targets}

		ok, err := ev.Evaluate(context.Background(), p, repo, "", action)
		if err != nil {
			t.Fatal(err)
		}

		return ok
	}

	only := []*models.PermissionTarget{sr}
	if !evaluate(only, user, "docker-a", ActionSecurityRead) || evaluate(only, user, "maven", ActionSecurityRead) {
		t.Error("security_read must hold on the matching repositories only")
	}

	for _, action := range []string{"read", "write", "delete", "annotate", "distribute", "manage"} {
		t.Run("does not imply "+action, func(t *testing.T) {
			if evaluate(only, user, "docker-a", action) {
				t.Errorf("security_read implies %q", action)
			}
		})
	}

	if evaluate([]*models.PermissionTarget{full}, user, "docker-a", ActionSecurityRead) {
		t.Error("another action implies security_read")
	}

	if evaluate([]*models.PermissionTarget{narrow}, user, "docker-a", ActionSecurityRead) {
		t.Error("a target with a path pattern grants security_read")
	}

	deploy := user
	deploy.TokenKind = TokenKindDeploy

	if evaluate(only, deploy, "docker-a", ActionSecurityRead) {
		t.Error("a deploy token holds security_read")
	}

	anonymous := Principal{IsAnonymous: true}
	if evaluate(only, anonymous, "docker-a", ActionSecurityRead) {
		t.Error("anonymous holds security_read")
	}
}

func TestSecurityReadScopedToken(t *testing.T) {
	sr := scopeTarget("sr", "docker-.*", "*", ActionSecurityRead)
	srB := scopeTarget("sr-b", "docker-b", "*", ActionSecurityRead)
	read := scopeTarget("read", "docker-.*", ".*", "read")
	admin := scopeTarget("admin", ".*", ".*", "read", "write", "delete", "manage")
	all := []*models.PermissionTarget{sr, srB, read, admin}

	tests := []struct {
		name  string
		owner *models.PermissionTarget
		scope string
		repo  string
		want  bool
	}{
		{"owner holds it", sr, "sr", "docker-a", true},
		{"owner is a global admin", admin, "sr", "docker-a", true},
		{"scope narrows the owner", sr, "sr-b", "docker-a", false},
		{"owner does not hold it", read, "sr", "docker-a", false},
		{"scope does not name it", sr, "read", "docker-a", false},
		{"scope of a global admin target", admin, "admin", "docker-a", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := NewEvaluator(&scopeMockDB{all: all, assigned: []*models.PermissionTarget{tc.owner}}, nil, false)

			got, err := ev.Evaluate(context.Background(), scopedPrincipal(tc.scope), tc.repo, "", ActionSecurityRead)
			if err != nil {
				t.Fatal(err)
			}

			if got != tc.want {
				t.Errorf("allowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSecurityReadFilter(t *testing.T) {
	sr := scopeTarget("sr", "docker-.*", "*", ActionSecurityRead)
	read := scopeTarget("read", ".*", ".*", "read")
	uid := "u"
	user := Principal{UserID: &uid, Username: "u", TokenKind: TokenKindAccess}

	ev := NewEvaluator(&scopeMockDB{assigned: []*models.PermissionTarget{read}}, nil, false)

	match, err := ev.SecurityReadFilter(context.Background(), user)
	if err != nil || match != nil {
		t.Fatalf("filter without the action = %v, %v, want none", match != nil, err)
	}

	ev = NewEvaluator(&scopeMockDB{assigned: []*models.PermissionTarget{sr}}, nil, false)

	match, err = ev.SecurityReadFilter(context.Background(), user)
	if err != nil || match == nil {
		t.Fatalf("filter = %v, %v, want one", match != nil, err)
	}

	for repo, want := range map[string]bool{"docker-a": true, "maven": false} {
		t.Run(repo, func(t *testing.T) {
			if got, err := match(repo); err != nil || got != want {
				t.Errorf("match(%s) = %v, %v, want %v", repo, got, err, want)
			}
		})
	}
}
