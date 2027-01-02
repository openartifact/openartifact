// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Notifier queues the metadata regeneration of replicated changes (the
// RegenQueue of the format's worker). It ignores the formats whose metadata is
// generated on read.
type Notifier interface {
	Notify(r Regen)
}

// OptionsStore is the part of the database Options needs.
type OptionsStore interface {
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	EnsureBlob(ctx context.Context, sha256 string, mediaType string, size int64) (string, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
}

// Options configures an Engine.
type Options struct {
	Store    *Store
	SQL      *sql.DB
	DB       OptionsStore
	Blobs    storage.BlobStore
	Log      *logger.Logger
	Webhooks webhook.Publisher
	Notify   Notifier
	Metrics  *Metrics
	// VEX receives the VEX decisions of the peers that are trusted with them,
	// fetched after a successful pull (nil: no VEX exchange).
	VEX VEXReceiver

	PollInterval       time.Duration
	BatchSize          int
	MaxBackoff         time.Duration
	RequestTimeout     time.Duration
	TombstoneRetention time.Duration
	// TrashDefaultDays is the server-wide trash retention applied to
	// repositories without their own (0: applied deletes are permanent).
	TrashDefaultDays int
	// SpoolDir is where blobs of peers are downloaded to, and where an
	// interrupted download waits to be resumed by the next pull (empty: a
	// directory under the OS temp dir). Give every instance its own.
	SpoolDir string
	// MaxPartialBytes caps the total size of the partial downloads kept in
	// the spool (0: DefaultMaxPartialBytes); the least recently written go first.
	MaxPartialBytes int64
	// MaxPartialAge discards a partial download untouched for this long
	// (0: DefaultMaxPartialAge).
	MaxPartialAge time.Duration
	// MaxClockSkew is how far ahead of the local clock the stamp of a peer's
	// change may be; a change beyond it is set aside until the local clock
	// catches up (0: DefaultMaxClockSkew).
	MaxClockSkew time.Duration
	// MaxBlobBytes refuses a blob of a peer larger than this (0: no limit
	// beyond the declared size of each blob being verified).
	MaxBlobBytes int64
}

// Engine applies the changes pulled from peers and runs the pull workers.
type Engine struct {
	Options

	instance uuid.UUID
	wake     chan struct{}
	spool    *spool
	// resumeBackoff is the pause before the first retry of an interrupted
	// blob transfer (0: defaultResumeBackoff).
	resumeBackoff time.Duration
	// codecFor resolves a repository format to its codec (nil: CodecFor);
	// tests wrap codecs through it.
	codecFor func(format string) (Codec, error)

	mu sync.Mutex
	// failures counts, per peer and unit, the pulls that failed on the unit
	// (see handleUnitError).
	failures map[string]int
}

// maxDepth bounds the chain of dependencies applied ahead of a unit (tag ->
// index -> manifests -> subject).
const maxDepth = 8

// NewEngine builds an engine; the instance identity is read from the database.
func NewEngine(ctx context.Context, o Options) (*Engine, error) {
	id, err := o.Store.InstanceID(ctx)
	if err != nil {
		return nil, err
	}

	if o.Log == nil {
		return nil, errEngineNoLogger
	}

	e := &Engine{
		Options: o, instance: id, wake: make(chan struct{}, 1),
		spool: newSpool(o.SpoolDir, o.MaxPartialBytes, o.MaxPartialAge),
	}

	if o.Metrics != nil {
		fn := e.spool.partialBytes
		o.Metrics.partialBytes.Store(&fn)
	}

	return e, nil
}

// Kick asks the worker to look for due peers now (after a peer was added or a
// resync requested on this replica).
func (e *Engine) Kick() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// outcome is the result of applying one log entry.
type outcome int

const (
	outcomeApplied outcome = iota
	outcomeSkipped
	outcomeDeferred
)

func (o outcome) label() string {
	switch o {
	case outcomeApplied:
		return "applied"
	case outcomeSkipped:
		return "skipped"
	default:
		return "deferred"
	}
}

// pullCtx is what applying a peer's entries needs, built once per pull.
type pullCtx struct {
	repo   *RepoInfo
	peer   *Peer
	client *Client
	codec  Codec
	// conflicts counts the local changes the pull superseded.
	conflicts int64
	// repair is set on a full pass and for the deferred units it may have left:
	// units that compare equal also get their missing local blobs refetched (see
	// repairBlobs).
	repair bool
	// pending holds the units whose local state is a local change about to
	// be superseded (see markConflict).
	pending map[string]struct{}
}

func (pc *pullCtx) markConflict(key string) {
	if pc.pending == nil {
		pc.pending = map[string]struct{}{}
	}

	pc.pending[key] = struct{}{}
}

// takeConflict reports and clears the mark of a unit.
func (pc *pullCtx) takeConflict(key string) bool {
	_, ok := pc.pending[key]
	delete(pc.pending, key)

	return ok
}

// deferError marks a unit that cannot be applied now but is not the peer's
// fault in general: it is set aside and retried on its own backoff.
type deferError struct {
	reason string
	err    error
}

func (d *deferError) Error() string { return d.reason + ": " + d.err.Error() }
func (d *deferError) Unwrap() error { return d.err }

func deferred(reason string, err error) error { return &deferError{reason: reason, err: err} }

// applyEntry applies one log entry of a peer. A newer state of the unit than
// the entry's is fetched and applied instead; an entry the local log already
// supersedes is skipped.
func (e *Engine) applyEntry(ctx context.Context, pc *pullCtx, entry Entry) (outcome, error) {
	if err := e.checkStamp(entry.Stamp); err != nil {
		return outcomeDeferred, err
	}

	if e.superseded(ctx, pc, entry) {
		if pc.repair && !entry.Tombstone {
			return e.repairBlobs(ctx, pc, entry)
		}

		return outcomeSkipped, nil
	}

	if entry.Tombstone {
		return e.applyDelete(ctx, pc, entry)
	}

	return e.applyFetched(ctx, pc, entry.UnitKey, 0)
}

// repairBlobs refetches the blobs of a unit the local log holds at exactly the
// peer's stamp whose bytes are gone from the local store (a resync of equal
// state). A unit that is locally newer is left alone.
func (e *Engine) repairBlobs(ctx context.Context, pc *pullCtx, entry Entry) (outcome, error) {
	local, err := e.Store.GetEntry(ctx, e.SQL, pc.repo.ID, entry.UnitKey)
	if err != nil || local.Tombstone || local.Stamp.Compare(entry.Stamp) != 0 {
		return outcomeSkipped, nil
	}

	content, err := pc.codec.Export(ctx, e.SQL, pc.repo.ID, entry.UnitKey)
	if err != nil || content == nil {
		return outcomeSkipped, nil
	}

	staged, err := e.stageBlobs(ctx, pc, entry.UnitKey, content.Blobs)
	if err != nil {
		return outcomeDeferred, err
	}

	defer cleanupStaged(staged)

	if len(staged) == 0 {
		return outcomeSkipped, nil
	}

	blobs, closeBlobs, err := blobSources(content.Blobs, staged)
	if err != nil {
		return 0, err
	}

	defer closeBlobs()

	err = storage.CommitBlobs(ctx, e.DB, e.Blobs, blobs, func(ctx context.Context, _ []string) error {
		_, err := e.recordBlobs(ctx, verifiedRefs(content.Blobs, staged))

		return err
	})
	if err != nil {
		if errors.Is(err, storage.ErrBlobGone) {
			return outcomeDeferred, deferred("blob_gone", err)
		}

		return 0, err
	}

	return outcomeApplied, nil
}

// blobSources turns the blobs of a unit into CommitBlobs sources: a staged
// blob is read from its temp file, any other (already in the local store) has
// no source and must still exist when the rows are committed. The temp files
// are opened once; the returned func closes them.
func blobSources(refs []BlobRef, staged []stagedBlob) ([]storage.Blob, func(), error) {
	files := make(map[string]*os.File, len(staged))

	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}

	for _, s := range staged {
		if _, ok := files[s.ref.SHA256]; ok {
			continue
		}

		f, err := os.Open(s.path)
		if err != nil {
			closeAll()

			return nil, nil, fmt.Errorf("open staged blob: %w", err)
		}

		files[s.ref.SHA256] = f
	}

	blobs := make([]storage.Blob, 0, len(refs))

	for _, ref := range refs {
		if f, ok := files[ref.SHA256]; ok {
			blobs = append(blobs, storage.SeekerBlob(ref.SHA256, f, nil))

			continue
		}

		blobs = append(blobs, storage.Blob{SHA256: ref.SHA256})
	}

	return blobs, closeAll, nil
}

// checkStamp refuses the stamp of a peer's change when it is outside what the
// repository's hybrid logical clock can absorb (see validateStamp): applying it
// would move the clock of the repository to the stamp's time for good. The unit
// is set aside, so a peer whose clock was only briefly ahead gets its changes
// applied once the local clock has caught up.
func (e *Engine) checkStamp(s Stamp) error {
	skew := e.MaxClockSkew
	if skew <= 0 {
		skew = DefaultMaxClockSkew
	}

	if err := validateStamp(s, time.Now(), skew); err != nil {
		return deferred("clock_skew", err)
	}

	return nil
}

// superseded reports whether the local log already holds the unit at or past
// the entry's stamp. A strictly newer local state that the entry's writer had
// not seen is a conflict, counted here: the entry is skipped, so no apply
// follows to count it.
func (e *Engine) superseded(ctx context.Context, pc *pullCtx, incoming Entry) bool {
	local, err := e.Store.GetEntry(ctx, e.SQL, pc.repo.ID, incoming.UnitKey)
	if err != nil {
		return false
	}

	if local.Stamp.Compare(incoming.Stamp) < 0 {
		return false
	}

	if isConflict(*local, incoming, e.instance) {
		e.addConflict(pc, incoming.UnitKey, "federation: peer change superseded by a newer local change (last writer wins)")
	}

	return true
}

// applyFetched fetches a unit's current state from the peer and applies it.
func (e *Engine) applyFetched(ctx context.Context, pc *pullCtx, key string, depth int) (outcome, error) {
	ur, err := pc.client.Unit(ctx, key)
	if errors.Is(err, ErrNotFound) {
		// Gone at the peer since the log page: a newer entry follows.
		return outcomeSkipped, nil
	}

	if errors.Is(err, ErrQuarantined) {
		return outcomeDeferred, deferred("quarantined", err)
	}

	if errors.Is(err, ErrNotReady) {
		return outcomeDeferred, deferred("not_ready", err)
	}

	if err != nil {
		return 0, err
	}

	if ur.Entry.UnitKey != key {
		return outcomeDeferred, deferred(
			"invalid_unit",
			fmt.Errorf("%w: asked for unit %s, the peer answered with %s", errUnitKeyMismatch, key, ur.Entry.UnitKey),
		)
	}

	if err := e.checkStamp(ur.Entry.Stamp); err != nil {
		return outcomeDeferred, err
	}

	if e.superseded(ctx, pc, ur.Entry) {
		if pc.repair && !ur.Entry.Tombstone {
			return e.repairBlobs(ctx, pc, ur.Entry)
		}

		return outcomeSkipped, nil
	}

	if ur.Entry.Tombstone || ur.Content == nil {
		return e.applyDelete(ctx, pc, ur.Entry)
	}

	return e.applyLive(ctx, pc, ur, depth)
}

// ensureDeps applies the units a unit depends on that the local log lacks.
func (e *Engine) ensureDeps(ctx context.Context, pc *pullCtx, content *Content, depth int) error {
	if len(content.Deps) == 0 {
		return nil
	}

	if depth >= maxDepth {
		return deferred("dependency_depth", errDependencyDepth)
	}

	for _, dep := range content.Deps {
		local, err := e.Store.GetEntry(ctx, e.SQL, pc.repo.ID, dep)
		if err == nil && !local.Tombstone {
			continue
		}

		if err == nil && local.Tombstone {
			return deferred("dependency_deleted", fmt.Errorf("%w: %s", errDependencyDeleted, dep))
		}

		if !errors.Is(err, ErrNotFound) {
			return err
		}

		res, err := e.applyFetched(ctx, pc, dep, depth+1)
		if err != nil {
			return err
		}

		if res == outcomeSkipped {
			return deferred("dependency_missing", fmt.Errorf("%w: %s", errDependencyMissing, dep))
		}
	}

	return nil
}

// stagedBlob is a blob downloaded from the peer and verified, waiting in a
// temp file for the commit. size is the number of bytes that were received and
// hashed, not what the peer declared.
type stagedBlob struct {
	ref  BlobRef
	path string
	size int64
}

// emptyBlobSHA256 is the digest of the empty blob, the only blob a peer may
// declare with size 0.
const emptyBlobSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// checkBlob refuses a blob reference whose declared size cannot be right or is
// over the limit: the size bounds the download, so a peer must not get to leave
// it open (a size of 0 for anything but the empty blob) or choose an absurd one.
func (e *Engine) checkBlob(ref BlobRef) error {
	if err := storage.ValidateBlobID(ref.SHA256); err != nil {
		return deferred("invalid_blob", err)
	}

	if ref.Size < 0 || (ref.Size == 0 && ref.SHA256 != emptyBlobSHA256) {
		return deferred("invalid_blob", fmt.Errorf("%w: %s declares %d bytes", errBlobSize, ref.SHA256, ref.Size))
	}

	if e.MaxBlobBytes > 0 && ref.Size > e.MaxBlobBytes {
		return deferred(
			"blob_too_large",
			fmt.Errorf("%w: %s declares %d bytes, the limit is %d", errBlobTooLarge, ref.SHA256, ref.Size, e.MaxBlobBytes),
		)
	}

	return nil
}

// checkBlobs applies checkBlob to the blobs of a unit, and refuses one digest
// listed with two sizes.
func (e *Engine) checkBlobs(blobs []BlobRef) error {
	sizes := make(map[string]int64, len(blobs))

	for _, ref := range blobs {
		if err := e.checkBlob(ref); err != nil {
			return err
		}

		if prev, ok := sizes[ref.SHA256]; ok && prev != ref.Size {
			return deferred("invalid_blob", fmt.Errorf("%w: %s is declared with two sizes", errBlobSize, ref.SHA256))
		}

		sizes[ref.SHA256] = ref.Size
	}

	return nil
}

// stageBlobs downloads the blobs of a unit into verified temp files. A blob is
// taken from the local store without a download only when this repository
// already references it (with the size the peer declares): the digest is
// otherwise the only thing the peer would have to know to attach a blob that
// belongs to another repository, a private one included. Any other blob is
// downloaded and its digest and length verified, whether or not the store
// already holds it.
func (e *Engine) stageBlobs(ctx context.Context, pc *pullCtx, key string, blobs []BlobRef) ([]stagedBlob, error) {
	if err := e.checkBlobs(blobs); err != nil {
		return nil, err
	}

	shas := make([]string, len(blobs))
	for i, ref := range blobs {
		shas[i] = ref.SHA256
	}

	held, err := e.Store.RepoBlobSizes(ctx, pc.repo.ID, shas)
	if err != nil {
		return nil, err
	}

	var (
		staged []stagedBlob
		seen   = make(map[string]bool, len(blobs))
	)

	for _, ref := range blobs {
		if seen[ref.SHA256] {
			continue
		}

		seen[ref.SHA256] = true

		sb, err := e.stageBlob(ctx, pc, key, ref, held)
		if err != nil {
			e.keepStaged(staged)

			return nil, err
		}

		if sb != nil {
			staged = append(staged, *sb)
		}
	}

	return staged, nil
}

// stageBlob returns the verified temp file of one blob, or nil when the
// repository already holds it.
func (e *Engine) stageBlob(ctx context.Context, pc *pullCtx, key string, ref BlobRef, held map[string]int64) (*stagedBlob, error) {
	if size, ok := held[ref.SHA256]; ok && size == ref.Size {
		// A copy that only a fallback can read is not stored: fetch it again.
		_, have, err := e.Blobs.ExistsBySHA256(ctx, ref.SHA256)
		if err != nil {
			return nil, fmt.Errorf("check blob %s: %w", ref.SHA256, err)
		}

		if have {
			return nil, nil //nolint:nilnil // nothing to stage
		}
	}

	path, err := e.download(ctx, pc, key, ref)
	if err != nil {
		return nil, err
	}

	st, err := os.Stat(path)
	if err != nil {
		_ = os.Remove(path)

		return nil, fmt.Errorf("stat staged blob: %w", err)
	}

	return &stagedBlob{ref: ref, path: path, size: st.Size()}, nil
}

// keepStaged puts the finished downloads of a unit that could not be staged as
// a whole back among the partials, where the next pull finds them complete and
// only verifies them.
func (e *Engine) keepStaged(staged []stagedBlob) {
	for _, s := range staged {
		e.spool.demote(s.path, s.ref.SHA256)
	}

	if len(staged) > 0 {
		e.spool.sweep(time.Now())
	}
}

func cleanupStaged(staged []stagedBlob) {
	for _, s := range staged {
		_ = os.Remove(s.path)
	}
}

// applyLive applies a live unit: dependencies first, then the blobs, then the
// rows in one transaction that also logs the unit under the remote stamp.
func (e *Engine) applyLive(ctx context.Context, pc *pullCtx, ur *UnitResponse, depth int) (outcome, error) {
	entry, content := ur.Entry, ur.Content

	if content.Kind != entry.Kind {
		return outcomeDeferred, deferred(
			"invalid_unit",
			fmt.Errorf("%w: unit %s: content kind %q, log kind %q", errUnitKindMismatch, entry.UnitKey, content.Kind, entry.Kind),
		)
	}

	if err := e.checkBlobs(content.Blobs); err != nil {
		return outcomeDeferred, err
	}

	if err := e.ensureDeps(ctx, pc, content, depth); err != nil {
		return outcomeDeferred, err
	}

	e.markConflict(ctx, pc, entry)

	// The quota is checked on the declared sizes before anything is downloaded;
	// they are what the download is then held to (see appendBody), so the usage
	// reserved here is the usage of the verified bytes.
	usage, err := pc.codec.Usage(ctx, e.SQL, pc.repo.ID, entry.UnitKey, content)
	if err != nil {
		return 0, err
	}

	reserved, err := e.reserve(ctx, pc.repo.ID, usage)
	if err != nil {
		if errors.Is(err, quota.ErrExceeded) {
			return outcomeDeferred, deferred("quota_exceeded", err)
		}

		return 0, err
	}

	staged, err := e.stageBlobs(ctx, pc, entry.UnitKey, content.Blobs)
	if err != nil {
		e.release(ctx, pc.repo.ID, reserved)

		return outcomeDeferred, err
	}

	defer cleanupStaged(staged)

	var change *Change

	err = e.commitLive(ctx, pc, entry, content, staged, &change)
	if err != nil {
		e.release(ctx, pc.repo.ID, reserved)

		if errors.Is(err, ErrStale) {
			return outcomeSkipped, nil
		}

		return 0, err
	}

	e.afterLive(ctx, pc, entry, change)

	return outcomeApplied, nil
}

// reserve takes the quota reservations of a unit one by one (the
// quota_pending triggers consume them per file row); when one fails it gives
// back the ones already taken and returns the error.
func (e *Engine) reserve(ctx context.Context, repoID string, usage []Reservation) ([]Reservation, error) {
	var taken []Reservation

	for _, r := range usage {
		if err := quota.EnforceN(ctx, e.DB, repoID, r.Size, r.Count); err != nil {
			e.release(ctx, repoID, taken)

			return nil, err //nolint:wrapcheck // quota.ErrExceeded is matched by the caller
		}

		taken = append(taken, r)
	}

	return taken, nil
}

func (e *Engine) release(ctx context.Context, repoID string, taken []Reservation) {
	for _, r := range taken {
		_ = quota.ReleaseN(ctx, e.DB, repoID, r.Size, r.Count)
	}
}

// commitLive stores the staged blobs and applies the unit's rows. The bytes
// are stored first; under the blob locks every blob's presence is checked
// again (a blob that has no staged copy and vanished since staging fails the
// unit with storage.ErrBlobGone, which defers it for a retry), so a concurrent
// delete cannot remove a blob between its storage and the row that references
// it. The locks cover only the database work.
func (e *Engine) commitLive(ctx context.Context, pc *pullCtx, entry Entry, content *Content, staged []stagedBlob, out **Change) error {
	blobs, closeBlobs, err := blobSources(content.Blobs, staged)
	if err != nil {
		return err
	}

	defer closeBlobs()

	err = storage.CommitBlobs(ctx, e.DB, e.Blobs, blobs, func(ctx context.Context, _ []string) error {
		blobIDs, err := e.recordBlobs(ctx, verifiedRefs(content.Blobs, staged))
		if err != nil {
			return err
		}

		tx, err := e.SQL.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin apply: %w", err)
		}

		defer func() { _ = tx.Rollback() }()

		if err := e.enterApplyMode(ctx, tx); err != nil {
			return err
		}

		change, err := pc.codec.Import(ctx, tx, pc.repo.ID, entry.UnitKey, content, blobIDs)
		if err != nil {
			return err
		}

		if err := e.recordUnit(ctx, tx, pc.repo.ID, entry, false); err != nil {
			return err
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit apply: %w", err)
		}

		*out = change

		return nil
	})
	if errors.Is(err, storage.ErrBlobGone) {
		return deferred("blob_gone", err)
	}

	return err //nolint:wrapcheck // commit errors and *storage.StoreError pass through
}

// enterApplyMode silences the capture triggers for the transaction: applied
// changes are logged with the remote stamp by recordUnit, not as local ones.
func (e *Engine) enterApplyMode(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT set_config('oa.federation_apply', 'on', true)`); err != nil {
		return fmt.Errorf("enter apply mode: %w", err)
	}

	return nil
}

// recordUnit logs the unit under its remote stamp; ErrStale when a newer state
// won meanwhile (the caller's transaction is then abandoned).
func (e *Engine) recordUnit(ctx context.Context, tx *sql.Tx, repoID string, entry Entry, tombstone bool) error {
	var applied bool

	args := append([]any{
		repoID, entry.UnitKey, entry.Kind, entry.Event, entry.ContentRef, tombstone,
		entry.Stamp.Wall, entry.Stamp.Counter, entry.Stamp.Origin.String(),
	}, baseArgs(entry.Base)...)

	err := tx.QueryRowContext(ctx,
		`SELECT federation_apply_unit($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::uuid, $10, $11, $12::uuid)`,
		args...,
	).Scan(&applied)
	if err != nil {
		return fmt.Errorf("log applied unit: %w", err)
	}

	if !applied {
		return ErrStale
	}

	return nil
}

// baseArgs returns the base stamp of an entry as the three nullable arguments
// of federation_apply_unit.
func baseArgs(base *Stamp) []any {
	if base == nil {
		return []any{nil, nil, nil}
	}

	return []any{base.Wall, base.Counter, base.Origin.String()}
}

// verifiedRefs returns the blob references of a unit with the size of every
// blob that was downloaded replaced by the number of bytes received and hashed:
// that, not the peer's declaration, is what the blobs row records.
func verifiedRefs(refs []BlobRef, staged []stagedBlob) []BlobRef {
	sizes := make(map[string]int64, len(staged))
	for _, sb := range staged {
		sizes[sb.ref.SHA256] = sb.size
	}

	out := slices.Clone(refs)

	for i := range out {
		if n, ok := sizes[out[i].SHA256]; ok {
			out[i].Size = n
		}
	}

	return out
}

// recordBlobs makes sure every blob of the unit has a blobs row; it returns
// sha256 -> blobs.id. It is database work only, run by the CommitBlobs commit
// once the objects are in the store.
func (e *Engine) recordBlobs(ctx context.Context, refs []BlobRef) (map[string]string, error) {
	ids := make(map[string]string, len(refs))

	for _, ref := range refs {
		media := ref.MediaType
		if media == "" {
			media = "application/octet-stream"
		}

		id, err := e.DB.EnsureBlob(ctx, ref.SHA256, media, ref.Size)
		if err != nil {
			return nil, fmt.Errorf("record blob %s: %w", ref.SHA256, err)
		}

		ids[ref.SHA256] = id
	}

	return ids, nil
}

// afterLive does the work that follows a committed live apply: quota and blob
// cleanup of a replaced row, metadata regeneration, the webhook.
func (e *Engine) afterLive(ctx context.Context, pc *pullCtx, entry Entry, change *Change) {
	if change == nil {
		return
	}

	e.countConflict(pc, entry)

	if change.Replaced && (change.ReplacedSize > 0 || change.ReplacedCount > 0) {
		if err := quota.ReleaseN(ctx, e.DB, pc.repo.ID, change.ReplacedSize, change.ReplacedCount); err != nil {
			e.Log.Warnw("federation: release quota of replaced unit", "repo", pc.repo.Name, "unit", entry.UnitKey, "error", err)
		}
	}

	e.releaseBlobs(ctx, change.ReleasedBlobs)
	e.notify(change.Regen)
	e.publish(ctx, pc, webhook.EventArtifactUploaded, change.Artifact)
}

// countConflict records that a pull superseded a change made on this instance.
// Called after the commit, so the pre-image is gone; the decision was taken
// from the local log before applying (see markConflict).
func (e *Engine) countConflict(pc *pullCtx, entry Entry) {
	if pc.takeConflict(entry.UnitKey) {
		e.addConflict(pc, entry.UnitKey, "federation: local change superseded by peer (last writer wins)")
	}
}

// addConflict counts one conflict of a pull: the metric, the pull's total and
// a warning.
func (e *Engine) addConflict(pc *pullCtx, key, msg string) {
	pc.conflicts++

	if e.Metrics != nil {
		e.Metrics.Conflicts.WithLabelValues(pc.repo.Name, pc.peer.Name).Inc()
	}

	e.Log.Warnw(msg, "repo", pc.repo.Name, "peer", pc.peer.Name, "unit", key)
}

func (e *Engine) releaseBlobs(ctx context.Context, shas []string) {
	for _, sha := range slices.Compact(slices.Sorted(slices.Values(shas))) {
		if err := storage.SafeDeleteBlob(ctx, e.DB, e.Blobs, sha); err != nil {
			e.Log.Warnw("federation: release blob", "sha256", sha, "error", err)
		}
	}
}

func (e *Engine) notify(regen []Regen) {
	if e.Notify == nil {
		return
	}

	for _, r := range regen {
		e.Notify.Notify(r)
	}
}

func (e *Engine) publish(ctx context.Context, pc *pullCtx, event string, a *ArtifactInfo) {
	if e.Webhooks == nil || a == nil {
		return
	}

	webhook.Emit(ctx, e.Webhooks, pc.repo.ID, event, webhook.ArtifactPayload(event, webhook.Artifact{
		Repository: pc.repo.Name, Format: pc.repo.Format, Name: a.Name, Version: a.Version,
		Path: a.Path, SHA256: a.SHA256, Size: a.Size,
	}))
}

// applyDelete applies a tombstone: the live row (if any) goes to the trash, or
// is removed when the repository keeps no trash, and the tombstone is logged
// under the remote stamp so an older copy of the unit can never come back.
func (e *Engine) applyDelete(ctx context.Context, pc *pullCtx, entry Entry) (outcome, error) {
	days, err := e.Store.TrashRetentionDays(ctx, e.SQL, pc.repo.ID, e.TrashDefaultDays)
	if err != nil {
		return 0, err
	}

	soft := days > 0

	var change *Change

	e.markConflict(ctx, pc, entry)

	err = func() error {
		tx, err := e.SQL.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin apply delete: %w", err)
		}

		defer func() { _ = tx.Rollback() }()

		if err := e.enterApplyMode(ctx, tx); err != nil {
			return err
		}

		change, err = pc.codec.Delete(ctx, tx, pc.repo.ID, entry.UnitKey, soft, "federation:"+pc.peer.Name)
		if err != nil {
			return err
		}

		if err := e.recordUnit(ctx, tx, pc.repo.ID, entry, true); err != nil {
			return err
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit apply delete: %w", err)
		}

		return nil
	}()
	if errors.Is(err, ErrStale) {
		return outcomeSkipped, nil
	}

	if err != nil {
		return 0, err
	}

	e.countConflict(pc, entry)
	e.afterDelete(ctx, pc, entry, change, soft)

	return outcomeApplied, nil
}

func (e *Engine) afterDelete(ctx context.Context, pc *pullCtx, entry Entry, change *Change, soft bool) {
	if change == nil || change.Missing {
		return
	}

	if !soft {
		if err := quota.ReleaseN(ctx, e.DB, pc.repo.ID, change.RemovedSize, change.RemovedCount); err != nil {
			e.Log.Warnw("federation: release quota of deleted unit", "repo", pc.repo.Name, "unit", entry.UnitKey, "error", err)
		}

		e.releaseBlobs(ctx, change.ReleasedBlobs)
	}

	e.notify(change.Regen)
	e.publish(ctx, pc, webhook.EventArtifactDeleted, change.Artifact)
}

// markConflict remembers, before an apply replaces it, that the unit's local
// state is a change made on this instance that the incoming state's writer had
// not seen.
func (e *Engine) markConflict(ctx context.Context, pc *pullCtx, incoming Entry) {
	local, err := e.Store.GetEntry(ctx, e.SQL, pc.repo.ID, incoming.UnitKey)
	if err != nil || local.Stamp.Compare(incoming.Stamp) >= 0 {
		return
	}

	if isConflict(*local, incoming, e.instance) {
		pc.markConflict(incoming.UnitKey)
	}
}

// isConflict decides whether two different states of a unit, the local one
// and an incoming one, are concurrent writes: a change made on this instance
// that the other writer had not seen when it wrote, or the reverse. A change
// that replaced the other state knowingly (its base is at or past that state)
// is a sequential overwrite. A missing base (a peer without base stamps, or no
// previous state) counts as unseen. A local delete replaced by a peer's
// change is not counted. Equal stamps, a local state written
// elsewhere and states that do not differ are never conflicts.
func isConflict(local, incoming Entry, instance uuid.UUID) bool {
	if local.Stamp.Origin != instance {
		return false
	}

	if local.Tombstone != incoming.Tombstone || (!local.Tombstone && local.ContentRef != incoming.ContentRef) {
		switch cmp := local.Stamp.Compare(incoming.Stamp); {
		case cmp < 0:
			return !local.Tombstone && (incoming.Base == nil || local.Stamp.Compare(*incoming.Base) > 0)
		case cmp > 0:
			return local.Base == nil || incoming.Stamp.Compare(*local.Base) > 0
		}
	}

	return false
}
