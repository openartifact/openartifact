// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package npm

import "testing"

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"2.0.0", "1.9.9", 1},
		{"1.9.9", "2.0.0", -1},
		{"1.2.3", "1.2.4", -1},
		{"1.2.4", "1.2.3", 1},
		{"1.0.0-alpha", "1.0.0", -1},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0-alpha.2", "1.0.0-alpha.10", -1},
		{"1.0.0-beta", "1.0.0-alpha", 1},
		{"2.0.0-rc.1", "1.9.0", 1},
		{"2.0.0+build", "2.0.0", 0}, // build metadata stripped
		{"10.0.0", "9.0.0", 1},
		// components beyond uint64 compare by value, not saturated
		{"1.99999999999999999999.0", "1.99999999999999999998.0", 1},
		{"1.99999999999999999998.0", "1.99999999999999999999.0", -1},
		{"1.99999999999999999999.0", "1.99999999999999999999.0", 0},
		{"1.0.100000000000000000000", "1.0.99999999999999999999", 1},
		{"18446744073709551616.0.0", "18446744073709551615.0.0", 1},
		{"1.2.0007", "1.2.7", 0},
		{"1.2.10", "1.2.9", 1},
		{"1.x.0", "1.0.0", 0},
		{"1.1.0", "1.x.0", 1},
	}
	for _, tt := range tests {
		got := CompareVersions(tt.a, tt.b)
		if got != tt.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
