// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package gitlfs

// The fuzz targets are in the package itself: the OSS-Fuzz Go build compiles a
// package's test files as ordinary sources and removes the external test package
// (gitlfs_test) first (.clusterfuzzlite/build.sh), and tests/fuzz_targets_test.go
// keeps it that way.

import (
	"strings"
	"testing"
)

// FuzzPeekOperation: whatever the body, a download verdict from the peek (which
// the middleware authorizes as a read) is the operation the handler parses.
func FuzzPeekOperation(f *testing.F) {
	f.Add([]byte(`{"operation":"download","objects":[]}`))
	f.Add([]byte(`{"operation":"download","operation":"upload"}`))
	f.Add([]byte(`{"OPERATION":"upload","objects":[{"oid":"x","size":1}]}`))
	f.Add([]byte(`{"operation":"download","objects":[` + strings.Repeat(`{"oid":"a","size":1},`, 3) + `{}]}`))

	f.Fuzz(func(t *testing.T, body []byte) {
		peek := PeekOperation(body)
		if peek != OperationDownload {
			return
		}

		req, err := ParseBatch(body)
		if err != nil {
			// A body that is a document for the peek but not for the handler is
			// refused with 400 there; it never reads or writes anything.
			return
		}

		if req.Operation != peek {
			t.Fatalf("peek %q, parsed %q for %q", peek, req.Operation, body)
		}
	})
}
