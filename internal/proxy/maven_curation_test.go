// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/curation"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

const (
	mavenCuratedDoc = "org/ex/lib/maven-metadata.xml"
	mavenCuratedXML = `<?xml version="1.0"?>
<metadata><groupId>org.ex</groupId><artifactId>lib</artifactId><versioning><latest>1.10</latest><release>1.10</release>` +
		`<versions><version>1.2</version><version>1.9</version><version>1.10</version></versions></versioning></metadata>`
	mavenPluginsXML  = `<metadata><plugins><plugin><prefix>p</prefix><artifactId>p-plugin</artifactId></plugin></plugins></metadata>`
	mavenSnapshotXML = `<metadata><version>1.0-SNAPSHOT</version><versioning><snapshot><buildNumber>1</buildNumber></snapshot></versioning></metadata>`
	upstreamSum      = "checksum of the upstream"
)

func mavenCurationFixture(t *testing.T) *fixture {
	t.Helper()

	docs := map[string]string{
		mavenCuratedDoc:                              mavenCuratedXML,
		mavenCuratedDoc + ".sha1":                    upstreamSum,
		"org/ex/plugins/maven-metadata.xml":          mavenPluginsXML,
		"org/ex/lib/1.0-SNAPSHOT/maven-metadata.xml": mavenSnapshotXML,
		"org/ex/broken/maven-metadata.xml":           "<html>login",
	}

	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := docs[strings.TrimPrefix(r.URL.Path, "/maven2/")]
		if !ok {
			http.NotFound(w, r)
			return
		}

		_, _ = io.WriteString(w, body)
	})
	f.repo.Format = "maven"

	return f
}

func TestMavenCurationFiltersMetadata(t *testing.T) {
	for _, tt := range []struct {
		name, mode string
		rules      []curation.Rule
		versions   []string // nil: 404
		newest     string
	}{
		{"newest blocked", curation.ModeDenylist, []curation.Rule{blockRule("org.ex:lib", "1.10")}, []string{"1.2", "1.9"}, "1.9"},
		{"older blocked", curation.ModeDenylist, []curation.Rule{blockRule("org.ex:lib", "1.2")}, []string{"1.9", "1.10"}, "1.10"},
		{"allowlist", curation.ModeAllowlist, []curation.Rule{allowRule("org.ex:lib", "1.2")}, []string{"1.2"}, "1.2"},
		{"no version left", curation.ModeAllowlist, nil, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := mavenCurationFixture(t)
			f.useCuration(tt.mode, tt.rules...)

			w := f.do(http.MethodGet, mavenCuratedDoc)
			if tt.versions == nil {
				if w.Code != http.StatusNotFound {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}

				return
			}

			meta, err := pkgmaven.ParseMetadata(w.Body.Bytes())
			if w.Code != http.StatusOK || err != nil {
				t.Fatalf("status %d, %v: %s", w.Code, err, w.Body)
			}

			if v := meta.Versioning; !slices.Equal(v.Versions, tt.versions) || v.Latest != tt.newest || v.Release != tt.newest {
				t.Errorf("versioning = %+v", v)
			}

			for _, suffix := range []string{".md5", ".sha1", ".sha256", ".sha512"} {
				sum, _, _ := strings.Cut(f.do(http.MethodGet, mavenCuratedDoc+suffix).Body.String(), " ")
				if want := pkgmaven.Checksum(suffix, w.Body.Bytes()); want == "" || sum != want {
					t.Errorf("%s = %q, want %q", suffix, sum, want)
				}
			}
		})
	}
}

// Documents without a version list of one artifact are the upstream's own, and
// so is everything while curation is off.
func TestMavenCurationLeavesOtherMetadata(t *testing.T) {
	for _, tt := range []struct{ name, mode, path, want string }{
		{"curation off", curation.ModeOff, mavenCuratedDoc, mavenCuratedXML},
		{"curation off, checksum", curation.ModeOff, mavenCuratedDoc + ".sha1", upstreamSum},
		{"plugin prefixes", curation.ModeAllowlist, "org/ex/plugins/maven-metadata.xml", mavenPluginsXML},
		{"snapshot builds", curation.ModeAllowlist, "org/ex/lib/1.0-SNAPSHOT/maven-metadata.xml", mavenSnapshotXML},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := mavenCurationFixture(t)
			f.useCuration(tt.mode)

			if w := f.do(http.MethodGet, tt.path); w.Code != http.StatusOK || w.Body.String() != tt.want {
				t.Errorf("= %d %q", w.Code, w.Body)
			}
		})
	}
}

// A rule applies to the cached document at once: no new fetch, another validator.
func TestMavenCurationRuleChangeAppliesAtOnce(t *testing.T) {
	f := mavenCurationFixture(t)
	src := f.useCuration(curation.ModeDenylist)

	before := f.do(http.MethodGet, mavenCuratedDoc)
	if before.Body.String() != mavenCuratedXML {
		t.Fatalf("nothing blocked: %q", before.Body)
	}

	hits := f.hits.Load()

	src.set(blockRule("org.ex:lib", "1.10"))

	after := f.do(http.MethodGet, mavenCuratedDoc)

	meta, err := pkgmaven.ParseMetadata(after.Body.Bytes())
	if after.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, %v: %s", after.Code, err, after.Body)
	}

	if v := meta.Versioning; !slices.Equal(v.Versions, []string{"1.2", "1.9"}) || v.Latest != "1.9" || v.Release != "1.9" {
		t.Errorf("versioning = %+v", v)
	}

	if after.Header().Get("ETag") == before.Header().Get("ETag") {
		t.Error("the validator did not change")
	}

	if f.hits.Load() != hits {
		t.Error("the upstream was asked again")
	}
}

// A quarantined document is refused, also to a client that revalidates its copy.
func TestMavenCurationKeepsQuarantine(t *testing.T) {
	f := mavenCurationFixture(t)
	f.useCuration(curation.ModeDenylist, blockRule("org.ex:lib", "1.10"))
	etag := f.do(http.MethodGet, mavenCuratedDoc).Header().Get("ETag")
	f.svc.db = &quarantineDB{memDB: f.db, blocked: mavenCuratedDoc}

	for _, tt := range []struct{ name, path, etag string }{
		{"document", mavenCuratedDoc, ""},
		{"revalidation", mavenCuratedDoc, etag},
		{"checksum", mavenCuratedDoc + ".sha1", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			if tt.etag != "" {
				r.Header.Set("If-None-Match", tt.etag)
			}

			w := httptest.NewRecorder()
			f.svc.Serve(w, r, f.repo, tt.path)

			if w.Code != http.StatusForbidden {
				t.Errorf("status %d: %s", w.Code, w.Body)
			}
		})
	}
}

func TestMavenCurationFailsClosedWithoutRules(t *testing.T) {
	f := mavenCurationFixture(t)
	f.svc.WithCuration(&dlRules{err: errors.New("database is down")})
	f.repo.CurationMode = curation.ModeDenylist

	if w := f.do(http.MethodGet, mavenCuratedDoc); w.Code != http.StatusInternalServerError {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}

func TestMavenCurationRefusesUnreadableMetadata(t *testing.T) {
	f := mavenCurationFixture(t)
	f.useCuration(curation.ModeDenylist, blockRule("org.ex:lib", "1.10"))

	if w := f.do(http.MethodGet, "org/ex/broken/maven-metadata.xml"); w.Code != http.StatusBadGateway {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}
