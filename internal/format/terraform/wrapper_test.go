// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package terraform

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// The download answer points clients at the directory that holds the module,
// so what they install has the .tf files at its top; the archive itself is
// served as published.
func TestModuleDownloadNamesTheWrapperDirectory(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	for version, tc := range map[string]struct {
		archive []byte
		dir     string
	}{
		"1.0.0": {tarGzOf(t, tarEntry{name: "./vpc-1.0/main.tf", body: "x"}), "//vpc-1.0"},
		"2.0.0": {zipOf(t, [2]string{"vpc/main.tf", "x"}, [2]string{"vpc/modules/a/main.tf", "y"}), "//vpc"},
		"3.0.0": {tarGzOf(t, tarEntry{name: "main.tf", body: "x"}, tarEntry{name: "modules/a/main.tf", body: "y"}), ""},
	} {
		if w := e.putModule("vpc", "aws", version, tc.archive); w.Code != http.StatusCreated {
			t.Fatalf("%s: upload: %d %s", version, w.Code, w.Body)
		}

		// Twice: the second answer comes from the remembered layout.
		for range 2 {
			w := e.do(http.MethodGet, "/repos/myrepo/vpc/aws/"+version+"/download", nil)
			link := w.Header().Get("X-Terraform-Get")
			file, dir, found := strings.Cut(link, ".tar.gz")

			if !found {
				file, dir, found = strings.Cut(link, ".zip")
			}

			if w.Code != http.StatusNoContent || !found || dir != tc.dir {
				t.Fatalf("%s: status %d, link %q, want directory %q", version, w.Code, link, tc.dir)
			}

			got := e.do(http.MethodGet, ticketPathOf(t, link), nil)
			if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), tc.archive) || file == "" {
				t.Fatalf("%s: download: %d, %d bytes", version, got.Code, got.Body.Len())
			}
		}
	}
}

func TestModuleUploadRefusesUnnameableWrapper(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	w := e.putModule("vpc", "aws", "1.0.0", tarGzOf(t, tarEntry{name: "my vpc/main.tf", body: "x"}))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
}
