// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import "testing"

func TestCachedPackageOf(t *testing.T) {
	for _, tt := range []struct {
		format, key string
		want        CachedPackage // zero: names no package
	}{
		{"deb", "pool/main/c/curl/curl_7.88.1-10+deb12u5_amd64.deb", CachedPackage{"curl", "7.88.1-10+deb12u5", "amd64"}},
		{
			"deb", "dists/bookworm/pool/stable/arm64/docker-ce_24.0.7-1~debian.12~bookworm_arm64.deb",
			CachedPackage{"docker-ce", "24.0.7-1~debian.12~bookworm", "arm64"},
		},
		{"deb", "dists/bookworm/main/binary-amd64/Packages.xz", CachedPackage{}},
		{"rpm", "Packages/b/bash-5.1.8-9.el9.x86_64.rpm", CachedPackage{"bash", "5.1.8-9.el9", "x86_64"}},
		{"rpm", "repodata/repomd.xml", CachedPackage{}},
		{"apk", "v3.20/main/aarch64/busybox-1.36.1-r29.apk", CachedPackage{"busybox", "1.36.1-r29", "aarch64"}},
		{"apk", "v3.20/main/aarch64/APKINDEX.tar.gz", CachedPackage{}},
		{"pacman", "core/os/x86_64/zlib-1.3.1-2-x86_64.pkg.tar.zst", CachedPackage{"zlib", "1.3.1-2", "x86_64"}},
		{"xbps", "current/bash-5.2.032_1.x86_64.xbps", CachedPackage{"bash", "5.2.032_1", "x86_64"}},
		{"conda", "linux-64/numpy-1.26.4-py311h64a7726_0.conda", CachedPackage{"numpy", "1.26.4-py311h64a7726_0", "linux-64"}},
		{"conda", "linux-64/repodata.json", CachedPackage{}},
		{"npm", "@babel/core/-/core-7.0.0.tgz", CachedPackage{"@babel/core", "7.0.0", ""}},
		{"npm", "lodash", CachedPackage{}},
		{"composer", "dists/monolog/monolog/3.5.0/abc.zip", CachedPackage{"monolog/monolog", "3.5.0", ""}},
		{"composer", "p2/monolog/monolog.json", CachedPackage{}},
		{"ansible", "api/v3/artifacts/collections/community-general-9.1.0.tar.gz", CachedPackage{"community.general", "9.1.0", ""}},
		{"maven", "org/slf4j/slf4j-api/2.0.1/slf4j-api-2.0.1.jar", CachedPackage{"org.slf4j:slf4j-api", "2.0.1", ""}},
		{"raw", "a/b.bin", CachedPackage{}},
	} {
		t.Run(tt.format+" "+tt.key, func(t *testing.T) {
			got, ok := CachedPackageOf(tt.format, tt.key)
			if got != tt.want || ok != (tt.want != CachedPackage{}) {
				t.Errorf("CachedPackageOf = %+v, %t; want %+v", got, ok, tt.want)
			}
		})
	}

	if KeysNamePackages("raw") || !KeysNamePackages("deb") || !KeysNamePackages("npm") {
		t.Error("KeysNamePackages is wrong for raw, deb or npm")
	}
}
