// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package npm

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestIsAbbreviatedFieldInstallMetadata(t *testing.T) {
	for _, key := range []string{"os", "cpu", "libc", "hasInstallScript", "funding", "acceptDependencies", "dist", "bin"} {
		if !isAbbreviatedField([]byte(key)) {
			t.Errorf("%q dropped from the abbreviated form", key)
		}
	}

	for _, key := range []string{"readme", "description", "scripts"} {
		if isAbbreviatedField([]byte(key)) {
			t.Errorf("%q kept in the abbreviated form", key)
		}
	}
}

// npm asks for the abbreviated packument and runs the install scripts of a
// package only when it says hasInstallScript; what npm publish sends has just
// the scripts.
func TestAbbreviatedPackumentTellsInstallScripts(t *testing.T) {
	for name, tc := range map[string]struct {
		manifest string
		want     string // raw hasInstallScript, "" when absent
	}{
		"preinstall":                 {`"scripts":{"preinstall":"node pre.js"}`, "true"},
		"install":                    {`"scripts":{"test":"jest","install":"node-gyp rebuild"}`, "true"},
		"postinstall":                {`"scripts": { "postinstall" : "node post.js" }`, "true"},
		"escaped key":                {`"scripts":{"post\u0069nstall":"node post.js"}`, "true"},
		"other scripts only":         {`"scripts":{"test":"jest","prepare":"tsc","uninstall":"x"}`, ""},
		"empty script":               {`"scripts":{"postinstall":"","install":" "}`, ""},
		"script of the wrong type":   {`"scripts":{"postinstall":{"a":1},"install":null}`, ""},
		"scripts of the wrong type":  {`"scripts":"postinstall"`, ""},
		"no scripts":                 {`"license":"MIT"`, ""},
		"stated by the publisher":    {`"hasInstallScript":true`, "true"},
		"publisher contradicts them": {`"hasInstallScript":false,"scripts":{"install":"make"}`, "true"},
	} {
		t.Run(name, func(t *testing.T) {
			v := &models.NPMVersion{Version: "1.0.0", ManifestJSON: []byte(`{"name":"demo","version":"1.0.0",` + tc.manifest + `}`)}

			out, err := BuildAbbreviatedPackument("repo", "demo", []*models.NPMVersion{v}, nil, "http://oa.test")
			if err != nil {
				t.Fatal(err)
			}

			var doc struct {
				Versions map[string]map[string]json.RawMessage `json:"versions"`
			}
			if err := json.Unmarshal(out, &doc); err != nil {
				t.Fatalf("%v in %s", err, out)
			}

			got := doc.Versions["1.0.0"]
			if string(got["hasInstallScript"]) != tc.want {
				t.Errorf("hasInstallScript = %q, want %q in %s", got["hasInstallScript"], tc.want, out)
			}

			if _, ok := got["scripts"]; ok {
				t.Errorf("scripts kept in the abbreviated form: %s", out)
			}
		})
	}
}

// A client that cached the document of an older server revalidates it with the
// old entity-tag. It must get the new one, or a package published before the
// upgrade stays without its install scripts.
func TestAbbreviatedPackumentIsNotRevalidatedAcrossTheFormatChange(t *testing.T) {
	db := newPackumentDB(time.Unix(1700000000, 0), "1.0.0")
	router := newPackumentRouter(t, db, &tarballMockBlobStore{})
	accept := "application/vnd.npm.install-v1+json"

	full := getPackument(router, nil).Header().Get("ETag")
	old := `"abbr-` + full[1:]

	w := getPackument(router, map[string]string{"Accept": accept, "If-None-Match": old})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d for the entity-tag of the previous format, want 200", w.Code)
	}

	again := getPackument(router, map[string]string{"Accept": accept, "If-None-Match": w.Header().Get("ETag")})
	if again.Code != http.StatusNotModified {
		t.Errorf("status = %d for the current entity-tag, want 304", again.Code)
	}
}
