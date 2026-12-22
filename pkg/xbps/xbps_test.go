// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"strings"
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

func TestPlistRejectsHostileInput(t *testing.T) {
	deep := strings.Repeat("<array>", 40) + strings.Repeat("</array>", 40)

	for name, doc := range map[string]string{
		"array root":  `<plist version="1.0"><array/></plist>`,
		"truncated":   `<plist version="1.0"><dict><key>a</key>`,
		"deep":        `<plist version="1.0"><dict><key>a</key>` + deep + `</dict></plist>`,
		"bad integer": `<plist version="1.0"><dict><key>a</key><integer>x</integer></dict></plist>`,
		"real":        `<plist version="1.0"><dict><key>a</key><real>1.5</real></dict></plist>`,
		"value first": `<plist version="1.0"><dict><string>a</string></dict></plist>`,
	} {
		if _, err := xbps.Decode(strings.NewReader(doc)); !errors.Is(err, xbps.ErrPlist) {
			t.Errorf("%s: err = %v, want ErrPlist", name, err)
		}
	}
}

func TestSplitPkgver(t *testing.T) {
	for pkgver, want := range map[string][2]string{
		"clang-21_3":             {"clang", "21_3"},
		"perl-Digest-1.17_01_1":  {"perl-Digest", "1.17_01_1"},
		"libstdc++-15.2.0_1":     {"libstdc++", "15.2.0_1"},
		"python3-devel-3.12.3_2": {"python3-devel", "3.12.3_2"},
		"base-system-0.114_1":    {"base-system", "0.114_1"},
		"foo-bar":                {},
		"foo-1.0":                {},
		"-1.0_1":                 {},
		"foo-1.0_x":              {},
		"nodash":                 {},
	} {
		name, version, ok := xbps.SplitPkgver(pkgver)
		if ok != (want[0] != "") || name != want[0] || version != want[1] {
			t.Errorf("SplitPkgver(%q) = %q %q %v, want %v", pkgver, name, version, ok, want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0_1", "1.0_1", 0},
		{"1.0_2", "1.0_1", 1},
		{"1.10_1", "1.9_1", 1},
		{"1.0_1", "1.0.1_1", -1},
		{"1.0rc1_1", "1.0_1", -1},
		{"1.0beta1_1", "1.0alpha1_1", 1},
		{"1.0a_1", "1.0_1", 1},
		{"2.0_1", "10.0_1", -1},
		{"1.0pl1_1", "1.0_1", 1},
	} {
		if got := xbps.CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}

		if got := xbps.CompareVersions(c.b, c.a); got != -c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

func TestClassifyFile(t *testing.T) {
	for file, want := range map[string]xbps.FileKind{
		"x86_64-repodata":             xbps.FileRepodata,
		"x86_64-musl-repodata":        xbps.FileRepodata,
		"clang-21_3.x86_64.xbps":      xbps.FilePackage,
		"clang-21_3.x86_64.xbps.sig2": xbps.FilePackageSig,
		"foo-1.2.3_1.noarch.xbps":     xbps.FilePackage,
		"clang-21_3.x86_64.xbps.sig":  xbps.FileInvalid,
		"../x86_64-repodata":          xbps.FileInvalid,
		"clang.x86_64.xbps":           xbps.FileInvalid,
		"clang-21_3.X86.xbps":         xbps.FileInvalid,
		"a b-1_1.x86_64.xbps":         xbps.FileInvalid,
		"-repodata":                   xbps.FileInvalid,
	} {
		if got, _ := xbps.ClassifyFile(file); got != want {
			t.Errorf("ClassifyFile(%q) = %d, want %d", file, got, want)
		}
	}

	pkgver, arch, ok := xbps.ParsePackageFileName("foo-1.2.3_1.aarch64.xbps")
	if !ok || pkgver != "foo-1.2.3_1" || arch != "aarch64" {
		t.Fatalf("ParsePackageFileName = %q %q %v", pkgver, arch, ok)
	}
}

func TestReadProps(t *testing.T) {
	raw := xbpstest.Package(t, "hello", "1.2_3", "x86_64", xbps.Dict{"installed_size": int64(1234)})

	props, err := xbps.ReadProps(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	pkg, err := xbps.ParseProps(props)
	if err != nil {
		t.Fatal(err)
	}

	if pkg.Name != "hello" || pkg.Version != "1.2_3" || pkg.Pkgver != "hello-1.2_3" || pkg.Arch != "x86_64" {
		t.Fatalf("package = %+v", pkg)
	}

	if props.Int("installed_size") != 1234 {
		t.Fatalf("installed_size = %v", props["installed_size"])
	}
}

func TestReadPropsRejects(t *testing.T) {
	if _, err := xbps.ReadProps(strings.NewReader("not an archive at all")); err == nil {
		t.Fatal("garbage accepted")
	}

	if _, err := xbps.ReadProps(strings.NewReader("")); !errors.Is(err, xbps.ErrNotArchive) {
		t.Fatalf("empty: %v", err)
	}

	for name, props := range map[string]xbps.Dict{
		"no pkgver":        {"architecture": "x86_64"},
		"bad arch":         {"pkgver": "a-1_1", "architecture": "X86 64"},
		"name mismatch":    {"pkgver": "a-1_1", "pkgname": "b", "architecture": "noarch"},
		"version mismatch": {"pkgver": "a-1_1", "version": "2_1", "architecture": "noarch"},
	} {
		if _, err := xbps.ParseProps(props); !errors.Is(err, xbps.ErrBadProps) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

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

	pk, err := xbpstest.ParsePublicKey(meta["public-key"].([]byte))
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
