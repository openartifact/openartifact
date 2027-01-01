// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package homebrew

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"strings"
	"testing"
)

// bottle returns its error: the fuzz build replaces testing.F with a type that is
// no testing.TB.
func bottle(entry string) ([]byte, error) {
	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if err := tw.WriteHeader(&tar.Header{Name: entry, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		return nil, err
	}

	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func TestParsePath(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("a1", 32)

	tests := []struct {
		name, rel string
		want      Path
		ok        bool
	}{
		{"signed index", "/api/internal/packages.arm64_tahoe.jws.json", Path{Kind: KindAPI}, true},
		{"formula document", "api/formula/gtk+3.json", Path{Kind: KindAPI}, true},
		{"cask index", "api/cask.jws.json", Path{Kind: KindAPI}, true},
		{"bottle", "v2/homebrew/core/jq/blobs/sha256:" + sum, Path{Kind: KindBlob, Image: "jq", SHA256: sum}, true},
		{
			"manifest by digest", "v2/homebrew/core/openssl/3/manifests/sha256:" + sum,
			Path{Kind: KindManifest, Image: "openssl/3", SHA256: sum}, true,
		},
		{"manifest by tag", "v2/homebrew/core/openssl/3/manifests/3.5.10-1", Path{Kind: KindManifest, Image: "openssl/3"}, true},
		{
			"image with a dash", "v2/homebrew/core/portable-ruby/blobs/sha256:" + sum,
			Path{Kind: KindBlob, Image: "portable-ruby", SHA256: sum}, true,
		},
		{
			"other tap", "v2/homebrew/command-not-found/x/manifests/sha256:" + sum,
			Path{Kind: KindManifest, Image: "x", SHA256: sum}, true,
		},
		{name: "empty", rel: ""},
		{name: "api without slash", rel: "api"},
		{name: "api root", rel: "api/"},
		{name: "api without extension", rel: "api/formula"},
		{name: "api traversal", rel: "api/../x.json"},
		{name: "api too deep", rel: "api/a/b/c/d/e.json"},
		{name: "api prefix only", rel: "apis/x.json"},
		{name: "other file", rel: "index.html"},
		{name: "registry root", rel: "v2/"},
		{name: "other owner", rel: "v2/library/nginx/manifests/latest"},
		{name: "no image", rel: "v2/homebrew/core/manifests/1"},
		{name: "image traversal", rel: "v2/homebrew/core/../x/manifests/1"},
		{name: "blob by tag", rel: "v2/homebrew/core/jq/blobs/1.8.2"},
		{name: "short digest", rel: "v2/homebrew/core/jq/blobs/sha256:abc"},
		{name: "tag list", rel: "v2/homebrew/core/jq/tags/list"},
		{name: "upload", rel: "v2/homebrew/core/jq/blobs/uploads/"},
		{name: "absolute URL", rel: "https://example.com/x.tar.gz"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, ok := ParsePath(tt.rel); ok != tt.ok || got != tt.want {
				t.Errorf("ParsePath(%q) = %+v, %v; want %+v, %v", tt.rel, got, ok, tt.want, tt.ok)
			}
		})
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
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if (tt.err == nil) != tt.ok {
				t.Errorf("err = %v, want ok %v", tt.err, tt.ok)
			}
		})
	}
}

func TestBottleRelease(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, entry, image, formula, version string }{
		{"plain", "jq/1.8.2", "jq", "jq", "1.8.2"},
		{"leading dot and plus", "./gtk+3/3.24.52_1/", "gtkx3", "gtk+3", "3.24.52_1"},
		{"versioned formula", "openssl@3/3.5.10/.brew/openssl@3.rb", "openssl/3", "openssl@3", "3.5.10"},
		{"another image", "wget/1.25.0", "jq", "", ""},
		{"no version", "jq", "jq", "", ""},
		{"traversal", "jq/../x", "jq", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body, err := bottle(tt.entry)
			if err != nil {
				t.Fatal(err)
			}

			formula, version, ok := BottleRelease(bytes.NewReader(body), tt.image)
			if formula != tt.formula || version != tt.version || ok != (tt.formula != "") {
				t.Errorf("BottleRelease(%q, %q) = %q, %q, %v", tt.entry, tt.image, formula, version, ok)
			}
		})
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

	tests := []struct {
		name  string
		extra int
		ok    bool
	}{
		{"one", 0, true},
		{"chain", maxBottleHead >> 20, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write(bytes.Repeat(extension, tt.extra))
			_, _ = gz.Write(entry)
			_ = gz.Close()

			if _, _, ok := BottleRelease(&buf, "jq"); ok != tt.ok {
				t.Errorf("%d more extension headers: ok = %v, want %v", tt.extra, ok, tt.ok)
			}
		})
	}
}

func FuzzBottleRelease(f *testing.F) {
	body, err := bottle("jq/1.8.2")
	if err != nil {
		f.Fatal(err)
	}

	f.Add(body, "jq")
	f.Add([]byte("<html>"), "jq")

	f.Fuzz(func(t *testing.T, body []byte, image string) {
		name, version, ok := BottleRelease(bytes.NewReader(body), image)
		if ok != (name != "" && version != "") && ok {
			t.Errorf("BottleRelease said ok for %q %q", name, version)
		}
	})
}
