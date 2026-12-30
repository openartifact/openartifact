// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// maxBody is the request body cap of the secret scan endpoint.
const maxBody = 1 << 20

// passwordHits returns text of n "password=<value>" matches joined by sep,
// each with a distinct value.
func passwordHits(n int, sep string) string {
	var b strings.Builder

	for i := range n {
		fmt.Fprintf(&b, "password=hunter%06d%s", i, sep)
	}

	return b.String()
}

func BenchmarkScanText_Hits(b *testing.B) {
	log := newTestScanner(b)

	for _, n := range []int{100, 1000, 5000, 20000} {
		for _, sep := range []struct{ name, s string }{{"lines", "\n"}, {"oneline", " "}} {
			text := passwordHits(n, sep.s)

			b.Run(fmt.Sprintf("%d/%s", n, sep.name), func(b *testing.B) {
				b.SetBytes(int64(len(text)))

				for b.Loop() {
					log.ScanText(text)
				}
			})
		}
	}
}

// A body that is nothing but matches, on one line, must scan in a fraction of a
// second: the quadratic hint code needed seconds for this 256 KiB and minutes
// for a body at the 1 MiB request cap.
func TestScanText_ManyHitsStayLinear(t *testing.T) {
	scanner := newTestScanner(t)

	for name, sep := range map[string]string{"one line": " ", "many lines": "\n"} {
		t.Run(name, func(t *testing.T) {
			text := passwordHits(maxBody/4/len("password=hunter000000 "), sep)

			start := time.Now()
			findings := scanner.ScanText(text)
			elapsed := time.Since(start)

			if elapsed > 2*time.Second {
				t.Fatalf("scanning %d bytes took %s", len(text), elapsed)
			}

			if len(findings) != MaxFindings {
				t.Fatalf("findings = %d, want the cap %d", len(findings), MaxFindings)
			}
		})
	}
}

func TestScanText_CapsFindings(t *testing.T) {
	scanner := newTestScanner(t)

	text := passwordHits(MaxFindings+500, "\n")

	findings := scanner.ScanText(text)
	if len(findings) != MaxFindings {
		t.Fatalf("findings = %d, want %d", len(findings), MaxFindings)
	}

	// Below the cap nothing is dropped.
	if got := len(scanner.ScanText(passwordHits(MaxFindings, "\n"))); got != MaxFindings {
		t.Fatalf("findings at the cap = %d, want %d", got, MaxFindings)
	}

	if got := len(scanner.ScanText(passwordHits(3, "\n"))); got != 3 {
		t.Fatalf("findings below the cap = %d, want 3", got)
	}
}
