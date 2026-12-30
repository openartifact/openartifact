// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rubygems

import (
	"strings"
	"testing"
)

func TestParseYAMLGemspecAliases(t *testing.T) {
	t.Parallel()

	const spec = "--- !ruby/object:Gem::Specification\nname: demo\nversion: !ruby/object:Gem::Version\n  version: 1.0.0\n"

	// gem build anchors requirement objects that several fields share.
	shared := spec + "required_ruby_version: &1 !ruby/object:Gem::Requirement\n  requirements:\n" +
		"  - - \">=\"\n    - !ruby/object:Gem::Version\n      version: '0'\ndependencies:\n" +
		"- !ruby/object:Gem::Dependency\n  name: rake\n  requirement: *1\n  type: :runtime\n"
	if m := parseYAMLGemspec([]byte(shared)); m == nil || m["name"] != "demo" {
		t.Fatalf("shared anchor: %v", m)
	}

	repeated := spec + "summary: &s " + strings.Repeat("x", 200<<10) + "\nauthors: [" + strings.Repeat("*s,", 10000) + "]\n"
	if m := parseYAMLGemspec([]byte(repeated)); m != nil {
		t.Fatalf("repeated alias was expanded into %d authors", len(yamlStringList(m["authors"])))
	}
}
