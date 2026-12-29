// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"maps"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

type apkProxyStore struct {
	artifacts []models.ApkArtifact
	entries   map[string]*models.ProxyCacheEntry
	reads     int
}

func (s *apkProxyStore) ListApkArtifacts(context.Context, []string) ([]models.ApkArtifact, error) {
	return s.artifacts, nil
}

func (s *apkProxyStore) GetProxyCacheEntry(_ context.Context, repoID, key string) (*models.ProxyCacheEntry, error) {
	s.reads++

	return s.entries[repoID+"/"+key], nil
}

type memBlobs map[string][]byte

func (b memBlobs) Get(_ context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b[key])), nil
}

// apkIndex is an APKINDEX.tar.gz of the given stanzas.
func apkIndex(t *testing.T, text string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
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

	return buf.Bytes()
}

// A proxied file takes its release from its path and its source package from
// the cached index of its directory; without either it is not scanned.
func TestApkSourcesProxy(t *testing.T) {
	t.Parallel()

	cached := func(id, key string) models.ApkArtifact {
		return models.ApkArtifact{ID: id, RepositoryID: "r", CacheKey: key}
	}
	store := &apkProxyStore{
		artifacts: []models.ApkArtifact{
			cached("sub", "v3.20/main/x86_64/libssl3-3.3.0-r2.apk"),
			cached("same", "v3.20/main/x86_64/openssl-3.3.0-r2.apk"),
			cached("unlisted", "v3.20/main/x86_64/curl-8.0.0-r0.apk"),
			cached("edge", "edge/main/x86_64/libssl3-3.3.0-r2.apk"),
			cached("noindex", "v3.19/main/x86_64/libssl3-3.1.0-r0.apk"),
			cached("flat", "libssl3-3.3.0-r2.apk"),
			cached("index", "v3.20/main/x86_64/APKINDEX.tar.gz"),
		},
		entries: map[string]*models.ProxyCacheEntry{
			"r/v3.20/main/x86_64/APKINDEX.tar.gz": {StatusCode: 200, BlobKey: "idx"},
		},
	}
	blobs := memBlobs{"idx": apkIndex(
		t,
		"C:Q1qqqqqqqqqqqqqqqqqqqqqqqqqqo=\nP:libssl3\nV:3.3.0-r2\nA:x86_64\no:openssl\n\nC:Q1qqqqqqqqqqqqqqqqqqqqqqqqqqo=\nP:openssl\nV:3.3.0-r2\nA:x86_64\no:openssl\n\n",
	)}

	got, err := NewApkSources(store, blobs).Resolve(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	packages := map[string]Package{}
	for id, src := range got {
		packages[id] = src.Package
	}

	apk := func(name, version, distro, source string) Package {
		return Package{Name: name, Version: version, Ecosystem: "apk", Distro: distro, Source: source}
	}
	want := map[string]Package{
		"sub":      apk("libssl3", "3.3.0-r2", "alpine-3.20", "openssl"),
		"same":     apk("openssl", "3.3.0-r2", "alpine-3.20", "openssl"),
		"unlisted": apk("curl", "8.0.0-r0", "", ""),
		"edge":     apk("libssl3", "3.3.0-r2", "", ""),
		"noindex":  apk("libssl3", "3.1.0-r0", "", ""),
	}

	if !maps.Equal(packages, want) {
		t.Errorf("packages = %+v\nwant %+v", packages, want)
	}

	// One read per index, however many files of its directory.
	if store.reads != 2 {
		t.Errorf("index lookups = %d, want 2", store.reads)
	}
}
