// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/metrics"
)

func newGitHubOverlay(t *testing.T) (*githubCacheFake, *GitHubActionsBlobStore) {
	t.Helper()
	fake, remote := newGitHubCacheFake(t)
	local, err := NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &GitHubActionsBlobStore{
		StagingForwarder: NewStagingForwarder(func() BlobStore { return local }),
		local:            local, remote: remote, spoolDir: SpoolDirFor(StorageConfig{Path: local.basePath}),
		budget: githubCacheBudget{
			limit: 4 << 30, sizes: make(map[string]int64), deleted: make(map[string]bool),
		},
		flushTimeout: githubDefaultFlushTimeout, metrics: metrics.NewGitHubCacheMetrics(),
	}
	return fake, store
}

type githubWaitReader struct {
	entered chan struct{}
	release chan struct{}
	data    io.Reader
	once    sync.Once
}

func (r *githubWaitReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.release
	return r.data.Read(p)
}

func TestGitHubOverlaySlowWriteDoesNotBlockOtherWrites(t *testing.T) {
	_, store := newGitHubOverlay(t)
	held := &githubWaitReader{
		entered: make(chan struct{}), release: make(chan struct{}),
		data: bytes.NewReader([]byte("slow")),
	}
	first := make(chan error, 1)
	go func() {
		_, err := store.Put(t.Context(), held, nil)
		first <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	defer func() { close(held.release); <-first }()
	select {
	case <-held.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second := make(chan error, 1)
	go func() {
		_, err := store.Put(ctx, bytes.NewReader([]byte("fast")), nil)
		second <- err
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("a stalled writer blocked another blob")
	}
}

func TestGitHubOverlayResumableUploadUsesFilesystemPromotion(t *testing.T) {
	_, store := newGitHubOverlay(t)
	store.publish = true
	store.publisher = newGitHubCachePublisher(store)
	uploads := UploadsFor(store, t.TempDir())
	if uploads != store {
		t.Fatal("resumable uploads fell back to a separate directory store")
	}
	data := []byte("controller image layer")
	id := "123e4567-e89b-12d3-a456-426614174000"
	at := UploadPosition{}
	err := uploads.AppendUpload(t.Context(), id, at, bytes.NewReader(data), func(_ context.Context, state string, n int64) error {
		at = UploadPosition{State: state, Offset: n}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	staged, err := uploads.CompleteUpload(t.Context(), id, at)
	if err != nil {
		t.Fatal(err)
	}
	sha := githubTestDigest(data)
	if err := uploads.PromoteUpload(t.Context(), id, sha, staged.Version, nil); err != nil {
		t.Fatal(err)
	}
	path, err := store.local.uploads().path(id)
	if err != nil {
		t.Fatal(err)
	}
	assertGitHubLocalFileReused(t, store, sha, path)
	assertOverlayBytes(t, store, sha, data)
	if ids := store.publisher.snapshot(); len(ids) != 1 || ids[0] != sha {
		t.Fatalf("promotion did not enqueue publication: %v", ids)
	}
}

func TestGitHubOverlayOfflineLocalWrites(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("a local metadata worker result")
	id := githubTestDigest(data)
	got, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id})
	if err != nil || got != id {
		t.Fatalf("local write: %q %v", got, err)
	}
	if len(fake.calls) != 0 {
		t.Fatal("ordinary local writes contacted the remote service")
	}
	if err := store.Publish(t.Context(), id); !errors.Is(err, ErrGitHubCacheReadOnly) {
		t.Fatalf("reader published: %v", err)
	}
	assertOverlayBytes(t, store, id, data)
}

func assertOverlayBytes(t *testing.T, store *GitHubActionsBlobStore, id string, want []byte) {
	t.Helper()
	rc, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read: %q %v", got, err)
	}
}

func TestGitHubOverlayRemoteFillAndEviction(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("remote layer")
	id := githubTestDigest(data)
	key := "openartifact-blob-v1-" + id
	fake.objects[key] = data
	assertOverlayBytes(t, store, id, data)
	if len(fake.calls) != 1 {
		t.Fatalf("unexpected restore calls: %v", fake.calls)
	}
	delete(fake.objects, key)
	assertOverlayBytes(t, store, id, data)
	if len(fake.calls) != 1 {
		t.Fatal("local hit fetched a remote object again")
	}
	if err := store.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	fake.objects[key] = data
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("deleted blob reappeared from the remote cache: %v", err)
	}
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	assertOverlayBytes(t, store, id, data)
}

func TestGitHubOverlayUnavailableCacheDoesNotBlockRefill(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	fake.failMethod = "GetCacheEntryDownloadURL"
	data := []byte("fresh upstream body")
	id := githubTestDigest(data)
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("cache failure did not become a local miss: %v", err)
	}
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	assertOverlayBytes(t, store, id, data)
	if err := store.HealthCheck(t.Context()); err != nil {
		t.Fatalf("remote outage broke local health: %v", err)
	}
	if err := store.RemoteHealthCheck(t.Context()); !errors.Is(err, ErrGitHubCacheTransfer) {
		t.Fatalf("health hid access denial: %v", err)
	}
}

type gatedGitHubReader struct {
	githubCacheBlobs

	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *gatedGitHubReader) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return s.githubCacheBlobs.Get(ctx, id)
	}
}

func TestGitHubOverlayLeaderCancellationDoesNotAbortFollower(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("shared fill")
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	gate := &gatedGitHubReader{githubCacheBlobs: store.remote, entered: make(chan struct{}), release: make(chan struct{})}
	store.remote = gate
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	leaderCtx, cancelLeader := context.WithCancel(ctx)
	leader := make(chan error, 1)
	go func() {
		rc, err := store.Get(leaderCtx, id)
		if rc != nil {
			_ = rc.Close()
		}
		leader <- err
	}()
	select {
	case <-gate.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	follower := make(chan error, 1)
	go func() {
		rc, err := store.Get(ctx, id)
		if rc != nil {
			_ = rc.Close()
		}
		follower <- err
	}()
	cancelLeader()
	if err := <-leader; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader: %v", err)
	}
	close(gate.release)
	select {
	case err := <-follower:
		if err != nil {
			t.Fatalf("follower: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestGitHubOverlayWriteLookupDoesNotDownloadRemoteBytes(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("writer has these bytes")
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	_, found, err := store.ExistsBySHA256(t.Context(), id)
	if err != nil || found || len(fake.calls) != 0 {
		t.Fatalf("write lookup contacted remote: found=%v err=%v calls=%v", found, err, fake.calls)
	}
}

func TestGitHubOverlayPublicationFailureRetainsLocalBlob(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	fake.failMethod = "CreateCacheEntry"
	store.publish = true
	data := []byte("still usable locally")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	assertOverlayBytes(t, store, id, data)
	if err := store.Publish(t.Context(), id); !errors.Is(err, ErrGitHubCacheTransfer) {
		t.Fatalf("explicit publication did not report failure: %v", err)
	}
}

func TestGitHubOverlayCoalescesConcurrentRestores(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := bytes.Repeat([]byte("layer"), 4096)
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	var group sync.WaitGroup
	failures := make(chan error, 20)
	for range 20 {
		group.Go(func() {
			rc, err := store.Get(t.Context(), id)
			if err == nil {
				_, err = io.Copy(io.Discard, rc)
				_ = rc.Close()
			}
			failures <- err
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.calls) != 1 {
		t.Fatalf("wanted one shared restore, got %v", fake.calls)
	}
	if store.budget.used != int64(len(data)) {
		t.Fatalf("incorrect local payload accounting: %d", store.budget.used)
	}
}

func TestGitHubOverlayDiskBudget(t *testing.T) {
	_, store := newGitHubOverlay(t)
	store.budget.limit = 5
	data := []byte("too large")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); !errors.Is(err, ErrGitHubCacheDiskBudget) {
		t.Fatalf("write exceeded payload budget: %v", err)
	}
	if store.budget.used != 0 {
		t.Fatalf("failed write leaked budget: %d", store.budget.used)
	}
	if exists, err := store.local.Exists(t.Context(), id); err != nil || exists {
		t.Fatalf("failed write left a blob: %t %v", exists, err)
	}
}

func TestGitHubOverlayFillBudgetIsReleasedOnFailure(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("cached")
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	store.budget.limit = int64(len(data) - 1)
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrGitHubCacheDiskBudget) {
		t.Fatalf("over-budget fill succeeded: %v", err)
	}
	if store.budget.used != 0 {
		t.Fatalf("failed fill leaked budget: %d", store.budget.used)
	}
	store.budget.limit = int64(len(data))
	assertOverlayBytes(t, store, id, data)
	if store.budget.used != int64(len(data)) {
		t.Fatalf("successful fill retained temporary reservation: %d", store.budget.used)
	}
}

type githubReadFailure struct{ err error }

func (r githubReadFailure) Read([]byte) (int, error) { return 0, r.err }

type githubExpiredCache struct {
	githubCacheBlobs

	inBody bool
}

func (s githubExpiredCache) Get(context.Context, string) (io.ReadCloser, error) {
	if !s.inBody {
		return nil, context.DeadlineExceeded
	}
	return io.NopCloser(io.MultiReader(
		strings.NewReader("partial"), githubReadFailure{err: context.DeadlineExceeded},
	)), nil
}

func TestGitHubOverlayFailedStreamsRemainCacheMisses(t *testing.T) {
	for _, mode := range []string{"truncated", "oversized chunked", "expired lookup", "expired body"} {
		t.Run(mode, func(t *testing.T) {
			fake, store := newGitHubOverlay(t)
			data := []byte("remote blob payload")
			id := githubTestDigest(data)
			fake.objects["openartifact-blob-v1-"+id] = data
			switch mode {
			case "truncated":
				fake.truncate = true
			case "oversized chunked":
				fake.chunked = true
				remote, ok := store.remote.(*githubCacheRemote)
				if !ok {
					t.Fatal("unexpected remote")
				}
				remote.maxBytes = 4
			default:
				store.remote = githubExpiredCache{githubCacheBlobs: store.remote, inBody: mode == "expired body"}
			}
			if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrBlobNotFound) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("failed cache stream did not become an ordinary miss: %v", err)
			}
			if store.budget.used != 0 {
				t.Fatalf("failed stream leaked payload budget: %d", store.budget.used)
			}
			files, err := os.ReadDir(store.spoolDir)
			if err != nil || len(files) != 0 {
				t.Fatalf("failed stream left partial files: %v, %v", files, err)
			}
		})
	}
}

func TestGitHubOverlayConstructorBudget(t *testing.T) {
	newGitHubCacheFake(t)
	cfg := StorageConfig{
		Path: t.TempDir(), Options: map[string]string{"concurrentJobs": "30"},
	}
	store, err := NewGitHubActionsBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	remote, ok := store.remote.(*githubCacheRemote)
	if !ok {
		t.Fatal("unexpected remote store")
	}
	// 1200 lookups a minute split over 30 jobs: 40 each, spent in a burst if need be.
	if remote.api.readPace.limit != 40 || remote.api.readPace.window != time.Minute ||
		remote.api.writePace.limit != 1 || remote.api.writePace.window != 12*time.Second {
		t.Fatal("matrix budget was not divided across jobs")
	}
	cfg.Options["concurrentPublishers"] = "1"
	single, err := NewGitHubActionsBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	singleRemote, ok := single.remote.(*githubCacheRemote)
	if !ok || singleRemote.api.writePace.window != 400*time.Millisecond {
		t.Fatal("a single publisher did not receive its independent write budget")
	}
}

func TestGitHubOverlayReusesVerifiedFile(t *testing.T) {
	_, store := newGitHubOverlay(t)
	data := []byte("already verified by the upload spool")
	source := newFileReader(t, t.TempDir(), data)
	// Reading again would hash different bytes and fail. The shared
	// FilesystemStore verified-file path must use the original file.
	source.Reader = strings.NewReader("must not read this")
	id, err := store.Put(t.Context(), source, map[string]string{"sha256": source.sha})
	if err != nil {
		t.Fatal(err)
	}
	assertGitHubLocalFileReused(t, store, id, source.path)
	assertOverlayBytes(t, store, id, data)
	if store.budget.used != int64(len(data)) {
		t.Fatalf("verified file escaped payload accounting: %d", store.budget.used)
	}
}

func TestGitHubOverlayBlobStoreContract(t *testing.T) {
	fake, store := newGitHubOverlay(t)
	data := []byte("abcdef")
	id := githubTestDigest(data)
	fake.objects["openartifact-blob-v1-"+id] = data
	body, err := OpenAt(t.Context(), store, id, 3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || string(got) != "def" {
		t.Fatalf("range = %q, %v", got, err)
	}
	if found, err := store.Exists(t.Context(), id); err != nil || !found {
		t.Fatalf("exists = %t, %v", found, err)
	}
	if n, err := store.GetSize(t.Context(), id); err != nil || n != int64(len(data)) {
		t.Fatalf("size = %d, %v", n, err)
	}
	if meta, err := store.GetMetadata(t.Context(), id); err != nil || meta["sha256"] != id || meta["_size"] != "6" {
		t.Fatalf("metadata = %v, %v", meta, err)
	}
	if fake.downloadGets != 1 {
		t.Fatalf("local operations caused %d downloads, want one", fake.downloadGets)
	}
	if _, _, err := store.List(t.Context(), "", 10); !errors.Is(err, ErrListNotSupported) {
		t.Fatalf("list claimed a complete remote inventory: %v", err)
	}
	if _, err := store.PresignURL(t.Context(), id, time.Minute); !errors.Is(err, ErrPresignNotSupported) {
		t.Fatalf("presign bypassed verified local reads: %v", err)
	}
}

func assertGitHubLocalFileReused(t *testing.T, store *GitHubActionsBlobStore, id, source string) {
	t.Helper()
	path, err := store.local.getBlobPath(id)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("verified bytes were copied instead of using FilesystemStore's file handoff")
	}
}
