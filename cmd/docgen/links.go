// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	linkRe     = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	headingRe  = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$`)
	codeSpanRe = regexp.MustCompile("`[^`]*`")
	mdLinkRe   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	slugDropRe = regexp.MustCompile(`[^\p{L}\p{N} _-]`)
)

// mdFile is a parsed markdown page: the heading anchors it defines and the
// links it contains, with the line each link is on.
type mdFile struct {
	anchors map[string]bool
	links   []mdLink
}

type mdLink struct {
	target string
	line   int
}

// slug turns heading text into a GitHub-style anchor.
func slug(text string) string {
	text = mdLinkRe.ReplaceAllString(text, "$1")
	text = strings.NewReplacer("`", "", "*", "", "~", "").Replace(text)
	text = strings.ToLower(strings.TrimSpace(text))
	text = slugDropRe.ReplaceAllString(text, "")

	return strings.ReplaceAll(text, " ", "-")
}

func parseMarkdown(data []byte) mdFile {
	f := mdFile{anchors: map[string]bool{}}
	seen := map[string]int{}
	fence := ""

	for i, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			switch fence {
			case "":
				fence = marker
			case marker:
				fence = ""
			}

			continue
		}

		if fence != "" {
			continue
		}

		if m := headingRe.FindStringSubmatch(line); m != nil {
			s := slug(m[1])
			if n := seen[s]; n > 0 {
				f.anchors[fmt.Sprintf("%s-%d", s, n)] = true
			} else {
				f.anchors[s] = true
			}

			seen[s]++
		}

		for _, m := range linkRe.FindAllStringSubmatch(codeSpanRe.ReplaceAllString(line, ""), -1) {
			f.links = append(f.links, mdLink{target: m[1], line: i + 1})
		}
	}

	return f
}

// docTrees are the documentation trees that carry their own index page. A page
// outside docs/reference and docs/assets must be linked from the index of the
// tree it lives in, so a translation (docs/zh/README.md) is checked like the
// English one.
//
//nolint:gochecknoglobals // fixed table
var docTrees = []string{"docs", "docs/zh"}

// indexOf returns the index page owning a page, longest prefix first, so a page
// under docs/zh/ belongs to docs/zh/README.md and not to docs/README.md.
func indexOf(rel string) string {
	owner := docTrees[0]

	for _, tree := range docTrees {
		if rel == tree+"/README.md" || strings.HasPrefix(rel, tree+"/") {
			if len(tree) > len(owner) {
				owner = tree
			}
		}
	}

	return owner + "/README.md"
}

// isTreeIndex reports whether rel is the index page of one of the trees. An
// index is exempt from being linked from itself, but a nested README (for
// example docs/formats/README.md) is an ordinary page its tree index must link.
func isTreeIndex(rel string) bool {
	return path.Base(rel) == "README.md" && slices.Contains(docTrees, path.Dir(rel))
}

// checkLinks verifies every relative link and heading anchor in the markdown
// under docs/ (plus the repository root pages they point at) and that each
// documentation tree's index links every page of that tree outside
// docs/reference and docs/assets.
func checkLinks(root string) error {
	docs := filepath.Join(root, "docs")
	pages := map[string]mdFile{}

	load := func(rel string) (mdFile, error) {
		if f, ok := pages[rel]; ok {
			return f, nil
		}

		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return mdFile{}, err
		}

		f := parseMarkdown(data)
		pages[rel] = f

		return f, nil
	}

	var files []string

	err := filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}

		return nil
	})
	if err != nil {
		return err
	}

	slices.Sort(files)

	var problems []string

	// indexed records which index page links a page, keyed by index and target,
	// so a page must be linked from the index of its own tree and not merely
	// from some other tree's index.
	indexed := map[string]bool{}

	for _, rel := range files {
		f, err := load(rel)
		if err != nil {
			return err
		}

		isIndex := isTreeIndex(rel)

		for _, l := range f.links {
			problem := checkLink(root, rel, l.target, load)
			if problem != "" {
				problems = append(problems, fmt.Sprintf("%s:%d: %s", rel, l.line, problem))
			}

			if isIndex {
				if t, _, _ := strings.Cut(l.target, "#"); t != "" {
					indexed[rel+"\x00"+path.Join(path.Dir(rel), t)] = true
				}
			}
		}
	}

	for _, rel := range files {
		if strings.HasPrefix(rel, "docs/reference/") || isTreeIndex(rel) || indexed[indexOf(rel)+"\x00"+rel] {
			continue
		}

		problems = append(problems, fmt.Sprintf("%s: not linked from %s", rel, indexOf(rel)))
	}

	if len(problems) > 0 {
		return fmt.Errorf("documentation links are broken:\n  %s", strings.Join(problems, "\n  "))
	}

	return nil
}

func checkLink(root, from, target string, load func(string) (mdFile, error)) string {
	if u, err := url.Parse(target); err != nil || u.Scheme != "" || strings.HasPrefix(target, "//") {
		return ""
	}

	file, frag, _ := strings.Cut(target, "#")
	dest := from

	if file != "" {
		file, _, _ = strings.Cut(file, "?")
		if strings.HasPrefix(file, "/") {
			return "" // site-absolute path, resolved by the site
		}

		dest = path.Join(path.Dir(from), file)
	}

	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(dest)))
	if err != nil {
		return target + " does not exist"
	}

	if frag == "" || info.IsDir() || !strings.HasSuffix(dest, ".md") {
		return ""
	}

	f, err := load(dest)
	if err != nil {
		return err.Error()
	}

	if frag, err = url.PathUnescape(frag); err == nil && !f.anchors[strings.ToLower(frag)] {
		return fmt.Sprintf("%s: no heading anchor #%s in %s", target, frag, dest)
	}

	return ""
}
