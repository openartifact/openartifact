// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package terraform

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const testOrigin = "http://registry.test"

// storeModule puts a vpc/aws version holding archive in the repository, past
// the checks of an upload, as a row stored by an earlier release.
func storeModule(t *testing.T, e *env, version string, archive []byte) {
	t.Helper()

	if w := e.putModule("vpc", "aws", version, tarGzOf(t, tarEntry{name: "main.tf", body: version})); w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}

	sum := fmt.Sprintf("%x", sha256.Sum256(archive))

	key, err := e.bs.Put(t.Context(), bytes.NewReader(archive), map[string]string{"sha256": sum})
	if err != nil {
		t.Fatal(err)
	}

	row := e.db.mods[len(e.db.mods)-1]
	row.BlobKey, row.Checksum, row.SizeBytes = key, sum, int64(len(archive))
}

func downloadLink(t *testing.T, e *env, version string) string {
	t.Helper()

	w := e.do(http.MethodGet, "/repos/myrepo/vpc/aws/"+version+"/download", nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}

	return w.Header().Get("X-Terraform-Get")
}

// splitLink separates the archive URL of a download link from its "//DIR".
func splitLink(link string) (string, string) {
	scheme := ""
	if rest, ok := strings.CutPrefix(link, testOrigin); ok {
		scheme, link = testOrigin, rest
	}

	file, dir, _ := strings.Cut(link, "//")

	return scheme + file, dir
}

// The download answer points clients at the directory that holds the module,
// so what they install has the .tf files at its top; the archive itself is
// served as published.
func TestModuleDownloadNamesTheWrapperDirectory(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		archive  []byte
		dir      string
		absolute bool
	}{
		{name: "dot-prefixed tar", archive: tarGzOf(t, tarEntry{name: "./vpc-1.0/main.tf", body: "x"}), dir: "vpc-1.0"},
		{name: "zip with submodule", archive: zipOf(t, [2]string{"vpc/main.tf", "x"}, [2]string{"vpc/modules/a/main.tf", "y"}), dir: "vpc"},
		{name: "module at the root", archive: tarGzOf(t, tarEntry{name: "main.tf", body: "x"}, tarEntry{name: "modules/a/main.tf", body: "y"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			if w := e.putModule("vpc", "aws", "1.0.0", tc.archive); w.Code != http.StatusCreated {
				t.Fatalf("upload: %d %s", w.Code, w.Body)
			}

			checkDownload(t, e, tc.archive, tc.dir, tc.absolute)
			// Twice: the second answer comes from the remembered layout.
			checkDownload(t, e, tc.archive, tc.dir, tc.absolute)
		})
	}
}

// Archives stored under a directory name an upload may not use stay
// downloadable: an absolute link carries the name as written, and a name no
// link can carry is left out.
func TestModuleDownloadOfStoredDirectoryNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		top      string
		dir      string
		absolute bool
	}{
		{name: "space", top: "my vpc", dir: "my vpc", absolute: true},
		{name: "non-ascii", top: "r\u00e9seau", dir: "r\u00e9seau", absolute: true},
		{name: "url syntax", top: "a#b%20[1]*", dir: "a#b%20[1]*", absolute: true},
		{name: "longer than an upload allows", top: strings.Repeat("v", 101), dir: strings.Repeat("v", 101), absolute: true},
		{name: "query mark", top: "a?b"},
		{name: "trailing space", top: "vpc "},
		{name: "control character", top: "a\tb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			archive := tarGzOf(t, tarEntry{name: tc.top + "/main.tf", body: "x"})
			storeModule(t, e, "1.0.0", archive)

			checkDownload(t, e, archive, tc.dir, tc.absolute)
		})
	}
}

func TestModuleDownloadOfUnreadableStoredArchive(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	archive := []byte("not an archive")
	storeModule(t, e, "1.0.0", archive)

	checkDownload(t, e, archive, "", false)
}

// A link names a directory of the archive it was minted for, so it is refused
// once the version holds another one.
func TestModuleTicketIsBoundToItsArchive(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	storeModule(t, e, "1.0.0", tarGzOf(t, tarEntry{name: "a/main.tf", body: "x"}))
	file, _ := splitLink(downloadLink(t, e, "1.0.0"))

	// A ticket without the archive, as minted before, serves what is there.
	unbound := e.h.pathPrefix() + ticketPath + encodeTicket(e.h.ticketKey, ticket{
		repoID: e.db.mods[0].RepositoryID, kind: kindModule, a: "vpc", b: "aws", c: "1.0.0", expires: e.now.Add(ticketTTL),
	}) + "/" + file[strings.LastIndex(file, "/")+1:]

	e.db.mods = nil
	replacement := tarGzOf(t, tarEntry{name: "b/main.tf", body: "y"})
	storeModule(t, e, "1.0.0", replacement)

	if w := e.do(http.MethodGet, file, nil); w.Code != http.StatusNotFound {
		t.Errorf("link of the replaced archive: %d, want 404", w.Code)
	}

	if w := e.do(http.MethodGet, unbound, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), replacement) {
		t.Errorf("ticket without an archive: %d", w.Code)
	}
}

func checkDownload(t *testing.T, e *env, archive []byte, dir string, absolute bool) {
	t.Helper()

	link := downloadLink(t, e, "1.0.0")
	file, got := splitLink(link)

	if got != dir || strings.HasPrefix(link, testOrigin) != absolute {
		t.Fatalf("link %q, want directory %q, absolute %v", link, dir, absolute)
	}

	w := e.do(http.MethodGet, ticketPathOf(t, file), nil)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), archive) {
		t.Fatalf("fetch: %d, %d bytes", w.Code, w.Body.Len())
	}
}
