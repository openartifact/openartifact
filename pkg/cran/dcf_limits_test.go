// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package cran

import (
	"strings"
	"testing"
)

// TestParseDescriptionFoldedFieldAllocations: a field continued over very many
// lines is assembled without one copy per line.
func TestParseDescriptionFoldedFieldAllocations(t *testing.T) {
	const lines = 100_000

	text := "Package: demo\nDescription: x\n" + strings.Repeat(" y\n", lines) + "Version: 1.0\n"

	var rec Record

	res := testing.Benchmark(func(b *testing.B) {
		b.Helper()

		for b.Loop() {
			var err error
			if rec, err = ParseDescription(strings.NewReader(text)); err != nil {
				b.Fatal(err)
			}
		}
	})

	if v := rec.Get("Description"); v != "x"+strings.Repeat("\ny", lines) {
		t.Fatalf("description is %d bytes", len(v))
	}

	if n := res.AllocedBytesPerOp(); n > int64(32*len(text)) {
		t.Fatalf("allocated %d bytes for %d bytes of input", n, len(text))
	}
}
