// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import "testing"

func TestCellKeepsControlCharactersOffTheTerminal(t *testing.T) {
	t.Parallel()

	for _, v := range []any{"a\x1b]52;c;eA==\x07b\n", []any{"a\x1bb"}} {
		if got := cell(v); got != printable(got) {
			t.Errorf("cell(%q) = %q", v, got)
		}
	}
}
