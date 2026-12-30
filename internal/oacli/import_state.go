// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
)

const (
	stateFileMode  = 0o600
	maxStateLineSz = 1 << 20
)

// importState remembers which assets were fully imported so an interrupted run
// resumes where it stopped. It is an append-only JSON-lines file; an entry is
// written only after the asset (bytes, checksum verification and properties) is
// complete. With no path it is purely in-memory.
type importState struct {
	// adopted: a file that held records was bound to its servers on opening.
	adopted bool
	mu      sync.Mutex
	done    map[string]string // key -> source sha256
	f       *os.File
}

type stateRecord struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

// stateTarget is the header record of a state file: the servers its records
// were copied between. It has no key, so it is never read as an asset.
type stateTarget struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

var errStateTarget = errors.New("the state file belongs to another import")

// openImportState loads the state file (creating it when missing) for an
// import from source to destination, and refuses one recorded for other
// servers. A file without a header (written by an earlier version, or new) is
// accepted and, unless readOnly, bound to these servers; adopted is set when it
// already held records.
func openImportState(path string, target stateTarget, readOnly bool) (*importState, error) {
	s := &importState{done: map[string]string{}}
	if path == "" {
		return s, nil
	}

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, stateFileMode)
	if err != nil {
		return nil, fmt.Errorf("opening state file: %w", err)
	}

	bound := false

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxStateLineSz)

	for sc.Scan() {
		var r struct {
			stateRecord
			stateTarget
		}
		// A torn last line from a crash is simply not a record.
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}

		switch {
		case r.Key != "":
			s.done[r.Key] = r.SHA256
		case r.Destination != "":
			if r.stateTarget != target {
				_ = f.Close()

				return nil, fmt.Errorf("%w: %s records an import from %s to %s, this one is from %s to %s; use another --state-file",
					errStateTarget, path, r.Source, r.Destination, target.Source, target.Destination)
			}

			bound = true
		}
	}

	if err := sc.Err(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("reading state file: %w", err)
	}

	s.f = f

	if bound || readOnly {
		return s, nil
	}

	if err := bindState(f, target); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing state file: %w", err)
	}

	s.adopted = len(s.done) > 0

	return s, nil
}

// bindState appends the header on a line of its own, after a torn one too.
func bindState(f *os.File, target stateTarget) error {
	line, err := json.Marshal(target)
	if err != nil {
		return err
	}

	info, err := f.Stat()
	if err != nil {
		return err
	}

	if size := info.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return err
		}

		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}

	_, err = f.Write(append(line, '\n'))

	return err
}

func stateKey(srcRepo, dstRepo, assetPath string) string {
	return srcRepo + "\x00" + dstRepo + "\x00" + assetPath
}

// isDone reports whether the asset was already imported with this content.
func (s *importState) isDone(key, sha string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	got, ok := s.done[key]

	return ok && got == sha
}

func (s *importState) markDone(key, sha string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.done[key] = sha

	if s.f == nil {
		return nil
	}

	line, err := json.Marshal(stateRecord{Key: key, SHA256: sha})
	if err != nil {
		return err
	}

	if _, err := s.f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("writing state file: %w", err)
	}

	return nil
}

func (s *importState) close() {
	if s.f != nil {
		_ = s.f.Close()
	}
}
