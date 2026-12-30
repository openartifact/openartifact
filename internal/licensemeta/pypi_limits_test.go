// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package licensemeta

import (
	"slices"
	"strings"
	"testing"
)

// TestParsePyPIFoldedHeaderAllocations: a METADATA header folded over very many
// lines is read in memory proportional to the file, and the license after it is
// still found.
func TestParsePyPIFoldedHeaderAllocations(t *testing.T) {
	text := "Name: demo\nDescription: x\n" + strings.Repeat(" \n", 1<<19) + "License-Expression: MIT\n\n" +
		strings.Repeat("long description\n", 1000)

	var got Result

	res := testing.Benchmark(func(b *testing.B) {
		b.Helper()

		for b.Loop() {
			got = parsePyPI(text)
		}
	})

	if !slices.Equal(got.Licenses, []string{"MIT"}) {
		t.Fatalf("licenses = %q", got.Licenses)
	}

	if n := res.AllocedBytesPerOp(); n > int64(32*len(text)) {
		t.Fatalf("allocated %d bytes for %d bytes of input", n, len(text))
	}
}
