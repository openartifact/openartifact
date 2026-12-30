// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"cmp"
	"testing"
)

// TestVersionOrderPreRelease: a label after zero components marks a
// pre-release of the shorter version, never a release newer than it, so a
// pre-release is not reported as the fix of its own release.
func TestVersionOrderPreRelease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.0.0-rc", "1.0", -1},
		{"1.0.0-rc", "1.0.0", -1},
		{"1.0.0.0-rc1", "1.0", -1},
		{"1.0", "1.0.0-rc", 1},
		{"1.0.1", "1.0.0-rc", 1},
		{"1.0.0-rc", "1.0.0-rc", 0},
		{"1.0.0", "1.0", 0},
		{"1.0.0.1", "1.0", 1},
	} {
		ta, aok := versionTokens(tc.a)
		tb, bok := versionTokens(tc.b)

		if !aok || !bok {
			t.Fatalf("versionTokens(%q) or versionTokens(%q) failed", tc.a, tc.b)
		}

		if got := cmp.Compare(compareTokens(ta, tb), 0); got != tc.want {
			t.Errorf("compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}

	if fixed, ok := versionAtLeast("npm", "1.0.0-rc", "1.0"); !ok || fixed {
		t.Errorf("versionAtLeast(1.0.0-rc, 1.0) = %v, %v, want a known not-fixed", fixed, ok)
	}
}

func TestFixedByAnyAcrossEpochs(t *testing.T) {
	tests := []struct {
		name, format, version, fixedIn string
		fixed                          bool
	}{
		{"unmet fix of the epoch", "rpm", "1:1.0-1", "1:1.0-2, 0:1.0-1", false},
		{"unmet fix of the epoch, pacman", "pacman", "1:1.0-1", "1:1.0-2, 1.0-1", false},
		{"unmet fix of the epoch, deb", "deb", "1:1.0-1", "1:1.0-2, 1.0-1", false},
		{"unepoched fix of an older epoch", "rpm", "1:7.61.1-30.el8", "7.61.1-25.el8", true},
		{"two unepoched fixes", "rpm", "1:7.61.1-30.el8", "7.61.1-25.el8, 7.61.1-20.el8", true},
		{"closer version of another epoch", "rpm", "1:2.0.1-1", "1:2.1-1, 0:2.0.1-5", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := fixedByAny(tc.format, tc.version, tc.fixedIn); got != tc.fixed {
				t.Errorf("fixedByAny(%s, %s, %q) = %v, want %v", tc.format, tc.version, tc.fixedIn, got, tc.fixed)
			}
		})
	}
}
