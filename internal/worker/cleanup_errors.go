// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
)

// failureKind is why a selected row stayed.
type failureKind int

const (
	failedCheck failureKind = iota
	failedTrash
	failedDelete
	failureKinds
)

func (k failureKind) text() string {
	switch k {
	case failedTrash:
		return "could not be moved to the trash"
	case failedDelete:
		return "could not be deleted"
	default:
		return "kept because a protection check failed"
	}
}

// cleanupFailures counts, per kind, the selected rows a run left in place
// because of an error. The errors themselves are only logged, where they happen.
type cleanupFailures [failureKinds]int

func (f *cleanupFailures) add(kind failureKind, rows int) { f[kind] += rows }

// err is nil when nothing failed. selected is the number of rows handled.
func (f *cleanupFailures) err(selected int) error {
	total := 0

	var parts []string

	for kind, rows := range f {
		if rows > 0 {
			total += rows
			parts = append(parts, fmt.Sprintf("%d %s", rows, failureKind(kind).text()))
		}
	}

	if total == 0 {
		return nil
	}

	return &rowsError{msg: fmt.Sprintf("%d of %d selected rows could not be removed (%s); see the server log",
		total, selected, strings.Join(parts, ", "))}
}

// rowsError reports the rows a run failed to remove: counts and fixed text only.
type rowsError struct{ msg string }

func (e *rowsError) Error() string { return e.msg }

// repositoryError is the failure of one repository of a project default policy.
type repositoryError struct {
	repoID string
	err    error
}

func (e *repositoryError) Error() string { return "repository " + e.repoID + ": " + e.err.Error() }

func (e *repositoryError) Unwrap() error { return e.err }

// runErrors are the failures of one run. It is its own type, not errors.Join,
// so that storedRunError can tell them apart.
type runErrors []error

func (e runErrors) Error() string {
	msgs := make([]string, len(e))
	for i, err := range e {
		msgs[i] = err.Error()
	}

	return strings.Join(msgs, "\n")
}

func (e runErrors) Unwrap() []error { return e }

// storedRunError is what last_run_error keeps of err. The API and the web UI
// show it, so it never carries a database or storage error: the log has those.
func storedRunError(err error) error {
	if err == nil {
		return nil
	}

	return &storedError{msg: publicRunError(err)}
}

// storedError is the client-safe form of a run's failure.
type storedError struct{ msg string }

func (e *storedError) Error() string { return e.msg }

func publicRunError(err error) string {
	switch e := err.(type) { //nolint:errorlint // the run's own wrappers, taken apart one level at a time
	case runErrors:
		msgs := make([]string, len(e))
		for i, child := range e {
			msgs[i] = publicRunError(child)
		}

		return strings.Join(msgs, "\n")
	case *repositoryError:
		return "repository " + e.repoID + ": " + publicRunError(e.err)
	case *rowsError, *skippedError:
		return e.Error()
	}

	switch {
	// These are built from the policy and the repository format alone.
	case errors.Is(err, models.ErrInvalidCleanupPolicy), errors.Is(err, ErrDownloadsNotRecorded),
		errors.Is(err, errUnsupportedCleanupFormat), errors.Is(err, ErrRepositoryNotFound):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "the run exceeded its time limit"
	case errors.Is(err, context.Canceled):
		return "the run was interrupted"
	default:
		return "the run failed; see the server log"
	}
}
