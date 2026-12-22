// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
)

func TestSplitPkgver(t *testing.T) {
	for pkgver, want := range map[string][2]string{
		"clang-21_3":             {"clang", "21_3"},
		"perl-Digest-1.17_01_1":  {"perl-Digest", "1.17_01_1"},
		"libstdc++-15.2.0_1":     {"libstdc++", "15.2.0_1"},
		"python3-devel-3.12.3_2": {"python3-devel", "3.12.3_2"},
		"base-system-0.114_1":    {"base-system", "0.114_1"},
		"foo-bar":                {},
		"foo-1.0":                {},
		"-1.0_1":                 {},
		"foo-1.0_x":              {},
		"nodash":                 {},
	} {
		t.Run(pkgver, func(t *testing.T) {
			name, version, ok := xbps.SplitPkgver(pkgver)
			if ok != (want[0] != "") || name != want[0] || version != want[1] {
				t.Errorf("SplitPkgver(%q) = %q %q %v, want %v", pkgver, name, version, ok, want)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0_1", "1.0_1", 0},
		{"1.0_2", "1.0_1", 1},
		{"1.10_1", "1.9_1", 1},
		{"1.0_1", "1.0.1_1", -1},
		{"1.0rc1_1", "1.0_1", -1},
		{"1.0beta1_1", "1.0alpha1_1", 1},
		{"1.0a_1", "1.0_1", 1},
		{"2.0_1", "10.0_1", -1},
		{"1.0pl1_1", "1.0_1", 1},
		{"1.0RC1_1", "1.0rc1_1", 0},
		{"1.0Alpha1_1", "1.0BETA1_1", -1},
		{"1.0B_1", "1.0a_1", 1},
		{"1.0al_1", "1.0alpha_1", 1},
	} {
		t.Run(c.a+" and "+c.b, func(t *testing.T) {
			if got := xbps.CompareVersions(c.a, c.b); got != c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
			}

			if got := xbps.CompareVersions(c.b, c.a); got != -c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
			}
		})
	}
}
