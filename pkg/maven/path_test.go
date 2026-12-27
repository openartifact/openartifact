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
