// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

type xbpsFixedResolver struct{ signer *xbps.Signer }

func (r xbpsFixedResolver) SignerForRepo(context.Context, *models.Repository) (*xbps.Signer, error) {
	return r.signer, nil
}

func storeXbpsPackage(
	t *testing.T,
	pg *database.PostgresDB,
	store *formattest.BlobStore,
	repoID, name, version, arch string,
) *models.XbpsPackage {
	t.Helper()

	sum := sha256.Sum256([]byte(name + version + arch))
	sha := hex.EncodeToString(sum[:])

	key, err := store.Put(context.Background(), strings.NewReader(name+version+arch), map[string]string{"sha256": sha})
	if err != nil {
		t.Fatal(err)
	}

	props, err := xbps.ToJSON(xbps.Dict{"pkgname": name, "version": version, "pkgver": name + "-" + version, "architecture": arch})
	if err != nil {
		t.Fatal(err)
	}

	pkg := &models.XbpsPackage{
		RepositoryID: repoID, Name: name, Version: version, Arch: arch, Props: props, BlobKey: key,
		BlobSHA256: sha, SizeBytes: 5, Filename: name + "-" + version + "." + arch + ".xbps",
	}

	if err := pg.CreateXbpsPackage(context.Background(), pkg); err != nil {
		t.Fatalf("CreateXbpsPackage: %v", err)
	}

	return pkg
}

func TestXbpsRegeneratePublishesSignedIndex(t *testing.T) {
	pg := newTrashPurgeTestDB(t)
	store := formattest.NewBlobStore()
	ctx := context.Background()
	org := trashTestOrgID

	repo := &models.Repository{Name: "void-hosted", Format: "xbps", RepoType: "hosted", ProjectID: &org}
	if err := pg.CreateRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}

	hello := storeXbpsPackage(t, pg, store, repo.ID, "hello", "1.0_1", "x86_64")
	storeXbpsPackage(t, pg, store, repo.ID, "data", "2_1", "noarch")

	read := func() map[string]xbps.Dict {
		row, err := pg.GetRepoMetadataByPath(ctx, repo.ID, "x86_64-repodata")
		if err != nil || row == nil {
			t.Fatalf("x86_64-repodata: %v, %v", row, err)
		}

		rc, err := store.Get(ctx, row.BlobSHA256)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()

		data, _ := io.ReadAll(rc)
		got := map[string]xbps.Dict{}

		meta, err := xbpstest.ReadRepodata(bytes.NewReader(data), func(name string, e xbps.Dict) error {
			got[name] = e
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		got[""] = meta

		return got
	}

	key, err := xbps.GenerateKey(2048)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := xbps.NewSigner(key, "test")
	if err != nil {
		t.Fatal(err)
	}

	w := NewXbpsMetadataWorker(pg, store, xbpsFixedResolver{signer}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.regenerate(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}

	idx := read()
	if idx["hello"] == nil || idx["data"] == nil || idx[""].Str("signature-by") != "test" {
		t.Fatalf("index = %v", idx)
	}

	if row, _ := pg.GetRepoMetadataByPath(ctx, repo.ID, "noarch-repodata"); row != nil {
		t.Error("noarch has an index of its own")
	}

	// Deleting the last package of the architecture removes its index.
	if err := pg.DeleteXbpsPackage(ctx, repo.ID, hello.ID); err != nil {
		t.Fatal(err)
	}

	if err := w.regenerate(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}

	if row, _ := pg.GetRepoMetadataByPath(ctx, repo.ID, "x86_64-repodata"); row != nil {
		t.Error("the index of an architecture without packages is still published")
	}
}
