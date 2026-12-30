// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package tiering

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/storage"
)

// downStore is a backend that cannot be reached: every read and its health
// check fail, and the reads are counted.
type downStore struct {
	failingStore

	reads *atomic.Int32
}

func (d downStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	d.reads.Add(1)

	return d.failingStore.Get(ctx, id)
}

func (d downStore) HealthCheck(context.Context) error { return errBackendDown }

// hangingStore is a backend whose health check blocks until its context ends,
// like a host that drops packets.
type hangingStore struct{ storage.BlobStore }

func (hangingStore) HealthCheck(ctx context.Context) error {
	<-ctx.Done()

	return ctx.Err()
}

// stuckStore is a backend whose health check ignores its context until release
// is closed, like a file system call on a stalled mount.
type stuckStore struct {
	storage.BlobStore

	probes  *atomic.Int32
	release chan struct{}
}

func (s stuckStore) HealthCheck(context.Context) error {
	s.probes.Add(1)
	<-s.release

	return nil
}

// unreadableStore is reachable, but refuses reads.
type unreadableStore struct{ storage.BlobStore }

func (unreadableStore) HealthCheck(context.Context) error { return nil }
func (unreadableStore) CheckRead(context.Context) error   { return errBackendDown }

// noPresignStore has the blob but cannot sign URLs.
type noPresignStore struct{ storage.BlobStore }

func (noPresignStore) PresignURL(context.Context, string, time.Duration) (string, error) {
	return "", storage.ErrPresignNotSupported
}

// tierDown makes the tier on backendID unreachable and returns its read counter.
func (r *rig) tierDown(backendID string) *atomic.Int32 {
	r.t.Helper()

	reads := &atomic.Int32{}
	r.replaceTier(backendID, func(c *Tier) {
		c.Store = downStore{failingStore{c.Store}, reads}

		if c.Primary() {
			r.reg.primary = c.Store
		}
	})

	return reads
}

// A blob on a cold tier does not depend on the primary store: every read of it
// works while the primary store is down, without waiting for it.
func TestStoreReadsColdBlobWhilePrimaryIsDown(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	data := []byte("lives on the cold tier")
	sha := r.addBlob(data, 0)

	r.moveCold(sha)
	r.restart()

	reads := r.tierDown("")

	r.mustReadable(sha, data)

	if n := reads.Load(); n != 0 {
		t.Errorf("the primary store was asked %d times for a blob placed elsewhere", n)
	}

	if n, err := r.store.GetSize(ctx, sha); err != nil || n != int64(len(data)) {
		t.Errorf("GetSize = %d, %v", n, err)
	}

	if ok, err := r.store.Exists(ctx, sha); err != nil || !ok {
		t.Errorf("Exists = %v, %v", ok, err)
	}

	if _, err := r.store.GetMetadata(ctx, sha); err != nil {
		t.Errorf("GetMetadata = %v", err)
	}
}

// A failing tier does not end the search: the bytes are served from any other
// tier that holds them, also when the placement is stale or cannot be read.
func TestStoreFallsBackToAnotherTierOnFailure(t *testing.T) {
	t.Parallel()

	data := []byte("a copy is reachable")

	for name, breakIt := range map[string]func(r *rig, sha string){
		"stale placement on the failing tier": func(r *rig, sha string) {
			r.db.blobs[sha].BackendID = ""
		},
		"database down as well": func(r *rig, _ string) {
			r.db.placementErr = errors.New("connection refused")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			sha := r.addBlob(data, 0)
			r.moveCold(sha)
			r.restart()
			breakIt(r, sha)
			r.tierDown("")

			r.mustReadable(sha, data)
		})
	}
}

// With the primary store down, a blob that no reachable tier holds is a
// failure, never a 404: clients take a 404 as "deleted".
func TestStoreReportsTheFailureWhenNoOtherTierHasTheBlob(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	sha := r.addBlob([]byte("only on the primary store"), 0)

	r.tierDown("")

	for _, tc := range []struct{ name, id string }{
		{"placed on the primary store", sha},
		{"unknown blob", "ab" + sha[2:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := r.store.Get(ctx, tc.id); !errors.Is(err, errBackendDown) || errors.Is(err, storage.ErrBlobNotFound) {
				t.Errorf("Get = %v, want the primary store's failure", err)
			}

			if ok, err := r.store.Exists(ctx, tc.id); !errors.Is(err, errBackendDown) || ok {
				t.Errorf("Exists = %v, %v; want the primary store's failure", ok, err)
			}
		})
	}
}

// A canceled caller ends the search instead of asking the remaining tiers.
func TestStoreStopsWhenTheCallerIsGone(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	sha := r.addBlob([]byte("nobody waits for it"), 0)
	reads := r.tierDown(testColdBackend)

	r.replaceTier("", func(c *Tier) { c.Store = failingStore{c.Store} })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := r.store.Get(ctx, sha); err == nil {
		t.Fatal("Get succeeded")
	}

	if n := reads.Load(); n != 0 {
		t.Errorf("another tier was asked %d times for a canceled read", n)
	}
}

// "Cannot sign URLs" is an answer of the tier that holds the blob, not a
// failure: callers stream instead, so it must reach them unchanged.
func TestStorePresignNotSupportedIsNotAFailure(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	sha := r.addBlob([]byte("streamed"), 0)
	r.moveCold(sha)
	r.restart()
	r.replaceTier(testColdBackend, func(c *Tier) { c.Store = noPresignStore{c.Store} })
	r.tierDown("")

	if _, err := r.store.PresignURL(context.Background(), sha, time.Minute); !errors.Is(err, storage.ErrPresignNotSupported) {
		t.Errorf("PresignURL = %v, want ErrPresignNotSupported", err)
	}
}

// A blob on the primary store costs one placement query per cache period, not
// one per read.
func TestStoreCachesPrimaryPlacement(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	data := []byte("read often")
	sha := r.addBlob(data, 0)

	r.mustReadable(sha, data)

	placementCalls := func() int {
		r.db.mu.Lock()
		defer r.db.mu.Unlock()

		return r.db.placementCalls
	}
	before := placementCalls()

	reads := r.tierDown(testColdBackend)

	r.mustReadable(sha, data)

	if n := reads.Load(); n != 0 {
		t.Errorf("the cold tier was asked %d times", n)
	}

	if n := placementCalls() - before; n != 0 {
		t.Errorf("the second read asked the database %d times", n)
	}
}

// slowStore answers a Get only once release is closed, whatever its context
// says, and reports the reader it opened then as closed.
type slowStore struct {
	storage.BlobStore

	release, closed chan struct{}
}

func (s slowStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	<-s.release

	rc, err := s.BlobStore.Get(ctx, id)

	return closeSignal{rc, s.closed}, err
}

type closeSignal struct {
	io.ReadCloser

	closed chan struct{}
}

func (c closeSignal) Close() error {
	close(c.closed)

	return c.ReadCloser.Close()
}

// Another replica moved the blob, but this one still remembers the primary
// store, which hangs: the read goes on to the tier the database names.
func TestStoreLeavesAHangingTierTheBlobMovedOff(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	data := []byte("moved by another replica")
	sha := r.addBlob(data, 0)
	hot := slowStore{r.hot, make(chan struct{}), make(chan struct{})}

	r.replaceTier("", func(c *Tier) { c.Store = hot })

	if _, err := r.cold.Put(context.Background(), bytes.NewReader(data), map[string]string{"sha256": sha}); err != nil {
		t.Fatalf("put on the cold tier: %v", err)
	}

	r.db.blobs[sha].BackendID = testColdBackend
	r.store.patience = 10 * time.Millisecond
	r.store.cachePut(sha, "")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		rc, err := r.store.Get(ctx, sha)
		if err == nil {
			err = rc.Close()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Get = %v", err)
		}
	case <-ctx.Done():
		t.Error("the read waited for the hanging tier")
	}

	if backend, ok := r.store.cacheGet(sha); !ok || backend != testColdBackend {
		t.Errorf("cached placement = %q, %v; want the cold tier", backend, ok)
	}

	close(hot.release)

	select {
	case <-hot.closed:
	case <-time.After(10 * time.Second):
		t.Error("the reader of the late answer was not closed")
	}
}

// blockedPlacementDB does not answer a placement query until its context ends.
type blockedPlacementDB struct {
	placementDB

	asked, canceled chan struct{}
}

func (b blockedPlacementDB) GetBlobPlacement(ctx context.Context, _ string) (string, int64, bool, error) {
	close(b.asked)
	<-ctx.Done()
	close(b.canceled)

	return "", 0, false, ctx.Err()
}

// The answer of a slow tier does not wait for a database that is slower still.
func TestStoreSlowTierAnswerDoesNotWaitForTheDatabase(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	data := []byte("slow tier, slower database")
	sha := r.addBlob(data, 0)
	hot := slowStore{r.hot, make(chan struct{}), make(chan struct{})}
	db := blockedPlacementDB{r.db, make(chan struct{}), make(chan struct{})}

	r.replaceTier("", func(c *Tier) { c.Store = hot })

	r.store.db = db
	r.store.patience = time.Millisecond
	r.store.cachePut(sha, "")

	go func() {
		<-db.asked
		close(hot.release)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rc, err := r.store.Get(ctx, sha)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}

	defer func() { _ = rc.Close() }()

	if ctx.Err() != nil {
		t.Error("the read waited for the database")
	}

	select {
	case <-db.canceled:
	case <-ctx.Done():
		t.Error("the placement query was not canceled")
	}

	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, data) {
		t.Errorf("read %q, %v", got, err)
	}
}

// A slow tier that still holds the blob is waited for.
func TestStoreWaitsForASlowTierThatHoldsTheBlob(t *testing.T) {
	t.Parallel()

	for name, placementErr := range map[string]error{
		"placed there":  nil,
		"database down": errors.New("connection refused"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			data := []byte("slow but there")
			sha := r.addBlob(data, 0)
			hot := slowStore{r.hot, make(chan struct{}), make(chan struct{})}

			r.replaceTier("", func(c *Tier) { c.Store = hot })

			r.db.placementErr = placementErr
			r.store.patience = time.Millisecond
			r.store.cachePut(sha, "")
			time.AfterFunc(50*time.Millisecond, func() { close(hot.release) })

			r.mustReadable(sha, data)
		})
	}
}

// Readiness: the server can serve downloads while any tier answers.
func TestStoreReadinessNeedsOneReachableTier(t *testing.T) {
	t.Parallel()

	check := func(r *rig, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		return storage.CheckHealth(ctx, r.store.Readiness())
	}

	t.Run("primary down, cold tier up", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.tierDown("")

		if err := check(r, time.Minute); err != nil {
			t.Errorf("not ready: %v", err)
		}

		if err := r.store.HealthCheck(context.Background()); err == nil {
			t.Error("HealthCheck hides the primary store's outage")
		}
	})

	t.Run("a hanging primary does not use up the time", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.replaceTier("", func(c *Tier) { c.Store = hangingStore{c.Store} })

		if err := check(r, time.Minute); err != nil {
			t.Errorf("not ready: %v", err)
		}
	})

	t.Run("every tier down", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.tierDown("")
		r.tierDown(testColdBackend)

		if err := check(r, time.Minute); !errors.Is(err, errBackendDown) {
			t.Errorf("check = %v, want the outage", err)
		}
	})

	t.Run("a tier that is up but refuses reads does not count", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.tierDown("")
		r.replaceTier(testColdBackend, func(c *Tier) { c.Store = unreadableStore{c.Store} })

		if err := check(r, time.Minute); !errors.Is(err, errBackendDown) {
			t.Errorf("check = %v, want the outage", err)
		}
	})

	t.Run("a tier that cannot be probed proves nothing", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.tierDown("")
		r.replaceTier(testColdBackend, func(c *Tier) { c.Store = struct{ storage.BlobStore }{c.Store} })

		if err := check(r, time.Minute); !errors.Is(err, errBackendDown) {
			t.Errorf("check = %v, want the primary store's outage", err)
		}
	})

	t.Run("without a cold tier only the primary counts", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.tierDown("")

		primary, _ := r.reg.Snapshot().ByBackend("")
		r.reg.snap.Store(newSnapshot([]*Tier{primary}))

		if err := check(r, time.Minute); !errors.Is(err, errBackendDown) {
			t.Errorf("check = %v, want the primary store's outage", err)
		}
	})
}

// A probe that ignores its context neither outlives the caller's deadline nor
// is started again while it still runs.
func TestStoreReadinessWithStuckProbe(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	probes, release := &atomic.Int32{}, make(chan struct{})

	r.tierDown("")
	r.replaceTier(testColdBackend, func(c *Tier) { c.Store = stuckStore{c.Store, probes, release} })

	ready := r.store.Readiness()
	check := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		done := make(chan error, 1)
		go func() { done <- storage.CheckHealth(ctx, ready) }()

		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the check outlived its deadline")

			return nil
		}
	}

	for range 3 {
		if err := check(50 * time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("check = %v, want the deadline", err)
		}
	}

	if n := probes.Load(); n != 1 {
		t.Errorf("%d probes were started, want 1", n)
	}

	close(release)

	if err := check(time.Minute); err != nil {
		t.Errorf("not ready after the backend recovered: %v", err)
	}
}
