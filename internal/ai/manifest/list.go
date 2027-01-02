// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/M0Rf30/pkgformat/deb"
	"github.com/M0Rf30/pkgformat/rpm"
)

const (
	// MaxListedFiles bounds the files List returns.
	MaxListedFiles = 20_000
	// maxListBytes bounds what is decompressed in all to find the files of a package.
	maxListBytes = 2 << 30
	// sniffBytes reaches the magic of a tar, at offset 257.
	sniffBytes = 262

	// The type bits of a Unix file mode, and those of a directory.
	rpmTypeMask, rpmDirectory = 0o170000, 0o040000
)

// File is one file inside a package.
type File struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	// Link is the target of a symbolic or hard link, else empty.
	Link string `json:"link"`
}

// Listing is the files inside a package.
type Listing struct {
	Files []File `json:"files"`
	// Truncated says that the package holds more than was listed.
	Truncated bool `json:"truncated"`
}

// errListFull stops a walk at MaxListedFiles.
var errListFull = errors.New("manifest: enough files listed")

// lister fills a Listing. left is how much it may still decompress, over all
// the archives nested in the package.
type lister struct {
	Listing

	left int64
	// visit, when set, sees every file with its content.
	visit func(name string, r io.Reader) error
}

// bounded counts what is read of r against the limit of the lister.
type bounded struct {
	l *lister
	r io.Reader
}

func (b bounded) Read(p []byte) (int, error) {
	if b.l.left <= 0 {
		return 0, ErrTooLarge
	}

	n, err := b.r.Read(p[:min(int64(len(p)), b.l.left)])
	b.l.left -= int64(n)

	return n, err //nolint:wrapcheck // a reader passes io.EOF on as it is
}

func (l *lister) add(name string, size int64, link string) error {
	if len(l.Files) >= MaxListedFiles {
		l.Truncated = true
		return errListFull
	}

	l.Files = append(l.Files, File{
		Path: strings.ToValidUTF8(strings.TrimPrefix(name, "./"), "\uFFFD"), Size: size, Link: strings.ToValidUTF8(link, "\uFFFD"),
	})

	return nil
}

// List returns the files inside a package. The container is told from the
// content, never from the format or the file name; ErrUnsupported when it is
// none that is known, such as a single binary or a text file. A package that
// decompresses to more than the limit is listed as far as it was read.
func List(ctx context.Context, src Source) (*Listing, error) {
	out := &lister{Files: []File{}, left: maxListBytes}
	if err := out.list(ctx, src); err != nil {
		return nil, err
	}

	return &out.Listing, nil
}

func (l *lister) list(ctx context.Context, src Source) error {
	rc, err := src.Open()
	if err != nil {
		return fmt.Errorf("open artifact: %w", err)
	}
	defer func() { _ = rc.Close() }()

	br := bufio.NewReader(ctxReader{ctx: ctx, r: rc})

	head, err := br.Peek(sniffBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read artifact: %w", err)
	}

	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		err = l.zip(ctx, src)
	case l.visit != nil && isDistroPackage(head):
		return errDistroPackage
	case bytes.HasPrefix(head, debMagic):
		err = l.deb(ctx, src)
	case bytes.HasPrefix(head, rpmMagic):
		err = l.rpm(br)
	default:
		err = l.stream(br)
	}

	if errors.Is(err, errListFull) {
		err = nil
	}

	if errors.Is(err, ErrTooLarge) && len(l.Files) > 0 {
		l.Truncated, err = true, nil
	}

	return err
}

var (
	debMagic = []byte("!<arch>\ndebian-binary") //nolint:gochecknoglobals // constant
	rpmMagic = []byte{0xed, 0xab, 0xee, 0xdb}   //nolint:gochecknoglobals // constant
)

func isDistroPackage(head []byte) bool {
	return bytes.HasPrefix(head, debMagic) || bytes.HasPrefix(head, rpmMagic)
}

// sniffCompression tells the compression of a stream from its first bytes.
func sniffCompression(head []byte) compression {
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return compGzip
	case bytes.HasPrefix(head, []byte("BZh")):
		return compBzip2
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return compZstd
	case bytes.HasPrefix(head, []byte("\xfd7zXZ\x00")):
		return compXz
	default:
		return compNone
	}
}

// stream lists a tar, compressed or not.
func (l *lister) stream(r io.Reader) error {
	br := bufio.NewReader(r)
	head, _ := br.Peek(sniffBytes) // a short stream fails as a tar below

	plain, done, err := decompress(br, sniffCompression(head))
	if err != nil {
		return err
	}
	defer done()

	body := bufio.NewReader(bounded{l: l, r: plain})

	head, err = body.Peek(sniffBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("decompress: %w", err)
	}

	// A tar without files is zeros only.
	if len(head) < sniffBytes || (string(head[257:]) != "ustar" && !bytes.Equal(head, make([]byte, sniffBytes))) {
		return ErrUnsupported
	}

	return l.tar(tar.NewReader(body))
}

func (l *lister) tar(tr *tar.Reader) error {
	gem := false

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}

		// A gem holds its files in a compressed tar, after its metadata.
		gem = gem || hdr.Name == "metadata.gz"
		if gem && hdr.Name == "data.tar.gz" {
			if err := l.stream(tr); err != nil {
				return err
			}

			continue
		}

		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeSymlink, tar.TypeLink:
			if err := l.add(hdr.Name, hdr.Size, hdr.Linkname); err != nil {
				return err
			}

			if l.visit != nil && hdr.Typeflag == tar.TypeReg {
				if err := l.visit(hdr.Name, tr); err != nil {
					return err
				}
			}
		}
	}
}

func (l *lister) zip(ctx context.Context, src Source) error {
	ra, err := openAt(ctx, src.Open)
	if err != nil {
		return err
	}
	defer ra.release()

	zr, err := zip.NewReader(ra, ra.size)
	if err != nil {
		return fmt.Errorf("read zip: %w", err)
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}

		// A .conda is a zip of two compressed tars.
		if root, ok := rootFile(f.Name); ok && strings.HasSuffix(root, ".tar.zst") {
			if err := l.member(ctx, f); err != nil {
				return err
			}

			continue
		}

		if err := l.add(f.Name, int64(min(f.UncompressedSize64, 1<<62)), ""); err != nil {
			return err
		}

		if l.visit != nil {
			if err := l.visitZip(ctx, f); err != nil {
				return err
			}
		}
	}

	return nil
}

func (l *lister) member(ctx context.Context, f *zip.File) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open zip member: %w", err)
	}
	defer func() { _ = rc.Close() }()

	return l.stream(ctxReader{ctx: ctx, r: rc})
}

func (l *lister) visitZip(ctx context.Context, f *zip.File) error {
	if !wantsBundled(f.Name) {
		return nil
	}

	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open zip member: %w", err)
	}
	defer func() { _ = rc.Close() }()

	return l.visit(f.Name, bounded{l: l, r: ctxReader{ctx: ctx, r: rc}})
}

func (l *lister) deb(ctx context.Context, src Source) error {
	ra, err := openAt(ctx, src.Open)
	if err != nil {
		return err
	}
	defer ra.release()

	pkg, err := deb.ParseDebFileAt(ra, ra.size)
	if err != nil {
		return fmt.Errorf("parse deb: %w", err)
	}

	data, err := pkg.OpenData()
	if err != nil {
		return fmt.Errorf("open deb data: %w", err)
	}
	defer func() { _ = data.Close() }()

	return l.tar(tar.NewReader(bounded{l: l, r: ctxReader{ctx: ctx, r: data}}))
}

// rpm reads the file list of the header; the payload is not decompressed.
func (l *lister) rpm(r io.Reader) error {
	pkg, err := rpm.ReadPackage(r)
	if err != nil {
		return fmt.Errorf("parse rpm: %w", err)
	}

	for _, f := range pkg.Files {
		if f.Mode&rpmTypeMask == rpmDirectory {
			continue
		}

		if err := l.add(f.Path, f.Size, f.LinkTo); err != nil {
			return err
		}
	}

	return nil
}
