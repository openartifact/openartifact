// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestXbpsKeyClassification(t *testing.T) {
	for key, want := range map[string]bool{
		"x86_64-repodata":             true,
		"x86_64-musl-repodata":        true,
		"aarch64-stagedata":           true,
		"nonfree/x86_64-repodata":     true,
		"-repodata":                   false,
		"clang-21_3.x86_64.xbps":      false,
		"clang-21_3.x86_64.xbps.sig2": false,
		// The index of Void carries its signature inside; there is no detached one.
		"x86_64-repodata.sig2":                 false,
		"some-repodata-tool-1.0_1.noarch.xbps": false,
	} {
		t.Run("index "+key, func(t *testing.T) {
			if got := isXbpsIndex(key); got != want {
				t.Errorf("isXbpsIndex(%q) = %v, want %v", key, got, want)
			}
		})
	}

	for key, want := range map[string][2]string{
		"clang-21_3.x86_64.xbps":             {"clang", "21_3"},
		"libfoo-2-devel-1.2.3_1.noarch.xbps": {"libfoo-2-devel", "1.2.3_1"},
	} {
		t.Run("package "+key, func(t *testing.T) {
			name, version, ok := xbpsCoordinates(key)
			if !ok || name != want[0] || version != want[1] {
				t.Errorf("xbpsCoordinates(%q) = %q %q %v, want %v", key, name, version, ok, want)
			}
		})
	}

	for _, key := range []string{"x86_64-repodata", "clang-21_3.x86_64.xbps.sig2", "garbage.xbps"} {
		t.Run("not a package "+key, func(t *testing.T) {
			if _, _, ok := xbpsCoordinates(key); ok {
				t.Errorf("xbpsCoordinates(%q) names a package", key)
			}
		})
	}
}

func TestServe_XbpsMirror(t *testing.T) {
	var paths []string

	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = io.WriteString(w, "bytes of "+r.URL.Path)
	})
	f.repo.Format = "xbps"
	f.repo.UpstreamURL = f.upstream.URL + "/current"

	for _, key := range []string{"x86_64-repodata", "clang-21_3.x86_64.xbps", "clang-21_3.x86_64.xbps.sig2"} {
		w := f.do(http.MethodGet, key)
		if w.Code != http.StatusOK || w.Body.String() != "bytes of /current/"+key {
			t.Errorf("%s: %d %q", key, w.Code, w.Body.String())
		}
	}

	if len(paths) != 3 || paths[0] != "/current/x86_64-repodata" {
		t.Errorf("upstream requests = %v", paths)
	}

	modified := f.do(http.MethodGet, "x86_64-repodata").Header().Get("Last-Modified")
	if modified == "" {
		t.Fatal("no Last-Modified on an index")
	}

	get := func(key, since string) int {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		req.Header.Set("If-Modified-Since", since)

		w := httptest.NewRecorder()
		f.svc.Serve(w, req, f.repo, key)

		return w.Code
	}

	if code := get("x86_64-repodata", modified); code != http.StatusNotModified {
		t.Errorf("If-Modified-Since = Last-Modified: %d, want 304", code)
	}

	// Packages carry no Last-Modified of ours and are never answered 304 from it.
	if w := f.do(http.MethodGet, "clang-21_3.x86_64.xbps"); w.Header().Get("Last-Modified") != "" {
		t.Error("Last-Modified on a package")
	}

	if code := get("clang-21_3.x86_64.xbps", modified); code != http.StatusOK {
		t.Errorf("package with If-Modified-Since: %d, want 200", code)
	}
}

func TestTTLForXbpsIndexIsCapped(t *testing.T) {
	repo := &models.Repository{Format: "xbps", CacheTTLSeconds: 3600}

	if got := ttlFor(repo, "x86_64-repodata", true); got != xbpsIndexMaxTTL {
		t.Errorf("index TTL = %v, want %v", got, xbpsIndexMaxTTL)
	}

	if got := ttlFor(repo, "clang-21_3.x86_64.xbps", true); got != time.Hour {
		t.Errorf("package TTL = %v, want the repository TTL", got)
	}
}
