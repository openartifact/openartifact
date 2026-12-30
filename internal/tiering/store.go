// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package tiering

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// placementCacheTTL bounds how long a cached placement is trusted. A stale
	// entry can only cause a miss on the cached tier (blobs are content
	// addressed, so bytes found anywhere are the right bytes); the miss falls
	// back to the authoritative placement.
	placementCacheTTL = time.Minute
	// placementCacheMax caps the cache; it is cleared when full.
	placementCacheMax = 20000
	// cachedTierPatience is how long a read waits for the cached tier before it
	// checks with the database that the blob is still placed there.
	cachedTierPatience = time.Second
	// registryRetryInterval rate-limits on-demand registry reloads triggered by
	// a placement on a tier this replica does not know yet.
	registryRetryInterval = 5 * time.Second
	// settleTimeout bounds the placement re-check after a write. It runs on a
	// context detached from the caller's: an upload abandoned by its client
	// right after the bytes landed must still have a stray copy queued.
	settleTimeout = 30 * time.Second
)

// placementDB is the database side the tiered store needs: placement reads, and
// the deferred-deletion queue a write that raced a placement flip uses to retire
// its copy (see Store.settleWrite).
type placementDB interface {
	GetBlobPlacement(ctx context.Context, sha256 string) (backendID string, size int64, found bool, err error)
	WithBlobLock(ctx context.Context, sha256 string, fn func(ctx context.Context) error) error
	// EnqueueBlobDeletion queues the copy on backendID ("" = primary store) of
	// sha256 for deferred deletion.
	EnqueueBlobDeletion(ctx context.Context, sha256, backendID string) error
}

// Store is a storage.BlobStore over every tier. Reads resolve the tier holding
// a blob transparently; writes go to the tier the blob is already placed on (the
// primary store for new blobs); deletes remove every copy. With only the
// primary tier configured it forwards straight to the primary store.
//
// It also forwards the optional presign and staging capabilities of the primary
// store (client-direct uploads always land on the primary tier).
type Store struct {
	storage.StagingForwarder

	reg     *Registry
	db      placementDB
	tracker *AccessTracker
	log     *logger.Logger
	metrics *metrics.Registry

	cacheMu sync.Mutex
	cache   map[string]placementEntry

	reloadMu   sync.Mutex
	lastReload time.Time

	patience time.Duration // cachedTierPatience, shorter in tests
}

type placementEntry struct {
	backend string
	at      time.Time
}

var (
	_ storage.BlobStore             = (*Store)(nil)
	_ storage.Presigner             = (*Store)(nil)
	_ storage.StagingStore          = (*Store)(nil)
	_ storage.MultipartStagingStore = (*Store)(nil)
	_ storage.UploadStore           = (*Store)(nil)
)

// NewStore creates the tiered store. tracker and reg may be nil.
func NewStore(reg *Registry, db placementDB, tracker *AccessTracker, m *metrics.Registry, log *logger.Logger) *Store {
	return &Store{
		StagingForwarder: storage.NewStagingForwarder(reg.Primary),
		reg:              reg,
		db:               db,
		tracker:          tracker,
		metrics:          m,
		log:              log,
		cache:            map[string]placementEntry{},
		patience:         cachedTierPatience,
	}
}

// cacheGet returns the backend sha was last found on ("" = the primary store).
func (s *Store) cacheGet(sha string) (string, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	e, ok := s.cache[sha]
	if !ok || time.Since(e.at) > placementCacheTTL {
		delete(s.cache, sha)

		return "", false
	}

	return e.backend, true
}

func (s *Store) cachePut(sha, backend string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	if len(s.cache) >= placementCacheMax {
		clear(s.cache)
	}

	s.cache[sha] = placementEntry{backend: backend, at: time.Now()}
}

// forget drops a cached placement (the mover calls it after a flip).
func (s *Store) forget(sha string) {
	s.cacheMu.Lock()
	delete(s.cache, sha)
	s.cacheMu.Unlock()
}

// resolveTier finds the tier for a backend id, reloading the registry once (rate
// limited) when the id is unknown to this replica.
func (s *Store) resolveTier(ctx context.Context, snap *Snapshot, backend string) (*Tier, *Snapshot) {
	if t, ok := snap.ByBackend(backend); ok {
		return t, snap
	}

	s.reloadMu.Lock()
	if time.Since(s.lastReload) > registryRetryInterval {
		s.lastReload = time.Now()
		s.reloadMu.Unlock()

		if err := s.reg.Refresh(ctx); err != nil && s.log != nil {
			s.log.Warnw("storage tier reload failed", "error", err)
		}
	} else {
		s.reloadMu.Unlock()
	}

	snap = s.reg.Snapshot()
	t, _ := snap.ByBackend(backend)

	return t, snap
}

func (s *Store) countRead(t *Tier) {
	if s.metrics != nil {
		s.metrics.TierReadsTotal.WithLabelValues(t.Name).Inc()
	}
}

func (s *Store) touch(ctx context.Context, sha string) {
	// Access times only feed idle-based policies and promote-on-read, which
	// need a cold tier to act on; without one reads stay free of bookkeeping.
	if s.tracker != nil && storage.AccessTracked(ctx) && s.reg.Snapshot().HasCold() {
		s.tracker.Touch(sha)
	}
}

// onTiers runs fn against the tier that holds id and returns its result with the
// tier that answered. It asks, in order: the cached tier, the authoritative
// placement from the database, the primary tier, then every other tier.
//
// A tier that does not have the blob, or that fails, only passes the question
// on: a blob is served as long as one reachable tier holds it, and a blob placed
// on another tier never waits for the primary store. See finalAnswer for the
// errors that end the search.
//
// "Not found" is only reported when every tier that could be asked said so: the
// first failure met along the way (the database, a backend, a placement on a
// tier this server cannot open) is returned instead of being masked as a missing
// blob, which clients would take as a 404.
func onTiers[T any](ctx context.Context, s *Store, id string, fn func(st storage.BlobStore) (T, error)) (T, *Tier, error) {
	var (
		zero   T
		failed error // the first failure that is not "not found"
	)

	snap := s.reg.Snapshot()

	if !snap.HasCold() {
		v, err := fn(snap.Primary().Store)

		return v, snap.Primary(), err
	}

	tried := map[string]bool{}

	// ask reports done when the search is over: t answered, or err is final.
	ask := func(t *Tier, read func(st storage.BlobStore) (T, error)) (T, bool, error) {
		tried[t.BackendID] = true

		v, err := read(t.Store)

		switch {
		case err == nil:
			s.cachePut(id, t.BackendID)

			return v, true, nil
		case errors.Is(err, storage.ErrBlobNotFound):
			return zero, false, nil
		case finalAnswer(ctx, err):
			return zero, true, err
		}

		if failed == nil {
			failed = fmt.Errorf("tier %s: %w", t.Name, err)
		}

		return zero, false, nil
	}

	if t := s.cachedTier(snap, id); t != nil {
		if v, done, err := ask(t, unlessMoved(ctx, s, t, id, fn)); done {
			return v, t, err
		}
	}

	t, snap, err := s.placement(ctx, snap, id)

	switch {
	case err != nil && ctx.Err() != nil:
		return zero, nil, err
	case err != nil && failed == nil:
		failed = err
	case t != nil && !tried[t.BackendID]:
		if v, done, err := ask(t, fn); done {
			return v, t, err
		}
	}

	// No row, a placement that just flipped, or a tier or database that failed:
	// the bytes can still be on any tier.
	for _, t := range append([]*Tier{snap.Primary()}, snap.Tiers...) {
		if tried[t.BackendID] || t.Store == nil {
			continue
		}

		if v, done, err := ask(t, fn); done {
			return v, t, err
		}
	}

	if failed != nil {
		return zero, nil, failed
	}

	return zero, nil, storage.ErrBlobNotFound
}

// unlessMoved wraps fn for the cached tier t. When t takes longer than
// s.patience and the database places id on another tier, the read gives up on t,
// so a tier that hangs does not hold up a blob that another replica moved off it.
// Reads that t answers in time cost no placement query.
func unlessMoved[T any](
	ctx context.Context, s *Store, t *Tier, id string, fn func(st storage.BlobStore) (T, error),
) func(st storage.BlobStore) (T, error) {
	type answer struct {
		v   T
		err error
	}

	return func(st storage.BlobStore) (T, error) {
		answers := make(chan answer, 1)

		go func() {
			v, err := fn(st)
			answers <- answer{v, err}
		}()

		timer := time.NewTimer(s.patience)
		defer timer.Stop()

		select {
		case a := <-answers:
			return a.v, a.err
		case <-timer.C:
		}

		// The lookup runs next to the read, so a slow database does not hold up
		// an answer of t.
		lookupCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		moved := make(chan bool, 1)

		go func() {
			backend, _, found, err := s.db.GetBlobPlacement(lookupCtx, id)
			moved <- err == nil && found && backend != t.BackendID
		}()

		select {
		case a := <-answers:
			return a.v, a.err
		case elsewhere := <-moved:
			if !elsewhere {
				a := <-answers

				return a.v, a.err
			}
		}

		s.forget(id)

		// A late answer is not used, but a reader it opened must be closed.
		go func() {
			if c, ok := any((<-answers).v).(io.Closer); ok {
				_ = c.Close()
			}
		}()

		var zero T

		return zero, fmt.Errorf("%w: no answer within %s, and the blob has moved", ErrTierUnavailable, s.patience)
	}
}

// cachedTier returns the usable tier id was last found on, nil when unknown.
func (s *Store) cachedTier(snap *Snapshot, id string) *Tier {
	backend, ok := s.cacheGet(id)
	if !ok {
		return nil
	}

	if t, known := snap.ByBackend(backend); known && t.Store != nil {
		return t
	}

	return nil
}

// finalAnswer reports an error no other tier can improve on: the caller is gone,
// the id is malformed, or the tier cannot sign URLs (callers then stream).
func finalAnswer(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, storage.ErrInvalidBlobID) || errors.Is(err, storage.ErrPresignNotSupported)
}

// placement returns the usable tier the database places id on, nil when the blob
// has no row, and the snapshot that knows the tier.
func (s *Store) placement(ctx context.Context, snap *Snapshot, id string) (*Tier, *Snapshot, error) {
	backend, _, found, err := s.db.GetBlobPlacement(ctx, id)
	if err != nil {
		return nil, snap, fmt.Errorf("read blob placement: %w", err)
	}

	if !found {
		return nil, snap, nil
	}

	t, snap := s.resolveTier(ctx, snap, backend)
	if t == nil || t.Store == nil {
		return nil, snap, fmt.Errorf("%w: blob %s is placed on a tier this server cannot open", ErrTierUnavailable, id)
	}

	return t, snap, nil
}

// Get implements storage.BlobStore.
func (s *Store) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	rc, t, err := onTiers(ctx, s, id, func(st storage.BlobStore) (io.ReadCloser, error) { return st.Get(ctx, id) })
	if err != nil {
		return nil, err
	}

	s.countRead(t)
	s.touch(ctx, id)

	return rc, nil
}

// GetFrom implements storage.RangeReader.
func (s *Store) GetFrom(ctx context.Context, id string, offset int64) (io.ReadCloser, error) {
	rc, t, err := onTiers(ctx, s, id, func(st storage.BlobStore) (io.ReadCloser, error) { return storage.OpenAt(ctx, st, id, offset) })
	if err != nil {
		return nil, err
	}

	s.countRead(t)
	s.touch(ctx, id)

	return rc, nil
}

// GetSize implements storage.BlobStore.
func (s *Store) GetSize(ctx context.Context, id string) (int64, error) {
	n, _, err := onTiers(ctx, s, id, func(st storage.BlobStore) (int64, error) { return st.GetSize(ctx, id) })

	return n, err
}

// GetMetadata implements storage.BlobStore.
func (s *Store) GetMetadata(ctx context.Context, id string) (map[string]string, error) {
	m, _, err := onTiers(ctx, s, id, func(st storage.BlobStore) (map[string]string, error) { return st.GetMetadata(ctx, id) })

	return m, err
}

// Exists implements storage.BlobStore: a blob exists when any tier holds it.
func (s *Store) Exists(ctx context.Context, id string) (bool, error) {
	ok, _, err := onTiers(ctx, s, id, func(st storage.BlobStore) (bool, error) {
		found, err := st.Exists(ctx, id)
		if err == nil && !found {
			return false, storage.ErrBlobNotFound
		}

		return found, err
	})
	if errors.Is(err, storage.ErrBlobNotFound) {
		return false, nil
	}

	return ok, err
}

// ExistsBySHA256 implements storage.BlobStore. It is the question of an upload
// ("must I store these bytes?"), so for a blob without a row only a copy on the
// primary tier counts, where the row the upload creates will place it; see
// existsUnplaced.
func (s *Store) ExistsBySHA256(ctx context.Context, sha string) (string, bool, error) {
	// The GitHub Actions cache answers an upload lookup from its local copy only;
	// Exists would download a missing blob from the remote cache. Every other
	// backend keeps the tier-wide answer below, whose ID is the digest itself.
	if snap := s.reg.Snapshot(); !snap.HasCold() {
		if cache, ok := snap.Primary().Store.(*storage.GitHubActionsBlobStore); ok {
			return cache.ExistsBySHA256(ctx, sha)
		}
	}

	exists := s.Exists

	if s.reg.Snapshot().HasCold() && storage.ValidateBlobID(sha) == nil {
		_, _, placed, err := s.db.GetBlobPlacement(ctx, sha)
		if err != nil {
			return "", false, fmt.Errorf("read blob placement: %w", err)
		}

		if !placed {
			exists = s.existsUnplaced
		}
	}

	ok, err := exists(ctx, sha)
	if err != nil || !ok {
		return "", false, err
	}

	return sha, true, nil
}

// existsUnplaced reports whether the primary tier holds sha, a blob without a
// row. Only the primary tier counts: a deleted blob whose bytes wait for the end
// of the grace period can still be on another tier, but a new row would not say
// so and the tier would look unused.
//
// Such a copy is queued for deletion on its own, because the queued deletion of
// the whole blob is dropped once the blob has a row again. It is queued only
// when the primary tier has the bytes, so never before they are written there:
// an upload that has to write them asks again afterwards (storage.CommitBlobs).
// A tier that cannot be asked does not fail the upload.
func (s *Store) existsUnplaced(ctx context.Context, sha string) (bool, error) {
	snap := s.reg.Snapshot()

	ok, err := snap.Primary().Store.Exists(ctx, sha)
	if err != nil || !ok {
		return ok, err //nolint:wrapcheck // the primary store's own answer
	}

	for _, t := range snap.Tiers {
		if t.Primary() || t.Store == nil {
			continue
		}

		tierCtx, cancel := context.WithTimeout(ctx, s.patience)
		found, err := t.Store.Exists(tierCtx, sha)

		cancel()

		if err != nil {
			if s.log != nil {
				s.log.Warnw("could not look for an old copy of an uploaded blob", "blob", sha, "tier", t.Name, "error", err)
			}

			continue
		}

		if !found {
			continue
		}

		s.forget(sha)

		if err := s.db.EnqueueBlobDeletion(ctx, sha, t.BackendID); err != nil {
			return false, fmt.Errorf("queue the old copy of blob %s on tier %s for deletion: %w", sha, t.Name, err)
		}
	}

	return true, nil
}

// PresignURL implements storage.BlobStore: the URL is signed by the tier that
// holds the blob; tiers that cannot presign answer ErrPresignNotSupported.
func (s *Store) PresignURL(ctx context.Context, sha string, ttl time.Duration) (string, error) {
	u, t, err := onTiers(ctx, s, sha, func(st storage.BlobStore) (string, error) {
		url, err := st.PresignURL(ctx, sha, ttl)
		if err != nil {
			return "", err
		}

		return url, s.requireExists(ctx, st, sha)
	})
	if err == nil {
		s.countRead(t)
		s.touch(ctx, sha)
	}

	return u, err
}

// PresignGet implements storage.Presigner.
func (s *Store) PresignGet(ctx context.Context, sha string, ttl time.Duration, opts storage.PresignGetOptions) (string, error) {
	u, t, err := onTiers(ctx, s, sha, func(st storage.BlobStore) (string, error) {
		p, ok := st.(storage.Presigner)
		if !ok {
			return "", storage.ErrPresignNotSupported
		}

		url, err := p.PresignGet(ctx, sha, ttl, opts)
		if err != nil {
			return "", err
		}

		return url, s.requireExists(ctx, st, sha)
	})
	if err == nil {
		s.countRead(t)
		s.touch(ctx, sha)
	}

	return u, err
}

// requireExists turns "signed a URL for an object this tier does not hold" into
// ErrBlobNotFound, so onTiers keeps looking: signing alone proves nothing.
func (s *Store) requireExists(ctx context.Context, st storage.BlobStore, sha string) error {
	if !s.reg.Snapshot().HasCold() {
		return nil
	}

	ok, err := st.Exists(ctx, sha)
	if err != nil {
		return fmt.Errorf("check blob before signing: %w", err)
	}

	if !ok {
		return storage.ErrBlobNotFound
	}

	return nil
}

// Put implements storage.BlobStore. A blob that already has a row is written
// to the tier it is placed on (an existing copy is left untouched by every
// backend), so a re-upload never creates a second copy; anything else lands on
// the primary tier.
//
// The placement is read before the write, and a write can be slow, so a move of
// the same blob may flip the placement in between (the per-blob lock the
// uploaders hold serializes the flip against them, but not every caller holds
// it). settleWrite therefore re-reads the placement once the bytes are in
// place and queues the copy this call wrote for deferred deletion when it no
// longer is the placement: no write, locked or not, leaves a copy behind a flip
// that nothing is going to remove.
func (s *Store) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	snap := s.reg.Snapshot()
	primary := snap.Primary()

	if !snap.HasCold() {
		return primary.Store.Put(ctx, data, metadata)
	}

	target, err := s.placedTier(ctx, snap, metadata["sha256"])
	if err != nil {
		return "", err
	}

	id, err := target.Store.Put(ctx, data, metadata)
	if err != nil {
		return "", err //nolint:wrapcheck // backend errors (digest mismatch, ...) are matched by callers
	}

	if err := s.settleWrite(ctx, id, target); err != nil {
		return "", err
	}

	return id, nil
}

// placedTier is the tier a write of sha belongs on: the tier the blob is placed
// on when it has a row there, the primary tier otherwise (a new blob, an
// unknown sha, or a placement that could not be read: settleWrite re-checks it
// after the write).
func (s *Store) placedTier(ctx context.Context, snap *Snapshot, sha string) (*Tier, error) {
	if storage.ValidateBlobID(sha) == nil {
		if backend, _, found, err := s.db.GetBlobPlacement(ctx, sha); err == nil && found && backend != "" {
			t, _ := s.resolveTier(ctx, snap, backend)

			if t == nil || t.Store == nil {
				return nil, fmt.Errorf("%w: blob %s is placed on a tier this server cannot open", ErrTierUnavailable, sha)
			}

			return t, nil
		}
	}

	return snap.Primary(), nil
}

// settleWrite closes the window between reading a blob's placement and writing
// its bytes. Called after a write of sha to the tier `written` succeeded, it
// re-reads the placement: when the blob has a row that now points somewhere
// else (a move flipped it meanwhile) the copy just written is a stray, and it
// is queued for deferred deletion on `written`'s backend, the same queue the
// mover uses for the source copy of a move. The sweeper re-checks the placement
// under the per-blob lock before it deletes anything, so queuing needs no lock
// here (the caller may already hold it) and a placement that points back at the
// tier keeps its bytes.
//
// A blob without a row is a new upload: the row will be created with the
// primary placement, so nothing is stray. An error is returned when the
// placement cannot be verified or the copy cannot be queued, so the caller
// fails the upload instead of leaving an unaccounted copy.
func (s *Store) settleWrite(ctx context.Context, sha string, written *Tier) error {
	if storage.ValidateBlobID(sha) != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()

	placed, _, found, err := s.db.GetBlobPlacement(ctx, sha)
	if err != nil {
		return fmt.Errorf("verify placement of blob %s after write: %w", sha, err)
	}

	if !found || placed == written.BackendID {
		return nil
	}

	s.forget(sha)

	if err := s.db.EnqueueBlobDeletion(ctx, sha, written.BackendID); err != nil {
		return fmt.Errorf("queue stray copy of blob %s on tier %s for deletion: %w", sha, written.Name, err)
	}

	if s.log != nil {
		s.log.Infow("a write raced a tier move; its copy is queued for deletion", "blob", sha, "tier", written.Name)
	}

	return nil
}

// Delete implements storage.BlobStore: every tier's copy is removed. A failure
// on the primary store or on the tier the blob is placed on is returned (the
// caller keeps its row and retries). A blob without a placement row (the
// deletion sweeper runs after the row was dropped) may have its only copy on any
// tier, so there every failure is returned and the sweeper retries; swallowing
// one would orphan the bytes for good. With a known placement a failure on
// another tier is logged only: a stray copy there is queued for deletion on its
// own, and an unreachable tier must not make unrelated deletes fail.
func (s *Store) Delete(ctx context.Context, id string) error {
	snap := s.reg.Snapshot()
	primary := snap.Primary()

	if !snap.HasCold() {
		return primary.Store.Delete(ctx, id)
	}

	placed, _, found, perr := s.db.GetBlobPlacement(ctx, id)
	s.forget(id)

	if perr == nil && found && placed != "" {
		// A tier created on another replica may not be in this snapshot yet.
		// Deleting without touching it would orphan the bytes (the caller
		// removes the row on success), so resolve it or keep the row.
		t, cur := s.resolveTier(ctx, snap, placed)
		if t == nil {
			return fmt.Errorf("%w: blob %s is placed on a tier this server does not know", ErrTierUnavailable, id)
		}

		snap = cur
	}

	var errs []error

	for _, t := range snap.Tiers {
		if t.Store == nil {
			// Without a row the only copy may be on this tier.
			if perr != nil || !found || t.BackendID == placed {
				errs = append(errs, fmt.Errorf("%w: %s", ErrTierUnavailable, t.Name))
			}

			continue
		}

		err := t.Store.Delete(ctx, id)
		if err == nil || errors.Is(err, storage.ErrBlobNotFound) {
			continue
		}

		if t.Primary() || perr != nil || !found || t.BackendID == placed {
			errs = append(errs, fmt.Errorf("delete from tier %s: %w", t.Name, err))

			continue
		}

		if s.log != nil {
			s.log.Warnw("could not delete blob copy from tier", "blob", id, "tier", t.Name, "error", err)
		}
	}

	return errors.Join(errs...)
}

// DeleteCopy removes the copy of id held by the tier on backendID ("" = the
// primary store) and no other. The blob deletion sweeper uses it to finish
// retiring the old copy of a blob a flip moved: the other tier's copy is the
// authoritative one. A copy that is already gone is storage.ErrBlobNotFound.
func (s *Store) DeleteCopy(ctx context.Context, backendID, id string) error {
	snap := s.reg.Snapshot()

	t, _ := s.resolveTier(ctx, snap, backendID)
	if t == nil || t.Store == nil {
		return fmt.Errorf("%w: backend %q", ErrTierUnavailable, backendID)
	}

	s.forget(id)

	return t.Store.Delete(ctx, id) //nolint:wrapcheck // ErrBlobNotFound is matched by the caller
}

// TierStores returns the stores of the usable tiers, primary first. The
// replication verify job lists each one separately: List concatenates the
// tiers, so its ids are only ascending within one tier.
func (s *Store) TierStores() []storage.BlobStore {
	snap := s.reg.Snapshot()
	out := make([]storage.BlobStore, 0, len(snap.Tiers))

	for _, t := range snap.Tiers {
		if t.Store != nil {
			out = append(out, t.Store)
		}
	}

	return out
}

// List implements storage.BlobStore: it walks the tiers in order, primary first.
// A blob mid-move can appear once per tier. Tiers that cannot list are skipped,
// except the primary, whose ErrListNotSupported is returned. Backups do not use
// it: they enumerate the blobs table (see internal/backup).
func (s *Store) List(ctx context.Context, token string, limit int) ([]string, string, error) {
	snap := s.reg.Snapshot()
	if !snap.HasCold() {
		return snap.Primary().Store.List(ctx, token, limit)
	}

	idx, inner := 0, ""

	if token != "" {
		i, rest, ok := strings.Cut(token, ":")

		n, err := strconv.Atoi(i)
		if !ok || err != nil || n < 0 {
			return nil, "", fmt.Errorf("%w: bad list token", storage.ErrListNotSupported)
		}

		idx, inner = n, rest
	}

	for ; idx < len(snap.Tiers); idx, inner = idx+1, "" {
		t := snap.Tiers[idx]
		if t.Store == nil {
			continue
		}

		ids, next, err := t.Store.List(ctx, inner, limit)
		if errors.Is(err, storage.ErrListNotSupported) && !t.Primary() {
			continue
		}

		if err != nil {
			return nil, "", err //nolint:wrapcheck // sentinel errors (ErrListNotSupported) are matched by callers
		}

		switch {
		case next != "":
			return ids, strconv.Itoa(idx) + ":" + next, nil
		case idx+1 < len(snap.Tiers):
			return ids, strconv.Itoa(idx+1) + ":", nil
		default:
			return ids, "", nil
		}
	}

	return nil, "", nil
}

// PromoteStaging implements storage.StagingStore; the rest of the staging and
// multipart staging calls go to the primary store unchanged (see
// storage.StagingForwarder). The verified object becomes the blob on the tier
// the blob belongs on, like Put: the primary tier for a new blob, the tier it
// is placed on otherwise. Staging lives on the primary store,
// so a blob placed on a cold tier is not copied back onto the primary store: a
// cold tier that already holds it needs nothing (content addressing makes the
// bytes identical), one that lost it gets the staged bytes streamed in, still
// conditional on the verified version. Like Put, the promotion re-checks the
// placement afterwards (settleWrite), so a move that flipped the blob while the
// object was being promoted cannot leave a primary copy nothing removes.
func (s *Store) PromoteStaging(ctx context.Context, id, sha, version string, metadata map[string]string) error {
	st, ok := s.reg.Primary().(storage.StagingStore)
	if !ok {
		return storage.ErrPresignNotSupported
	}

	return s.promote(ctx, sha, metadata,
		func() error { return st.PromoteStaging(ctx, id, sha, version, metadata) },
		func() (io.ReadCloser, error) { return st.OpenStaging(ctx, id, version) })
}

// PromoteUpload implements storage.UploadStore; the rest of the upload calls go
// to the primary store unchanged. The completed upload becomes the blob on the
// tier it belongs on, exactly as PromoteStaging does for a staged object.
func (s *Store) PromoteUpload(ctx context.Context, id, sha, version string, metadata map[string]string) error {
	up, ok := s.reg.Primary().(storage.UploadStore)
	if !ok || !up.UploadsSupported() {
		return storage.ErrUploadsNotSupported
	}

	return s.promote(ctx, sha, metadata,
		func() error { return up.PromoteUpload(ctx, id, sha, version, metadata) },
		func() (io.ReadCloser, error) { return up.OpenUpload(ctx, id, version) })
}

// promote makes a verified object of the primary store (staged or uploaded) the
// blob sha: promoteOnPrimary links or copies it in place, open streams it to a
// cold tier.
func (s *Store) promote(
	ctx context.Context,
	sha string,
	metadata map[string]string,
	promoteOnPrimary func() error,
	open func() (io.ReadCloser, error),
) error {
	snap := s.reg.Snapshot()

	if !snap.HasCold() {
		return promoteOnPrimary()
	}

	target, err := s.placedTier(ctx, snap, sha)
	if err != nil {
		return err
	}

	if target.Primary() {
		err = promoteOnPrimary()
	} else {
		err = promoteToTier(ctx, open, target, sha, metadata)
	}

	if err != nil {
		return err
	}

	return s.settleWrite(ctx, sha, target)
}

// promoteToTier makes the verified object open reads the blob sha on a cold
// tier.
func promoteToTier(
	ctx context.Context,
	open func() (io.ReadCloser, error),
	target *Tier,
	sha string,
	metadata map[string]string,
) error {
	if ok, err := target.Store.Exists(ctx, sha); err != nil {
		return fmt.Errorf("check blob on tier %s: %w", target.Name, err)
	} else if ok {
		return nil
	}

	rc, err := open()
	if err != nil {
		return err //nolint:wrapcheck // ErrStagingNotFound and ErrStagingChanged are matched by callers
	}

	defer func() { _ = rc.Close() }()

	md := maps.Clone(metadata)
	if md == nil {
		md = map[string]string{}
	}

	md["sha256"] = sha

	if _, err := target.Store.Put(ctx, rc, md); err != nil {
		return fmt.Errorf("promote staging object to tier %s: %w", target.Name, err)
	}

	return nil
}

// HealthCheck probes the primary store: it is where new blobs land, and the
// tier stores of backend records are probed by their own test button.
func (s *Store) HealthCheck(ctx context.Context) error {
	return storage.CheckHealth(ctx, s.reg.Primary())
}

// Readiness returns the store as the readiness probe sees it: healthy while any
// tier that can be probed answers, because the blobs on that tier can be served.
// Taking every server replica out of rotation for an outage of the primary store
// would make those blobs unreachable too. HealthCheck still reports the outage.
func (s *Store) Readiness() storage.BlobStore {
	return &readiness{Store: s, slots: map[string]chan struct{}{}}
}

type readiness struct {
	*Store

	mu sync.Mutex
	// slots holds one probe slot per backend. A probe that ignores its context
	// (a stalled mount) keeps its slot, so later calls do not pile up on it.
	slots map[string]chan struct{}
}

// readChecker is implemented by stores whose health check also accepts a
// backend that is reachable but refuses reads.
type readChecker interface {
	CheckRead(ctx context.Context) error
}

// readProbe returns the check that shows t can serve blobs, nil when it has none.
func readProbe(t *Tier) func(ctx context.Context) error {
	switch st := t.Store.(type) {
	case readChecker:
		return st.CheckRead
	case storage.HealthChecker:
		return st.HealthCheck
	default:
		return nil
	}
}

func (r *readiness) slot(backendID string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	slot, ok := r.slots[backendID]
	if !ok {
		slot = make(chan struct{}, 1)
		r.slots[backendID] = slot
	}

	return slot
}

// HealthCheck probes the tiers at the same time, so one that hangs does not use
// up the time of the others, and returns with the first that answers, or when
// ctx ends.
func (r *readiness) HealthCheck(ctx context.Context) error {
	snap := r.reg.Snapshot()
	if !snap.HasCold() {
		return storage.CheckHealth(ctx, snap.Primary().Store)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan error, len(snap.Tiers))
	probes := 0

	for _, t := range snap.Tiers {
		probe := readProbe(t)
		if probe == nil {
			continue
		}

		probes++

		go func() {
			if err := inSlot(ctx, r.slot(t.BackendID), probe); err != nil {
				results <- fmt.Errorf("tier %s: %w", t.Name, err)

				return
			}

			results <- nil
		}()
	}

	var errs []error

	for range probes {
		select {
		case err := <-results:
			if err == nil {
				return nil
			}

			errs = append(errs, err)
		case <-ctx.Done():
			return errors.Join(append(errs, fmt.Errorf("probe storage tiers: %w", ctx.Err()))...)
		}
	}

	return errors.Join(errs...)
}

// inSlot runs probe once slot is free, and gives up waiting for it when ctx ends.
func inSlot(ctx context.Context, slot chan struct{}, probe func(ctx context.Context) error) error {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("previous probe still running: %w", ctx.Err())
	}

	defer func() { <-slot }()

	return probe(ctx)
}
