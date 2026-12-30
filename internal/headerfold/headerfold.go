// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package headerfold reads an RFC 822 style header block (METADATA, PKG-INFO,
// a control file) in time linear in its size, however its values are folded.
package headerfold

import "strings"

// Each calls fn with the name (as written) and value of every header of the
// block at the start of text, which ends at the first empty line. Continuation
// lines (leading space or tab) are trimmed and joined to their value with sep.
// Lines that are neither a header nor the continuation of one are skipped.
func Each(text, sep string, fn func(name, value string)) {
	var (
		name  string
		value strings.Builder
		open  bool
	)

	flush := func() {
		if open {
			fn(name, value.String())
		}

		value.Reset()
		open = false
	}

	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			break
		}

		if line[0] == ' ' || line[0] == '\t' {
			if open {
				value.WriteString(sep)
				value.WriteString(strings.TrimSpace(line))
			}

			continue
		}

		flush()

		if n, v, ok := strings.Cut(line, ":"); ok {
			name, open = n, true

			value.WriteString(strings.TrimSpace(v))
		}
	}

	flush()
}
