// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

// xbpsDB is an in-memory xbps package store with the unique live file name.
type xbpsDB struct {
	*formattest.DB

	pkgs map[string]*models.XbpsPackage
	meta map[string]*models.RepoMetadata
	used int64
}

func (*xbpsDB) ListLicensePolicies(context.Context, string) ([]*models.LicensePolicy, error) {
	return nil, nil
}

func (d *xbpsDB) ReserveStorageUsage(_ context.Context, _ string, size int64, _ int) (bool, error) {
	d.used += size
	return true, nil
}

func (d *xbpsDB) DecrementStorageUsage(_ context.Context, _ string, size int64, _ int) error {
	d.used -= size
	return nil
}

func (d *xbpsDB) CreateXbpsPackage(_ context.Context, p *models.XbpsPackage) error {
	if d.pkgs[p.Filename] != nil {
		return database.ErrDuplicate
	}

	p.ID = "pkg-" + p.Filename
	d.pkgs[p.Filename] = p

	return nil
}

func (d *xbpsDB) GetXbpsPackageByFilename(_ context.Context, _, filename string) (*models.XbpsPackage, error) {
	return d.pkgs[filename], nil
}

func (d *xbpsDB) DeleteXbpsPackage(_ context.Context, _, id string) error {
	for name, p := range d.pkgs {
		if p.ID == id {
			delete(d.pkgs, name)

			return nil
		}
	}

	return database.ErrTrashNotFound
}

func (d *xbpsDB) GetRepoMetadataByPath(_ context.Context, _, path string) (*models.RepoMetadata, error) {
	return d.meta[path], nil
}

type regenRecorder struct{ repos []string }

func (r *regenRecorder) NotifyStale(repoID string) { r.repos = append(r.repos, repoID) }

type staticKeys struct{ signer *xbps.Signer }

func (k staticKeys) SignerForRepo(context.Context, *models.Repository) (*xbps.Signer, error) {
	return k.signer, nil
}

type fixture struct {
	h     *HTTPHandler
	db    *xbpsDB
	bs    *formattest.BlobStore
	pub   *formattest.Publisher
	regen *regenRecorder
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	db := &xbpsDB{DB: formattest.NewDB("xbps"), pkgs: map[string]*models.XbpsPackage{}, meta: map[string]*models.RepoMetadata{}}
	f := &fixture{db: db, bs: formattest.NewBlobStore(), pub: &formattest.Publisher{}, regen: &regenRecorder{}}
	f.h = NewHTTPHandler(formattest.NewLogger(t), db, f.bs, "http://localhost")
	f.h.SetPublisher(f.pub)
	f.h.SetRegenerator(f.regen)

	return f
}

func (f *fixture) do(method, target string, body []byte, headers ...string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == nil {
		req = formattest.Request(method, target, nil)
	} else {
		req = formattest.Request(method, target, bytes.NewReader(body))
	}

	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}

	return formattest.Do(f.h.RegisterRepoRoutes, req)
}

const helloFile = "hello-1.0_1.x86_64.xbps"

func TestUploadDownloadDelete(t *testing.T) {
	f := newFixture(t)
	pkg := xbpstest.Package(t, "hello", "1.0_1", "x86_64", nil)
	url := "/repos/myrepo/" + helloFile

	if w := f.do(http.MethodPut, url, pkg); w.Code != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", w.Code, w.Body.String())
	}

	row := f.db.pkgs[helloFile]
	if row == nil || row.Name != "hello" || row.Version != "1.0_1" || row.Arch != "x86_64" || row.BlobKey == "" {
		t.Fatalf("row = %+v", row)
	}

	sum := sha256.Sum256(pkg)
	if row.SizeBytes != int64(len(pkg)) || row.BlobSHA256 != hexOf(sum[:]) {
		t.Errorf("size/digest = %d %s", row.SizeBytes, row.BlobSHA256)
	}

	props, err := xbps.FromJSON(row.Props)
	if err != nil || props.Str("short_desc") != "test package hello" {
		t.Errorf("stored props = %v, %v", props, err)
	}

	if len(f.regen.repos) != 1 || f.db.used != int64(len(pkg)) {
		t.Errorf("regeneration requests = %v, quota used = %d", f.regen.repos, f.db.used)
	}

	if evs := f.pub.Events(); len(evs) != 1 || evs[0].Type != webhook.EventArtifactUploaded || evs[0].Artifact()["path"] != helloFile {
		t.Errorf("events = %+v", evs)
	}

	if w := f.do(http.MethodPut, url, pkg); w.Code != http.StatusConflict {
		t.Errorf("duplicate upload = %d, want 409", w.Code)
	}

	assertDownload(t, f, url, pkg)
	assertDelete(t, f, url)
}

func assertDownload(t *testing.T, f *fixture, url string, pkg []byte) {
	t.Helper()

	if w := f.do(http.MethodGet, url, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), pkg) {
		t.Fatalf("download status = %d, %d bytes", w.Code, w.Body.Len())
	}

	w := f.do(http.MethodGet, url, nil, "Range", "bytes=10-")
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), pkg[10:]) {
		t.Fatalf("range status = %d, %d bytes", w.Code, w.Body.Len())
	}
}

func assertDelete(t *testing.T, f *fixture, url string) {
	t.Helper()

	if w := f.do(http.MethodDelete, url, nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", w.Code, w.Body.String())
	}

	if f.db.pkgs[helloFile] != nil || len(f.regen.repos) != 2 || f.db.used != 0 {
		t.Errorf("after delete: row %v, regeneration requests %v, quota used %d", f.db.pkgs[helloFile], f.regen.repos, f.db.used)
	}

	if w := f.do(http.MethodGet, url, nil); w.Code != http.StatusNotFound {
		t.Errorf("download after delete = %d, want 404", w.Code)
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"

	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}

	return string(out)
}

// lostRaceDB still finds the package a concurrent request has just deleted.
type lostRaceDB struct {
	*xbpsDB

	stale *models.XbpsPackage
}

func (d *lostRaceDB) GetXbpsPackageByFilename(context.Context, string, string) (*models.XbpsPackage, error) {
	return d.stale, nil
}

func TestDeleteLosingARaceKeepsTheQuota(t *testing.T) {
	f := newFixture(t)
	f.db.used = 100
	f.h.DB = &lostRaceDB{xbpsDB: f.db, stale: &models.XbpsPackage{ID: "gone", Name: "hello", Filename: helloFile, SizeBytes: 40}}

	if w := f.do(http.MethodDelete, "/repos/myrepo/"+helloFile, nil); w.Code != http.StatusNotFound {
		t.Errorf("delete = %d, want 404", w.Code)
	}

	if f.db.used != 100 || len(f.regen.repos) != 0 {
		t.Errorf("quota used %d, regenerations %v; want 100 and none", f.db.used, f.regen.repos)
	}
}

func TestUploadRefusals(t *testing.T) {
	f := newFixture(t)
	pkg := xbpstest.Package(t, "hello", "1.0_1", "x86_64", nil)

	for name, tc := range map[string]struct {
		file string
		body []byte
	}{
		"index":          {"x86_64-repodata", pkg},
		"signature":      {helloFile + ".sig2", []byte("sig")},
		"not a package":  {"foo-1.0_1.x86_64.xbps", []byte("not an archive")},
		"wrong name":     {"hello-2.0_1.x86_64.xbps", pkg},
		"wrong arch":     {"hello-1.0_1.aarch64.xbps", pkg},
		"no arch suffix": {"hello-1.0_1.xbps", pkg},
	} {
		t.Run(name, func(t *testing.T) {
			if w := f.do(http.MethodPut, "/repos/myrepo/"+tc.file, tc.body); w.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", w.Code)
			}
		})
	}

	if len(f.db.pkgs) != 0 || f.db.used != 0 || len(f.regen.repos) != 0 {
		t.Errorf("a refused upload left rows %v, quota %d, regenerations %v", f.db.pkgs, f.db.used, f.regen.repos)
	}
}

func TestSignature(t *testing.T) {
	f := newFixture(t)
	pkg := xbpstest.Package(t, "hello", "1.0_1", "x86_64", nil)

	if w := f.do(http.MethodPut, "/repos/myrepo/"+helloFile, pkg); w.Code != http.StatusCreated {
		t.Fatalf("upload = %d", w.Code)
	}

	// No key service: nothing to sign with.
	if w := f.do(http.MethodGet, "/repos/myrepo/"+helloFile+".sig2", nil); w.Code != http.StatusNotFound {
		t.Errorf("unsigned repository: .sig2 = %d, want 404", w.Code)
	}

	key, err := xbps.GenerateKey(2048)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := xbps.NewSigner(key, "test")
	if err != nil {
		t.Fatal(err)
	}

	f.h.SetKeys(staticKeys{signer})

	w := f.do(http.MethodGet, "/repos/myrepo/"+helloFile+".sig2", nil)
	if w.Code != http.StatusOK {
		t.Fatalf(".sig2 = %d", w.Code)
	}

	digest := sha256.Sum256(pkg)
	if err := xbpstest.VerifyDigest(&key.PublicKey, digest[:], w.Body.Bytes()); err != nil {
		t.Errorf("the signature does not verify with the published key: %v", err)
	}

	etag := w.Header().Get("ETag")
	if w := f.do(http.MethodGet, "/repos/myrepo/"+helloFile+".sig2", nil, "If-None-Match", etag); w.Code != http.StatusNotModified {
		t.Errorf("revalidated .sig2 = %d, want 304", w.Code)
	}

	if w := f.do(http.MethodGet, "/repos/myrepo/other-1.0_1.x86_64.xbps.sig2", nil); w.Code != http.StatusNotFound {
		t.Errorf(".sig2 of an unknown package = %d, want 404", w.Code)
	}
}

func TestServeRepodata(t *testing.T) {
	f := newFixture(t)

	if w := f.do(http.MethodGet, "/repos/myrepo/x86_64-repodata", nil); w.Code != http.StatusNotFound {
		t.Errorf("repodata before generation = %d, want 404", w.Code)
	}

	f.bs.Blobs["repodatasha"] = []byte("index bytes")
	f.db.meta["x86_64-repodata"] = &models.RepoMetadata{BlobSHA256: "repodatasha", LastGenerated: formattest.Origin()}

	w := f.do(http.MethodGet, "/repos/myrepo/x86_64-repodata", nil)
	if w.Code != http.StatusOK || w.Body.String() != "index bytes" || w.Header().Get("Last-Modified") == "" {
		t.Fatalf("repodata = %d %q", w.Code, w.Body.String())
	}

	if w := f.do(
		http.MethodGet,
		"/repos/myrepo/x86_64-repodata",
		nil,
		"If-None-Match",
		w.Header().Get("ETag"),
	); w.Code != http.StatusNotModified {
		t.Errorf("revalidated repodata = %d, want 304", w.Code)
	}

	since := f.do(http.MethodGet, "/repos/myrepo/x86_64-repodata", nil, "If-Modified-Since", w.Header().Get("Last-Modified"))
	if since.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since = Last-Modified: %d, want 304", since.Code)
	}

	for _, h := range []string{"ETag", "Cache-Control", "Vary"} {
		if got, want := since.Header().Get(h), w.Header().Get(h); want == "" || got != want {
			t.Errorf("%s of the 304 = %q, want %q as on the 200", h, got, want)
		}
	}

	for _, p := range []string{"/repos/myrepo/nothing", "/repos/other/x86_64-repodata"} {
		if w := f.do(http.MethodGet, p, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, w.Code)
		}
	}
}
