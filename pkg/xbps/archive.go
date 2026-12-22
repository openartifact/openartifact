// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/M0Rf30/pkgformat/xzlimit"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
)

// Limits on what reading an untrusted archive may cost.
const (
	// MaxPropsBytes bounds props.plist, repodata's index excepted.
	MaxPropsBytes = 4 << 20
	// maxScanBytes bounds the decompressed bytes read to find props.plist; xbps-create
	// writes it first, so this only matters for a hostile archive.
	maxScanBytes = 16 << 20
	// maxScanEntries bounds the entries looked at to find props.plist.
	maxScanEntries = 64
	// MaxIndexBytes bounds the decompressed index of a repository.
	MaxIndexBytes = 1 << 30
	zstdMaxWindow = 128 << 20
)

// Errors reading an archive.
var (
	ErrNotArchive = errors.New("xbps: not an xbps archive")
	ErrNoProps    = errors.New("xbps: package has no props.plist")
	ErrBadProps   = errors.New("xbps: invalid package properties")
)

// openCompressed detects the compression from the first bytes (zstd, xz, gzip,
// bzip2 or lz4: what xbps-create offers, besides none) and returns the
// decompressed stream and the function that releases the decoder. An archive
// without compression is returned as is.
func openCompressed(r io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReaderSize(r, 64<<10)

	head, err := br.Peek(6)
	if err != nil && len(head) < 4 {
		return nil, nil, ErrNotArchive
	}

	switch {
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(zstdMaxWindow), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrNotArchive, err)
		}

		return zr, zr.Close, nil
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		xr, err := xzlimit.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrNotArchive, err)
		}

		return xr, func() {}, nil
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		gr, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrNotArchive, err)
		}

		return gr, func() { _ = gr.Close() }, nil
	case bytes.HasPrefix(head, []byte("BZh")):
		return bzip2.NewReader(br), func() {}, nil
	case bytes.HasPrefix(head, []byte{0x04, 0x22, 0x4d, 0x18}):
		return lz4.NewReader(br), func() {}, nil
	}

	return br, func() {}, nil
}

// entryName normalises a tar member name: "./props.plist" and "props.plist" are one.
func entryName(name string) string { return strings.TrimPrefix(name, "./") }

// ReadProps returns the props.plist of a .xbps package read from r.
func ReadProps(r io.Reader) (Dict, error) {
	dr, closeFn, err := openCompressed(r)
	if err != nil {
		return nil, err
	}
	defer closeFn()

	tr := tar.NewReader(io.LimitReader(dr, maxScanBytes))

	for range maxScanEntries {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotArchive, err)
		}

		if entryName(hdr.Name) != "props.plist" {
			continue
		}

		if hdr.Size > MaxPropsBytes {
			return nil, fmt.Errorf("%w: props.plist is %d bytes", ErrBadProps, hdr.Size)
		}

		props, err := Decode(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBadProps, err)
		}

		return props, nil
	}

	return nil, ErrNoProps
}

// Str returns the string value of key, "" when it is absent or not a string.
func (d Dict) Str(key string) string {
	s, _ := d[key].(string)
	return s
}

// Int returns the integer value of key, 0 when it is absent or not an integer.
func (d Dict) Int(key string) int64 {
	n, _ := d[key].(int64)
	return n
}

// Package is the identity of a package read from its props.plist.
type Package struct {
	Name, Version, Pkgver, Arch string
	Props                       Dict
}

// ParseProps validates the props.plist of a package and returns its identity:
// pkgname, pkgver ("name-version_revision"), version ("version_revision") and
// architecture must be present and agree.
func ParseProps(props Dict) (*Package, error) {
	pkgver, arch := props.Str("pkgver"), props.Str("architecture")

	name, version, ok := SplitPkgver(pkgver)
	if !ok || !validPkgverChars(pkgver) {
		return nil, fmt.Errorf("%w: pkgver %q", ErrBadProps, pkgver)
	}

	if !ValidArch(arch) {
		return nil, fmt.Errorf("%w: architecture %q", ErrBadProps, arch)
	}

	if n := props.Str("pkgname"); n != "" && n != name {
		return nil, fmt.Errorf("%w: pkgname %q does not match pkgver %q", ErrBadProps, n, pkgver)
	}

	if v := props.Str("version"); v != "" && v != version {
		return nil, fmt.Errorf("%w: version %q does not match pkgver %q", ErrBadProps, v, pkgver)
	}

	return &Package{Name: name, Version: version, Pkgver: pkgver, Arch: arch, Props: props}, nil
}
