// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestImportStateFileBelongsToItsServers(t *testing.T) {
	t.Parallel()

	test := stateTarget{Source: "https://src.example", Destination: "https://test.example"}
	prod := stateTarget{Source: test.Source, Destination: "https://prod.example"}

	open := func(t *testing.T, path string, target stateTarget, readOnly bool) (*importState, bool) {
		t.Helper()

		s, err := openImportState(path, target, readOnly)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(s.close)

		return s, s.adopted
	}

	t.Run("new file", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "state")
		s, _ := open(t, path, test, false)

		if err := s.markDone("k", "sha"); err != nil {
			t.Fatal(err)
		}

		if again, adopted := open(t, path, test, false); adopted || !again.isDone("k", "sha") {
			t.Errorf("reopened: adopted=%v done=%v", adopted, again.isDone("k", "sha"))
		}

		if _, err := openImportState(path, prod, false); !errors.Is(err, errStateTarget) {
			t.Errorf("another destination: %v, want errStateTarget", err)
		}
	})

	t.Run("file without servers", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "state")
		// An earlier version's file, its last line torn.
		if err := os.WriteFile(path, []byte(`{"key":"k","sha256":"sha"}`+"\n"+`{"key":"to`), 0o600); err != nil {
			t.Fatal(err)
		}

		if s, adopted := open(t, path, prod, true); adopted || !s.isDone("k", "sha") {
			t.Errorf("dry run: adopted=%v", adopted)
		}

		if s, adopted := open(t, path, test, false); !adopted || !s.isDone("k", "sha") {
			t.Errorf("first writing run: adopted=%v", adopted)
		}

		if _, err := openImportState(path, prod, false); !errors.Is(err, errStateTarget) {
			t.Errorf("after binding: %v, want errStateTarget", err)
		}
	})
}
