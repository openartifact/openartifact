// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"errors"
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

// voidKey is the public key of the official Void repositories (index-meta.plist
// of repo-default.voidlinux.org); its fingerprint is the one the Void docs list.
const voidKey = `-----BEGIN PUBLIC KEY-----
MIICIjANBgkqhkiG9w0BAQEFAAOCAg8AMIICCgKCAgEAvrSzBZMvgvOCI3AXbOja
2rKRkJSTM3c/EjTIgCgDXgum93BPCtY8McFVoCU4OiXHGfTmq39BVNpLvLHL9Kk1
p278SBhXVOtbB2EVmDKnvfIDETldLGze7rZNRJdtuN2mZ/TVrUB9S0yQc+Iuf4hv
3+D97VIdTJHA7ASr0428ppEGJGwSShY2XJm9D5I0EuGRWc14MEG7dIKJiYiM0nE4
tYo2/vH4IFTHdnVA3gYiZyDnbuCAR/8ESfUTU13SNCOdbudf3D5Bcy+UiMDJI3Ye
4MFKBrT9ZhZ+GsXBZY482lqiZi6CL5ptc9IQFf8/eKZa8jatkiVFVgrKeNRjOTxN
fWSu2nkxGNX+bhXYthiGWmJEY8cCAPyFN+Lv5RetK256gdcb2skmEqefv2zPC+wV
WBbdH5bD4bZjn0N6Zl81rv5RzDvnvf+vD14aFUbZ8QFqu75PbL4w6mYM4ldM/g0R
6NXE8Az9Bwx2tDfYeKuutw1EpPm2YvFyTUb1coyAuTGRyAap1UTHvg9lhPIJmhFQ
J5kCg1qD7A31Wl0Rlne6hgGo0ZZNJ5cJM/v/zSTKJcuFgwo7H0hOGil6Dfo89B4j
G96ACyPS+DVKPFXRYwj/AkbHpaQ2f1FMAoSpBquDqHh3ukk71KX6j19t0iF8DQLr
vtFSSdIjDA02lweV9NaQpWsCAwEAAQ==
-----END PUBLIC KEY-----
`

func TestVoidFingerprint(t *testing.T) {
	k, err := xbpstest.ParsePublicKey([]byte(voidKey))
	if err != nil {
		t.Fatal(err)
	}

	if got, want := xbps.Fingerprint(k), "60:ae:0c:d6:f0:95:17:80:bc:93:46:7a:89:af:a3:2d"; got != want {
		t.Fatalf("fingerprint = %s, want %s", got, want)
	}
}

func TestPrivateKeyRoundTrip(t *testing.T) {
	key, err := xbps.GenerateKey(2048)
	if err != nil {
		t.Fatal(err)
	}

	pemData, err := xbps.MarshalPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	back, err := xbps.ParsePrivateKey(pemData)
	if err != nil || !back.Equal(key) {
		t.Fatalf("round trip: %v", err)
	}

	if _, err := xbps.ParsePrivateKey([]byte("nope")); !errors.Is(err, xbps.ErrBadKey) {
		t.Fatalf("garbage: %v", err)
	}
}
