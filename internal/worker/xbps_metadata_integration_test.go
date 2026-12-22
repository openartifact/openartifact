// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

type xbpsFixedResolver struct {
	signer *xbps.Signer
	err    error
}

func (r xbpsFixedResolver) SignerForRepo(context.Context, *models.Repository) (*xbps.Signer, error) {
	return r.signer, r.err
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

func newXbpsTestRepo(t *testing.T, pg *database.PostgresDB) *models.Repository {
	t.Helper()

	org := trashTestOrgID

	repo := &models.Repository{Name: "void-hosted", Format: "xbps", RepoType: "hosted", ProjectID: &org}
	if err := pg.CreateRepository(context.Background(), repo); err != nil {
		t.Fatal(err)
	}

	return repo
}

// readXbpsIndex returns the published index of x86_64 and its blob; the entry
// "" is the index-meta.plist.
func readXbpsIndex(t *testing.T, pg *database.PostgresDB, store *formattest.BlobStore, repoID string) (map[string]xbps.Dict, string) {
	t.Helper()

	ctx := context.Background()

	row, err := pg.GetRepoMetadataByPath(ctx, repoID, "x86_64-repodata")
	if err != nil || row == nil {
		t.Fatalf("x86_64-repodata: %v, %v", row, err)
	}

	rc, err := store.Get(ctx, row.BlobSHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()

	got := map[string]xbps.Dict{}

	meta, err := xbpstest.ReadRepodata(rc, func(name string, e xbps.Dict) error {
		got[name] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	got[""] = meta

	return got, row.BlobSHA256
}

func assertNoXbpsIndex(t *testing.T, pg *database.PostgresDB, repoID, path string) {
	t.Helper()

	if row, err := pg.GetRepoMetadataByPath(context.Background(), repoID, path); err != nil || row != nil {
		t.Errorf("%s: %+v, %v; want no index", path, row, err)
	}
}

func TestXbpsRegeneratePublishesSignedIndex(t *testing.T) {
	pg := newTrashPurgeTestDB(t)
	store := formattest.NewBlobStore()
	ctx := context.Background()
	repo := newXbpsTestRepo(t, pg)

	hello := storeXbpsPackage(t, pg, store, repo.ID, "hello", "1.0_1", "x86_64")
	storeXbpsPackage(t, pg, store, repo.ID, "data", "2_1", "noarch")

	key, err := xbps.GenerateKey(2048)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := xbps.NewSigner(key, "test")
	if err != nil {
		t.Fatal(err)
	}

	w := NewXbpsMetadataWorker(pg, store, xbpsFixedResolver{signer: signer}, testLogger(t))
	t.Cleanup(w.Stop)

	regenerate := func() {
		if err := w.regenerate(ctx, repo.ID); err != nil {
			t.Fatal(err)
		}
	}

	regenerate()

	idx, sha := readXbpsIndex(t, pg, store, repo.ID)
	if idx["hello"] == nil || idx["data"] == nil || idx[""].Str("signature-by") != "test" {
		t.Fatalf("index = %v", idx)
	}

	assertNoXbpsIndex(t, pg, repo.ID, "noarch-repodata")

	// An object that went missing is stored again although the index is unchanged.
	if err := store.Delete(ctx, sha); err != nil {
		t.Fatal(err)
	}

	regenerate()

	if _, again := readXbpsIndex(t, pg, store, repo.ID); again != sha {
		t.Errorf("blob of an unchanged index = %s, want %s", again, sha)
	}

	// Deleting the last package of the architecture removes its index.
	if err := pg.DeleteXbpsPackage(ctx, repo.ID, hello.ID); err != nil {
		t.Fatal(err)
	}

	regenerate()
	assertNoXbpsIndex(t, pg, repo.ID, "x86_64-repodata")
}

// TestXbpsRegenErrorReportsAFailedPublication: a rebuild learns from RegenError
// that an index was not published after the queue has drained.
func TestXbpsRegenErrorReportsAFailedPublication(t *testing.T) {
	pg := newTrashPurgeTestDB(t)
	store := formattest.NewBlobStore()
	repo := newXbpsTestRepo(t, pg)
	storeXbpsPackage(t, pg, store, repo.ID, "hello", "1.0_1", "x86_64")

	w := NewXbpsMetadataWorker(pg, store, xbpsFixedResolver{err: errTestBoom}, testLogger(t))
	w.NotifyStale(repo.ID)
	w.Stop()

	if err := w.RegenError(); !errors.Is(err, errTestBoom) {
		t.Errorf("RegenError = %v, want the publication's error", err)
	}
}
