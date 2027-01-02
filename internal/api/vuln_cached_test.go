// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
)

const cachedPkgID = "dddddddd-dddd-dddd-dddd-dddddddddddd"

// cachedScanDB is a repository that holds one file, listed without a version.
type cachedScanDB struct {
	*distroScanDB

	repo models.Repository
	file string
}

func (db *cachedScanDB) GetRepositoryByName(context.Context, string) (*models.Repository, error) {
	repo := db.repo
	return &repo, nil
}

func (db *cachedScanDB) GetRepoComponentBlob(_ context.Context, repoID, id string) (*models.ComponentBlob, error) {
	if repoID != db.repo.ID || id != cachedPkgID {
		return nil, nil
	}

	return &models.ComponentBlob{ID: id, Format: db.repo.Format, Filename: db.file, Name: db.file, SHA256: "blob"}, nil
}

// debWithControl is a .deb that holds only its control member.
func debWithControl(t *testing.T, control string) string {
	t.Helper()

	var member bytes.Buffer

	gw := gzip.NewWriter(&member)
	tw := tar.NewWriter(gw)

	if err := tw.WriteHeader(&tar.Header{Name: "./control", Mode: 0o644, Size: int64(len(control))}); err != nil {
		t.Fatal(err)
	}

	if _, err := tw.Write([]byte(control)); err != nil {
		t.Fatal(err)
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder

	out.WriteString("!<arch>\n")

	for _, m := range []struct{ name, data string }{{"debian-binary", "2.0\n"}, {"control.tar.gz", member.String()}} {
		fmt.Fprintf(&out, "%-16s%-12s%-6s%-6s%-8s%-10d`\n%s", m.name, "0", "0", "0", "100644", len(m.data), m.data)

		if len(m.data)%2 == 1 {
			out.WriteString("\n")
		}
	}

	return out.String()
}

// A proxy lists a cached file by its path and without a version; the scan of one
// looks up the package the file holds.
func TestVulnScan_CachedFileOfAProxy(t *testing.T) {
	hello, err := os.ReadFile("../../testdata/rpm/hello.rpm")
	if err != nil {
		t.Fatal(err)
	}

	deb := debWithControl(t, "Package: libssl3\nSource: openssl (1:3.0.11-1)\nVersion: 2:3.0.11-1~deb12u2\n"+
		"Architecture: amd64\nMaintainer: A <a@b.c>\nDescription: test\n")
	debWant := vuln.Package{Name: "libssl3", Version: "2:3.0.11-1~deb12u2", Ecosystem: "deb"}.WithDebSource("openssl (1:3.0.11-1)")
	debPath := "pool/main/o/openssl/libssl3_3.0.11-1~deb12u2_amd64.deb"

	for _, tt := range []struct {
		name, repoType, format, ecosystem, id, file, body string

		want       vuln.Package
		wantStatus int
		wantCode   string
	}{
		{name: "deb", format: "deb", file: debPath, body: deb, want: debWant},
		{
			name: "rpm", format: "rpm", file: "Packages/o/oa-hello-1.0.0-1.x86_64.rpm", body: string(hello),
			want: vuln.Package{Name: "oa-hello", Version: "1.0.0", Release: "1", Ecosystem: "rpm"},
		},
		{
			name: "npm", format: "npm", file: "@babel/core/-/core-7.0.0.tgz",
			want: vuln.Package{Name: "@babel/core", Version: "7.0.0", Ecosystem: "npm"},
		},
		{
			name: "composer", format: "composer", file: "dists/monolog/monolog/2.9.1/abc.zip",
			want: vuln.Package{Name: "monolog/monolog", Version: "2.9.1", Ecosystem: "composer"},
		},
		{
			name: "pub", format: "pub", file: "api/archives/http-1.2.0.tar.gz",
			want: vuln.Package{Name: "http", Version: "1.2.0", Ecosystem: "pub"},
		},
		{name: "index", format: "deb", file: "dists/bookworm/main/binary-amd64/Packages.gz", wantStatus: http.StatusBadRequest},
		{name: "other ecosystem", format: "deb", ecosystem: "npm", file: debPath, body: deb, wantStatus: http.StatusBadRequest},
		{name: "damaged deb", format: "deb", file: debPath, body: "junk", wantStatus: 422, wantCode: "unreadable_artifact"},
		{name: "file of another repository", format: "deb", id: distroDebID, file: debPath, body: deb, wantStatus: http.StatusBadRequest},
		{name: "hosted", repoType: "hosted", format: "deb", file: debPath, body: deb, wantStatus: http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ecosystem, id, repoType := tt.ecosystem, tt.id, tt.repoType
			if ecosystem == "" {
				ecosystem = tt.format
			}

			if id == "" {
				id = cachedPkgID
			}

			if repoType == "" {
				repoType = "proxy"
			}

			db := &cachedScanDB{
				distroScanDB: newDistroScanDB(), file: tt.file,
				repo: models.Repository{ID: testRepoID, Name: "repo", Format: tt.format, RepoType: repoType},
			}
			db.debPackages, db.components = nil, nil

			rec := &scanRecorder{calls: map[string]vuln.Package{}}
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{"osv": rec.backend("osv")}).
				WithBlobs(&memBlobs{content: map[string]string{"blob": tt.body}})
			h.db, h.repoAccess.db = db, db

			rw := serveAs(func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") }, http.MethodPost,
				"/api/v1/repositories/repo/vuln/scan", scanBody(id, tt.file, "", ecosystem, `["osv"]`))

			if tt.wantStatus != 0 {
				if rw.Code != tt.wantStatus || !strings.Contains(rw.Body.String(), tt.wantCode) || len(db.created) != 0 {
					t.Fatalf("status = %d (%s), %d scans stored; want %d and none", rw.Code, rw.Body, len(db.created), tt.wantStatus)
				}

				return
			}

			if rw.Code != http.StatusOK {
				t.Fatalf("status = %d (%s), want 200", rw.Code, rw.Body)
			}

			<-db.updated

			got := rec.calls["osv"]
			got.Distro = ""

			if got != tt.want {
				t.Errorf("scanned %+v, want %+v", got, tt.want)
			}

			if s := db.created[0]; s.PackageName != tt.want.Name || s.PackageVersion != tt.want.Version {
				t.Errorf("stored scan of %s@%s, want %s@%s", s.PackageName, s.PackageVersion, tt.want.Name, tt.want.Version)
			}
		})
	}
}
