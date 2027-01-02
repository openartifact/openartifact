// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReadComponentLayers(t *testing.T) {
	l1, l2 := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64)

	tests := []struct {
		name, format, doc string
		want              map[string][]string
	}{
		{
			"Syft CycloneDX", "cyclonedx",
			`{"components":[{"name":"curl","version":"8","purl":"pkg:deb/debian/curl@8","properties":[
				{"name":"syft:location:0:layerID","value":"` + l2 + `"},{"name":"syft:location:0:path","value":"/var/lib/dpkg/status"},
				{"name":"syft:location:1:layerID","value":"` + l1 + `"}]},{"name":"none","version":"1"}]}`,
			map[string][]string{"pkg:deb/debian/curl@8": {l1, l2}},
		},
		{
			"Trivy CycloneDX", "cyclonedx",
			`{"components":[{"name":"six","version":"1","properties":[{"name":"aquasecurity:trivy:LayerDiffID","value":"` + l1 + `"}]}]}`,
			map[string][]string{"six@1": {l1}},
		},
		{
			// The relationships may come before what they connect.
			"BuildKit SPDX", "spdx-json",
			`{"relationships":[
				{"spdxElementId":"P","relatedSpdxElement":"F1","relationshipType":"OTHER","comment":"evident-by: indicates the package"},
				{"spdxElementId":"P","relatedSpdxElement":"F2","relationshipType":"CONTAINS"},
				{"spdxElementId":"P","relatedSpdxElement":"F4","relationshipType":"CONTAINS"},
				{"spdxElementId":"P","relatedSpdxElement":"F3","relationshipType":"OTHER"}],
			"packages":[{"SPDXID":"P","name":"bash","versionInfo":"5"},{"SPDXID":"Q","name":"lonely","versionInfo":"1"}],
			"files":[{"SPDXID":"F1","comment":"layerID: ` + l1 + `"},{"SPDXID":"F2","comment":"layerID: ` + l2 + `"},
				{"SPDXID":"F4","comment":"layerID: ` + l2 + `"},
				{"SPDXID":"F3","comment":"layerID: sha256:` + strings.Repeat("3", 64) + `"}]}`,
			map[string][]string{"bash@5": {l1, l2}},
		},
		{
			"Trivy SPDX", "spdx-json",
			`{"packages":[{"SPDXID":"A","name":"a","versionInfo":"1","attributionTexts":["PkgID: a@1","LayerDiffID: ` + l1 + `"]},
				{"SPDXID":"B","name":"b","versionInfo":"1","annotations":[{"comment":"LayerDiffID: ` + l2 + `"}]}],"files":null}`,
			map[string][]string{"a@1": {l1}, "b@1": {l2}},
		},
		{
			"a layer stated by packages of one component and by their files", "spdx-json",
			`{"packages":[{"SPDXID":"A","name":"a","versionInfo":"1","attributionTexts":["LayerDiffID: ` + l1 + `"]},
				{"SPDXID":"B","name":"a","versionInfo":"1"}],
			"files":[{"SPDXID":"F1","comment":"layerID: ` + l1 + `"},{"SPDXID":"F2","comment":"layerID: ` + l2 + `"}],
			"relationships":[
				{"spdxElementId":"A","relatedSpdxElement":"F1","relationshipType":"CONTAINS"},
				{"spdxElementId":"A","relatedSpdxElement":"F2","relationshipType":"CONTAINS"},
				{"spdxElementId":"B","relatedSpdxElement":"F1","relationshipType":"CONTAINS"},
				{"spdxElementId":"B","relatedSpdxElement":"F2","relationshipType":"CONTAINS"}]}`,
			map[string][]string{"a@1": {l1, l2}},
		},
		{"a format without layers", "spdx", "SPDXVersion: SPDX-2.3\nPackageName: zlib\n", map[string][]string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadComponentLayers(strings.NewReader(tt.doc), tt.format)
			if err != nil {
				t.Fatal(err)
			}

			for _, layers := range got {
				slices.Sort(layers)
			}

			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("layers = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReadComponentLayersRefusesDamagedDocuments(t *testing.T) {
	for _, doc := range []string{``, `[]`, `{"packages":{}}`, `{"packages":[{"name":1}]}`, `{"packages":[`, `{"files":[{"SPDXID":"x"}`} {
		if _, err := ReadComponentLayers(strings.NewReader(doc), "spdx-json"); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%q: err = %v, want ErrUnreadable", doc, err)
		}
	}
}
