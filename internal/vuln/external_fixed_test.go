// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import "testing"

func TestFixedFrom(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"trivy with a fix", "Severity: HIGH\nFixed Version: 1.2.4\nLink: [CVE-1](https://example.com)", "1.2.4"},
		{"trivy without a fix", "Severity: HIGH\nFixed Version: \nLink: [CVE-1](https://example.com)", ""},
		{"trivy without a fix and trailing space", "Fixed Version:\nLink: [CVE-1](https://example.com)", ""},
		{"several fixed versions", "Fixed Version: 1.2.4, 2.0.1\nLink: x", "1.2.4"},
		{"version with an epoch", "Fixed Version: 1:2.30-1", "1:2.30-1"},
		{"no colon", "fixed version 3.1", "3.1"},
		{"nothing after the label", "Fixed Version:", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fixedFrom(tt.text); got != tt.want {
				t.Errorf("fixedFrom() = %q, want %q", got, tt.want)
			}
		})
	}
}
