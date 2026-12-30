// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// A delete that arrives after the bundle was sealed leaves it in place.
func TestDeleteReleaseBundleKeepsSealedBundle(t *testing.T) {
	pg := newQuotaTestDB(t, 5)
	ctx := context.Background()

	b := &models.ReleaseBundle{Name: "rel", Version: "1", State: models.BundleStateDraft}
	if err := pg.CreateReleaseBundle(ctx, b); err != nil {
		t.Fatal(err)
	}

	if _, err := pg.GetDB().ExecContext(ctx, `UPDATE release_bundles SET state = 'sealed' WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}

	deleted, err := pg.DeleteReleaseBundle(ctx, b.ID)
	if err != nil || deleted {
		t.Fatalf("delete of a sealed bundle = %v, %v; want false", deleted, err)
	}

	got, err := pg.GetReleaseBundleByID(ctx, b.ID)
	if err != nil || got == nil {
		t.Fatalf("sealed bundle is gone: %v", err)
	}
}
