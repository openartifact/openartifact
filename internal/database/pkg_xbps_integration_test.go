// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestXbpsStore(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	org := systemOrgID

	repo := &models.Repository{Name: "void-store", Format: "xbps", RepoType: "hosted", ProjectID: &org}
	if err := pg.CreateRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}

	pkg := &models.XbpsPackage{
		RepositoryID: repo.ID, Name: "hello", Version: "1.0_1", Arch: "x86_64", Filename: "hello-1.0_1.x86_64.xbps",
		Props: []byte(`{"pkgname":"hello"}`), BlobKey: strings.Repeat("a", 64), BlobSHA256: strings.Repeat("a", 64), SizeBytes: 3,
	}
	if err := pg.CreateXbpsPackage(ctx, pkg); err != nil || pkg.ID == "" {
		t.Fatalf("create: %v, id %q", err, pkg.ID)
	}

	dup := *pkg
	dup.ID = ""

	if err := pg.CreateXbpsPackage(ctx, &dup); !errors.Is(err, ErrDuplicate) {
		t.Errorf("duplicate file name: %v, want ErrDuplicate", err)
	}

	got, err := pg.GetXbpsPackageByFilename(ctx, repo.ID, pkg.Filename)
	if err != nil || got == nil || got.Name != "hello" || got.BlobSHA256 != strings.Repeat("a", 64) ||
		!strings.Contains(string(got.Props), "hello") {
		t.Fatalf("get: %+v, %v", got, err)
	}

	if list, err := pg.ListXbpsPackages(ctx, repo.ID); err != nil || len(list) != 1 {
		t.Fatalf("list: %v, %v", list, err)
	}

	assertXbpsSigningKey(t, pg, repo.ID)

	if err := pg.DeleteXbpsPackage(ctx, repo.ID, pkg.ID); err != nil {
		t.Fatal(err)
	}

	if err := pg.DeleteXbpsPackage(ctx, repo.ID, pkg.ID); !errors.Is(err, ErrTrashNotFound) {
		t.Errorf("second delete: %v, want ErrTrashNotFound", err)
	}

	if got, err := pg.GetXbpsPackageByFilename(ctx, repo.ID, pkg.Filename); err != nil || got != nil {
		t.Errorf("after delete: %+v, %v; want no package", got, err)
	}
}

func assertXbpsSigningKey(t *testing.T, pg *PostgresDB, repoID string) {
	t.Helper()

	ctx := context.Background()
	key := &models.XbpsSigningKey{RepositoryID: repoID, Fingerprint: "ff", PublicKeyPEM: "pub", PrivateKeyEnc: []byte("enc")}

	if created, err := pg.CreateXbpsSigningKeyIfAbsent(ctx, key); err != nil || !created {
		t.Fatalf("create key: %v, %v", created, err)
	}

	if created, err := pg.CreateXbpsSigningKeyIfAbsent(ctx, key); err != nil || created {
		t.Errorf("second create key: %v, %v; want not created", created, err)
	}

	if k, err := pg.GetXbpsSigningKey(ctx, repoID); err != nil || k == nil || k.Fingerprint != "ff" || string(k.PrivateKeyEnc) != "enc" {
		t.Errorf("get key: %+v, %v", k, err)
	}
}
