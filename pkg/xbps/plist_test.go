// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
)

func TestPlistRoundTrip(t *testing.T) {
	in := xbps.Dict{
		"s":     "a <b> & \"c\"",
		"n":     int64(-42),
		"t":     true,
		"f":     false,
		"data":  []byte("hello"),
		"arr":   xbps.Array{"x", int64(1), xbps.Dict{"k": "v"}},
		"empty": xbps.Dict{},
		"none":  xbps.Array{},
	}

	out, err := xbps.Decode(bytes.NewReader(xbps.Encode(in)))
	if err != nil {
		t.Fatal(err)
	}

	if got, want := string(xbps.Encode(out)), string(xbps.Encode(in)); got != want {
		t.Fatalf("round trip changed the document:\n%s\nwant\n%s", got, want)
	}

	if out.Str("s") != in.Str("s") || out.Int("n") != -42 {
		t.Fatalf("values changed: %#v", out)
	}
}

func TestPlistLayoutMatchesProplib(t *testing.T) {
	got := string(xbps.Encode(xbps.Dict{"b": "2", "a": xbps.Array{"1"}}))
	want := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple Computer//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\">\n<dict>\n\t<key>a</key>\n\t<array>\n\t\t<string>1</string>\n\t</array>\n\t<key>b</key>\n\t<string>2</string>\n</dict>\n</plist>\n"

	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// proplib's parser refuses a document with a numeric character reference.
func TestPlistEscapesLikeProplib(t *testing.T) {
	const desc = "GNU's \"file\" <utils> & more\n\tline two"

	out := xbps.Encode(xbps.Dict{"it's": desc})

	want := "\t<key>it's</key>\n\t<string>GNU's \"file\" &lt;utils&gt; &amp; more\n\tline two</string>\n"
	if !strings.Contains(string(out), want) {
		t.Errorf("got\n%s\nwant it to contain\n%s", out, want)
	}

	back, err := xbps.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}

	if got := back.Str("it's"); got != desc {
		t.Errorf("read back %q, want %q", got, desc)
	}
}

func TestPlistRejectsHostileInput(t *testing.T) {
	deep := strings.Repeat("<array>", 40) + strings.Repeat("</array>", 40)

	for name, doc := range map[string]string{
		"no plist":         `<dict/>`,
		"nested plist":     `<plist version="1.0"><plist version="1.0"><dict/></plist></plist>`,
		"plist not closed": `<plist version="1.0"><dict><key>a</key><true/></dict>`,
		"second root":      `<plist version="1.0"><dict/><dict/></plist>`,
		"second document":  `<plist version="1.0"><dict/></plist><plist version="1.0"><dict/></plist>`,
		"broken suffix":    `<plist version="1.0"><dict/></plist><broken`,
		"text suffix":      `<plist version="1.0"><dict/></plist>junk`,
		"array root":       `<plist version="1.0"><array/></plist>`,
		"truncated":        `<plist version="1.0"><dict><key>a</key>`,
		"deep":             `<plist version="1.0"><dict><key>a</key>` + deep + `</dict></plist>`,
		"bad integer":      `<plist version="1.0"><dict><key>a</key><integer>x</integer></dict></plist>`,
		"real":             `<plist version="1.0"><dict><key>a</key><real>1.5</real></dict></plist>`,
		"value first":      `<plist version="1.0"><dict><string>a</string></dict></plist>`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := xbps.Decode(strings.NewReader(doc)); !errors.Is(err, xbps.ErrPlist) {
				t.Errorf("err = %v, want ErrPlist", err)
			}
		})
	}
}
