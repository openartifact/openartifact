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
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The per-repository request budgets of the Actions Cache service. Concurrent
// jobs and publishers divide them.
const (
	githubReadBudgetPerMinute  = 1200
	githubWriteBudgetPerMinute = 150
)

var (
	ErrGitHubCacheConfig   = errors.New("github-actions: invalid runtime configuration")
	ErrGitHubCacheReadOnly = errors.New("github-actions: cache is read-only")
	ErrGitHubCacheTransfer = errors.New("github-actions: cache transfer failed")
	ErrGitHubCacheSize     = errors.New("github-actions: blob exceeds configured size limit")
	// ErrGitHubCacheReserved reports that another upload holds the entry's
	// reservation and has not finalized it. The entry may be published later.
	ErrGitHubCacheReserved = errors.New("github-actions: cache entry is reserved by another upload")
	// ErrGitHubCacheUnavailable marks a read the cache service could not answer
	// (as opposed to a miss). Reads still report ErrBlobNotFound so callers fall
	// back to the origin; it lets a caller that must not do that tell the two apart.
	ErrGitHubCacheUnavailable = errors.New("github-actions: remote cache unavailable")
	githubCachePrefixRE       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

// githubCacheRemote stores raw, content-addressed blobs in Actions Cache v2.
// Its private wire version deliberately differs from actions/cache tar archives.
// Metadata (including repository paths and OCI tags) remains in PostgreSQL.
type githubCacheRemote struct {
	api      *githubCacheAPI
	prefix   string
	readOnly bool
	maxBytes int64
}

// newGitHubCacheRemote opens the job-scoped Actions Cache service. Runtime
// credentials come only from the environment, never from database-backed config.
// Options: prefix, readOnly (default true), maxBlobBytes (default 1 GiB).
func newGitHubCacheRemote(cfg StorageConfig) (*githubCacheRemote, error) {
	if cfg.SafeDial || cfg.Endpoint != "" {
		return nil, fmt.Errorf("%w: only operator runtime configuration is supported", ErrGitHubCacheConfig)
	}

	endpoint := os.Getenv("ACTIONS_RESULTS_URL")
	token, err := githubRuntimeToken()
	if err != nil {
		return nil, err
	}
	api, err := newGitHubCacheAPI(endpoint, token)
	if err != nil {
		return nil, err
	}
	jobs, err := githubConcurrentJobs(cfg.Options["concurrentJobs"])
	if err != nil {
		return nil, err
	}
	// GitHub limits lookups per minute, not per instant: this process may spend
	// its share of the budget in a burst, then waits for it to refill.
	api.readPace = newGitHubCachePace(int(max(1, githubReadBudgetPerMinute/jobs)), time.Minute)
	publishers := jobs
	if value := cfg.Options["concurrentPublishers"]; value != "" {
		publishers, err = githubConcurrentJobs(value)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid concurrentPublishers", ErrGitHubCacheConfig)
		}
	}
	// Writes stay evenly spaced: each blob costs a reservation and a finalization.
	api.writePace = newGitHubCachePace(1, time.Minute*time.Duration(publishers)/githubWriteBudgetPerMinute)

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
	return &githubCacheRemote{api: api, prefix: prefix, readOnly: readOnly, maxBytes: maxBytes}, nil
}

func githubConcurrentJobs(value string) (int64, error) {
	if value == "" {
		return 1, nil
	}
	jobs, err := strconv.ParseInt(value, 10, 64)
	if err != nil || jobs < 1 || jobs > 1000 {
		return 0, fmt.Errorf("%w: concurrentJobs must be between 1 and 1000", ErrGitHubCacheConfig)
	}
	return jobs, nil
}

func githubRuntimeToken() (string, error) {
	name := os.Getenv("ACTIONS_RUNTIME_TOKEN_FILE")
	if name == "" {
		return os.Getenv("ACTIONS_RUNTIME_TOKEN"), nil
	}
	file, err := os.Open(name) // #nosec G703 -- operator-supplied secret mount, never request or database input.
	if err != nil {
		return "", fmt.Errorf("%w: cannot open runtime token file", ErrGitHubCacheConfig)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w: runtime token file must be owner-only and regular", ErrGitHubCacheConfig)
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10+1))
	if err != nil || len(data) > 64<<10 {
		return "", fmt.Errorf("%w: invalid runtime token file", ErrGitHubCacheConfig)
	}
	return strings.TrimSpace(string(data)), nil
}

// setRetryCounter counts the request retries of the remote's API client.
func (s *githubCacheRemote) setRetryCounter(c prometheus.Counter) { s.api.retries = c }

func (s *githubCacheRemote) key(id string) (string, error) {
	if err := ValidateBlobID(id); err != nil {
		return "", err
	}
	return s.prefix + "-" + id, nil
}

// Put verifies all bytes before reserving and uploading one immutable entry.
// Success means FinalizeCacheEntryUpload completed, not merely that bytes were sent.
func (s *githubCacheRemote) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	if s.readOnly {
		return "", ErrGitHubCacheReadOnly
	}
	id := metadata["sha256"]
	key, err := s.key(id)
	if err != nil {
		return "", err
	}
	file, ok := data.(interface {
		io.Reader
		io.ReaderAt
		io.Seeker
	})
	if !ok {
		return "", ErrGitHubCacheTransfer
	}
	size, err := s.verify(ctx, file, id)
	if err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", ErrGitHubCacheTransfer
	}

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

func (s *githubCacheRemote) verifyExisting(ctx context.Context, id string) (bool, error) {
	rc, err := s.Get(ctx, id)
	if errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer rc.Close()
	_, err = s.verify(ctx, rc, id)
	return err == nil, err
}

// Get opens a bounded remote stream. The overlay's filesystem commit verifies
// its digest before any caller can observe it; signed URLs stay private.
func (s *githubCacheRemote) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	key, err := s.key(id)
	if err != nil {
		return nil, err
	}
	location, err := s.api.lookup(ctx, key)
	if err != nil {
		return nil, err
	}
	resp, err := s.api.download(ctx, location)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > s.maxBytes {
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			return nil, ErrBlobNotFound
		case resp.ContentLength > s.maxBytes:
			return nil, ErrGitHubCacheSize
		default:
			return nil, fmt.Errorf("%w: download HTTP %d", ErrGitHubCacheTransfer, resp.StatusCode)
		}
	}
	return struct {
		io.Reader
		io.Closer
	}{s.limit(ctx, resp.Body), resp.Body}, nil
}

// verify hashes a stream without allocating another file. Publication reads
// the immutable local file in place; existing remote entries are checked the same way.
func (s *githubCacheRemote) verify(ctx context.Context, data io.Reader, id string) (int64, error) {
	size, got, err := copyDigest(io.Discard, s.limit(ctx, data))
	if err != nil {
		return 0, err
	}
	if got != id {
		return 0, ErrDigestMismatch
	}
	return size, nil
}

func (s *githubCacheRemote) limit(ctx context.Context, data io.Reader) io.Reader {
	return &githubCacheReader{ctx: ctx, reader: io.LimitReader(data, s.maxBytes+1), max: s.maxBytes}
}

type githubCacheReader struct {
	ctx    context.Context //nolint:containedctx // bounded to this transfer
	reader io.Reader
	n, max int64
}

func (r *githubCacheReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	r.n += int64(n)
	if r.n > r.max {
		return 0, ErrGitHubCacheSize
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, ErrGitHubCacheTransfer
	}
	return n, err
}

// GetSize checks the signed object rather than assuming a lookup implies existence.
func (s *githubCacheRemote) GetSize(ctx context.Context, id string) (int64, error) {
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

func githubCacheVersion() string {
	sum := sha256.Sum256([]byte("openartifact/github-actions/raw-blob/v1"))
	return hex.EncodeToString(sum[:])
}
