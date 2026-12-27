// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import "testing"

func TestPackageDir(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
	}{
		{"nested group", "org.apache.commons:commons-lang3", "org/apache/commons/commons-lang3"},
		{"no artifact", "org.apache", ""},
		{"empty artifact", "org:", ""},
		{"empty group", ":a", ""},
		{"dot-dot group", "a..b:c", ""},
		{"dot-dot artifact", "a:..", ""},
		{"slash", "a:b/c", ""},
		{"extra colon", "a:b:c", ""},
		{"control character", "a:b\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := PackageDir(tt.in)
			if ok != (tt.want != "") || ok && got != tt.want {
				t.Errorf("PackageDir(%q) = %q, %v; want %q", tt.in, got, ok, tt.want)
			}
		})
	}
}

func TestSplitMetadataPath(t *testing.T) {
	cases := map[string]bool{
		"g/a/maven-metadata.xml":        true,
		"g/a/maven-metadata.xml.sha1":   true,
		"g/a/maven-metadata.xml.sha512": true,
		"g/a/maven-metadata.xml.asc":    false,
		"g/a/1.0/a-1.0.jar":             false,
		"g/a/other-maven-metadata.xml":  false,
	}

	for p, want := range cases {
		if _, _, ok := SplitMetadataPath(p); ok != want {
			t.Errorf("SplitMetadataPath(%q) = %v, want %v", p, ok, want)
		}
	}
}
