// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package base

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ReaderAtLimited returns r as an io.ReaderAt and its size without copying
// when r already is one (*io.SectionReader, *bytes.Reader: it must be unread,
// as their size ignores the read position); any other reader is read to its end
// into memory, failing with ErrContentTooLarge past limit bytes. Zip parsers need
// random access, so they use this instead of always buffering.
func ReaderAtLimited(r io.Reader, limit int64) (io.ReaderAt, int64, error) {
	if sized, ok := r.(interface {
		io.ReaderAt
		Size() int64
	}); ok {
		if sized.Size() > limit {
			return nil, 0, fmt.Errorf("%w: limit is %d bytes", ErrContentTooLarge, limit)
		}

		return sized, sized.Size(), nil
	}

	data, err := ReadAllLimited(r, limit)
	if err != nil {
		return nil, 0, err
	}

	return bytes.NewReader(data), int64(len(data)), nil
}

// RandomAccess adapts a seeker (a storage.BlobSeeker) to the io.ReaderAt a zip
// parser needs, so an entry is read from a stored archive with ranged reads
// instead of loading the archive. Reads past budget bytes in total fail with
// ErrContentTooLarge, which bounds what an archive's directory can make the
// parser hold.
func RandomAccess(r io.ReadSeeker, budget int64) io.ReaderAt {
	return &seekerAt{r: r, left: budget}
}

type seekerAt struct {
	mu   sync.Mutex
	r    io.ReadSeeker
	left int64
}

// ReadAt implements io.ReaderAt.
func (s *seekerAt) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if int64(len(p)) > s.left {
		return 0, fmt.Errorf("%w: archive needs too many bytes read", ErrContentTooLarge)
	}

	if _, err := s.r.Seek(off, io.SeekStart); err != nil {
		return 0, fmt.Errorf("seek: %w", err)
	}

	n, err := io.ReadFull(s.r, p)
	s.left -= int64(n)

	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}

	return n, err //nolint:wrapcheck // io.ReaderAt returns io.EOF unwrapped
}
