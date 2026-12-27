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
	for _, tt := range []struct {
		name, in, doc, suffix string
	}{
		{"document", "g/a/maven-metadata.xml", "g/a/maven-metadata.xml", ""},
		{"leading slash", "/g/a/maven-metadata.xml", "g/a/maven-metadata.xml", ""},
		{"sha1", "g/a/maven-metadata.xml.sha1", "g/a/maven-metadata.xml", ".sha1"},
		{"sha512", "g/a/maven-metadata.xml.sha512", "g/a/maven-metadata.xml", ".sha512"},
		{"signature", "g/a/maven-metadata.xml.asc", "", ""},
		{"artifact", "g/a/1.0/a-1.0.jar", "", ""},
		{"similar name", "g/a/other-maven-metadata.xml", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc, suffix, ok := SplitMetadataPath(tt.in)
			if ok != (tt.doc != "") || doc != tt.doc || suffix != tt.suffix {
				t.Errorf("SplitMetadataPath(%q) = %q, %q, %v", tt.in, doc, suffix, ok)
			}
		})
	}
}
