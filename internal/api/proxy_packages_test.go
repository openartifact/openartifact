// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
)

// ListCachedProxyFiles pages cachedFiles; the id of a file is its key.
func (db *catalogDB) ListCachedProxyFiles(_ context.Context, _, after string, limit int) ([]models.CachedProxyFile, error) {
	var out []models.CachedProxyFile

	for _, f := range db.cachedFiles {
		if f.CacheKey > after && len(out) < limit {
			out = append(out, f)
		}
	}

	return out, nil
}

func newProxyPackagesDB(format string, keys ...string) *catalogDB {
	slices.Sort(keys)

	db := &catalogDB{}
	db.repo = &models.Repository{ID: "r1", Name: "mirror", Format: format, RepoType: "proxy"}

	for i, k := range keys {
		db.cachedFiles = append(db.cachedFiles, models.CachedProxyFile{
			ID: k, CacheKey: k, SizeBytes: int64(10 * (i + 1)), CachedAt: time.Unix(int64(1000+i), 0),
		})
	}

	return db
}

func listProxyPackages(t *testing.T, db *catalogDB, query string) (responses.ProxyPackageListResponse, []string) {
	t.Helper()

	rw := serveCatalog(newCatalogHandler(t, db, adminTargets()), "/api/v1/repositories/mirror/proxy-packages?"+query)
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rw.Code, rw.Body.String())
	}

	var resp responses.ProxyPackageListResponse
	if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	var lines []string
	for _, p := range resp.Packages {
		lines = append(lines, fmt.Sprintf("%s %s %s %s", p.Name, p.Version, p.Arch, p.Distro))
	}

	return resp, lines
}

const (
	curlDeb = "pool/main/c/curl/curl_7.88.1-10+deb12u5_amd64.deb"
	vimDeb  = "pool/main/v/vim/vim_9.0.1378-2_arm64.deb"
)

func TestProxyPackagesDistribution(t *testing.T) {
	for _, tt := range []struct {
		name, format string
		keys, want   []string
	}{
		{
			"deb of the only cached release", "deb",
			[]string{"dists/bookworm/InRelease", "dists/bookworm-updates/InRelease", curlDeb, vimDeb},
			[]string{"curl 7.88.1-10+deb12u5 amd64 debian-12", "vim 9.0.1378-2 arm64 debian-12"},
		},
		{
			"deb of one of two releases", "deb", []string{"dists/bookworm/InRelease", "dists/trixie/InRelease", curlDeb, vimDeb},
			[]string{"curl 7.88.1-10+deb12u5 amd64 debian-12", "vim 9.0.1378-2 arm64 "},
		},
		{"deb beside an unknown release", "deb", []string{"dists/bookworm/InRelease", "dists/custom/InRelease", vimDeb}, []string{"vim 9.0.1378-2 arm64 "}},
		{"rpm", "rpm", []string{"repodata/repomd.xml", "Packages/bash-5.1.8-9.el9.x86_64.rpm"}, []string{"bash 5.1.8-9.el9 x86_64 rhel-9"}},
		{
			"apk in two releases", "apk", []string{"edge/main/x86_64/zlib-1.3.1-r2.apk", "v3.20/main/x86_64/zlib-1.3.1-r2.apk"},
			[]string{"zlib 1.3.1-r2 x86_64 alpine-3.20", "zlib 1.3.1-r2 x86_64 alpine-edge"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, got := listProxyPackages(t, newProxyPackagesDB(tt.format, tt.keys...), ""); !slices.Equal(got, tt.want) {
				t.Errorf("packages = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProxyPackagesFilterAndPage(t *testing.T) {
	db := newProxyPackagesDB("deb", "dists/bookworm/InRelease", curlDeb, vimDeb, "pool/main/z/zlib/zlib1g_1.2.13_amd64.deb")
	db.security = map[string]models.ArtifactSecurity{curlDeb: {SecurityCounts: models.SecurityCounts{High: 2}}}

	for _, tt := range []struct {
		query string
		total int
		first string
	}{
		{"", 3, "curl"}, {"limit=1&page=2", 3, "vim"}, {"limit=1&page=9", 3, ""},
		{"q=ZLIB", 1, "zlib1g"}, {"q=9.0", 1, "vim"}, {"arch=arm64", 1, "vim"}, {"distro=debian-11", 0, ""}, {"flagged=true", 1, "curl"},
	} {
		t.Run(tt.query, func(t *testing.T) {
			resp, _ := listProxyPackages(t, db, tt.query)

			first := ""
			if len(resp.Packages) > 0 {
				first = resp.Packages[0].Name
			}

			if resp.Total != tt.total || first != tt.first {
				t.Errorf("total %d, first %q; want %d, %q", resp.Total, first, tt.total, tt.first)
			}

			// The filter choices do not depend on the filters.
			if !slices.Equal(resp.Archs, []string{"amd64", "arm64"}) || !slices.Equal(resp.Distros, []string{"debian-12"}) {
				t.Errorf("archs %q, distros %q", resp.Archs, resp.Distros)
			}
		})
	}
}

func TestProxyPackagesCombinesTheFilesOfAVersion(t *testing.T) {
	scanned := time.Unix(5000, 0)
	dir := "org/acme/lib/1.0/lib-1.0"
	db := newProxyPackagesDB("maven", dir+".jar", dir+".pom")
	db.security = map[string]models.ArtifactSecurity{dir + ".jar": {ScannedAt: &scanned, Quarantined: true}}

	resp, _ := listProxyPackages(t, db, "")
	if len(resp.Packages) != 1 {
		t.Fatalf("packages = %+v", resp.Packages)
	}

	p := resp.Packages[0]
	if p.Name != "org.acme:lib" || p.FileCount != 2 || p.SizeBytes != 30 || p.Path != dir+".pom" ||
		!p.Quarantined || !p.Flagged || p.ScannedAt == nil {
		t.Errorf("package = %+v", p)
	}
}

func TestProxyPackagesUnsupportedAndRefused(t *testing.T) {
	if resp, _ := listProxyPackages(t, newProxyPackagesDB("raw", "a.bin"), ""); resp.Supported || resp.Total != 0 {
		t.Errorf("raw = %+v, want unsupported", resp)
	}

	hosted := newProxyPackagesDB("deb")
	hosted.repo.RepoType = "hosted"

	for _, tt := range []struct {
		name, query string
		db          *catalogDB
	}{{"hosted", "", hosted}, {"bad flagged", "flagged=x", newProxyPackagesDB("deb")}} {
		t.Run(tt.name, func(t *testing.T) {
			rw := serveCatalog(newCatalogHandler(t, tt.db, adminTargets()), "/api/v1/repositories/mirror/proxy-packages?"+tt.query)
			if rw.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rw.Code)
			}
		})
	}
}

func TestProxyPackagesDistributionFromTheURL(t *testing.T) {
	const docker = "dists/bookworm/pool/stable/arm64/docker-ce_24.0.7-1_arm64.deb"

	for _, tt := range []struct{ name, upstream, key, want string }{
		{"path below dists", "https://download.docker.com/linux/debian", docker, "debian-12"},
		{"path before the upstream", "https://packages.example/debian/11", docker, "debian-12"},
		{"version before the upstream", "https://packages.example/debian/11/prod", curlDeb, "debian-12"},
		{"number", "https://packages.microsoft.com/ubuntu/24.04/prod", vimDeb, "ubuntu-24.04"},
		{"openSUSE build service", "https://download.opensuse.org/repositories/x/xUbuntu_22.04/", vimDeb, "ubuntu-22.04"},
		{"codename", "https://mirror.example/trixie", vimDeb, "debian-13"},
		{"archive of every release", "https://deb.debian.org/debian", vimDeb, ""},
		{"codename in the host", "https://jammy.example/debian", vimDeb, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newProxyPackagesDB("deb", tt.key, "dists/bookworm/InRelease", "dists/trixie/InRelease")
			db.repo.UpstreamURL = tt.upstream

			resp, _ := listProxyPackages(t, db, "")
			if len(resp.Packages) != 1 || resp.Packages[0].Distro != tt.want {
				t.Errorf("packages = %+v, want one of %q", resp.Packages, tt.want)
			}
		})
	}
}
