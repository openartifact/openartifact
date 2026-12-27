// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"slices"
	"testing"
)

func TestParseMetadataEncodings(t *testing.T) {
	doc := func(encoding, name string) string {
		return `<?xml version="1.0" encoding="` + encoding + `"?><metadata><plugins><plugin><name>` + name +
			"</name><prefix>p</prefix><artifactId>p-plugin</artifactId></plugin></plugins></metadata>"
	}

	for _, tt := range []struct{ name, doc, want string }{
		{"UTF-8", doc("UTF-8", "Caf\u00e9"), "Caf\u00e9"},
		{"ISO-8859-1", doc("iso-8859-1", "Caf\xe9"), "Caf\u00e9"},
		{"unsupported", doc("UTF-7", "Cafe"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ParseMetadata([]byte(tt.doc))
			if tt.want == "" {
				if err == nil {
					t.Fatal("parsed")
				}

				return
			}

			if err != nil || m.Plugins[0].Name != tt.want {
				t.Errorf("= %+v, %v", m, err)
			}
		})
	}
}

func TestDropVersions(t *testing.T) {
	const (
		head = "<metadata><groupId>g</groupId><artifactId>a</artifactId>"
		list = "<versions><version>1.9</version><version>1.10</version><version>2.0-SNAPSHOT</version></versions>"
	)

	for _, tt := range []struct {
		name, doc       string
		held            []string
		changed         bool
		latest, release string
		versions        []string
	}{
		{
			name: "nothing held", doc: head + "<versioning><latest>1.9</latest><release>1.9</release>" + list + "</versioning></metadata>",
			latest: "1.9", release: "1.9", versions: []string{"1.9", "1.10", "2.0-SNAPSHOT"},
		},
		{
			name: "pointers move in Maven order, release skips snapshots",
			doc:  head + "<versioning><latest>3.0</latest><release>3.0</release>" + list + "</versioning></metadata>",
			held: []string{"3.0"}, changed: true, latest: "2.0-SNAPSHOT", release: "1.10", versions: []string{"1.9", "1.10", "2.0-SNAPSHOT"},
		},
		{
			name: "pointers to a version left stay",
			doc:  head + "<versioning><latest>1.9</latest><release>1.9</release>" + list + "</versioning></metadata>",
			held: []string{"1.10"}, changed: true, latest: "1.9", release: "1.9", versions: []string{"1.9", "2.0-SNAPSHOT"},
		},
		{
			name: "no pointers are invented", doc: head + "<versioning>" + list + "</versioning></metadata>",
			held: []string{"1.10"}, changed: true, versions: []string{"1.9", "2.0-SNAPSHOT"},
		},
		{
			name: "whitespace, old encoding and a top-level version",
			doc: `<?xml version="1.0" encoding="ISO-8859-1"?>` + head +
				"<version>1.0</version><versioning><versions><version> 1.0 </version><version>1.1</version></versions></versioning></metadata>",
			held: []string{"1.0"}, changed: true, versions: []string{"1.1"},
		},
		{
			name: "pointers without a list", doc: head + "<versioning><latest>1.0</latest><release>1.0</release></versioning></metadata>",
			held: []string{"1.0"}, changed: true,
		},
		{
			name: "everything held", doc: head + "<versioning><latest>1.10</latest>" + list + "</versioning></metadata>",
			held: []string{"1.9", "1.10", "2.0-SNAPSHOT"}, changed: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := mustParse(t, tt.doc)

			if got := m.DropVersions(func(v string) bool { return slices.Contains(tt.held, v) }); got != tt.changed {
				t.Errorf("changed = %v, want %v", got, tt.changed)
			}

			v := m.Versioning
			if v.Latest != tt.latest || v.Release != tt.release || !slices.Equal(v.Versions, tt.versions) {
				t.Errorf("latest %q release %q versions %v", v.Latest, v.Release, v.Versions)
			}

			if m.Version != "" {
				t.Errorf("top-level version = %q", m.Version)
			}
		})
	}
}
