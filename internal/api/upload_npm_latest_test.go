// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	formatnpm "github.com/openartifact/openartifact/internal/format/npm"
)

// The first publish of a package sets latest whatever tag it carries; a later
// one leaves latest alone.
func TestNPMPublishSetsFirstLatest(t *testing.T) {
	payload := []byte("tarball-bytes")
	b64 := base64.StdEncoding.EncodeToString(payload)
	e := newNPMEnv(t)

	publish := func(version string) {
		t.Helper()

		body := strings.Replace(npmBody("demo", version, b64, len(payload), "data-middle"), `{"latest":`, `{"beta":`, 1)
		if rw := e.do(npmUser(), http.MethodPut, "/repos/myrepo/demo", body); rw.Code != http.StatusCreated {
			t.Fatalf("publish %s: status = %d; body = %s", version, rw.Code, rw.Body.String())
		}
	}

	publish("1.0.0-beta.1")

	want := map[string]string{"beta": "1.0.0-beta.1", "latest": "1.0.0-beta.1"}
	if got := e.db.tags["pkg-1"]; !maps.Equal(got, want) {
		t.Fatalf("tags after the first publish = %v, want %v", got, want)
	}

	publish("1.0.0-beta.2")

	want["beta"] = "1.0.0-beta.2"
	if got := e.db.tags["pkg-1"]; !maps.Equal(got, want) {
		t.Errorf("tags after the second publish = %v, want %v", got, want)
	}
}

// The revision of a packument that shows a stand-in for latest is the one the
// unpublish of a version sends back.
func TestNPMRevPutWithoutStoredLatest(t *testing.T) {
	e := newNPMEnv(t)
	pkg := e.db.addPackage(npmTestRepoID, "demo", time.Hour, map[string]string{"beta": "1.1.0-beta"}, "1.0.0", "1.1.0-beta")
	live := e.db.versions[pkg.ID]
	shown := formatnpm.WithLatest(e.db.tags[pkg.ID], live)

	if shown["latest"] != "1.0.0" {
		t.Fatalf("latest = %q, want 1.0.0", shown["latest"])
	}

	target := "/repos/myrepo/demo/-rev/" + formatnpm.PackumentRev(live, shown)
	body := npmRevBody("demo", map[string]string{"latest": "1.0.0"}, "1.0.0")

	if rw := e.do(npmUser(), http.MethodPut, target, body); rw.Code != http.StatusOK && rw.Code != http.StatusCreated {
		t.Fatalf("status = %d; body = %s", rw.Code, rw.Body.String())
	}

	if got := e.db.versions[pkg.ID]; len(got) != 1 || got[0].Version != "1.0.0" {
		t.Errorf("live versions = %v, want 1.0.0 only", got)
	}
}

func TestNPMDistTagAnswerIncludesLatest(t *testing.T) {
	e := newNPMEnv(t)
	e.db.addPackage(npmTestRepoID, "demo", time.Hour, nil, "1.0.0", "2.0.0-rc.1")

	rw := e.do(npmUser(), http.MethodPut, "/repos/myrepo/-/package/demo/dist-tags/next", `"2.0.0-rc.1"`)

	var got map[string]string
	if err := json.Unmarshal(rw.Body.Bytes(), &got); err != nil {
		t.Fatalf("status = %d: %v", rw.Code, err)
	}

	if want := map[string]string{"next": "2.0.0-rc.1", "latest": "1.0.0"}; !maps.Equal(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
}

// The first latest of a publish skips deprecated versions, as the packument's
// stand-in does.
func TestNPMFirstLatestSkipsDeprecated(t *testing.T) {
	e := newNPMEnv(t)
	h := &NPMUploadHandler{db: e.db}
	pkg := e.db.addPackage(npmTestRepoID, "demo", time.Hour, nil)

	err := h.setFirstLatest(t.Context(), pkg.ID, []*npmPreparedVersion{
		{version: "1.0.0", manifest: []byte(`{}`)},
		{version: "2.0.0", manifest: []byte(`{"deprecated":"broken"}`)},
	})
	if err != nil || e.db.tags[pkg.ID]["latest"] != "1.0.0" {
		t.Errorf("latest = %q, %v, want 1.0.0", e.db.tags[pkg.ID]["latest"], err)
	}
}

// A package that is entirely in the trash counts as new to a publish; the latest
// stored for it stays.
func TestNPMFirstLatestKeepsAStoredTag(t *testing.T) {
	e := newNPMEnv(t)
	h := &NPMUploadHandler{db: e.db}
	pkg := e.db.addPackage(npmTestRepoID, "demo", time.Hour, map[string]string{"latest": "1.0.0"})

	err := h.setFirstLatest(t.Context(), pkg.ID, []*npmPreparedVersion{{version: "2.0.0", manifest: []byte(`{}`)}})
	if err != nil || e.db.tags[pkg.ID]["latest"] != "1.0.0" {
		t.Errorf("latest = %q, %v, want 1.0.0", e.db.tags[pkg.ID]["latest"], err)
	}
}

// npm sends a new latest when it unpublishes the version shown as latest. A
// stand-in is not stored, so a hidden tag keeps its version.
func TestNPMRevPutKeepsAHiddenLatest(t *testing.T) {
	e := newNPMEnv(t)
	pkg := e.db.addPackage(npmTestRepoID, "demo", time.Hour, nil, "1.0.0", "1.1.0")
	live := e.db.versions[pkg.ID]
	shown := formatnpm.WithLatest(e.db.tags[pkg.ID], live)

	target := "/repos/myrepo/demo/-rev/" + formatnpm.PackumentRev(live, shown)
	body := npmRevBody("demo", map[string]string{"latest": "1.0.0"}, "1.0.0")

	if rw := e.do(npmUser(), http.MethodPut, target, body); rw.Code != http.StatusOK && rw.Code != http.StatusCreated {
		t.Fatalf("status = %d; body = %s", rw.Code, rw.Body.String())
	}

	if got, ok := e.db.tags[pkg.ID]["latest"]; ok {
		t.Errorf("the stand-in latest was stored as %q", got)
	}
}
