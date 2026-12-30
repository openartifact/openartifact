// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	pkgrpm "github.com/M0Rf30/pkgformat/rpm"
	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

type staleUploadDB struct {
	RPMUploadStore

	stale   []string
	created []*models.Component
}

// ListLicensePolicies is not exercised by the tests.
func (*staleUploadDB) ListLicensePolicies(context.Context, string) ([]*models.LicensePolicy, error) {
	return nil, nil
}

// GetOrCreateStorageQuota is not exercised by the tests.
func (*staleUploadDB) GetOrCreateStorageQuota(context.Context, string) (*models.StorageQuota, error) {
	return nil, errNotImplemented
}

func (d *staleUploadDB) GetRepositoryByName(context.Context, string) (*models.Repository, error) {
	return &models.Repository{ID: "r1", Name: "rpms", Format: "rpm", RepoType: "hosted"}, nil
}

func (d *staleUploadDB) GetRPMRepo(context.Context, string) (*models.RPMRepo, error) {
	return &models.RPMRepo{RepositoryID: "r1"}, nil
}

func (d *staleUploadDB) ArtifactExists(context.Context, string, string) (bool, error) {
	return false, nil
}

func (d *staleUploadDB) RpmPackageExists(context.Context, string, string, string, string, int, string) (bool, error) {
	return false, nil
}

func (d *staleUploadDB) GetComponentByFilename(context.Context, string, string) (*models.Component, error) {
	return nil, nil
}

func (d *staleUploadDB) UpsertBlob(_ context.Context, sha256, _ string, _ int64) (string, error) {
	return sha256, nil
}

func (d *staleUploadDB) CreateRpmPackage(_ context.Context, pkg *models.Component) error {
	pkg.ID = "p1"
	d.created = append(d.created, pkg)

	return nil
}

func (d *staleUploadDB) ReserveStorageUsage(context.Context, string, int64, int) (bool, error) {
	return true, nil
}

func (d *staleUploadDB) MarkRepoStale(_ context.Context, repoID string) error {
	d.stale = append(d.stale, repoID)
	return nil
}

// Every successful upload flags the repository stale: the metadata worker skips
// repositories that are not flagged, so without it a second package never
// reaches primary.xml.
func TestRPMUploadMarksRepoStale(t *testing.T) {
	data, err := os.ReadFile("../../testdata/rpm/weakdeps.rpm")
	if err != nil {
		t.Fatal(err)
	}

	db := uploadRPM(t, "weakdeps.rpm", data)

	if len(db.stale) != 1 || db.stale[0] != "r1" {
		t.Errorf("MarkRepoStale calls = %v, want [r1]", db.stale)
	}
}

// uploadRPM uploads one package and returns the database it was stored in.
func uploadRPM(t *testing.T, filename string, data []byte) *staleUploadDB {
	t.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	store, err := storage.NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)

	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	db := &staleUploadDB{}
	router := chi.NewRouter()
	NewRPMUploadHandler(log, db, store, nil).Register(router)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/repositories/rpms/packages", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, req)

	if rw.Code != http.StatusOK {
		t.Fatalf("upload status %d: %s", rw.Code, rw.Body.String())
	}

	return db
}

// A source package is stored as src or nosrc, not as the architecture of the
// host that built it: it must not take the name of the binary package.
func TestRPMUploadSourcePackage(t *testing.T) {
	data, err := os.ReadFile("../../testdata/rpm/hello.rpm")
	if err != nil {
		t.Fatal(err)
	}

	// The package type in the lead: 0 is binary, 1 is source.
	data[7] = 1

	db := uploadRPM(t, "hello.src.rpm", data)

	if len(db.created) != 1 {
		t.Fatalf("stored packages = %d, want 1", len(db.created))
	}

	c := db.created[0]
	if want := c.Name + "-" + c.Version + "-" + c.Release + ".src.rpm"; c.Arch != "src" || c.Filename != want {
		t.Errorf("stored as %q with arch %q, want %q and src", c.Filename, c.Arch, want)
	}
}

func TestRPMArch(t *testing.T) {
	shipped, left := pkgrpm.SourceFile{Name: "a"}, pkgrpm.SourceFile{Name: "b", NoSource: true}

	for name, tc := range map[string]struct {
		pkg  pkgrpm.Package
		want string
	}{
		"binary":             {pkgrpm.Package{Arch: "x86_64"}, "x86_64"},
		"source":             {pkgrpm.Package{Arch: "x86_64", IsSource: true, Sources: []pkgrpm.SourceFile{shipped}}, "src"},
		"source left out":    {pkgrpm.Package{Arch: "noarch", IsSource: true, Sources: []pkgrpm.SourceFile{shipped, left}}, "nosrc"},
		"patch left out":     {pkgrpm.Package{Arch: "noarch", IsSource: true, Patches: []pkgrpm.SourceFile{left}}, "nosrc"},
		"source without any": {pkgrpm.Package{Arch: "noarch", IsSource: true}, "src"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := rpmArch(&tc.pkg); got != tc.want {
				t.Errorf("arch = %q, want %q", got, tc.want)
			}
		})
	}
}

// An rpm larger than the old in-memory form threshold (1 MiB) must leave no
// scratch file behind: the multipart parser's own temp file was never removed
// for a routed (copied) request.
func TestRPMUploadLeavesNoTempFile(t *testing.T) {
	assertEmpty := formattest.IsolatedTemp(t)

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	store, err := storage.NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile("../../testdata/rpm/weakdeps.rpm")
	if err != nil {
		t.Fatal(err)
	}

	// The payload is never read: padding it is a larger, still parseable, rpm.
	data = append(data, make([]byte, 3<<20)...)

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "weakdeps.rpm")
	_, _ = fw.Write(data)
	_ = mw.Close()

	router := chi.NewRouter()
	NewRPMUploadHandler(log, &staleUploadDB{}, store, nil).Register(router)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/repositories/rpms/packages", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, req)

	if rw.Code != http.StatusOK {
		t.Fatalf("upload status %d: %s", rw.Code, rw.Body.String())
	}

	assertEmpty()
}
