// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
)

func TestJSONRoundTripKeepsTypes(t *testing.T) {
	in := xbps.Dict{
		"data":   []byte("hello"),
		"empty":  []byte{},
		"base64": "aGVsbG8=",
		"n":      int64(1) << 60,
		"flag":   true,
		"nested": xbps.Array{xbps.Dict{"d": []byte{0, 255}}, []byte("x"), "x"},
		"$data":  "a key that looks like the marker",
		"dict":   xbps.Dict{"$data": "aGVsbG8="},
		"$$":     "dollars",
	}

	raw, err := xbps.ToJSON(in)
	if err != nil {
		t.Fatal(err)
	}

	out, err := xbps.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip of %s:\n got %#v\nwant %#v", raw, out, in)
	}
}

func TestFromJSONRejects(t *testing.T) {
	for name, raw := range map[string]string{
		"bad base64":    `{"a":{"$data":"%"}}`,
		"data not text": `{"a":{"$data":1}}`,
		"null":          `{"a":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := xbps.FromJSON([]byte(raw)); !errors.Is(err, xbps.ErrBadProps) {
				t.Errorf("err = %v, want ErrBadProps", err)
			}
		})
	}
}
