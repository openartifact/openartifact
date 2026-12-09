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

const spdx = "<!--\nSPDX-FileCopyrightText: The OpenArtifact Authors\n\nSPDX-License-Identifier: AGPL-3.0-or-later\n-->\n\n"

// writePair writes an English page and its Chinese twin under root.
func writePair(t *testing.T, root, rel, enBody, zhBody string) {
	t.Helper()

	writeTestPage(t, root, "docs/"+rel, enBody)
	writeTestPage(t, root, "docs/zh/"+rel, zhBody)
}

func TestInsertSourceMark(t *testing.T) {
	t.Parallel()

	mark := sourceMark(strings.Repeat("a", 64))
	in := spdx + "# 页面\n"

	out := string(insertSourceMark([]byte(in), mark))
	if !strings.Contains(out, spdx+mark+"\n\n# 页面\n") {
		t.Errorf("marker not inserted below the SPDX header:\n%s", out)
	}

	// A second call replaces the marker rather than adding another.
	again := string(insertSourceMark([]byte(out), sourceMark(strings.Repeat("b", 64))))
	if strings.Count(again, "English source sha256:") != 1 {
		t.Errorf("marker was duplicated:\n%s", again)
	}

	if !strings.Contains(again, strings.Repeat("b", 64)) {
		t.Errorf("marker was not replaced:\n%s", again)
	}
}

func TestRecordSourcesAndStaleTranslations(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writePair(t, root, "a.md", spdx+"# A\n", spdx+"# 甲\n> 简体中文 · [English](../a.md)\n")

	if _, err := translationPages(root); err != nil {
		t.Fatal(err)
	}

	// Before recording, the page has no marker and is reported stale.
	stale, err := staleTranslations(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(stale) != 1 || !strings.Contains(stale[0], "no English source marker") {
		t.Fatalf("stale = %v, want one missing-marker entry", stale)
	}

	if err := recordSources(root); err != nil {
		t.Fatal(err)
	}

	stale, err = staleTranslations(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(stale) != 0 {
		t.Fatalf("stale = %v, want none after recording", stale)
	}

	// Changing the English page makes the pinned translation stale again.
	writeTestPage(t, root, "docs/a.md", spdx+"# A changed\n")

	stale, err = staleTranslations(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(stale) != 1 || !strings.Contains(stale[0], "changed since it was translated") {
		t.Fatalf("stale = %v, want the changed entry", stale)
	}
}

// TestTranslationPagesSkipsTwinless pins that a Chinese-only page (TRANSLATING.md
// today) is not asked for a marker.
func TestTranslationPagesSkipsTwinless(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writePair(t, root, "a.md", spdx+"# A\n", spdx+"# 甲\n")
	writeTestPage(t, root, "docs/zh/only.md", spdx+"# 只有中文\n")

	pages, err := translationPages(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(pages) != 1 || pages[0] != "docs/zh/a.md" {
		t.Fatalf("pages = %v, want only docs/zh/a.md", pages)
	}

	if err := recordSources(root); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(filepath.Join(root, "docs", "zh", "only.md"))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(b), "English source sha256") {
		t.Error("a page without an English twin gained a marker")
	}
}
