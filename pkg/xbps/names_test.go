// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
)

func TestClassifyFile(t *testing.T) {
	for file, want := range map[string]xbps.FileKind{
		"x86_64-repodata":             xbps.FileRepodata,
		"x86_64-musl-repodata":        xbps.FileRepodata,
		"clang-21_3.x86_64.xbps":      xbps.FilePackage,
		"clang-21_3.x86_64.xbps.sig2": xbps.FilePackageSig,
		"foo-1.2.3_1.noarch.xbps":     xbps.FilePackage,
		"clang-21_3.x86_64.xbps.sig":  xbps.FileInvalid,
		"../x86_64-repodata":          xbps.FileInvalid,
		"clang.x86_64.xbps":           xbps.FileInvalid,
		"clang-21_3.X86.xbps":         xbps.FileInvalid,
		"a b-1_1.x86_64.xbps":         xbps.FileInvalid,
		"-repodata":                   xbps.FileInvalid,
	} {
		t.Run(file, func(t *testing.T) {
			if got, _ := xbps.ClassifyFile(file); got != want {
				t.Errorf("ClassifyFile(%q) = %d, want %d", file, got, want)
			}
		})
	}
}

func TestParsePackageFileName(t *testing.T) {
	pkgver, arch, ok := xbps.ParsePackageFileName("foo-1.2.3_1.aarch64.xbps")
	if !ok || pkgver != "foo-1.2.3_1" || arch != "aarch64" {
		t.Fatalf("ParsePackageFileName = %q %q %v", pkgver, arch, ok)
	}
}
