// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/pkg/compactindex"
)

func gemInfo(lines ...string) string { return "---\n" + strings.Join(lines, "\n") + "\n" }

func gemLine(version, sumDigit string) string {
	return version + " |checksum:" + strings.Repeat(sumDigit, 64)
}

func gemVersions(created string, lines ...string) string {
	return "created_at: " + created + "\n---\n" + strings.Join(lines, "\n") + "\n"
}

func gemMD5(body string) string { return compactindex.InfoMD5([]byte(body)) }

func rubygemsGroup(t *testing.T, mergeProxy bool) *fixture {
	t.Helper()

	f := newFixture(t, "rubygems", member("hosted", "rubygems", "hosted"), member("mirror", "rubygems", "proxy"))
	f.grp.MergeProxyVersions = mergeProxy

	return f
}

func TestRubyGemsGroup_InfoHostedWinsAndMerge(t *testing.T) {
	hosted := gemInfo(gemLine("1.0.0", "a"))
	mirror := gemInfo(gemLine("1.0.0", "b"), gemLine("9.9.9", "b"))

	tests := []struct {
		name       string
		mergeProxy bool
		path       string
		want       string
		generated  bool // the group builds the response (else a single member answers it)
	}{
		{"hosted name hides the proxy", false, "info/internal", hosted, false},
		{"proxy only name is served verbatim", false, "info/rails", mirror, true},
		{"merge: union, hosted wins the duplicate", true, "info/internal", gemInfo(gemLine("1.0.0", "a"), gemLine("9.9.9", "b")), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := rubygemsGroup(t, tt.mergeProxy)
			f.set("hosted", "info/internal", 200, hosted)
			f.set("mirror", "info/internal", 200, mirror)
			f.set("mirror", "info/rails", 200, mirror)

			w := f.get(http.MethodGet, tt.path)
			if w.Code != http.StatusOK || w.Body.String() != tt.want {
				t.Fatalf("= %d %q, want %q", w.Code, w.Body.String(), tt.want)
			}

			if !tt.generated {
				return
			}

			if got, want := w.Header().Get("ETag"), `"`+gemMD5(tt.want)+`"`; got != want {
				t.Errorf("ETag %q, want %q", got, want)
			}

			if w.Header().Get("Repr-Digest") == "" || w.Header().Get("Digest") != w.Header().Get("Repr-Digest") {
				t.Errorf("digest headers: %v", w.Header())
			}
		})
	}
}

func TestRubyGemsGroup_InfoNotFoundAndMemberFailure(t *testing.T) {
	f := rubygemsGroup(t, false)
	if w := f.get(http.MethodGet, "info/none"); w.Code != http.StatusNotFound {
		t.Errorf("unknown gem = %d, want 404", w.Code)
	}

	// A hosted member that cannot say whether it holds the gem blocks the proxies.
	f.set("hosted", "info/x", 500, "boom")
	f.set("mirror", "info/x", 200, gemInfo(gemLine("1.0.0", "c")))

	if w := f.get(http.MethodGet, "info/x"); w.Code == http.StatusOK {
		t.Errorf("undecided ownership served %q", w.Body.String())
	}

	// Between two hosted members one failing leaves the other's answer, uncacheable.
	f = newFixture(t, "rubygems", member("h1", "rubygems", "hosted"), member("h2", "rubygems", "hosted"))
	f.set("h1", "info/x", 500, "boom")

	if w := f.get(http.MethodGet, "info/x"); w.Code != http.StatusBadGateway {
		t.Errorf("all members failing = %d, want 502", w.Code)
	}

	f.set("h2", "info/x", 200, gemInfo(gemLine("1.0.0", "c")))

	w := f.get(http.MethodGet, "info/x")
	if w.Code != http.StatusOK || w.Header().Get("ETag") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("partial = %d etag %q cache-control %q", w.Code, w.Header().Get("ETag"), w.Header().Get("Cache-Control"))
	}
}

func TestRubyGemsGroup_VersionsHostedWinsAndInfoConsistency(t *testing.T) {
	hostedInfo := gemInfo(gemLine("1.0.0", "a"))
	mirrorInfo := gemInfo(gemLine("1.0.0", "b"), gemLine("9.9.9", "b"))
	railsInfo := gemInfo(gemLine("7.0.0", "c"))
	hostedVersions := gemVersions("2024-01-01T00:00:00Z", "internal 1.0.0 "+gemMD5(hostedInfo))
	mirrorVersions := gemVersions("2024-06-01T00:00:00Z",
		"internal 1.0.0,9.9.9 "+gemMD5(mirrorInfo), "rails 7.0.0 "+gemMD5(railsInfo))

	setup := func(mergeProxy bool) *fixture {
		f := rubygemsGroup(t, mergeProxy)
		f.set("hosted", "versions", 200, hostedVersions)
		f.set("mirror", "versions", 200, mirrorVersions)
		f.set("hosted", "info/internal", 200, hostedInfo)
		f.set("mirror", "info/internal", 200, mirrorInfo)
		f.set("mirror", "info/rails", 200, railsInfo)

		return f
	}

	t.Run("hosted wins", func(t *testing.T) {
		w := setup(false).get(http.MethodGet, "versions")
		want := gemVersions("2024-06-01T00:00:00Z", "internal 1.0.0 "+gemMD5(hostedInfo), "rails 7.0.0 "+gemMD5(railsInfo))

		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("= %d %q, want %q", w.Code, w.Body.String(), want)
		}
	})

	t.Run("merged line carries the MD5 of the merged info file", func(t *testing.T) {
		f := setup(true)
		merged := f.get(http.MethodGet, "info/internal")
		w := f.get(http.MethodGet, "versions")

		want := gemVersions("2024-06-01T00:00:00Z",
			"internal 1.0.0,9.9.9 "+gemMD5(merged.Body.String()), "rails 7.0.0 "+gemMD5(railsInfo))
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("= %d %q, want %q", w.Code, w.Body.String(), want)
		}
	})
}

func TestRubyGemsGroup_NamesUnionAndSpecsNotServed(t *testing.T) {
	f := rubygemsGroup(t, false)
	f.set("hosted", "names", 200, "---\ninternal\nshared\n")
	f.set("mirror", "names", 200, "---\nrails\nshared\n")

	w := f.get(http.MethodGet, "names")
	if w.Code != http.StatusOK || w.Body.String() != "---\ninternal\nrails\nshared\n" {
		t.Errorf("names = %d %q", w.Code, w.Body.String())
	}

	f.set("mirror", "specs.4.8.gz", 200, "x")

	if w := f.get(http.MethodGet, "specs.4.8.gz"); w.Code != http.StatusNotFound {
		t.Errorf("legacy specs = %d, want 404", w.Code)
	}
}

func TestRubyGemsGroup_GemFileOfHostedNameIsNeverTheProxys(t *testing.T) {
	f := rubygemsGroup(t, false)
	// "a-1-2.gem" reads as gem a-1 version 2 or gem a version 1-2.
	f.set("hosted", "info/a-1", 200, gemInfo(gemLine("3.0.0", "a")))
	f.set("mirror", "gems/a-1-2.gem", 200, "proxy-bytes")

	if w := f.get(http.MethodGet, "gems/a-1-2.gem"); w.Code != http.StatusNotFound {
		t.Errorf("shadowed gem = %d %q, want 404", w.Code, w.Body.String())
	}

	if w := f.get(http.MethodGet, "gems/other-1.0.gem"); w.Code != http.StatusNotFound {
		t.Errorf("unknown gem = %d, want 404", w.Code)
	}

	f.set("mirror", "gems/other-1.0.gem", 200, "proxy-bytes")

	if w := f.get(http.MethodGet, "gems/other-1.0.gem"); w.Code != http.StatusOK || w.Body.String() != "proxy-bytes" {
		t.Errorf("proxy-only gem = %d %q", w.Code, w.Body.String())
	}
}

func TestRubyGemsGroup_SingleMemberPassesThrough(t *testing.T) {
	f := newFixture(t, "rubygems", member("mirror", "rubygems", "proxy"))
	f.set("mirror", "versions", 200, "raw-bytes")

	if w := f.get(http.MethodGet, "versions"); w.Code != http.StatusOK || w.Body.String() != "raw-bytes" {
		t.Errorf("= %d %q", w.Code, w.Body.String())
	}
}

// The merged versions file is built once for unchanged members: later requests
// only ask the members for their validators, whether they end in a 200 or a 304.
func TestRubyGemsGroup_VersionsMergedOncePerState(t *testing.T) {
	f := rubygemsGroup(t, true)
	f.set("hosted", "versions", 200, gemVersions("2024-01-01T00:00:00Z", "internal 1.0.0 "+strings.Repeat("a", 32)))
	f.set("mirror", "versions", 200, gemVersions("2024-06-01T00:00:00Z", "rails 7.0.0 "+strings.Repeat("b", 32)))

	delivered := 0
	be := Backend{
		Authorize: func(*http.Request, *models.Repository, string) (bool, error) { return true, nil },
		ServeMember: func(w http.ResponseWriter, r *http.Request, m *models.Repository, p string) {
			body := f.replies[m.Name][p].body
			if base.Revalidate(w, r, false, `"`+gemMD5(body)+`"`, 0) {
				return
			}

			delivered++

			_, _ = io.WriteString(w, body)
		},
	}
	get := func(etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}

		w := httptest.NewRecorder()
		f.h.Serve(w, r, f.grp, "versions", be)

		return w
	}

	first := get("")
	etag := first.Header().Get("ETag")

	if first.Code != http.StatusOK || etag != `"`+gemMD5(first.Body.String())+`"` || delivered != 2 {
		t.Fatalf("first = %d, ETag %s, %d documents read", first.Code, etag, delivered)
	}

	again := get("")
	if again.Body.String() != first.Body.String() || again.Header().Get("Repr-Digest") != first.Header().Get("Repr-Digest") {
		t.Errorf("second answer differs: %q %v", again.Body.String(), again.Header())
	}

	if w := get(etag); w.Code != http.StatusNotModified {
		t.Errorf("revalidation = %d, want 304", w.Code)
	}

	if delivered != 2 {
		t.Errorf("%d documents read for an unchanged group, want 2", delivered)
	}

	f.set("mirror", "versions", 200, gemVersions("2024-06-02T00:00:00Z", "rails 7.0.0,7.1.0 "+strings.Repeat("c", 32)))

	if w := get(etag); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "7.1.0") {
		t.Errorf("after a change = %d %q", w.Code, w.Body.String())
	}
}

// Yanking every version of a gem, or blocking its member, can leave the
// members' versions files as they were: the cached merge still follows.
func TestRubyGemsGroup_CachedVersionsFollowStoredGems(t *testing.T) {
	for _, mergeProxy := range []bool{false, true} {
		t.Run(fmt.Sprintf("merge=%v", mergeProxy), func(t *testing.T) {
			hosted := member("hosted", "rubygems", "hosted")
			f := newFixture(t, "rubygems", hosted, member("mirror", "rubygems", "proxy"))
			f.grp.MergeProxyVersions = mergeProxy
			md5 := strings.Repeat("a", 32)
			f.set("hosted", "versions", 200, gemVersions("2024-01-01T00:00:00Z", "own 1.0.0 "+strings.Repeat("a", 32)))
			f.set("mirror", "versions", 200, gemVersions("2024-06-01T00:00:00Z", "internal 9.9.9 "+md5, "rails 7.0.0 "+md5))

			be := f.backend()
			be.ServeMember = func(w http.ResponseWriter, r *http.Request, m *models.Repository, p string) {
				body := f.replies[m.Name][p].body
				if !base.Revalidate(w, r, false, `"`+gemMD5(body)+`"`, 0) {
					_, _ = io.WriteString(w, body)
				}
			}
			check := func(state string, internal bool) {
				t.Helper()

				w := httptest.NewRecorder()
				f.h.Serve(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), f.grp, "versions", be)

				got := w.Body.String()
				if w.Code != http.StatusOK || !strings.Contains(got, "rails") || strings.Contains(got, "internal") != internal {
					t.Errorf("%s: versions = %d %q, internal listed want %v", state, w.Code, got, internal)
				}
			}

			check("unknown gem", true)

			f.h.db.(*groupDB).rubyGems = map[string][]*models.RubyGem{"id-hosted": {{Name: "internal"}}}
			check("yanked", mergeProxy)

			hosted.Blocked = true
			check("blocked", mergeProxy)
		})
	}
}

// The line of a gem that several members hold follows their info files, which
// can change while their versions files do not; and a document that changes
// while the merge reads it must not be kept under the earlier validators.
func TestRubyGemsGroup_VersionsNotReusedBeyondTheirKey(t *testing.T) {
	tests := []struct {
		name string
		// change is what happens between the two requests.
		change func(f *fixture)
		// during makes the mirror's versions file differ from its validator.
		during bool
		want   string
	}{
		{
			name:   "info of a shared gem",
			change: func(f *fixture) { f.set("mirror", "info/internal", 200, gemInfo(gemLine("2.0.0", "b"))) },
			want:   "1.0.0,2.0.0",
		},
		{
			name:   "published while merging",
			during: true,
			want:   "rails 7.0.0 ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := rubygemsGroup(t, true)
			f.set("mirror", "info/internal", 200, gemInfo(gemLine("1.0.0", "b")))
			f.set("hosted", "info/internal", 200, gemInfo(gemLine("1.0.0", "a")))

			if tt.during {
				f.set("hosted", "versions", 200, gemVersions("2024-01-01T00:00:00Z", "own 1.0.0 "+strings.Repeat("a", 32)))
			} else {
				f.set("hosted", "versions", 200, gemVersions("2024-01-01T00:00:00Z", "internal 1.0.0 "+strings.Repeat("a", 32)))
			}

			before := gemVersions("2024-06-01T00:00:00Z", "internal 0.1.0 "+strings.Repeat("b", 32), "rails 7.0.0 "+strings.Repeat("b", 32))
			after := gemVersions("2024-06-02T00:00:00Z", "rails 7.0.0,7.1.0 "+strings.Repeat("c", 32))
			during := tt.during
			f.set("mirror", "versions", 200, before)

			be := f.backend()
			be.ServeMember = func(w http.ResponseWriter, r *http.Request, m *models.Repository, p string) {
				body := f.replies[m.Name][p].body
				// The mirror refreshes between the sampling of its validator and
				// the read of the file.
				if during && m.Name == "mirror" && r.Header.Get("If-None-Match") == "" {
					body = after
				}

				if !base.Revalidate(w, r, false, `"`+gemMD5(body)+`"`, 0) {
					_, _ = io.WriteString(w, body)
				}
			}
			get := func() string {
				w := httptest.NewRecorder()
				f.h.Serve(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), f.grp, "versions", be)

				return w.Body.String()
			}

			get()

			during = false

			if tt.change != nil {
				tt.change(f)
			}

			if got := get(); !strings.Contains(got, tt.want) || tt.during && strings.Contains(got, "7.1.0") {
				t.Errorf("versions = %q, want %q", got, tt.want)
			}
		})
	}
}
