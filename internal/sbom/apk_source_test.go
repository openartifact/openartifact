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
