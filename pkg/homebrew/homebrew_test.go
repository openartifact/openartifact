// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package homebrew

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

func bottle(tb testing.TB, entry string) []byte {
	tb.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if err := tw.WriteHeader(&tar.Header{Name: entry, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		tb.Fatal(err)
	}

	_ = tw.Close()
	_ = gz.Close()

	return buf.Bytes()
}

func TestParsePath(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("a1", 32)

	for rel, want := range map[string]Path{
		"/api/internal/packages.arm64_tahoe.jws.json":             {Kind: KindAPI},
		"api/formula/gtk+3.json":                                  {Kind: KindAPI},
		"api/cask.jws.json":                                       {Kind: KindAPI},
		"v2/homebrew/core/jq/blobs/sha256:" + sum:                 {Kind: KindBlob, Image: "jq", SHA256: sum},
		"v2/homebrew/core/openssl/3/manifests/sha256:" + sum:      {Kind: KindManifest, Image: "openssl/3", SHA256: sum},
		"v2/homebrew/core/openssl/3/manifests/3.5.10-1":           {Kind: KindManifest, Image: "openssl/3"},
		"v2/homebrew/core/portable-ruby/blobs/sha256:" + sum:      {Kind: KindBlob, Image: "portable-ruby", SHA256: sum},
		"v2/homebrew/command-not-found/x/manifests/sha256:" + sum: {Kind: KindManifest, Image: "x", SHA256: sum},
	} {
		if got, ok := ParsePath(rel); !ok || got != want {
			t.Errorf("ParsePath(%q) = %+v, %v; want %+v", rel, got, ok, want)
		}
	}

	for _, rel := range []string{
		"", "api", "api/", "api/formula", "api/../x.json", "api/a/b/c/d/e.json", "apis/x.json", "index.html",
		"v2/", "v2/library/nginx/manifests/latest", "v2/homebrew/core/manifests/1", "v2/homebrew/core/../x/manifests/1",
		"v2/homebrew/core/jq/blobs/1.8.2", "v2/homebrew/core/jq/blobs/sha256:abc", "v2/homebrew/core/jq/tags/list",
		"v2/homebrew/core/jq/blobs/uploads/", "https://example.com/x.tar.gz",
	} {
		if got, ok := ParsePath(rel); ok {
			t.Errorf("ParsePath(%q) = %+v, want it refused", rel, got)
		}
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	const html = "<html>sign in</html>"

	tests := []struct {
		name string
		err  error
		ok   bool
	}{
		{"signed", VerifyAPI([]byte(`{"payload":"{}","signatures":[{}]}`), true), true},
		{"unsigned payload", VerifyAPI([]byte(`{"payload":"{}","signatures":[]}`), true), false},
		{"plain in place of signed", VerifyAPI([]byte(`{}`), true), false},
		{"plain", VerifyAPI([]byte(`[{"name":"jq"}]`), false), true},
		{"login page", VerifyAPI([]byte(html), false), false},
		{"signed login page", VerifyAPI([]byte(html), true), false},
		{"manifest", VerifyManifest([]byte(`{"schemaVersion":2}`)), true},
		{"other JSON", VerifyManifest([]byte(`{"errors":[]}`)), false},
		{"manifest login page", VerifyManifest([]byte(html)), false},
	}

	for _, tt := range tests {
		if (tt.err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want ok %v", tt.name, tt.err, tt.ok)
		}
	}
}

func TestBottleRelease(t *testing.T) {
	t.Parallel()

	tests := []struct{ entry, image, name, version string }{
		{"jq/1.8.2", "jq", "jq", "1.8.2"},
		{"./gtk+3/3.24.52_1/", "gtkx3", "gtk+3", "3.24.52_1"},
		{"openssl@3/3.5.10/.brew/openssl@3.rb", "openssl/3", "openssl@3", "3.5.10"},
		{"wget/1.25.0", "jq", "", ""}, // another image's
		{"jq", "jq", "", ""},
		{"jq/../x", "jq", "", ""},
	}

	for _, tt := range tests {
		name, version, ok := BottleRelease(bytes.NewReader(bottle(t, tt.entry)), tt.image)
		if name != tt.name || version != tt.version || ok != (tt.name != "") {
			t.Errorf("BottleRelease(%q, %q) = %q, %q, %v", tt.entry, tt.image, name, version, ok)
		}
	}
}

// Extension headers compress to almost nothing and may precede an entry in any
// number: one large one is read, a chain of them is given up on.
func TestBottleReleaseBoundsExtensionHeaders(t *testing.T) {
	t.Parallel()

	var raw bytes.Buffer

	// A name this long is stored as an extension header before the entry's own block.
	name := "jq/1.8.2/" + strings.Repeat("a", 1<<20-512)
	if err := tar.NewWriter(&raw).WriteHeader(&tar.Header{Name: name, Mode: 0o644, Format: tar.FormatGNU}); err != nil {
		t.Fatal(err)
	}

	entry := raw.Bytes()
	extension := entry[:len(entry)-512]

	for extra, want := range map[int]bool{0: true, maxBottleHead >> 20: false} {
		var buf bytes.Buffer

		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write(bytes.Repeat(extension, extra))
		_, _ = gz.Write(entry)
		_ = gz.Close()

		if _, _, ok := BottleRelease(&buf, "jq"); ok != want {
			t.Errorf("%d more extension headers: ok = %v, want %v", extra, ok, want)
		}
	}
}

func FuzzBottleRelease(f *testing.F) {
	f.Add(bottle(f, "jq/1.8.2"), "jq")
	f.Add([]byte("<html>"), "jq")

	f.Fuzz(func(t *testing.T, body []byte, image string) {
		name, version, ok := BottleRelease(bytes.NewReader(body), image)
		if ok != (name != "" && version != "") && ok {
			t.Errorf("BottleRelease said ok for %q %q", name, version)
		}
	})
}
