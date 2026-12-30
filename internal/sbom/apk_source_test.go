// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"strings"
	"testing"
)

// Trivy states the source package of an Alpine package outside its Package
// URL; a scan looks the advisories up under it, so it must reach the URL.
func TestReadComponentsKeepsApkSourcePackage(t *testing.T) {
	const purl = "pkg:apk/alpine/libssl3@3.1.0-r4?arch=x86_64&distro=3.18.0"

	docs := map[string]struct{ format, doc string }{
		"trivy cyclonedx": {"cyclonedx", `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[
			{"type":"library","name":"libssl3","version":"3.1.0-r4","purl":"` + purl + `",
			 "properties":[{"name":"aquasecurity:trivy:SrcName","value":"openssl"}]}]}`},
		"trivy spdx": {"spdx-json", `{"spdxVersion":"SPDX-2.3","SPDXID":"SPDXRef-DOCUMENT","packages":[
			{"name":"libssl3","SPDXID":"SPDXRef-a","versionInfo":"3.1.0-r4",
			 "sourceInfo":"built package from: openssl 3.1.0-r4",
			 "externalRefs":[{"referenceCategory":"PACKAGE-MANAGER","referenceType":"purl","referenceLocator":"` + purl + `"}]}]}`},
		"trivy spdx tag-value": {"spdx", "SPDXVersion: SPDX-2.3\nSPDXID: SPDXRef-DOCUMENT\n\nPackageName: libssl3\n" +
			"SPDXID: SPDXRef-a\nPackageVersion: 3.1.0-r4\nPackageSourceInfo: <text>built package from: openssl 3.1.0-r4</text>\n" +
			"ExternalRef: PACKAGE-MANAGER purl " + purl + "\n"},
		"syft purl": {"cyclonedx", `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[
			{"type":"library","name":"libssl3","version":"3.1.0-r4","purl":"` + purl + `&upstream=openssl"}]}`},
	}

	for name, d := range docs {
		t.Run(name, func(t *testing.T) {
			comps, _, err := ReadComponents(strings.NewReader(d.doc), d.format, 10)
			if err != nil {
				t.Fatal(err)
			}

			if len(comps) != 1 || comps[0].PURL != purl+"&upstream=openssl" {
				t.Fatalf("components = %+v", comps)
			}
		})
	}
}

// A deb can share the name of its source package but not the version: a rebuild
// ("+b1") does.
func TestReadComponentsKeepsDebSourceVersion(t *testing.T) {
	const purl = "pkg:deb/debian/lvm2@2.03.16-2%2Bb1?distro=debian-12"

	for name, tc := range map[string]struct{ srcVersion, want string }{
		"rebuild":      {"2.03.16-2", purl + "&upstream=lvm2%402.03.16-2"},
		"same version": {"2.03.16-2+b1", purl},
	} {
		cdxVersion, release, _ := strings.Cut(tc.srcVersion, "-")

		docs := map[string]string{
			"cyclonedx": `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[
				{"type":"library","name":"lvm2","version":"2.03.16-2+b1","purl":"` + purl + `",
				 "properties":[{"name":"aquasecurity:trivy:SrcName","value":"lvm2"},
				  {"name":"aquasecurity:trivy:SrcVersion","value":"` + cdxVersion + `"},
				  {"name":"aquasecurity:trivy:SrcRelease","value":"` + release + `"}]}]}`,
			"spdx-json": `{"spdxVersion":"SPDX-2.3","SPDXID":"SPDXRef-DOCUMENT","packages":[
				{"name":"lvm2","SPDXID":"SPDXRef-a","versionInfo":"2.03.16-2+b1",
				 "sourceInfo":"built package from: lvm2 ` + tc.srcVersion + `",
				 "externalRefs":[{"referenceCategory":"PACKAGE-MANAGER","referenceType":"purl","referenceLocator":"` + purl + `"}]}]}`,
			"spdx": "SPDXVersion: SPDX-2.3\nSPDXID: SPDXRef-DOCUMENT\n\nPackageName: lvm2\nSPDXID: SPDXRef-a\n" +
				"PackageVersion: 2.03.16-2+b1\nPackageSourceInfo: <text>built package from: lvm2 " + tc.srcVersion + "</text>\n" +
				"ExternalRef: PACKAGE-MANAGER purl " + purl + "\n",
		}

		for format, doc := range docs {
			t.Run(name+"/"+format, func(t *testing.T) {
				comps, _, err := ReadComponents(strings.NewReader(doc), format, 10)
				if err != nil {
					t.Fatal(err)
				}

				if len(comps) != 1 || comps[0].PURL != tc.want {
					t.Fatalf("components = %+v, want %s", comps, tc.want)
				}
			})
		}
	}
}

// Debian advisories name the source package too, and a deb can be versioned
// apart from its source; Trivy splits that version into parts in CycloneDX.
func TestReadComponentsKeepsDebSourcePackage(t *testing.T) {
	const (
		purl = "pkg:deb/debian/libdevmapper1.02.1@1.02.185-2?arch=amd64&distro=debian-12&epoch=2"
		want = purl + "&upstream=lvm2%401%3A2.03.16-2"
	)

	docs := map[string]struct{ format, doc string }{
		"trivy cyclonedx": {"cyclonedx", `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[
			{"type":"library","name":"libdevmapper1.02.1","version":"2:1.02.185-2","purl":"` + purl + `",
			 "properties":[{"name":"aquasecurity:trivy:SrcEpoch","value":"1"},{"name":"aquasecurity:trivy:SrcName","value":"lvm2"},
			  {"name":"aquasecurity:trivy:SrcRelease","value":"2"},{"name":"aquasecurity:trivy:SrcVersion","value":"2.03.16"}]}]}`},
		"trivy spdx": {"spdx-json", `{"spdxVersion":"SPDX-2.3","SPDXID":"SPDXRef-DOCUMENT","packages":[
			{"name":"libdevmapper1.02.1","SPDXID":"SPDXRef-a","versionInfo":"2:1.02.185-2",
			 "sourceInfo":"built package from: lvm2 1:2.03.16-2",
			 "externalRefs":[{"referenceCategory":"PACKAGE-MANAGER","referenceType":"purl","referenceLocator":"` + purl + `"}]}]}`},
		"trivy spdx tag-value": {"spdx", "SPDXVersion: SPDX-2.3\nSPDXID: SPDXRef-DOCUMENT\n\nPackageName: libdevmapper1.02.1\n" +
			"SPDXID: SPDXRef-a\nPackageVersion: 2:1.02.185-2\nPackageSourceInfo: <text>built package from: lvm2 1:2.03.16-2</text>\n" +
			"ExternalRef: PACKAGE-MANAGER purl " + purl + "\n"},
	}

	for name, d := range docs {
		t.Run(name, func(t *testing.T) {
			comps, _, err := ReadComponents(strings.NewReader(d.doc), d.format, 10)
			if err != nil {
				t.Fatal(err)
			}

			if len(comps) != 1 || comps[0].PURL != want {
				t.Fatalf("components = %+v, want %s", comps, want)
			}
		})
	}
}
