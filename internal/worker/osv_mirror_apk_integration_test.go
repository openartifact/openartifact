// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/osv"
	"github.com/openartifact/openartifact/internal/vuln"
)

// The mirror imports the real Alpine records per release and re-matches hosted
// and cached apk files against their own release, by source package.
func TestOSVMirrorRematchApk(t *testing.T) {
	s := newOSVSeed(t)
	ctx := context.Background()
	org := trashTestOrgID

	repo := &models.Repository{Name: "osv-hosted-apk", Format: "apk", RepoType: "hosted", ProjectID: &org}
	if err := s.pg.CreateRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}

	ids := map[string]string{}
	hosted := func(branch, name, version string) {
		t.Helper()

		_, sha := s.blob(branch+name+version, 2*time.Hour)
		pkg := &models.ApkPackage{
			RepositoryID: repo.ID, Branch: branch, Repo: "main", Arch: "x86_64", PkgArch: "x86_64",
			Name: name, Version: version, Origin: "openssl", BlobKey: sha, BlobSHA256: sha, SizeBytes: 1,
		}
		if err := s.pg.CreateApkPackage(ctx, pkg); err != nil {
			t.Fatal(err)
		}

		ids[branch+" "+name+" "+version] = pkg.ID
	}

	hosted("v3.20", "libssl3", "3.3.0-r2")
	hosted("v3.20", "openssl", "3.3.2-r0")
	hosted("edge", "libssl3", "3.3.0-r2")

	proxyID := s.createProxyRepo(&models.Repository{Name: "osv-proxy-apk", Format: "apk"})

	index := apkIndexOf(t, "C:Q1qqqqqqqqqqqqqqqqqqqqqqqqqqo=\nP:libcrypto3\nV:3.3.0-r2\nA:x86_64\no:openssl\n\n")

	_, indexSHA := s.blob(index, 2*time.Hour)
	s.cacheEntry(proxyID, "v3.20/main/x86_64/APKINDEX.tar.gz", indexSHA, -time.Hour)

	_, pkgSHA := s.blob("cached apk", 2*time.Hour)
	s.cacheEntry(proxyID, "v3.20/main/x86_64/libcrypto3-3.3.0-r2.apk", pkgSHA, -time.Hour)

	fixture := newOSVFixtureServer(t)
	fixture.ecosystem = "Alpine"

	var records []string

	for _, id := range []string{"ALPINE-CVE-2024-5535", "ALPINE-CVE-2024-6119"} {
		raw, err := os.ReadFile("../vuln/testdata/alpine/" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}

		records = append(records, string(raw))
	}

	fixture.publish("v1", records...)

	importer, err := osv.NewImporter(
		s.pg,
		osv.Options{BaseURL: fixture.srv.URL, Ecosystems: []string{"Alpine"}, Client: fixture.srv.Client()},
		testLogger(t),
	)
	if err != nil {
		t.Fatal(err)
	}

	w := NewOSVMirrorWorker(s.pg, importer, []string{"Alpine"}, testLogger(t), 0).
		WithApkSources(vuln.NewApkSources(s.pg, s.blobs))

	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// The fixed openssl and the edge package have no result at all.
	want := map[string]string{
		"osv-hosted-apk v3.20/main/libssl3 3.3.0-r2": "5535,6119",
		"osv-proxy-apk libcrypto3 3.3.0-r2":          "5535,6119",
	}
	if got := apkFindings(t, s); !maps.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}

	advisories, err := s.pg.CountOSVAdvisories(ctx, "Alpine")
	if err != nil || advisories != 2 {
		t.Fatalf("CountOSVAdvisories(Alpine) = %d, %v; want 2", advisories, err)
	}

	// Removing the ecosystem drops the advisories of every release.
	if _, err := s.pg.RemoveOSVAdvisories(ctx, "Alpine", []string{"ALPINE-CVE-2024-5535"}); err != nil {
		t.Fatal(err)
	}

	if left, err := s.pg.ListOSVAdvisoryModified(
		ctx,
		"Alpine",
	); err != nil ||
		!slices.Equal(slices.Collect(maps.Keys(left)), []string{"ALPINE-CVE-2024-6119"}) {
		t.Fatalf("ListOSVAdvisoryModified(Alpine) = %v, %v", left, err)
	}

	hostedID := ids["v3.20 libssl3 3.3.0-r2"]

	// The listing ids a manual scan is asked for resolve within their repository.
	got, err := s.pg.ListApkArtifacts(ctx, []string{hostedID, "not-a-uuid"})
	if err != nil || len(got) != 1 || got[0].Branch != "v3.20" || got[0].Name != "libssl3" || got[0].Origin != "openssl" ||
		got[0].ListName != "v3.20/main/libssl3" || got[0].RepositoryID != repo.ID {
		t.Fatalf("ListApkArtifacts = %+v, %v", got, err)
	}
}

// apkFindings lists the advisories of each stored result, by repository, package
// version and release directory.
func apkFindings(t *testing.T, s *osvSeed) map[string]string {
	t.Helper()

	rows, err := s.pg.GetDB().QueryContext(context.Background(), `
		SELECT r.name, vr.package_name, vr.package_version, vr.vulnerabilities::text
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id AND sj.scanner = 'osv'
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		JOIN repositories r ON r.id = ref.repository_id`)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]string{}

	for rows.Next() {
		var repoName, name, version, raw string
		if err := rows.Scan(&repoName, &name, &version, &raw); err != nil {
			t.Fatal(err)
		}

		var found []string

		for _, id := range []string{"ALPINE-CVE-2024-5535", "ALPINE-CVE-2024-6119"} {
			if strings.Contains(raw, `"`+id+`"`) {
				found = append(found, strings.TrimPrefix(id, "ALPINE-CVE-2024-"))
			}
		}

		slices.Sort(found)
		out[repoName+" "+name+" "+version] = strings.Join(found, ",")
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// apkIndexOf is an APKINDEX.tar.gz of the given stanzas.
func apkIndexOf(t *testing.T, text string) string {
	t.Helper()

	var index bytes.Buffer

	gz := gzip.NewWriter(&index)
	tw := tar.NewWriter(gz)

	if err := tw.WriteHeader(&tar.Header{Name: "APKINDEX", Mode: 0o644, Size: int64(len(text))}); err != nil {
		t.Fatal(err)
	}

	if _, err := tw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	return index.String()
}
