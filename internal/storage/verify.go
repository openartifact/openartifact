// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// spoolBufSize is the copy buffer of spoolVerified. Large enough to keep the
// write syscalls few on multi-megabyte blobs.
const spoolBufSize = 256 * 1024

// spoolBufs pools the copy buffers: io.Copy into an *os.File allocates a fresh
// 32 KiB buffer per call, which showed up as io.copyBuffer in allocation
// profiles of upload-heavy servers.
var spoolBufs = sync.Pool{ //nolint:gochecknoglobals // process-wide buffer pool
	New: func() any {
		b := make([]byte, spoolBufSize)

		return &b
	},
}

// ErrDigestMismatch is returned by BlobStore.Put when the streamed bytes do
// not hash to the sha256 the caller claimed in the metadata. Nothing is
// stored when it is returned.
var ErrDigestMismatch = errors.New("blob digest mismatch")

// spoolVerified copies data into a private temp file in dir (os.TempDir when
// empty) while hashing it, and rejects the stream unless it hashes to want. On
// success the returned file is rewound and the caller owns it (Close and
// Remove). Every Put implementation that cannot commit a verified temp object
// atomically spools through here, so the bytes uploaded are exactly the bytes
// that were hashed.
func spoolVerified(data io.Reader, want, dir, pattern string) (*os.File, int64, error) {
	if want == "" {
		return nil, 0, ErrDigestMismatch
	}
	spool, size, _, err := spoolBlob(data, want, dir, pattern)
	return spool, size, err
}

// spoolBlob prepares a file for an atomic filesystem commit. An empty want
// computes the identity; callers with a claimed identity must supply it.
func spoolBlob(data io.Reader, want, dir, pattern string) (*os.File, int64, string, error) {
	spool, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, 0, "", fmt.Errorf("create spool file: %w", err)
	}

	discard := func() {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}

	size, got, err := copyDigest(spool, data)
	if err != nil {
		discard()
		return nil, 0, "", err
	}

	if want != "" && got != want {
		discard()
		return nil, 0, "", fmt.Errorf("%w: claimed %s, computed %s", ErrDigestMismatch, want, got)
	}

	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		discard()

		return nil, 0, "", fmt.Errorf("rewind spool: %w", err)
	}

	return spool, size, got, nil
}

// copyDigest is the shared hashing pass for a spool or an in-place verification.
func copyDigest(dst io.Writer, data io.Reader) (int64, string, error) {
	hasher := sha256.New()
	buf := spoolBufs.Get().(*[]byte) //nolint:forcetypeassert // the pool only holds *[]byte
	defer spoolBufs.Put(buf)
	size, err := io.CopyBuffer(struct{ io.Writer }{dst}, io.TeeReader(data, hasher), *buf)
	if err != nil {
		return 0, "", fmt.Errorf("read blob data: %w", err)
	}
	return size, hex.EncodeToString(hasher.Sum(nil)), nil
}

// openVerified returns a seekable file holding data, whose bytes hash to want,
// and the function that releases it. When data is the unread content of a file
// that was hashed on its way in (VerifiedFile) and the digest is want, that
// file is opened read-only and nothing is copied or hashed again; otherwise
// data is spooled and verified by spoolVerified. release is never nil after a
// successful call.
func openVerified(data io.Reader, want, dir, pattern string) (*os.File, int64, func(), error) {
	if path, sha, size, ok := verifiedFileOf(data); ok && sha == want {
		if f, err := os.Open(path); err == nil {
			return f, size, func() { _ = f.Close() }, nil
		}
	}

	spool, size, err := spoolVerified(data, want, dir, pattern)
	if err != nil {
		return nil, 0, nil, err
	}

	return spool, size, func() {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}, nil
}

// staleSpoolAge is how old a leftover spool file must be before the startup
// sweep removes it: anything younger may belong to a live Put.
const staleSpoolAge = time.Hour

// spoolPatterns match the spool files of remote backends and the
// upload spools of the handlers (base.Spool).
func spoolPatterns() []string {
	return []string{"s3-put-*.tmp", "azure-put-*.tmp", "oci-put-*.tmp", "oa-spool-*"}
}

// prepareSpoolDir creates the configured spool directory and removes the
// spool files a crashed Put left in it. An empty dir means os.TempDir and is
// neither created nor swept (it is shared with other programs).
func prepareSpoolDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create spool dir: %w", err)
	}

	sweepSpool(dir, staleSpoolAge)

	return dir, nil
}

// sweepSpool removes spool files older than minAge from dir. Best effort.
func sweepSpool(dir string, minAge time.Duration) {
	cutoff := time.Now().Add(-minAge)

	for _, pat := range spoolPatterns() {
		matches, err := filepath.Glob(filepath.Join(dir, pat))
		if err != nil {
			continue
		}

		for _, m := range matches {
			if info, err := os.Stat(m); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
				_ = os.Remove(m)
			}
		}
	}
}
