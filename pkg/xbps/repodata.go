// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"archive/tar"
	"bytes"
	"fmt"
	"maps"

	"github.com/klauspost/compress/zstd"
)

// Members of an <arch>-repodata archive, in the order xbps-rindex writes them.
const (
	indexMember = "index.plist"
	metaMember  = "index-meta.plist"
	stageMember = "stage.plist"
)

// SignatureTypeRSA is the signature-type of index-meta.plist: the only one XBPS knows.
const SignatureTypeRSA = "rsa"

// IndexEntry is the index.plist entry of a package: its props.plist without
// pkgname, version and packaged-with, plus the digest and size of the file.
func IndexEntry(props Dict, sha256Hex string, size int64) Dict {
	e := make(Dict, len(props)+2)
	maps.Copy(e, props)
	delete(e, "pkgname")
	delete(e, "version")
	delete(e, "packaged-with")

	e["filename-sha256"] = sha256Hex
	e["filename-size"] = size

	return e
}

// Meta is index-meta.plist: the key that signed the packages of the repository.
func Meta(pub PublicKey) Dict {
	return Dict{
		"public-key":      []byte(pub.PEM),
		"public-key-size": int64(pub.Bits),
		"signature-by":    pub.SignedBy,
		"signature-type":  SignatureTypeRSA,
	}
}

// BuildRepodata renders the <arch>-repodata archive: a zstd tar of index.plist
// (the entries keyed by package name), index-meta.plist and an empty
// stage.plist. An empty dictionary is an empty member, as xbps-rindex writes it.
func BuildRepodata(index map[string]Dict, meta Dict) ([]byte, error) {
	var out bytes.Buffer

	zw, err := zstd.NewWriter(&out, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		return nil, fmt.Errorf("xbps: repodata compressor: %w", err)
	}

	tw := tar.NewWriter(zw)

	idx := make(Dict, len(index))
	for k, v := range index {
		idx[k] = v
	}

	for _, m := range []struct {
		name string
		d    Dict
	}{{indexMember, idx}, {metaMember, meta}, {stageMember, nil}} {
		var body []byte
		if len(m.d) > 0 {
			body = Encode(m.d)
		}

		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(body)), Uname: "root", Gname: "root"}); err != nil {
			return nil, fmt.Errorf("xbps: repodata member %s: %w", m.name, err)
		}

		if _, err := tw.Write(body); err != nil {
			return nil, fmt.Errorf("xbps: repodata member %s: %w", m.name, err)
		}
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("xbps: repodata: %w", err)
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("xbps: repodata: %w", err)
	}

	return out.Bytes(), nil
}
