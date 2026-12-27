// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

const opensslCPE = "cpe:2.3:a:openssl:openssl:3.0.15-1\\~deb12u1:*:*:*:*:*:*:*"

// TestImageCycloneDXKeepsTheComponents converts an SBOM of every format an image
// can carry; each names openssl with a purl, a CPE and (but for SPDX 3) a license.
func TestImageCycloneDXKeepsTheComponents(t *testing.T) {
	const purl = "pkg:deb/debian/openssl@3.0.15-1~deb12u1"

	quoted, _ := json.Marshal(opensslCPE)
	cpe := string(quoted)

	tests := []struct{ name, format, doc, license string }{
		{"cyclonedx", "cyclonedx", `{"components":[{"type":"library","name":"openssl","version":"3.0.15-1~deb12u1","purl":"` + purl +
			`","cpe":` + cpe + `,"licenses":[{"license":{"id":"Apache-2.0"}}]}]}`, "Apache-2.0"},
		{
			"spdx json",
			"spdx-json",
			`{"packages":[{"name":"openssl","versionInfo":"3.0.15-1~deb12u1","licenseDeclared":"Apache-2.0","externalRefs":[
			{"referenceType":"cpe23Type","referenceLocator":` + cpe + `},{"referenceType":"purl","referenceLocator":"` + purl + `"}]}]}`,
			"Apache-2.0",
		},
		{"spdx 3", "spdx3-json", `{"@graph":[{"type":"software_Package","name":"openssl","software_packageVersion":"3.0.15-1~deb12u1",
			"software_packageUrl":"` + purl + `","externalIdentifier":[{"externalIdentifierType":"cpe23","identifier":` + cpe + `}]}]}`, ""},
		{"spdx tag-value", "spdx", "PackageName: openssl\nPackageVersion: 3.0.15-1~deb12u1\nPackageLicenseDeclared: Apache-2.0\n" +
			"ExternalRef: SECURITY cpe23Type " + opensslCPE + "\nExternalRef: PACKAGE-MANAGER purl " + purl + "\n", "Apache-2.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			comps, _, err := ReadComponents(strings.NewReader(tt.doc), tt.format, 10)
			if err != nil {
				t.Fatal(err)
			}

			bom := imageBOM(t, comps)
			if len(bom.Components) != 1 {
				t.Fatalf("components = %+v, want openssl only", bom.Components)
			}

			got, license := bom.Components[0], ""
			if len(got.Licenses) == 1 && got.Licenses[0].License != nil {
				license = got.Licenses[0].License.ID
			}

			if got.Name != "openssl" || got.Version != "3.0.15-1~deb12u1" || got.PURL != purl || got.CPE != opensslCPE ||
				license != tt.license {
				t.Errorf("component = %+v (license %q)", got, license)
			}
		})
	}
}

// TestImageCycloneDXStaysValid: packages an SBOM may name but a CycloneDX
// document may not hold as they are.
func TestImageCycloneDXStaysValid(t *testing.T) {
	bom := imageBOM(t, []Component{
		{Name: "no-purl", Version: "1"},
		{Name: "no-purl", Version: "1"},
		{Name: "no-purl", Version: "2", CPE: "cpe:2.3:a:broken"},
		{Version: "3"},
	})

	if len(bom.Components) != 2 {
		t.Fatalf("components = %+v, want the two versions of no-purl", bom.Components)
	}

	refs := map[string]bool{}

	for _, c := range bom.Components {
		if c.BOMRef == "" || refs[c.BOMRef] {
			t.Errorf("bom-ref %q is empty or repeated", c.BOMRef)
		}

		refs[c.BOMRef] = true

		if c.PURL != "" || c.CPE != "" {
			t.Errorf("component %s has purl %q and cpe %q, want none", c.BOMRef, c.PURL, c.CPE)
		}
	}
}

func imageBOM(t *testing.T, comps []Component) cdxBOM {
	t.Helper()

	decided := &fakeDB{stmts: []*models.VEXStatement{{ArtifactID: "imgs/app@1", VulnID: "CVE-2026-1", Status: "not_affected"}}}

	res, err := newFakeGen(decided).GenerateImageCycloneDX(context.Background(), "r", "imgs/app@1", "docker", nil, comps, CycloneDX15)
	if err != nil {
		t.Fatal(err)
	}

	var bom cdxBOM
	if err := json.Unmarshal(res.Body, &bom); err != nil {
		t.Fatal(err)
	}

	if len(bom.Vulnerabilities) != 0 {
		t.Errorf("vulnerabilities = %+v, want none", bom.Vulnerabilities)
	}

	if res.Components != len(bom.Components) {
		t.Errorf("count = %d, document has %d", res.Components, len(bom.Components))
	}

	return bom
}
