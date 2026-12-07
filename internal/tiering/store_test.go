// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package tiering

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/storage"
)

// TestSingleGitHubCacheTierLooksUpLocally pins that an upload lookup against the
// GitHub Actions cache never reaches the remote cache, as it would through Exists.
func TestSingleGitHubCacheTierLooksUpLocally(t *testing.T) {
	var connections atomic.Int32

	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	t.Setenv("ACTIONS_RESULTS_URL", server.URL)
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "test-runtime-secret")
	t.Setenv("ACTIONS_RUNTIME_TOKEN_FILE", "")
	t.Setenv("ACTIONS_CACHE_MODE", "")

	primary, err := storage.NewBlobStore(storage.StorageConfig{
		Type: "github-actions", Path: t.TempDir(), SpoolPath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	data := []byte("local to the job")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	if _, err := primary.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": sha}); err != nil {
		t.Fatal(err)
	}

	store := NewStore(NewRegistry(nil, primary, storage.StorageConfig{}, nil), nil, nil, nil, nil)

	if id, found, err := store.ExistsBySHA256(t.Context(), sha); err != nil || !found || id != sha {
		t.Fatalf("local lookup = %q, %t, %v; want %q, true", id, found, err, sha)
	}

	if id, found, err := store.ExistsBySHA256(t.Context(), strings.Repeat("a", 64)); err != nil || found || id != "" {
		t.Fatalf("missing lookup = %q, %t, %v; want a local miss", id, found, err)
	}

	if n := connections.Load(); n != 0 {
		t.Fatalf("upload lookup opened %d connections to the remote cache", n)
	}
}

// TestSingleFilesystemTierKeepsDigestLookup pins that a filesystem primary
// answers an upload lookup by the digest as a blob ID, as before the GitHub
// Actions backend: a blob stored under another ID is not resolved to it.
func TestSingleFilesystemTierKeepsDigestLookup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	primary, err := storage.NewBlobStore(storage.StorageConfig{Type: "filesystem", Path: dir})
	if err != nil {
		t.Fatal(err)
	}

	store := NewStore(NewRegistry(nil, primary, storage.StorageConfig{}, nil), nil, nil, nil, nil)

	// Stored by its digest: found under that ID.
	data := []byte("content addressed")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	if _, err := primary.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": sha}); err != nil {
		t.Fatal(err)
	}

	if id, found, err := store.ExistsBySHA256(t.Context(), sha); err != nil || !found || id != sha {
		t.Fatalf("lookup by digest = %q, %t, %v; want %q, true", id, found, err, sha)
	}

	// Stored by an older version under an ID that is not its digest: the
	// filesystem store resolves it through its alias index, the tiered store
	// does not.
	legacyData := []byte("stored under another id")
	legacySum := sha256.Sum256(legacyData)
	legacySHA := hex.EncodeToString(legacySum[:])
	legacyID := strings.Repeat("cd", 32)
	blobPath := filepath.Join(dir, legacyID[:2], legacyID[2:])

	if err := os.MkdirAll(filepath.Dir(blobPath), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(blobPath, legacyData, 0o600); err != nil {
		t.Fatal(err)
	}

	meta, _ := json.Marshal(map[string]string{"sha256": legacyID, "_sha256": legacySHA})
	if err := os.WriteFile(blobPath+".meta", meta, 0o600); err != nil {
		t.Fatal(err)
	}

	// The alias index is built in the background by the first miss; wait until
	// the filesystem store resolves the alias, then compare.
	deadline := time.Now().Add(10 * time.Second)

	for {
		id, found, err := primary.ExistsBySHA256(t.Context(), legacySHA)
		if err != nil {
			t.Fatal(err)
		}

		if found {
			if id != legacyID {
				t.Fatalf("filesystem alias = %q, want %q", id, legacyID)
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatal("filesystem alias index was not built in time")
		}

		time.Sleep(5 * time.Millisecond)
	}

	if id, found, err := store.ExistsBySHA256(t.Context(), legacySHA); err != nil || found || id != "" {
		t.Fatalf("tiered lookup of an aliased blob = %q, %t, %v; want a miss", id, found, err)
	}
}

// moveTo puts the blob on the cold tier through the real mover.
func (r *rig) moveCold(sha string) {
	r.t.Helper()

	if out, err := r.mover.Move(context.Background(), sha, testColdBackend, "test"); err != nil || out != OutcomeMoved {
		r.t.Fatalf("move to cold = %v, %v", out, err)
	}

	r.sweep()
}

func TestStoreReadsAreTransparentAcrossTiers(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	data := []byte("served from wherever it lives")
	sha := r.addBlob(data, 0)

	r.moveCold(sha)
	r.restart() // cold caches, nothing remembers where the blob is

	r.mustReadable(sha, data)

	if n, err := r.store.GetSize(ctx, sha); err != nil || n != int64(len(data)) {
		t.Errorf("GetSize = %d, %v", n, err)
	}

	if ok, err := r.store.Exists(ctx, sha); err != nil || !ok {
		t.Errorf("Exists = %v, %v", ok, err)
	}

	if id, ok, err := r.store.ExistsBySHA256(ctx, sha); err != nil || !ok || id != sha {
		t.Errorf("ExistsBySHA256 = %q, %v, %v", id, ok, err)
	}

	if _, err := r.store.GetMetadata(ctx, sha); err != nil {
		t.Errorf("GetMetadata = %v", err)
	}

	if ok, err := r.store.Exists(ctx, "ab"+sha[2:]); err != nil || ok {
		t.Errorf("Exists(unknown) = %v, %v; want false, nil", ok, err)
	}

	if _, err := r.store.Get(ctx, "ab"+sha[2:]); !errors.Is(err, storage.ErrBlobNotFound) {
		t.Errorf("Get(unknown) = %v, want ErrBlobNotFound", err)
	}
}

// A blob whose bytes sit on a tier the database does not name (a placement flip
// the store has not seen, or an unreachable database) is still found.
func TestStoreFindsBytesWhenPlacementIsStale(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	data := []byte("placement says hot, bytes say cold")
	sha := r.addBlob(data, 0)

	r.moveCold(sha)

	r.db.mu.Lock()
	r.db.blobs[sha].BackendID = "" // stale: bytes are only on cold
	r.db.mu.Unlock()
	r.restart()

	r.mustReadable(sha, data)
}

func TestStorePutLandsOnPlacementTier(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	data := []byte("uploaded twice")
	sha := r.addBlob(data, 0)

	r.moveCold(sha)

	// Re-upload of a cold-placed blob must not create a second (hot) copy.
	if _, err := r.store.Put(ctx, bytes.NewReader(data), map[string]string{"sha256": sha}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if hot, cold, placement := r.where(sha); hot || !cold || placement != testColdBackend {
		t.Errorf("after re-upload: hot=%v cold=%v placement=%q", hot, cold, placement)
	}

	// A new blob lands on the primary store.
	fresh := []byte("brand new")

	newSha, err := r.store.Put(ctx, bytes.NewReader(fresh), nil)
	if err != nil {
		t.Fatal(err)
	}

	if hot, cold, _ := r.where(newSha); !hot || cold {
		t.Errorf("new blob: hot=%v cold=%v; want primary only", hot, cold)
	}
}

func TestStoreDeleteRemovesEveryCopy(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	sha := r.addBlob([]byte("to be deleted"), 0)

	r.mover.fault = func(step string) error {
		if step == stepFlipped {
			return errInjectedCrash // leaves a copy on both tiers
		}

		return nil
	}

	if _, err := r.mover.Move(ctx, sha, testColdBackend, "test"); !errors.Is(err, errInjectedCrash) {
		t.Fatalf("Move = %v", err)
	}

	if hot, cold, _ := r.where(sha); !hot || !cold {
		t.Fatalf("setup: want a copy on both tiers, hot=%v cold=%v", hot, cold)
	}

	if err := r.store.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if hot, cold, _ := r.where(sha); hot || cold {
		t.Errorf("copies left after delete: hot=%v cold=%v", hot, cold)
	}

	if err := r.store.Delete(ctx, sha); err != nil {
		t.Errorf("deleting an absent blob = %v, want nil", err)
	}
}

func TestStoreListWalksEveryTier(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()

	var want []string

	for _, s := range []string{"one", "two", "three", "four", "five"} {
		want = append(want, r.addBlob([]byte("list "+s), 0))
	}

	r.moveCold(want[0])
	r.moveCold(want[1])

	var got []string

	token := ""

	for range 20 {
		ids, next, err := r.store.List(ctx, token, 2)
		if err != nil {
			t.Fatalf("List: %v", err)
		}

		got = append(got, ids...)

		if token = next; token == "" {
			break
		}
	}

	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("List returned %v, want %v", got, want)
	}
}

func TestStoreRecordsAccessOnlyForMarkedReads(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()
	sha := r.addBlob([]byte("downloaded"), 0)

	tracker := NewAccessTracker(r.db, time.Hour, nil)
	r.store = NewStore(r.reg, r.db, tracker, nil, nil)

	read := func(ctx context.Context) {
		rc, err := r.store.Get(ctx, sha)
		if err != nil {
			t.Fatal(err)
		}

		_ = rc.Close()
	}

	read(ctx) // background read: not a download

	if tracker.Pending() != 0 {
		t.Fatalf("unmarked read was recorded")
	}

	read(storage.WithAccessTracking(ctx))

	if tracker.Pending() != 1 {
		t.Fatalf("marked read pending = %d, want 1", tracker.Pending())
	}

	if err := tracker.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	if _, ok := r.db.touched[sha]; !ok || tracker.Pending() != 0 {
		t.Errorf("flush did not persist the access (touched=%v pending=%d)", r.db.touched, tracker.Pending())
	}
}

// The store probes the primary tier only: it is where blobs land, and a tier
// backend has its own test action.
func TestStoreHealthCheckProbesThePrimary(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	ctx := context.Background()

	if err := r.store.HealthCheck(ctx); err != nil {
		t.Fatalf("healthy rig: %v", err)
	}

	if err := os.RemoveAll(r.coldDir); err != nil {
		t.Fatal(err)
	}

	if err := r.store.HealthCheck(ctx); err != nil {
		t.Errorf("a missing cold tier fails the primary check: %v", err)
	}

	if err := os.RemoveAll(r.hotDir); err != nil {
		t.Fatal(err)
	}

	if err := r.store.HealthCheck(ctx); err == nil {
		t.Error("a missing primary directory passed the check")
	}
}
