// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package xbpstest builds .xbps packages for tests.
package xbpstest

import (
	"archive/tar"
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/openartifact/openartifact/pkg/xbps"
)

// TB is the part of testing.TB the builders use.
type TB interface {
	Helper()
	Fatal(args ...any)
}

// Package builds "<name>-<version>.<arch>.xbps": a zstd tar with ./props.plist,
// ./files.plist and one payload file, as xbps-create writes it. version is
// "version_revision"; extra overrides or extends the props.
func Package(t TB, name, version, arch string, extra xbps.Dict) []byte {
	t.Helper()

	props := xbps.Dict{
		"pkgname":      name,
		"version":      version,
		"pkgver":       name + "-" + version,
		"architecture": arch,
		"short_desc":   "test package " + name,
		"license":      "MIT",
		"homepage":     "https://example.com/" + name,
		"run_depends":  xbps.Array{"glibc>=2.30_1"},
	}
	maps.Copy(props, extra)

	var buf bytes.Buffer

	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}

	tw := tar.NewWriter(zw)

	for _, m := range []struct {
		name string
		body []byte
	}{
		{"./props.plist", xbps.Encode(props)},
		{"./files.plist", xbps.Encode(xbps.Dict{"files": xbps.Array{xbps.Dict{"file": "./usr/bin/" + name}}})},
		{"./usr/bin/" + name, []byte("#!/bin/sh\necho " + name + "\n")},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body))}); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write(m.body); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// ReadRepodata streams a zstd <arch>-repodata: fn is called with each entry of
// index.plist and the index-meta.plist is returned.
func ReadRepodata(r io.Reader, fn func(name string, entry xbps.Dict) error) (xbps.Dict, error) {
	zr, err := zstd.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("repodata: %w", err)
	}
	defer zr.Close()

	var meta xbps.Dict

	for tr := tar.NewReader(zr); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return meta, nil
		}

		if err != nil {
			return nil, fmt.Errorf("repodata: %w", err)
		}

		if hdr.Size == 0 {
			continue // BuildRepodata writes an empty dictionary as an empty member
		}

		switch strings.TrimPrefix(hdr.Name, "./") {
		case "index.plist":
			err = xbps.DecodeEach(tr, func(name string, v any) error {
				entry, _ := v.(xbps.Dict)
				return fn(name, entry)
			})
		case "index-meta.plist":
			meta, err = xbps.Decode(tr)
		}

		if err != nil {
			return nil, err
		}
	}
}

// ParsePublicKey decodes the PEM public key of an index-meta.plist.
func ParsePublicKey(pemData []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(pemData)
	if block == nil {
		return nil, fmt.Errorf("%w: not PEM", xbps.ErrBadKey)
	}

	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", xbps.ErrBadKey, err)
	}

	rk, ok := k.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("%w: not an RSA key", xbps.ErrBadKey)
	}

	return rk, nil
}

// VerifyDigest checks a .sig2 signature of a package whose SHA-256 is digest.
func VerifyDigest(k *rsa.PublicKey, sha256Digest, sig []byte) error {
	return rsa.VerifyPKCS1v15(k, crypto.SHA256, sha256Digest, sig)
}
