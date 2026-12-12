// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package cran

import (
	"html"
	"strings"
)

// MaxListingBytes bounds a directory listing read into memory: CRAN's largest
// Archive/<pkg>/ listings are a few tens of kilobytes.
const MaxListingBytes = 1 << 20

// Listing returns the link targets of an Apache-style directory index, in
// document order: what remotes::install_version reads out of
// src/contrib/Archive/<pkg>/ and what the hosted repository publishes at
// src/contrib/Archive/ as its package names. Absolute, query and parent links
// are not entries and are skipped.
func Listing(page []byte) []string {
	var out []string

	rest := string(page)

	for {
		i := strings.Index(rest, "href=\"")
		if i < 0 {
			return out
		}

		rest = rest[i+len("href=\""):]

		j := strings.IndexByte(rest, '"')
		if j < 0 {
			return out
		}

		target := html.UnescapeString(rest[:j])
		rest = rest[j+1:]

		if target == "" || strings.ContainsAny(target[:1], "/?#") || strings.HasPrefix(target, "..") || strings.Contains(target, "://") {
			continue
		}

		out = append(out, target)
	}
}

// ArchiveVersions returns the versions of pkg whose source files the listing
// of its Archive/<pkg>/ directory names, in document order and once each.
// Entries that are not a source file of pkg are skipped.
func ArchiveVersions(page []byte, pkg string) []string {
	var out []string

	seen := map[string]bool{}

	for _, entry := range Listing(page) {
		name, version, ok := ParseFile(entry, Source.Ext)
		if !ok || name != pkg || seen[version] {
			continue
		}

		seen[version] = true
		out = append(out, version)
	}

	return out
}

// RenderListing renders an Apache-style directory index of dir (shown as its
// title) with one link per entry: the form remotes and other tools parse for
// the versions in the Archive, and that Listing reads back.
func RenderListing(dir string, entries []string) []byte {
	var b strings.Builder

	title := "Index of " + html.EscapeString(dir)

	b.WriteString(
		"<!DOCTYPE HTML PUBLIC \"-//W3C//DTD HTML 3.2 Final//EN\">\n<html>\n <head>\n  <title>" + title +
			"</title>\n </head>\n <body>\n<h1>" + title + "</h1>\n<ul>\n",
	)

	for _, e := range entries {
		esc := html.EscapeString(e)
		b.WriteString("<li><a href=\"" + esc + "\">" + esc + "</a></li>\n")
	}

	b.WriteString("</ul>\n</body></html>\n")

	return []byte(b.String())
}
