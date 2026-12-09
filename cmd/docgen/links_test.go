// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"Installing `Trivy` and Grype": "installing-trivy-and-grype",
		"What's [new](x.md)? (v2.0)":   "whats-new-v20",
		"snake_case & more":            "snake_case--more",
		"Reset the **admin** password": "reset-the-admin-password",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseMarkdown(t *testing.T) {
	t.Parallel()

	src := "# A\n\n## Dup\n\n## Dup\n\n```\n# not a heading\n[x](gone.md)\n```\n\n" +
		"See [a](b.md#c) and `[x](nope.md)`.\n"
	f := parseMarkdown([]byte(src))
	for _, a := range []string{"a", "dup", "dup-1"} {
		if !f.anchors[a] {
			t.Errorf("missing anchor %q in %v", a, f.anchors)
		}
	}

	if f.anchors["not-a-heading"] {
		t.Error("heading inside a code fence was indexed")
	}

	if len(f.links) != 1 || f.links[0].target != "b.md#c" {
		t.Errorf("links = %v, want only b.md#c", f.links)
	}
}

func TestIndexOf(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"docs/README.md":                    "docs/README.md",
		"docs/formats/npm.md":               "docs/README.md",
		"docs/reference/config.md":          "docs/README.md",
		"docs/zh/README.md":                 "docs/zh/README.md",
		"docs/zh/formats/npm.md":            "docs/zh/README.md",
		"docs/zh/getting-started/web-ui.md": "docs/zh/README.md",
	}
	for in, want := range cases {
		if got := indexOf(in); got != want {
			t.Errorf("indexOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsTreeIndex(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"docs/README.md":             true,
		"docs/zh/README.md":          true,
		"docs/formats/README.md":     false, // ordinary page, its index must link it
		"docs/zh/formats/README.md":  false,
		"docs/development/README.md": false,
		"docs/formats/npm.md":        false,
	}
	for in, want := range cases {
		if got := isTreeIndex(in); got != want {
			t.Errorf("isTreeIndex(%q) = %v, want %v", in, got, want)
		}
	}
}

// writeTestPage writes a markdown page under root, creating parent directories.
func writeTestPage(t *testing.T, root, rel, body string) {
	t.Helper()

	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCheckLinksIndexPerTree pins that a page must be linked from the index of
// its own tree: a docs/zh page linked only from docs/README.md still fails, and
// a nested README is an ordinary page its tree index must link.
func TestCheckLinksIndexPerTree(t *testing.T) {
	t.Parallel()

	head := "<!--\nSPDX-FileCopyrightText: The OpenArtifact Authors\n\nSPDX-License-Identifier: AGPL-3.0-or-later\n-->\n\n"

	t.Run("zh page linked only from the English index", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeTestPage(t, root, "docs/README.md", head+"# Docs\n\n- [Page](../docs/zh/page.md)\n")
		writeTestPage(t, root, "docs/zh/README.md", head+"# Docs zh\n")
		writeTestPage(t, root, "docs/zh/page.md", head+"# 页面\n")

		err := checkLinks(root)
		if err == nil {
			t.Fatal("expected an error: the zh page is not linked from docs/zh/README.md")
		}

		if !strings.Contains(err.Error(), "docs/zh/page.md: not linked from docs/zh/README.md") {
			t.Errorf("error = %v, want the missing zh index link", err)
		}
	})

	t.Run("nested README must be linked from its tree index", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeTestPage(t, root, "docs/README.md", head+"# Docs\n\n- [Formats](formats/README.md)\n")
		writeTestPage(t, root, "docs/formats/README.md", head+"# Formats\n")

		if err := checkLinks(root); err != nil {
			t.Errorf("checkLinks = %v, want the nested README to be linked and accepted", err)
		}

		// Unlinked, the nested README is a page the index does not reach.
		writeTestPage(t, root, "docs/README.md", head+"# Docs\n")

		err := checkLinks(root)
		if err == nil {
			t.Fatal("expected an error for an unlinked nested README")
		}

		if !strings.Contains(err.Error(), "docs/formats/README.md: not linked from docs/README.md") {
			t.Errorf("error = %v, want the unlinked nested README", err)
		}
	})

	t.Run("tree index needs no self link", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeTestPage(t, root, "docs/README.md", head+"# Docs\n\n- [Page](page.md)\n")
		writeTestPage(t, root, "docs/page.md", head+"# Page\n")

		if err := checkLinks(root); err != nil {
			t.Errorf("checkLinks = %v, want no error", err)
		}
	})
}
