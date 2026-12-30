// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package terraform

import (
	"net/http"
	"testing"
)

func TestModuleUploadRefusesUnnameableWrapper(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, top string }{
		{"space", "my vpc"},
		{"query mark", "a?b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newEnv(t).putModule("vpc", "aws", "1.0.0", tarGzOf(t, tarEntry{name: tc.top + "/main.tf", body: "x"}))
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
		})
	}
}
