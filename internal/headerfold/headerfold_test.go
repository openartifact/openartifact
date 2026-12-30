// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package headerfold

import (
	"slices"
	"strings"
	"testing"
)

func TestEach(t *testing.T) {
	var got []string

	Each(" orphan\nName: demo\r\nLicense: line one\n\tline two\nnot a header\n lost\nEmpty:\n\nBody: no\n", "|",
		func(name, value string) { got = append(got, name+"="+value) })

	want := []string{"Name=demo", "License=line one|line two", "Empty="}
	if !slices.Equal(got, want) {
		t.Fatalf("headers = %q, want %q", got, want)
	}
}

// TestEachFoldedValueAllocations: a value folded over many lines is assembled
// with a bounded number of allocations, not one copy per line.
func TestEachFoldedValueAllocations(t *testing.T) {
	const lines = 200_000

	text := "Name: x\n" + strings.Repeat(" y\n", lines)

	var size int

	res := testing.Benchmark(func(b *testing.B) {
		b.Helper()

		for b.Loop() {
			Each(text, "\n", func(_, value string) { size = len(value) })
		}
	})

	if size != 1+2*lines {
		t.Fatalf("value is %d bytes, want %d", size, 1+2*lines)
	}

	if got := res.AllocedBytesPerOp(); got > int64(16*len(text)) {
		t.Fatalf("allocated %d bytes for %d bytes of input", got, len(text))
	}
}
