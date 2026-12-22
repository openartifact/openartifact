// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"bytes"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

func xbpsRow(t *testing.T, name, version, arch string) *models.XbpsPackage {
	t.Helper()

	props, err := xbps.ToJSON(xbps.Dict{"pkgname": name, "version": version, "pkgver": name + "-" + version, "architecture": arch})
	if err != nil {
		t.Fatal(err)
	}

	return &models.XbpsPackage{
		Name: name, Version: version, Arch: arch, Props: props,
		Filename: name + "-" + version + "." + arch + ".xbps", BlobSHA256: name + version + arch, SizeBytes: 10,
	}
}

func readIndex(t *testing.T, data []byte) (map[string]xbps.Dict, xbps.Dict) {
	t.Helper()

	got := map[string]xbps.Dict{}

	meta, err := xbpstest.ReadRepodata(bytes.NewReader(data), func(name string, e xbps.Dict) error {
		got[name] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return got, meta
}

func TestRenderXbpsRepodata(t *testing.T) {
	t.Parallel()

	pkgs := []*models.XbpsPackage{
		xbpsRow(t, "hello", "1.0_1", "x86_64"),
		xbpsRow(t, "hello", "1.10_1", "x86_64"), // newer than 1.9 by version order, not by string order
		xbpsRow(t, "hello", "1.9_1", "x86_64"),
		xbpsRow(t, "hello", "2.0_1", "aarch64"),
		xbpsRow(t, "data", "3_1", "noarch"),
	}

	blobs, err := renderXbpsRepodata(pkgs, xbps.Dict{"signature-by": "me"})
	if err != nil {
		t.Fatal(err)
	}

	if len(blobs) != 2 || blobs["x86_64-repodata"] == nil || blobs["aarch64-repodata"] == nil {
		t.Fatalf("documents = %d, want x86_64 and aarch64 only (noarch has none of its own)", len(blobs))
	}

	x86, meta := readIndex(t, blobs["x86_64-repodata"])
	if len(x86) != 2 || x86["hello"].Str("pkgver") != "hello-1.10_1" || x86["data"] == nil {
		t.Errorf("x86_64 index = %v, want the newest hello and the noarch package", x86)
	}

	if x86["hello"]["filename-sha256"] != "hello1.10_1x86_64" || x86["hello"]["filename-size"] != int64(10) {
		t.Errorf("entry = %v", x86["hello"])
	}

	if meta.Str("signature-by") != "me" {
		t.Errorf("meta = %v", meta)
	}

	arm, _ := readIndex(t, blobs["aarch64-repodata"])
	if len(arm) != 2 || arm["hello"].Str("pkgver") != "hello-2.0_1" {
		t.Errorf("aarch64 index = %v", arm)
	}
}

func TestRenderXbpsRepodataNoarchOnly(t *testing.T) {
	t.Parallel()

	blobs, err := renderXbpsRepodata([]*models.XbpsPackage{xbpsRow(t, "data", "3_1", "noarch")}, nil)
	if err != nil || len(blobs) != 0 {
		t.Errorf("noarch-only repository: %d documents, %v; want none", len(blobs), err)
	}
}

func TestXbpsIndexPrefersArchOverNoarchAtSameVersion(t *testing.T) {
	t.Parallel()

	idx, err := xbpsIndex([]*models.XbpsPackage{xbpsRow(t, "x", "1_1", "noarch"), xbpsRow(t, "x", "1_1", "x86_64")}, "x86_64")
	if err != nil {
		t.Fatal(err)
	}

	if idx["x"]["filename-sha256"] != "x1_1x86_64" {
		t.Errorf("entry = %v", idx["x"])
	}
}
