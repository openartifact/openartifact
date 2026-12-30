// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/ai/manifest"
)

const latin1Decl = `<?xml version="1.0" encoding="ISO-8859-1"?>`

func TestReadPOMCharset(t *testing.T) {
	m, err := ReadPOM(strings.NewReader(latin1Decl + `<project><groupId>g</groupId><artifactId>a</artifactId></project>`))
	if err != nil {
		t.Fatal(err)
	}

	if m.GroupID != "g" || m.ArtifactID != "a" {
		t.Errorf("model = %+v", m)
	}
}

func TestParseJVMCharset(t *testing.T) {
	tests := []struct {
		name, body string
	}{
		{"pom.xml", latin1Decl + `<project><dependencies><dependency><groupId>g</groupId><artifactId>dep</artifactId>` +
			`<version>1.0</version></dependency></dependencies></project>`},
		{"ivy.xml", latin1Decl + `<ivy-module version="2.0"><info organisation="o" module="m"/>` +
			`<dependencies><dependency org="g" name="dep" rev="1.0"/></dependencies></ivy-module>`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := parseJVM(tt.name, []manifest.Part{{Body: tt.body}})
			if err != nil {
				t.Fatal(err)
			}

			if len(res.Deps) != 1 {
				t.Errorf("deps = %+v, want 1", res.Deps)
			}
		})
	}
}
