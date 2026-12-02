// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"
)

var (
	ErrGitHubCacheConfig   = errors.New("github-actions: invalid runtime configuration")
	ErrGitHubCacheReadOnly = errors.New("github-actions: cache is read-only")
	ErrGitHubCacheDelete   = errors.New("github-actions: delete is not supported by the runtime cache API")
	ErrGitHubCacheTransfer = errors.New("github-actions: cache transfer failed")
	ErrGitHubCacheSize     = errors.New("github-actions: blob exceeds configured size limit")
	githubCachePrefixRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

// GitHubActionsBlobStore stores raw, content-addressed blobs in Actions Cache v2.
// Its private wire version deliberately differs from actions/cache tar archives.
// Metadata (including repository paths and OCI tags) remains in PostgreSQL.
type GitHubActionsBlobStore struct {
	api      *githubCacheAPI
	prefix   string
	readOnly bool
	maxBytes int64
	spoolDir string
}

// NewGitHubActionsBlobStore opens the job-scoped Actions Cache service. Runtime
// credentials come only from the environment, never from database-backed config.
// Options: prefix, readOnly (default true), maxBlobBytes (default 1 GiB).
func NewGitHubActionsBlobStore(cfg StorageConfig) (*GitHubActionsBlobStore, error) {
	if cfg.SafeDial || cfg.Endpoint != "" {
		return nil, fmt.Errorf("%w: only operator runtime configuration is supported", ErrGitHubCacheConfig)
	}

	endpoint := os.Getenv("ACTIONS_RESULTS_URL")
	token := os.Getenv("ACTIONS_RUNTIME_TOKEN")
	api, err := newGitHubCacheAPI(endpoint, token)
	if err != nil {
		return nil, err
	}

	prefix := cfg.Options["prefix"]
	if prefix == "" {
		prefix = "openartifact-blob-v1"
	}
	if !githubCachePrefixRE.MatchString(prefix) {
		return nil, fmt.Errorf("%w: invalid prefix", ErrGitHubCacheConfig)
	}

	readOnly := true
	if v := cfg.Options["readOnly"]; v != "" {
		readOnly, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%w: readOnly must be boolean", ErrGitHubCacheConfig)
		}
	}
	maxBytes := int64(1 << 30)
	if v := cfg.Options["maxBlobBytes"]; v != "" {
		maxBytes, err = strconv.ParseInt(v, 10, 64)
		if err != nil || maxBytes < 1 || maxBytes > 5<<30 {
			return nil, fmt.Errorf("%w: maxBlobBytes must be between 1 and 5368709120", ErrGitHubCacheConfig)
		}
	}
	mode := os.Getenv("ACTIONS_CACHE_MODE")
	if mode == "none" || mode == "write-only" || (!readOnly && mode == "read") {
		return nil, fmt.Errorf("%w: ACTIONS_CACHE_MODE does not permit configured access", ErrGitHubCacheConfig)
	}
	spool, err := prepareSpoolDir(cfg.SpoolPath)
	if err != nil {
		return nil, err
	}
	return &GitHubActionsBlobStore{api: api, prefix: prefix, readOnly: readOnly, maxBytes: maxBytes, spoolDir: spool}, nil
}

func (s *GitHubActionsBlobStore) key(id string) (string, error) {
	if err := ValidateBlobID(id); err != nil {
		return "", err
	}
	return s.prefix + "-" + id, nil
}

// Put verifies all bytes before reserving and uploading one immutable entry.
// Success means FinalizeCacheEntryUpload completed, not merely that bytes were sent.
func (s *GitHubActionsBlobStore) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	if s.readOnly {
		return "", ErrGitHubCacheReadOnly
	}
	id := metadata["sha256"]
	key, err := s.key(id)
	if err != nil {
		return "", err
	}
	file, size, release, err := s.spool(ctx, data, id)
	if err != nil {
		return "", err
	}
	defer release()

	// Verify an existing entry too: a key is not proof of its contents.
	if exists, err := s.verifyExisting(ctx, id); err != nil {
		return "", err
	} else if exists {
		return id, nil
	}
	if err := s.api.publish(ctx, key, file, size); err != nil {
		// A competing writer or lost finalize response may have committed it.
		if exists, checkErr := s.verifyExisting(ctx, id); checkErr == nil && exists {
			return id, nil
		}
		return "", err
	}
	return id, nil
}

func (s *GitHubActionsBlobStore) verifyExisting(ctx context.Context, id string) (bool, error) {
	rc, err := s.Get(ctx, id)
	if errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, rc.Close()
}

// Get checks the entire digest before exposing any bytes. Signed download URLs
// stay inside the backend; neither runtime tokens nor URLs reach callers.
func (s *GitHubActionsBlobStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	key, err := s.key(id)
	if err != nil {
		return nil, err
	}
	location, err := s.api.lookup(ctx, key)
	if err != nil {
		return nil, err
	}
	resp, err := s.api.transfer(ctx, http.MethodGet, location, nil, 0, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return nil, ErrBlobNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: download HTTP %d", ErrGitHubCacheTransfer, resp.StatusCode)
	}
	if resp.ContentLength > s.maxBytes {
		return nil, ErrGitHubCacheSize
	}
	file, _, release, err := s.spool(ctx, resp.Body, id)
	if err != nil {
		return nil, err
	}
	return &githubCacheFile{File: file, release: release}, nil
}

func (s *GitHubActionsBlobStore) spool(ctx context.Context, data io.Reader, id string) (*os.File, int64, func(), error) {
	// Limit even unknown-length and dishonest HTTP responses before allocating disk.
	reader := &githubCacheReader{canceled: ctx.Err, reader: io.LimitReader(data, s.maxBytes+1)}
	file, size, err := spoolVerified(reader, id, s.spoolDir, "github-cache-*.tmp")
	if err != nil {
		if reader.n > s.maxBytes {
			return nil, 0, nil, ErrGitHubCacheSize
		}
		return nil, 0, nil, err
	}
	release := func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	if size > s.maxBytes {
		release()
		return nil, 0, nil, ErrGitHubCacheSize
	}
	return file, size, release, nil
}

type githubCacheReader struct {
	canceled func() error
	reader   io.Reader
	n        int64
}

func (r *githubCacheReader) Read(p []byte) (int, error) {
	if err := r.canceled(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	r.n += int64(n)
	return n, err
}

type githubCacheFile struct {
	*os.File

	release func()
}

func (f *githubCacheFile) Close() error {
	f.release()
	return nil
}

// GetFrom verifies the complete blob before seeking to the requested offset.
func (s *GitHubActionsBlobStore) GetFrom(ctx context.Context, id string, offset int64) (io.ReadCloser, error) {
	if offset < 0 {
		return nil, ErrOffsetOutOfRange
	}
	rc, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return skipTo(rc, offset)
}

// Delete cannot delete a cache entry with a job runtime token. Report the
// unsupported operation instead of falsely acknowledging physical deletion.
func (s *GitHubActionsBlobStore) Delete(_ context.Context, id string) error {
	if _, err := s.key(id); err != nil {
		return err
	}
	return ErrGitHubCacheDelete
}

// Exists checks for an accessible, committed cache entry.
func (s *GitHubActionsBlobStore) Exists(ctx context.Context, id string) (bool, error) {
	_, err := s.GetSize(ctx, id)
	if errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	return err == nil, err
}

// GetMetadata returns content identity and size; package metadata is in PostgreSQL.
func (s *GitHubActionsBlobStore) GetMetadata(ctx context.Context, id string) (map[string]string, error) {
	size, err := s.GetSize(ctx, id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"sha256": id, "size": strconv.FormatInt(size, 10)}, nil
}

// GetSize checks the signed object rather than assuming a lookup implies existence.
func (s *GitHubActionsBlobStore) GetSize(ctx context.Context, id string) (int64, error) {
	key, err := s.key(id)
	if err != nil {
		return 0, err
	}
	location, err := s.api.lookup(ctx, key)
	if err != nil {
		return 0, err
	}
	resp, err := s.api.transfer(ctx, http.MethodHead, location, nil, 0, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return 0, ErrBlobNotFound
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 {
		return 0, fmt.Errorf("%w: invalid object HEAD response", ErrGitHubCacheTransfer)
	}
	if resp.ContentLength > s.maxBytes {
		return 0, ErrGitHubCacheSize
	}
	return resp.ContentLength, nil
}

// ExistsBySHA256 checks the exact content-addressed key.
func (s *GitHubActionsBlobStore) ExistsBySHA256(ctx context.Context, id string) (string, bool, error) {
	return existsByID(ctx, s, id)
}

// List is unsupported by the job-scoped runtime API.
func (s *GitHubActionsBlobStore) List(context.Context, string, int) ([]string, string, error) {
	return nil, "", ErrListNotSupported
}

// PresignURL is intentionally unsupported: reads must pass digest verification.
func (s *GitHubActionsBlobStore) PresignURL(context.Context, string, time.Duration) (string, error) {
	return "", ErrPresignNotSupported
}

func githubCacheVersion() string {
	sum := sha256.Sum256([]byte("openartifact/github-actions/raw-blob/v1"))
	return hex.EncodeToString(sum[:])
}
