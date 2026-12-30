// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/safeyaml"
)

// The alias allowance covers aliases that name a node of an earlier document.
func TestLoadChargesAliasesToEarlierDocuments(t *testing.T) {
	t.Parallel()

	stream := "a: &a \"" + strings.Repeat("x", 100<<10) + "\"\n---\nb: [" + strings.Repeat("*a,", 100) + "]\n"

	_, err := Load(NewRegistry(), LoadOptions{Paths: []string{"-"}, Stdin: strings.NewReader(stream)})
	if err == nil || !strings.Contains(err.Error(), safeyaml.ErrExpansion.Error()) {
		t.Fatalf("err = %v, want %v", err, safeyaml.ErrExpansion)
	}
}
