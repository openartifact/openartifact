// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"slices"
	"strings"
	"testing"
)

// A referrer table the tiering scope does not know would let a policy move a
// blob that a repository excluded by it still references.
func TestBlobRefScopeCoversEveryReferrer(t *testing.T) {
	t.Parallel()

	for _, ref := range blobRefSpecs {
		if !slices.ContainsFunc(blobRefScopeSpecs, func(s blobRefScopeSpec) bool {
			return strings.HasPrefix(strings.TrimPrefix(s.from, "("), ref.table+" t")
		}) {
			t.Errorf("table %s is missing from blobRefScopeSpecs", ref.table)
		}
	}
}
