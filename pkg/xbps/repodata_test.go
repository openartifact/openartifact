// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

func TestRepodataRoundTripAndSignature(t *testing.T) {
	key, err := xbps.GenerateKey(2048)
	if err != nil {
		t.Fatal(err)
	}

	pub, err := xbps.Describe(&key.PublicKey, "test repo")
	if err != nil {
		t.Fatal(err)
	}

	raw := xbpstest.Package(t, "hello", "1.0_1", "x86_64", xbps.Dict{"shlib-requires": xbps.Array{"libc.so.6"}})
	props, _ := xbps.ReadProps(bytes.NewReader(raw))
	sum := sha256.Sum256(raw)

	entry := xbps.IndexEntry(props, "abc", int64(len(raw)))
	if _, has := entry["pkgname"]; has || entry.Str("filename-sha256") != "abc" || entry.Int("filename-size") != int64(len(raw)) {
		t.Fatalf("entry = %v", entry)
	}

	data, err := xbps.BuildRepodata(map[string]xbps.Dict{"hello": entry}, xbps.Meta(pub))
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]xbps.Dict{}

	meta, err := xbpstest.ReadRepodata(bytes.NewReader(data), func(name string, e xbps.Dict) error {
		got[name] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if got["hello"].Str("pkgver") != "hello-1.0_1" || got["hello"].Str("architecture") != "x86_64" {
		t.Fatalf("index = %v", got)
	}

	if meta.Str("signature-type") != "rsa" || meta.Int("public-key-size") != 2048 || meta.Str("signature-by") != "test repo" {
		t.Fatalf("meta = %v", meta)
	}

	pemData, ok := meta["public-key"].([]byte)
	if !ok {
		t.Fatalf("public-key is %T, want a <data> value", meta["public-key"])
	}

	pk, err := xbpstest.ParsePublicKey(pemData)
	if err != nil {
		t.Fatal(err)
	}

	sig, err := xbps.SignDigest(key, sum[:])
	if err != nil {
		t.Fatal(err)
	}

	if err := xbpstest.VerifyDigest(pk, sum[:], sig); err != nil {
		t.Fatal(err)
	}

	sum[0] ^= 1
	if xbpstest.VerifyDigest(pk, sum[:], sig) == nil {
		t.Fatal("signature verifies another digest")
	}
}

func TestReadRepodataOfAnUnsignedEmptyIndex(t *testing.T) {
	data, err := xbps.BuildRepodata(map[string]xbps.Dict{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	meta, err := xbpstest.ReadRepodata(bytes.NewReader(data), func(name string, _ xbps.Dict) error {
		t.Errorf("entry %q in an empty index", name)
		return nil
	})
	if err != nil || len(meta) != 0 {
		t.Fatalf("meta = %v, err = %v; want none", meta, err)
	}
}

func TestRepodataStopsOnCallbackError(t *testing.T) {
	data, err := xbps.BuildRepodata(map[string]xbps.Dict{"a": {"pkgver": "a-1_1"}, "b": {"pkgver": "b-1_1"}}, xbps.Dict{})
	if err != nil {
		t.Fatal(err)
	}

	stop := errors.New("stop")
	if _, err := xbpstest.ReadRepodata(bytes.NewReader(data), func(string, xbps.Dict) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
}
