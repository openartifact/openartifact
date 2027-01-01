// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
)

const (
	brewIndexPath = "api/internal/packages.arm64_tahoe.jws.json"
	brewIndex     = `{"payload":"{\"formulae\":{}}","signatures":[{"header":{"kid":"homebrew-1"}}]}`
	brewManifest  = `{"schemaVersion":2,"layers":[]}`
)

func brewBottle(t *testing.T, dir string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}

	_ = tw.Close()
	_ = gz.Close()

	return buf.Bytes()
}

// fakeBrew serves files by path and counts the requests for each.
type fakeBrew struct {
	mu    sync.Mutex
	files map[string][]byte
	hits  map[string]int
}

func (b *fakeBrew) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.hits[r.URL.Path]++

	body, ok := b.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html")

	if strings.Contains(r.URL.Path, "/manifests/") {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	}

	_, _ = w.Write(body)
}

func (b *fakeBrew) count(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.hits["/"+path]
}

func homebrewFixture(t *testing.T, files map[string][]byte) (*fixture, *fakeBrew) {
	t.Helper()

	b := &fakeBrew{files: map[string][]byte{}, hits: map[string]int{}}
	for path, body := range files {
		b.files["/"+path] = body
	}

	f := newFixture(t, b.ServeHTTP)
	f.repo.Format = "homebrew"
	f.repo.Name = "brew"
	f.repo.UpstreamURL = f.upstream.URL

	return f, b
}

func TestHomebrew_ServesAndCaches(t *testing.T) {
	bottle := brewBottle(t, "jq/1.8.2")
	blob := "v2/homebrew/core/jq/blobs/sha256:" + sha256Hex(bottle)
	manifest := "v2/homebrew/core/jq/manifests/sha256:" + sha256Hex([]byte(brewManifest))
	tag := "v2/homebrew/core/jq/manifests/1.8.2-1"

	f, b := homebrewFixture(t, map[string][]byte{
		brewIndexPath: []byte(brewIndex), blob: bottle, manifest: []byte(brewManifest), tag: []byte(brewManifest),
	})

	tests := []struct{ path, body, contentType string }{
		{brewIndexPath, brewIndex, "application/json"},
		{blob, string(bottle), "application/octet-stream"},
		{manifest, brewManifest, "application/vnd.oci.image.manifest.v1+json"},
		{tag, brewManifest, "application/vnd.oci.image.manifest.v1+json"},
	}

	for _, tt := range tests {
		for range 2 {
			w := f.do(http.MethodGet, tt.path)
			if w.Code != http.StatusOK || w.Body.String() != tt.body || w.Header().Get("Content-Type") != tt.contentType {
				t.Fatalf("GET %s = %d %q, want the upstream's bytes as %q", tt.path, w.Code, w.Header().Get("Content-Type"), tt.contentType)
			}
		}

		if n := b.count(tt.path); n != 1 {
			t.Errorf("%s was fetched %d times, want once", tt.path, n)
		}
	}

	entry, err := f.db.GetProxyCacheEntry(t.Context(), f.repo.ID, blob)
	if err != nil || entry == nil || entry.Release == nil || entry.Release.Name != "jq" || entry.Release.Version != "1.8.2" {
		t.Errorf("cache entry of the bottle = %+v, %v; want the release jq 1.8.2", entry, err)
	}
}

func TestHomebrew_Refuses(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	wrong := "v2/homebrew/core/jq/blobs/sha256:" + sum
	loginPage := []byte("<html>sign in</html>")

	f, b := homebrewFixture(t, map[string][]byte{
		brewIndexPath: loginPage, wrong: []byte("other bytes"), "v2/homebrew/core/jq/manifests/1.8.2": loginPage,
		"v2/library/nginx/manifests/latest": []byte(brewManifest),
	})

	for path, want := range map[string]int{
		brewIndexPath:                         http.StatusBadGateway,
		wrong:                                 http.StatusBadGateway,
		"v2/homebrew/core/jq/manifests/1.8.2": http.StatusBadGateway,
		"v2/library/nginx/manifests/latest":   http.StatusNotFound,
		"api/formula/missing.json":            http.StatusNotFound,
	} {
		if w := f.do(http.MethodGet, path); w.Code != want {
			t.Errorf("GET %s = %d, want %d", path, w.Code, want)
		}

		if entry, _ := f.db.GetProxyCacheEntry(t.Context(), f.repo.ID, path); entry != nil && entry.BlobKey != "" {
			t.Errorf("%s was cached", path)
		}
	}

	if b.count("v2/library/nginx/manifests/latest") != 0 {
		t.Error("an image outside homebrew/ was requested from the upstream")
	}

	if w := f.do(http.MethodPut, brewIndexPath); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT = %d, want 405", w.Code)
	}
}

func TestHomebrew_Curation(t *testing.T) {
	gtk, odd := brewBottle(t, "gtk+3/3.24.52_1"), []byte("not an archive")
	gtkPath := "v2/homebrew/core/gtkx3/blobs/sha256:" + sha256Hex(gtk)
	oddPath := "v2/homebrew/core/odd/blobs/sha256:" + sha256Hex(odd)

	tests := []struct {
		name     string
		mode     string
		rule     curation.Rule
		gtk, odd int
	}{
		{"off", curation.ModeOff, blockRule("*", ""), http.StatusOK, http.StatusOK},
		{"blocked version", curation.ModeDenylist, blockRule("gtk+3", "3.24.*"), http.StatusForbidden, http.StatusForbidden},
		{"other version", curation.ModeDenylist, blockRule("gtk+3", "3.22.*"), http.StatusOK, http.StatusForbidden},
		{"allowed", curation.ModeAllowlist, allowRule("gtk+3", ""), http.StatusOK, http.StatusForbidden},
		{"not allowed", curation.ModeAllowlist, allowRule("jq", ""), http.StatusForbidden, http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := homebrewFixture(t, map[string][]byte{gtkPath: gtk, oddPath: odd})
			f.useCuration(tt.mode, tt.rule)

			for range 2 { // fetched, then cached
				if w := f.do(http.MethodGet, gtkPath); w.Code != tt.gtk {
					t.Errorf("gtk+3 = %d, want %d", w.Code, tt.gtk)
				}

				// A bottle that does not name its release cannot be checked.
				if w := f.do(http.MethodGet, oddPath); w.Code != tt.odd {
					t.Errorf("bottle without a release = %d, want %d", w.Code, tt.odd)
				}
			}
		})
	}
}

// The public sources are two hosts, and neither may see the repository's
// credentials; a private upstream is one host that does.
func TestHomebrewTarget(t *testing.T) {
	t.Parallel()

	const bottle = "v2/homebrew/core/jq/blobs/sha256:00"

	tests := []struct {
		upstream, key, target string
		noAuth                bool
		authorization         string
	}{
		{"https://formulae.brew.sh", brewIndexPath, "https://formulae.brew.sh/" + brewIndexPath, true, ""},
		{"https://formulae.brew.sh/", bottle, "https://ghcr.io/" + bottle, false, homebrewAnonymous},
		{"https://oa.example/repos/brew", brewIndexPath, "https://oa.example/repos/brew/" + brewIndexPath, false, ""},
		{"https://oa.example/repos/brew", bottle, "https://oa.example/repos/brew/" + bottle, false, ""},
	}

	for _, tt := range tests {
		target, o, err := homebrewTarget(&models.Repository{UpstreamURL: tt.upstream}, tt.key)
		if err != nil || target != tt.target || o.noAuth != tt.noAuth || o.authorization != tt.authorization {
			t.Errorf("homebrewTarget(%s, %s) = %s, noAuth %v, %q, %v", tt.upstream, tt.key, target, o.noAuth, o.authorization, err)
		}
	}
}

func TestHomebrew_IndexIsCompressed(t *testing.T) {
	big := strings.Replace(brewIndex, "{}", `{\"a\":\"`+strings.Repeat("x", 1<<16)+`\"}`, 1)
	f, _ := homebrewFixture(t, map[string][]byte{brewIndexPath: []byte(big)})

	w := f.doWith(brewIndexPath, map[string]string{"Accept-Encoding": "gzip"})
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET index = %d, encoding %q", w.Code, w.Header().Get("Content-Encoding"))
	}

	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}

	if body, err := io.ReadAll(zr); err != nil || string(body) != big {
		t.Errorf("the compressed index differs from the upstream's (%v)", err)
	}
}
