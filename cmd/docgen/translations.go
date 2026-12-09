// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// enTree is the English documentation tree; zhTree mirrors it page for page.
const (
	enTree = "docs"
	zhTree = "docs/zh"
)

// sourceMarkRe matches the marker recording the sha256 of the English page a
// Chinese page was translated from. The marker is its own HTML comment right
// below the SPDX header, so it survives on GitHub without rendering.
var sourceMarkRe = regexp.MustCompile(`(?m)^<!-- English source sha256: ([0-9a-f]{64}) -->$`)

// sourceMark is the marker line recording the sha256 of the English source.
func sourceMark(sum string) string { return "<!-- English source sha256: " + sum + " -->" }

// fileSum is the sha256 of a file's bytes.
func fileSum(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

// translationPages lists every Chinese page that has an English twin, as
// repository-relative slash paths, sorted. A page without a twin (TRANSLATING.md
// today) is skipped, because it has no source to pin.
func translationPages(root string) ([]string, error) {
	var pages []string

	err := filepath.WalkDir(filepath.Join(root, zhTree), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}

		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		en := filepath.Join(root, enTree, filepath.FromSlash(strings.TrimPrefix(rel, zhTree+"/")))
		if _, statErr := os.Stat(en); statErr != nil {
			return nil //nolint:nilerr // a zh-only page has no English source to pin
		}

		pages = append(pages, rel)

		return nil
	})
	if err != nil {
		return nil, err
	}

	slices.Sort(pages)

	return pages, nil
}

// staleTranslations reports every Chinese page whose English source differs from
// the sha256 recorded in the page, so a translation that fell behind is visible
// in `docgen -check`. A page without a marker is reported too.
func staleTranslations(root string) ([]string, error) {
	pages, err := translationPages(root)
	if err != nil {
		return nil, err
	}

	var stale []string

	for _, rel := range pages {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}

		en := enTree + "/" + strings.TrimPrefix(rel, zhTree+"/")

		sum, err := fileSum(filepath.Join(root, filepath.FromSlash(en)))
		if err != nil {
			return nil, err
		}

		m := sourceMarkRe.FindSubmatch(data)
		switch {
		case m == nil:
			stale = append(stale, fmt.Sprintf(
				"%s: no English source marker; sync it with %s and run `docgen -record-sources`", rel, en))
		case string(m[1]) != sum:
			stale = append(stale, fmt.Sprintf(
				"%s: %s changed since it was translated; sync the page and run `docgen -record-sources`", rel, en))
		}
	}

	return stale, nil
}

// recordSources rewrites each Chinese page's marker to the current sha256 of its
// English source. It asserts the page is in step, so run it only after syncing
// the page, never as part of `make docs-gen`.
func recordSources(root string) error {
	pages, err := translationPages(root)
	if err != nil {
		return err
	}

	for _, rel := range pages {
		en := enTree + "/" + strings.TrimPrefix(rel, zhTree+"/")

		sum, err := fileSum(filepath.Join(root, filepath.FromSlash(en)))
		if err != nil {
			return err
		}

		p := filepath.Join(root, filepath.FromSlash(rel))

		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}

		mark := sourceMark(sum)
		out := insertSourceMark(data, mark)

		if err := os.WriteFile(p, out, 0o600); err != nil { // git tracks only the exec bit, so the mode does not reach the repository
			return err
		}
	}

	return nil
}

// insertSourceMark replaces an existing marker or adds one below the SPDX
// header, so the marker sits in the same place on every page.
func insertSourceMark(data []byte, mark string) []byte {
	if loc := sourceMarkRe.FindIndex(data); loc != nil {
		return slices.Concat(data[:loc[0]], []byte(mark), data[loc[1]:])
	}

	const end = "-->\n"

	i := bytes.Index(data, []byte(end))
	if i < 0 {
		return slices.Concat([]byte(mark+"\n\n"), data)
	}

	// SPDX block, then a blank line, the marker, a blank line, the title.
	at := i + len(end)

	return slices.Concat(data[:at], []byte("\n"+mark+"\n"), data[at:])
}
