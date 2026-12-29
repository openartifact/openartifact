// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"errors"
	"fmt"
	"testing"
)

// TestStoredRunErrorOfAProjectRun: every repository of a project default policy
// keeps its line, and none of them the database error behind it.
func TestStoredRunErrorOfAProjectRun(t *testing.T) {
	var failed cleanupFailures

	failed.add(failedTrash, 1)

	got := storedRunError(runErrors{
		&repositoryError{repoID: "a", err: fmt.Errorf("failed to query: %w", errors.New("password=hunter2 host=db"))},
		&repositoryError{repoID: "b", err: failed.err(3)},
		&skippedError{repos: []string{"c (raw)"}},
	}).Error()

	want := "repository a: the run failed; see the server log\n" +
		"repository b: 1 of 3 selected rows could not be removed (1 could not be moved to the trash); see the server log\n" +
		"skipped, downloads are not recorded for the format: c (raw)"
	if got != want {
		t.Errorf("stored error = %q, want %q", got, want)
	}
}
