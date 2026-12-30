// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// A blocked hosted member serves nothing, and a proxy member does not list its
// names in its place.

func TestHelmGroup_BlockedHostedMemberKeepsItsNames(t *testing.T) {
	hosted := member("hosted", "helm", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "helm", hosted, member("mirror", "helm", "proxy"))
	f.grp.MergeProxyVersions = false
	f.set("hosted", "index.yaml", 200, memberIndex("hosted", map[string][]string{"app": {"1.0.0"}}))
	f.set("mirror", "index.yaml", 200, memberIndex("mirror", map[string][]string{"app": {"9.9.9"}, "other": {"0.1.0"}}))

	w := f.get(http.MethodGet, "index.yaml")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	if got := parseIndex(t, w.Body.String()); len(got["app"]) != 0 || len(got["other"]) != 1 {
		t.Errorf("index = %v, want only the proxy's other", got)
	}
}

func TestCondaGroup_BlockedHostedMemberKeepsItsNames(t *testing.T) {
	hosted := member("hosted", "conda", "hosted")
	hosted.Blocked = true
	f := newCondaFixture(t, hosted, member("mirror", "conda", "proxy"))
	f.db.condaNames["id-hosted"] = []string{"internal-lib"}

	proxy := cRepodata("linux-64", "internal-lib-9.9.9-0.conda=internal-lib", "numpy-1.0-0.conda=numpy")
	f.put("mirror", "linux-64/repodata.json", 200, proxy, `"m1"`)

	w := f.get("linux-64/repodata.json")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	_, conda, _ := cDecode(t, w.Body.Bytes())
	if got := strings.Join(condaKeys(conda), " "); got != "numpy-1.0-0.conda" {
		t.Errorf("packages.conda = %s, want only numpy", got)
	}
}

func TestCRANGroup_BlockedHostedMemberKeepsItsNames(t *testing.T) {
	hosted := member("hosted", "cran", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "cran", hosted, member("mirror", "cran", "proxy"))
	f.grp.MergeProxyVersions = false
	f.set("hosted", "src/contrib/PACKAGES", 200, cranIndexOf("hosted", map[string]string{"mine": "1.0"}))
	f.set("hosted", cranRoot, 200, cranArchiveListing("mine"))
	f.set("mirror", "src/contrib/PACKAGES", 200, cranIndexOf("mirror", map[string]string{"mine": "9.9", "jsonlite": "1.8"}))

	w := f.get(http.MethodGet, "src/contrib/PACKAGES")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	listed := cranListed(t, w.Body.Bytes())

	names := make([]string, 0, len(listed))
	for n := range listed {
		names = append(names, n)
	}

	if !slices.Equal(names, []string{"jsonlite"}) {
		t.Errorf("merged index = %v, want only the proxy's jsonlite", listed)
	}
}

func TestConanGroup_BlockedHostedMemberKeepsItsNames(t *testing.T) {
	hosted := member("hosted", "conan", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "conan", hosted, member("mirror", "conan", "proxy"))
	f.grp.MergeProxyVersions = false
	f.h.SetBaseURL(conanBase + "/")
	f.set("hosted", conanSearch, 200, `{"results":["zlib/9.9@_/_"]}`)
	f.set("mirror", conanSearch, 200, `{"results":["zlib/1.3.1@_/_","fmt/10.0@_/_"]}`)

	w := f.get(http.MethodGet, conanSearch)
	if got := conanResults(t, w.Body.String()); w.Code != http.StatusOK || !slices.Equal(got, []string{"fmt/10.0@_/_"}) {
		t.Errorf("search = %d %v, want only the proxy's fmt", w.Code, got)
	}
}

func TestRubyGemsGroup_BlockedHostedMemberKeepsItsNames(t *testing.T) {
	hosted := member("hosted", "rubygems", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "rubygems", hosted, member("mirror", "rubygems", "proxy"))
	f.grp.MergeProxyVersions = false
	info := gemInfo(gemLine("9.9.9", "b"))
	f.set("hosted", "versions", 200, gemVersions("2024-01-01T00:00:00Z", "internal 1.0.0 "+gemMD5(info)))
	f.set("mirror", "versions", 200, gemVersions("2024-06-01T00:00:00Z", "internal 9.9.9 "+gemMD5(info), "rails 7.0.0 "+gemMD5(info)))
	f.set("mirror", "info/internal", 200, info)
	f.set("mirror", "info/rails", 200, info)
	f.h.db.(*groupDB).rubyGems = map[string][]*models.RubyGem{"id-hosted": {{Name: "internal"}}}

	w := f.get(http.MethodGet, "versions")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "internal") || !strings.Contains(w.Body.String(), "rails") {
		t.Errorf("versions = %d %q, want only rails", w.Code, w.Body.String())
	}

	f.set("mirror", "names", 200, "---\ninternal\nrails\n")

	if w := f.get(http.MethodGet, "names"); w.Code != http.StatusOK || w.Body.String() != "---\nrails\n" {
		t.Errorf("names = %d %q, want only rails", w.Code, w.Body.String())
	}
}

// Without a proxy member no name has to be left out, so the blocked members'
// gems are not listed.
func TestRubyGemsGroup_NamesWithoutAProxySkipsTheBlockedGems(t *testing.T) {
	hosted := member("hosted", "rubygems", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "rubygems", hosted, member("own", "rubygems", "hosted"))
	f.grp.MergeProxyVersions = false
	f.set("own", "names", 200, "---\nrails\n")
	f.h.db.(*groupDB).rubyErr = errors.New("database unavailable")

	if w := f.get(http.MethodGet, "names"); w.Code != http.StatusOK || w.Body.String() != "---\nrails\n" {
		t.Errorf("names = %d %q, want the serving member's", w.Code, w.Body.String())
	}
}

// Whether the caller may see the names of a blocked member can be unknown too.
func TestGroup_UnknownBlockedMemberAccessIs503(t *testing.T) {
	hosted := member("hosted", "helm", "hosted")
	hosted.Blocked = true
	f := newFixture(t, "helm", hosted, member("mirror", "helm", "proxy"))
	f.set("mirror", "index.yaml", 200, memberIndex("mirror", map[string][]string{"app": {"9.9.9"}}))

	be := f.backend()
	be.Authorize = func(_ *http.Request, m *models.Repository, _ string) (bool, error) {
		if m.Name == "hosted" {
			return false, errors.New("permission store unavailable")
		}

		return true, nil
	}

	w := httptest.NewRecorder()
	f.h.Serve(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), f.grp, "index.yaml", be)

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("status %d, Cache-Control %q, want 503 no-store", w.Code, w.Header().Get("Cache-Control"))
	}
}
