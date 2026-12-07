// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/singleflight"

	"github.com/openartifact/openartifact/internal/metrics"
)

var ErrGitHubCacheDiskBudget = errors.New("github-actions: local cache payload budget exhausted")

// githubFillAttempts bounds how often a remote read is restarted when its
// connection drops mid-download; the lookup and the request retry on their own.
const githubFillAttempts = 2

// githubUnavailableLogInterval spaces the warnings about an unavailable cache:
// an outage fails every read of a warm install, and one line each would drown
// the log.
const githubUnavailableLogInterval = 30 * time.Second

// GitHubActionsBlobStore is a writable job-local store with an optional remote
// cache. Remote errors never prevent a verified local write. Cache publication
// is opt-in; PostgreSQL and local files remain authoritative for the job.
type GitHubActionsBlobStore struct {
	StagingForwarder

	local     *FilesystemStore
	spoolDir  string
	remote    githubCacheBlobs
	publish   bool
	immediate bool
	publisher *githubCachePublisher
	fills     singleflight.Group
	writeMu   sync.Mutex
	budget    githubCacheBudget
	// flushTimeout is the window ClosePublisher has to upload what is pending.
	flushTimeout time.Duration
	// metrics is replaced once, by SetMetrics, before the store serves.
	metrics *metrics.GitHubCacheMetrics
	outage  githubOutageLog
}

// githubOutageLog rate-limits the warning about an unavailable cache.
type githubOutageLog struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// allow reports whether to log now and how many warnings were skipped since
// the previous one.
func (l *githubOutageLog) allow() (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); l.last.IsZero() || now.Sub(l.last) >= githubUnavailableLogInterval {
		skipped := l.suppressed
		l.last, l.suppressed = now, 0
		return true, skipped
	}
	l.suppressed++
	return false, 0
}

// githubCacheBlobs is the remote transport needed by the cache. The public
// backend implements BlobStore; its remote half does not pretend it can delete,
// list or persist metadata independently of the writable local store.
type githubCacheBlobs interface {
	Put(context.Context, io.Reader, map[string]string) (string, error)
	Get(context.Context, string) (io.ReadCloser, error)
	GetSize(context.Context, string) (int64, error)
}

type githubCacheBudget struct {
	mu      sync.Mutex
	limit   int64
	used    int64
	sizes   map[string]int64
	deleted map[string]bool
}

// NewGitHubActionsBlobStore creates an ephemeral local store backed by Actions
// Cache. Path is required and must belong to this job, not a shared server.
func NewGitHubActionsBlobStore(cfg StorageConfig) (*GitHubActionsBlobStore, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("%w: a job-local storage.path is required", ErrGitHubCacheConfig)
	}
	publish := false
	var err error
	if v := cfg.Options["publish"]; v != "" {
		publish, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%w: publish must be boolean", ErrGitHubCacheConfig)
		}
	}
	immediate := false
	switch cfg.Options["publishMode"] {
	case "", "on-close":
	case "immediate":
		immediate = true
	default:
		return nil, fmt.Errorf("%w: publishMode must be on-close or immediate", ErrGitHubCacheConfig)
	}
	limit := int64(4 << 30)
	if v := cfg.Options["maxLocalBytes"]; v != "" {
		limit, err = strconv.ParseInt(v, 10, 64)
		if err != nil || limit < 1 {
			return nil, fmt.Errorf("%w: maxLocalBytes must be positive", ErrGitHubCacheConfig)
		}
	}
	flushTimeout := githubDefaultFlushTimeout
	if v := cfg.Options["flushTimeout"]; v != "" {
		flushTimeout, err = time.ParseDuration(v)
		if err != nil || flushTimeout < time.Second || flushTimeout > time.Hour {
			return nil, fmt.Errorf("%w: flushTimeout must be a duration between 1s and 1h", ErrGitHubCacheConfig)
		}
	}
	// The transport's readOnly is an internal safeguard, not local write policy.
	remoteCfg := cfg
	remoteCfg.Options = make(map[string]string, len(cfg.Options)+1)
	maps.Copy(remoteCfg.Options, cfg.Options)
	remoteCfg.Options["readOnly"] = strconv.FormatBool(!publish)
	remote, err := newGitHubCacheRemote(remoteCfg)
	if err != nil {
		return nil, err
	}
	local, err := NewFilesystemStore(cfg.Path)
	if err != nil {
		return nil, err
	}
	store := &GitHubActionsBlobStore{
		StagingForwarder: NewStagingForwarder(func() BlobStore { return local }),
		local:            local, spoolDir: SpoolDirFor(cfg), remote: remote, publish: publish, immediate: immediate,
		budget:       githubCacheBudget{limit: limit, sizes: make(map[string]int64), deleted: make(map[string]bool)},
		flushTimeout: flushTimeout, metrics: metrics.NewGitHubCacheMetrics(),
	}
	if store.spoolDir == "" {
		return nil, fmt.Errorf("%w: cannot create local spool directory", ErrGitHubCacheConfig)
	}
	if publish {
		store.publisher = newGitHubCachePublisher(store)
	}
	if err := store.accountExisting(context.Background()); err != nil {
		return nil, err
	}
	return store, nil
}

// SetMetrics reports the store's remote reads and publications to m. Call it
// once, before StartPublisher and before the store serves requests.
func (s *GitHubActionsBlobStore) SetMetrics(m *metrics.GitHubCacheMetrics) {
	s.metrics = m
	if r, ok := s.remote.(interface{ setRetryCounter(prometheus.Counter) }); ok {
		r.setRetryCounter(m.Retries)
	}
	if s.publisher != nil {
		s.publisher.exportPending()
	}
}

func (s *GitHubActionsBlobStore) accountExisting(ctx context.Context) error {
	var token string
	for {
		ids, next, err := s.local.List(ctx, token, 1000)
		if err != nil {
			return err
		}
		for _, id := range ids {
			size, err := s.local.GetSize(ctx, id)
			if err != nil {
				return err
			}
			if size > s.budget.limit-s.budget.used {
				return ErrGitHubCacheDiskBudget
			}
			s.budget.sizes[id] = size
			s.budget.used += size
			if s.publisher != nil {
				s.publisher.enqueue(id)
			}
		}
		if next == "" {
			return nil
		}
		token = next
	}
}

// Put commits locally first and queues optional publication independently of
// the client request. StartPublisher owns the worker's lifetime.
func (s *GitHubActionsBlobStore) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	id, err := s.putLocal(ctx, data, metadata, false)
	if err != nil {
		return "", err
	}
	if s.publisher != nil {
		s.publisher.enqueue(id)
	}
	return id, nil
}

func (s *GitHubActionsBlobStore) putLocal(
	ctx context.Context,
	data io.Reader,
	metadata map[string]string,
	remoteFill bool,
) (string, error) {
	if sha := metadata["sha256"]; sha != "" {
		if err := ValidateBlobID(sha); err != nil {
			return "", err
		}
	}
	reader := &githubBudgetReader{source: data, budget: &s.budget, ctx: ctx}
	committed := false
	defer func() {
		if !committed {
			s.budget.release(reader.n)
		}
	}()
	// Preserve the same VerifiedFile fast path as the other backends. Reserve
	// its size up front because FilesystemStore will not read through reader.
	var input io.Reader
	var id string
	if _, sha, size, ok := verifiedFileMatching(data, metadata["sha256"]); ok {
		if err := s.budget.reserve(size); err != nil {
			return "", err
		}
		reader.n = size
		input, id = data, sha
	} else {
		file, size, sha, err := spoolBlob(reader, metadata["sha256"], s.spoolDir, "oa-spool-*")
		if err != nil {
			return "", err
		}
		defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
		input, id = &verifiedBlobFile{File: file, sha: sha, size: size}, sha
	}
	// The slow read/hash happens outside this lock. Only installation and the
	// deletion shadow need serialization.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.budget.mu.Lock()
	deleted := s.budget.deleted[id]
	s.budget.mu.Unlock()
	if remoteFill && deleted {
		return "", ErrBlobNotFound
	}
	id, err := s.local.Put(ctx, input, metadata)
	s.budget.mu.Lock()
	defer s.budget.mu.Unlock()
	if err != nil {
		return "", err
	}
	// Concurrent duplicate puts replace the same local content, not its size.
	s.budget.used -= s.budget.sizes[id]
	s.budget.sizes[id] = reader.n
	delete(s.budget.deleted, id)
	committed = true
	return id, nil
}

// PromoteUpload uses the filesystem's verified-file installation path, with
// the same accounting and publication as Put. Resumable bytes stay on the
// blob filesystem through the shared StagingForwarder.
func (s *GitHubActionsBlobStore) PromoteUpload(ctx context.Context, id, sha, version string, metadata map[string]string) error {
	if err := ValidateBlobID(sha); err != nil {
		return err
	}
	data, err := s.local.OpenUpload(ctx, id, version)
	if err != nil {
		return err
	}
	defer data.Close()
	file, ok := data.(*os.File)
	if !ok {
		return ErrPromoteNotSupported
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	md := maps.Clone(metadata)
	if md == nil {
		md = make(map[string]string)
	}
	md["sha256"] = sha
	_, err = s.Put(ctx, &verifiedBlobFile{File: file, sha: sha, size: info.Size()}, md)
	return err
}

type githubBudgetReader struct {
	source io.Reader
	budget *githubCacheBudget
	ctx    context.Context //nolint:containedctx // lifetime of one local write
	n      int64
}

func (r *githubBudgetReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.source.Read(p)
	if reserveErr := r.budget.reserve(int64(n)); reserveErr != nil {
		return 0, reserveErr
	}
	r.n += int64(n)
	return n, err
}

func (b *githubCacheBudget) release(n int64) {
	b.mu.Lock()
	b.used -= n
	b.mu.Unlock()
}

func (b *githubCacheBudget) reserve(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || n > b.limit-b.used {
		return ErrGitHubCacheDiskBudget
	}
	b.used += n
	return nil
}

// Publish explicitly reports whether an immutable remote entry was published.
// Trusted publishers can retry this operation independently of package clients.
func (s *GitHubActionsBlobStore) Publish(ctx context.Context, id string) error {
	if !s.publish {
		return ErrGitHubCacheReadOnly
	}
	if s.publisher != nil {
		select {
		case s.publisher.uploadGate <- struct{}{}:
			defer func() { <-s.publisher.uploadGate }()
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	data, err := s.local.Get(ctx, id)
	if err != nil {
		s.recordPublication(ctx, id, err)
		return err
	}
	defer data.Close()
	_, err = s.remote.Put(ctx, data, map[string]string{"sha256": id})
	s.recordPublication(ctx, id, err)
	return err
}

// recordPublication counts the outcome of one attempt. An attempt the caller
// abandoned (shutdown, cancelled or expired Flush context) says nothing about
// the entry and is not counted; an upload that outran its own attempt timeout is.
func (s *GitHubActionsBlobStore) recordPublication(ctx context.Context, id string, err error) {
	if s.publisher == nil {
		return
	}
	if err != nil && ctx.Err() != nil && !errors.Is(context.Cause(ctx), errGitHubPublicationTimeout) {
		return
	}
	s.publisher.record(id, err)
}

// Get fills the local store once per digest. Waiters can cancel independently.
func (s *GitHubActionsBlobStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateBlobID(id); err != nil {
		return nil, err
	}
	s.budget.mu.Lock()
	deleted := s.budget.deleted[id]
	s.budget.mu.Unlock()
	if deleted {
		return nil, ErrBlobNotFound
	}
	if data, err := s.local.Get(ctx, id); !errors.Is(err, ErrBlobNotFound) {
		return data, err
	}
	result := s.fills.DoChan(id, func() (any, error) {
		// This fill belongs to all waiters, not to the first request's lifetime.
		fillCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		// A preceding fill may have completed before this group was started.
		if exists, err := s.local.Exists(fillCtx, id); err != nil || exists {
			return nil, err
		}
		return nil, s.fillFromRemote(fillCtx, id)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-result:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.Err != nil {
			return nil, result.Err
		}
		return s.local.Get(ctx, id)
	}
}

// fillFromRemote copies one blob from the cache into the local store. A cache
// miss is ErrBlobNotFound alone; a read the cache could not answer is reported
// as a miss too, so the repository proxy refetches, but also wraps
// ErrGitHubCacheUnavailable and is logged and counted separately.
func (s *GitHubActionsBlobStore) fillFromRemote(ctx context.Context, id string) error {
	for attempt := 1; ; attempt++ {
		body, err := s.remote.Get(ctx, id)
		if err != nil {
			return s.remoteReadFailed(ctx, id, err)
		}
		_, err = s.putLocal(ctx, body, map[string]string{"sha256": id}, true)
		_ = body.Close()
		switch {
		case err == nil:
			s.metrics.Lookups.WithLabelValues("hit").Inc()
			if s.publisher != nil {
				s.publisher.markKnown(id)
			}
			return nil
		case errors.Is(err, ErrGitHubCacheTransfer) && attempt < githubFillAttempts && ctx.Err() == nil:
			continue // The connection dropped mid-download; start over once.
		case errors.Is(err, ErrGitHubCacheTransfer) || errors.Is(err, ErrGitHubCacheSize) ||
			errors.Is(err, ErrDigestMismatch) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			return s.remoteReadFailed(ctx, id, err)
		}
		return err
	}
}

// remoteReadFailed classifies a failed remote read, counts it and returns the
// error the local store reports for it.
func (s *GitHubActionsBlobStore) remoteReadFailed(ctx context.Context, id string, err error) error {
	if errors.Is(err, ErrBlobNotFound) {
		s.metrics.Lookups.WithLabelValues("miss").Inc()
		return ErrBlobNotFound
	}
	result := "unavailable"
	if errors.Is(err, errGitHubCacheThrottled) {
		result = "throttled"
	}
	s.metrics.Lookups.WithLabelValues(result).Inc()
	if ok, skipped := s.outage.allow(); ok {
		// The error carries a status or a category, never a URL or a credential.
		slog.WarnContext(ctx, "GitHub cache read failed; serving a local miss so the proxy refetches",
			"result", result, "blob", id, "error", err, "similar_warnings_suppressed", skipped)
	}
	// This is a cache, not the job's authoritative store. The proxy may
	// refill locally; strict offline jobs must block upstream egress.
	return fmt.Errorf("%w: %w", ErrBlobNotFound, ErrGitHubCacheUnavailable)
}

// GetFrom serves ranges from the verified local copy.
func (s *GitHubActionsBlobStore) GetFrom(ctx context.Context, id string, offset int64) (io.ReadCloser, error) {
	if offset < 0 {
		return nil, ErrOffsetOutOfRange
	}
	rc, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	_ = rc.Close()
	return s.local.GetFrom(ctx, id, offset)
}

// Delete removes this job's local copy. Remote entries expire under GitHub's
// retention policy; no claim of remote erasure is made.
func (s *GitHubActionsBlobStore) Delete(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.budget.mu.Lock()
	defer s.budget.mu.Unlock()
	if err := s.local.Delete(ctx, id); err != nil {
		return err
	}
	s.budget.used -= s.budget.sizes[id]
	delete(s.budget.sizes, id)
	s.budget.deleted[id] = true
	if s.publisher != nil {
		s.publisher.remove(id)
	}
	return nil
}

// Exists materializes accessible remote data before claiming the blob exists.
func (s *GitHubActionsBlobStore) Exists(ctx context.Context, id string) (bool, error) {
	data, err := s.Get(ctx, id)
	if errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, data.Close()
}

// GetMetadata returns the locally persisted blob metadata.
func (s *GitHubActionsBlobStore) GetMetadata(ctx context.Context, id string) (map[string]string, error) {
	data, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	_ = data.Close()
	return s.local.GetMetadata(ctx, id)
}

// GetSize returns the size of a verified, materialized blob.
func (s *GitHubActionsBlobStore) GetSize(ctx context.Context, id string) (int64, error) {
	data, err := s.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	_ = data.Close()
	return s.local.GetSize(ctx, id)
}

// ExistsBySHA256 checks only locally materialized content.
func (s *GitHubActionsBlobStore) ExistsBySHA256(ctx context.Context, id string) (string, bool, error) {
	// CommitBlobs calls this before Put: the writer already has these bytes.
	// Do not download a remote copy merely to avoid a cheap local write.
	s.budget.mu.Lock()
	deleted := s.budget.deleted[id]
	s.budget.mu.Unlock()
	if deleted {
		return "", false, nil
	}
	return s.local.ExistsBySHA256(ctx, id)
}

// List cannot enumerate the remote cache, so it does not claim a complete list.
func (s *GitHubActionsBlobStore) List(context.Context, string, int) ([]string, string, error) {
	return nil, "", ErrListNotSupported
}

// PresignURL keeps verification and local caching on the read path.
func (s *GitHubActionsBlobStore) PresignURL(context.Context, string, time.Duration) (string, error) {
	return "", ErrPresignNotSupported
}

// HealthCheck reports the writable local store independently of remote cache
// availability. A cache outage must not make the local repository unhealthy.
func (s *GitHubActionsBlobStore) HealthCheck(ctx context.Context) error {
	return CheckHealth(ctx, s.local)
}

// RemoteHealthCheck is an explicit diagnostic, never a readiness dependency.
func (s *GitHubActionsBlobStore) RemoteHealthCheck(ctx context.Context) error {
	_, err := s.remote.GetSize(ctx, strings.Repeat("0", 64))
	if errors.Is(err, ErrBlobNotFound) {
		return nil
	}
	return err
}
