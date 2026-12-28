// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package curation

import "testing"

func TestNameBlocked(t *testing.T) {
	block := func(pkg, version string) Rule { return Rule{Action: ActionBlock, Package: pkg, Version: version} }
	allow := func(pkg string) Rule { return Rule{Action: ActionAllow, Package: pkg} }

	for _, tc := range []struct {
		name, mode, pkg string
		rules           []Rule
		want            bool
	}{
		{"off", ModeOff, "@corp/a", []Rule{block("@corp/*", "")}, false},
		{"blocked scope", ModeDenylist, "@Corp/a", []Rule{block("@corp/*", "")}, true},
		{"every version", ModeDenylist, "@corp/a", []Rule{block("@corp/a", "*")}, true},
		{"some versions", ModeDenylist, "@corp/a", []Rule{block("@corp/a", "1.*")}, false},
		{"other name", ModeDenylist, "@other/a", []Rule{block("@corp/*", "")}, false},
		{"not allowed", ModeAllowlist, "@corp/a", []Rule{allow("@other/*")}, true},
		{"allowed", ModeAllowlist, "@other/a", []Rule{allow("@other/*")}, false},
		{"allowed but blocked", ModeAllowlist, "@other/a", []Rule{allow("@other/*"), block("@other/a", "")}, true},
	} {
		if got := NewSet("npm", tc.mode, tc.rules).NameBlocked(tc.pkg); got != tc.want {
			t.Errorf("%s: NameBlocked(%q) = %v, want %v", tc.name, tc.pkg, got, tc.want)
		}
	}
}
