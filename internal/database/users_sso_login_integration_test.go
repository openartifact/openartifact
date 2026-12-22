// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestSSOLoginGroupsRoundTrip(t *testing.T) {
	ctx := context.Background()
	pg := newQuotaTestDB(t, 2)

	user, err := pg.CreateUser(ctx, &models.User{Username: "sso-login-groups"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _, _ = pg.DeleteUser(ctx, user.ID) })

	if got, err := pg.GetSSOLoginGroups(ctx, user.ID); err != nil || got != nil {
		t.Fatalf("before the first sign-in = %+v, %v; want nil", got, err)
	}

	want := &models.SSOLoginGroups{
		ProviderSlug: "entra",
		SignedInAt:   time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
		ClaimPresent: true,
		Total:        2,
		Groups:       []models.SSOLoginGroup{{Name: "guid-1", LocalGroup: "developers"}, {Name: `CORP\devs`}},
	}

	if err := pg.SetSSOLoginGroups(ctx, user.ID, want); err != nil {
		t.Fatal(err)
	}

	if got, err := pg.GetSSOLoginGroups(ctx, user.ID); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, %v; want %+v", got, err, want)
	}

	if got, err := pg.GetSSOLoginGroups(ctx, "00000000-0000-0000-0000-000000000000"); err != nil || got != nil {
		t.Errorf("unknown user = %+v, %v; want nil", got, err)
	}
}
