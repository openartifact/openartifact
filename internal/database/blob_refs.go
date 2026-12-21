// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// BlobRefStore owns the blobs table: upsert, reference counting, blob locks and the deferred-deletion queue.
type BlobRefStore struct{ *core }

// acquireLockSlot reserves one of the blob-lock slots (see lockSlots) and
// returns the function that gives it back. It blocks until a slot is free, so
// it MUST NOT be called while the caller (or a callback it runs for) already
// holds a slot.
func (p *core) acquireLockSlot(ctx context.Context) (func(), error) {
	if p.lockSlots == nil {
		return func() {}, nil
	}

	select {
	case p.lockSlots <- struct{}{}:
		return func() { <-p.lockSlots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for blob lock slot: %w", ctx.Err())
	}
}

// WithBlobLock runs fn inside a transaction holding a transaction-scoped
// advisory lock keyed on the blob sha256. Uploaders that create a reference to
// a blob and the garbage collector (DeleteBlobIfUnreferenced) serialize on the
// same lock, so a blob cannot be deleted between "ref count == 0" and the
// uploader's insert.
func (p *BlobRefStore) WithBlobLock(ctx context.Context, sha256 string, fn func(ctx context.Context) error) error {
	return p.WithBlobLocks(ctx, []string{sha256}, fn)
}

// ErrBlobLockLost is returned by WithBlobLocks when fn returned nil but the
// lock transaction could not be committed: its session ended while fn ran
// (connection loss, a failover, pg_terminate_backend), which releases the
// advisory locks, so fn may have run without the exclusion it relied on.
var ErrBlobLockLost = errors.New("blob lock lost while its holder ran")

// WithBlobLocks is WithBlobLock for several blobs at once: all locks are taken
// on ONE transaction connection, in sorted order (so two callers locking
// overlapping sets cannot deadlock each other), and held until fn returns.
// Taking them through nested WithBlobLock calls instead would pin one pooled
// connection per lock and let concurrent callers exhaust the pool.
//
// fn does its database work on other pooled connections (the lock transaction
// itself stays idle), so it MUST NOT take another blob lock or delete a blob
// (WithBlobLock(s), SafeDeleteBlob, DeleteBlobIfUnreferenced, FlipBlobPlacement):
// every one of those holds one of the bounded lock slots (see core.lockSlots)
// and a nested acquisition inside a holder can deadlock once the concurrent
// holders fill the slots, each waiting for a slot of its own.
//
// The lock transaction never writes. When fn returned nil but the transaction
// cannot be committed, the lock was lost during fn: ErrBlobLockLost is
// returned, wrapping the commit error. fn's own work is already committed by
// then and is not undone, so a caller must treat that as a failed operation
// and clean up the way it does for any other failure (SafeDeleteBlob keeps a
// blob a committed row references), never as proof that nothing was written.
func (p *BlobRefStore) WithBlobLocks(ctx context.Context, shas []string, fn func(ctx context.Context) error) error {
	keys := slices.Clone(shas)
	slices.Sort(keys)
	keys = slices.Compact(keys)

	release, err := p.acquireLockSlot(ctx)
	if err != nil {
		return err
	}
	defer release()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin blob lock tx: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockBlobs(ctx, tx, keys); err != nil {
		return err
	}

	if err := fn(ctx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: %w", ErrBlobLockLost, err)
	}

	return nil
}

// lockBlobs takes the transaction-scoped advisory lock of every key, in the
// order given (callers pass them sorted and unique, so overlapping sets cannot
// deadlock). The first statement also turns off idle_in_transaction_session_timeout
// for the transaction: a lock transaction is idle while its holder works on
// other connections (an upload's database work, a placement verify against the
// object store), so a server that sets the timeout would kill the session and
// silently drop the lock halfway through.
func lockBlobs(ctx context.Context, tx *sql.Tx, keys []string) error {
	for i, sha := range keys {
		query := `SELECT pg_advisory_xact_lock(hashtextextended('blob:' || $1, 0))`
		if i == 0 {
			query = `SELECT set_config('idle_in_transaction_session_timeout', '0', true), ` +
				`pg_advisory_xact_lock(hashtextextended('blob:' || $1, 0))`
		}

		if _, err := tx.ExecContext(ctx, query, sha); err != nil {
			return fmt.Errorf("acquire blob lock: %w", err)
		}
	}

	return nil
}

// DeleteBlobIfUnreferenced atomically removes the blobs row for sha256 and
// queues its bytes for deletion (BlobDeletionScopeAll), but only when no
// package row still references it. The check, row delete and enqueue run in
// one transaction under the blob advisory lock; the bytes are removed later by
// the sweeper, once the grace period has passed and no running backup can still
// need them. Returns true when the blob was removed.
func (p *BlobRefStore) DeleteBlobIfUnreferenced(ctx context.Context, sha256 string) (bool, error) {
	release, err := p.acquireLockSlot(ctx)
	if err != nil {
		return false, err
	}
	defer release()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin blob delete tx: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockBlobs(ctx, tx, []string{sha256}); err != nil {
		return false, err
	}

	referenced, err := blobReferenced(ctx, tx, sha256)
	if err != nil {
		return false, err
	}

	if referenced {
		return false, nil
	}

	var size int64

	err = tx.QueryRowContext(ctx, `DELETE FROM blobs WHERE sha256 = $1 RETURNING size_bytes`, sha256).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		size = 0 // no row: the bytes are queued all the same, size unknown
	} else if err != nil {
		if IsForeignKeyViolation(err) {
			return false, nil // still referenced by a table not covered by the count
		}

		return false, fmt.Errorf("delete blobs row: %w", err)
	}

	if _, err := tx.ExecContext(ctx, enqueueBlobDeletionSQL, sha256, BlobDeletionScopeAll, p.deletionGraceSeconds(), size); err != nil {
		return false, fmt.Errorf("queue blob bytes for deletion: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit blob delete: %w", err)
	}

	return true, nil
}

// ListUnreferencedBlobs scans one window of at most scan blobs rows whose
// sha256 sorts after the cursor and returns up to limit of them that no
// package row references and that are older than minAge (so in-flight uploads,
// which create the blobs row before their referencing row, are never picked).
// next is the cursor for the following call and is "" once the end of the
// table was reached, i.e. the scan wraps around.
//
// Bounding the window (instead of evaluating the reference check for every old
// blob on every call) keeps the cost of a pass independent of table size, and
// advancing by sha256 means orphans that cannot be removed never block the
// ones behind them. Used to reclaim storage after repository deletion cascades
// its package rows.
func (p *BlobRefStore) ListUnreferencedBlobs(
	ctx context.Context,
	minAge time.Duration,
	after string,
	scan, limit int,
) ([]string, string, error) {
	// One statement reads the window (the first scan blobs rows after the
	// cursor, an ordered index walk that stops at scan rows: no OFFSET pass),
	// reports its size and last sha, and lists the old unreferenced rows in it.
	// LEFT JOIN: the window row is returned even when it holds no orphan.
	rows, err := p.db.QueryContext(ctx,
		`WITH w AS MATERIALIZED (
		     SELECT b.id, b.sha256, b.created_at FROM blobs b WHERE b.sha256 > $1 ORDER BY b.sha256 LIMIT $2
		 )
		 SELECT s.size, s.last, o.sha256
		 FROM (SELECT count(*) AS size, max(sha256) AS last FROM w) s
		 LEFT JOIN LATERAL (
		     SELECT b.sha256 FROM w b
		     WHERE b.created_at < now() - make_interval(secs => $3)
		       AND `+blobUnreferencedExpr+`
		     ORDER BY b.sha256
		     LIMIT $4
		 ) o ON true`, after, scan, minAge.Seconds(), limit)
	if err != nil {
		return nil, "", fmt.Errorf("list unreferenced blobs: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var (
		out      []string
		winSize  int
		winLast  sql.NullString
		orphanID sql.NullString
	)

	for rows.Next() {
		if err := rows.Scan(&winSize, &winLast, &orphanID); err != nil {
			return nil, "", fmt.Errorf("scan unreferenced blob: %w", err)
		}

		if orphanID.Valid {
			out = append(out, orphanID.String)
		}
	}

	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("list unreferenced blobs: %w", err)
	}

	next := ""

	switch {
	case len(out) >= limit:
		// The window was cut short by the limit; resume right after the last hit.
		next = out[len(out)-1]
	case winSize >= scan && winLast.Valid:
		next = winLast.String
	}

	return out, next, nil
}

// BlobBatchLockChunk bounds how many blob advisory locks one batched delete
// holds in its transaction. A DeleteBlobsIfUnreferenced call of at most this
// many blobs is a single transaction, which commits or removes nothing.
const BlobBatchLockChunk = 100

// DeleteBlobsIfUnreferenced is DeleteBlobIfUnreferenced for many blobs: per
// chunk of BlobBatchLockChunk, ONE transaction takes the blobs' advisory locks
// (sorted, the order WithBlobLocks uses, so no deadlock with an uploader), then
// one statement re-checks the references, deletes the blobs rows still
// unreferenced and queues their bytes for deletion. The check runs after the
// locks, exactly as in the single-blob protocol, so a blob an uploader is
// about to reference is never removed. It returns how many blobs were
// removed. An error (a foreign key a table outside the reference list holds,
// for example) fails the chunk it happened in as a whole: the caller retries
// those blobs one by one to isolate the offender. The count returned with an
// error covers the chunks that committed before the failing one (none for a
// call of at most BlobBatchLockChunk blobs).
func (p *BlobRefStore) DeleteBlobsIfUnreferenced(ctx context.Context, shas []string) (int, error) {
	keys := slices.Clone(shas)
	slices.Sort(keys)
	keys = slices.Compact(keys)

	removed := 0

	for chunk := range slices.Chunk(keys, BlobBatchLockChunk) {
		n, err := p.deleteBlobChunk(ctx, chunk)
		if err != nil {
			return removed, err
		}

		removed += n
	}

	return removed, nil
}

func (p *BlobRefStore) deleteBlobChunk(ctx context.Context, keys []string) (int, error) {
	release, err := p.acquireLockSlot(ctx)
	if err != nil {
		return 0, err
	}
	defer release()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin blob batch delete tx: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockBlobs(ctx, tx, keys); err != nil {
		return 0, err
	}

	res, err := tx.ExecContext(ctx, deleteUnreferencedBlobsSQL, keys, BlobDeletionScopeAll, p.deletionGraceSeconds())
	if err != nil {
		return 0, fmt.Errorf("delete unreferenced blobs: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted blobs: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit blob batch delete: %w", err)
	}

	// RowsAffected of a data-modifying CTE counts the outer INSERT: one per blob.
	return int(n), nil
}

// deleteUnreferencedBlobsSQL removes the blobs rows of $1 that no table
// references and queues their bytes like enqueueBlobDeletionSQL does (keep the
// two in sync).
//
//nolint:gochecknoglobals // built once, read-only
var deleteUnreferencedBlobsSQL = `WITH gone AS (
    DELETE FROM blobs b WHERE b.sha256 = ANY($1::text[]) AND ` + blobUnreferencedExpr + `
    RETURNING b.sha256, b.size_bytes
)
INSERT INTO blob_deletions (sha256, scope, not_before, size_bytes)
SELECT sha256, $2::text, now() + make_interval(secs => $3::float8), size_bytes FROM gone
ON CONFLICT (sha256, scope) DO UPDATE
SET size_bytes = GREATEST(blob_deletions.size_bytes, EXCLUDED.size_bytes),
    queued_at = now(),
    deleted_xid = (pg_current_xact_id()::text)::bigint,
    not_before = EXCLUDED.not_before,
    claimed_until = NULL,
    attempts = 0`

// EnsureBlob ensures the global blobs table has a row for sha256 (creating
// it if it does not exist yet) and returns its
// blobs.id. Manifests are stored directly in the blob store without a
// per-repo registry row (unlike docker_blobs), so this is the manifest
// handlers' entry point into upsertBlobWithMediaType.
func (p *BlobRefStore) EnsureBlob(ctx context.Context, sha256, mediaType string, size int64) (string, error) {
	blobID, err := p.upsertBlobWithMediaType(ctx, sha256, sha256, mediaType, size)
	if err != nil {
		return "", fmt.Errorf("failed to ensure blob: %w", err)
	}

	return blobID, nil
}

// UpsertBlob inserts a blob row keyed by sha256 and returns its id, using ON
// CONFLICT to handle concurrent uploads safely.
func (p *BlobRefStore) UpsertBlob(ctx context.Context, sha256, blobKey string, sizeBytes int64) (string, error) {
	if err := validateBlobSHA256(sha256); err != nil {
		return "", err
	}

	var blobID string
	err := p.db.QueryRowContext(ctx,
		`INSERT INTO blobs (sha256, size_bytes, blob_key)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (sha256) DO UPDATE SET
		     size_bytes = CASE WHEN blobs.size_bytes = 0 THEN EXCLUDED.size_bytes ELSE blobs.size_bytes END
		 RETURNING id`,
		sha256, sizeBytes, blobKey,
	).Scan(&blobID)
	if err != nil {
		return "", fmt.Errorf("upsert blob: %w", err)
	}
	return blobID, nil
}

func (p *BlobRefStore) ArtifactExists(ctx context.Context, sha256 string, repositoryID string) (bool, error) {
	var exists bool
	err := p.db.QueryRowContext(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM package_files f JOIN blobs b ON b.id = f.blob_id
			WHERE b.sha256 = $1 AND f.repository_id = $2 AND f.deleted_at IS NULL)`,
		sha256,
		repositoryID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("failed to check artifact existence: %w", err)
	}

	return exists, nil
}

// BlobReferenceCount returns the number of rows, across package_files and the
// other tables that store a blob_id FK into the global blobs table, referencing the blob
// identified by sha256. A count of 0 means the blob is safe to delete from
// storage (see SafeDeleteBlob in internal/storage/refcount.go). A blob that
// does not exist in the blobs table is still checked against the tables that
// reference storage objects by sha256 alone (generated metadata, deltas,
// release bundles, proxy cache).
func (p *BlobRefStore) BlobReferenceCount(ctx context.Context, sha256 string) (int, error) {
	return blobRefCount(ctx, p.db, sha256)
}

// blobRefSumExpr is the SQL sum of every reference to blob alias b.
var blobRefSumExpr = buildBlobRefExpr(" +\n", "(SELECT COUNT(*) FROM %s WHERE %s)") //nolint:gochecknoglobals // built once, read-only

func blobRefCount(ctx context.Context, q rowQuerier, sha256 string) (int, error) {
	var count int

	err := q.QueryRowContext(ctx,
		`SELECT
			`+blobRefSumExpr+`
		 FROM (SELECT $1::text AS sha256, (SELECT id FROM blobs WHERE sha256 = $1::text) AS id) b`,
		sha256,
	).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("failed to count blob references: %w", err)
	}

	return count, nil
}

// blobReferenced reports whether any table references the blob identified by
// sha256. Unlike blobRefCount it stops at the first reference instead of
// counting them all, which matters for a blob that thousands of rows share.
func blobReferenced(ctx context.Context, q rowQuerier, sha256 string) (bool, error) {
	var unreferenced bool

	err := q.QueryRowContext(ctx,
		`SELECT
			`+blobUnreferencedExpr+`
		 FROM (SELECT $1::text AS sha256, (SELECT id FROM blobs WHERE sha256 = $1::text) AS id) b`,
		sha256,
	).Scan(&unreferenced)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to check blob references: %w", err)
	}

	return !unreferenced, nil
}

// enqueueBlobDeletionSQL is the statement behind sqlc's EnqueueBlobDeletion,
// run inside the transaction that removes the blobs row (sqlc's pgx queries
// cannot join a database/sql transaction). Keep the two in sync.
// $4 is the size of the blobs row the caller has just removed.
const enqueueBlobDeletionSQL = `INSERT INTO blob_deletions (sha256, scope, not_before, size_bytes)
VALUES ($1::text, $2::text, now() + make_interval(secs => $3::float8), $4::bigint)
ON CONFLICT (sha256, scope) DO UPDATE
SET size_bytes = GREATEST(blob_deletions.size_bytes, EXCLUDED.size_bytes),
    queued_at = now(),
    deleted_xid = (pg_current_xact_id()::text)::bigint,
    not_before = EXCLUDED.not_before,
    claimed_until = NULL,
    attempts = 0`

// SetBlobDeletionGrace sets how long the bytes of a deleted blob (or of a tier
// copy a placement flip retired) are kept before the sweeper may remove them.
// Zero means as soon as no running backup can still need them.
func (p *BlobRefStore) SetBlobDeletionGrace(d time.Duration) {
	p.blobDeletionGrace.Store(int64(max(d, 0)))
}

func (p *BlobRefStore) deletionGraceSeconds() float64 {
	return time.Duration(p.blobDeletionGrace.Load()).Seconds()
}

// EnqueueBlobDeletion queues the copies of sha256 named by scope for deletion
// (see BlobDeletionScope*). The caller has already removed what made the copies
// live (the blobs row, or the placement on that tier) and normally holds the
// per-blob lock; a caller that cannot (a write that raced a placement flip and
// queues its own stray copy) may enqueue without it, because the sweeper
// re-checks the placement under the lock before it deletes anything. The bytes
// stay until the grace period has passed and no live backup can still need them.
func (p *BlobRefStore) EnqueueBlobDeletion(ctx context.Context, sha256, scope string) error {
	return p.EnqueueBlobDeletionSized(ctx, sha256, scope, 0)
}

// EnqueueBlobDeletionSized is EnqueueBlobDeletion for a caller that still knows
// the size of bytes whose row it has already replaced or removed (generated
// metadata). sizeHint is used when no blobs, metadata or delta row still
// records the size; 0 means unknown.
func (p *BlobRefStore) EnqueueBlobDeletionSized(ctx context.Context, sha256, scope string, sizeHint int64) error {
	err := p.q.EnqueueBlobDeletion(ctx, dbsqlc.EnqueueBlobDeletionParams{
		Sha256: sha256, Scope: scope, GraceSeconds: p.deletionGraceSeconds(), SizeHint: max(sizeHint, 0),
	})
	if err != nil {
		return fmt.Errorf("enqueue blob deletion: %w", err)
	}

	return nil
}

// ClaimBlobDeletions hands out up to limit deletions that are due. A claimed
// row is invisible to other callers for claimFor (so two sweepers never take
// the same one, and a crashed sweeper's rows come back).
func (p *BlobRefStore) ClaimBlobDeletions(ctx context.Context, limit int, claimFor time.Duration) ([]BlobDeletion, error) {
	rows, err := p.q.ClaimDueBlobDeletions(ctx, dbsqlc.ClaimDueBlobDeletionsParams{
		ClaimSeconds: claimFor.Seconds(), Batch: toInt32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("claim blob deletions: %w", err)
	}

	out := make([]BlobDeletion, 0, len(rows))
	for _, r := range rows {
		out = append(out, BlobDeletion{
			SHA256: r.Sha256, Scope: r.Scope, QueuedAt: r.QueuedAt, NotBefore: r.NotBefore, Attempts: int(r.Attempts),
		})
	}

	return out, nil
}

// BlobDeletionDue reports whether the queued deletion may run right now: it
// exists, its grace period has passed and no live backup lease still needs the
// bytes. The sweeper asks again after taking the per-blob lock, because the
// blob may have been deleted once more (a newer deletion a backup still sees)
// since it was claimed.
func (p *BlobRefStore) BlobDeletionDue(ctx context.Context, sha256, scope string) (bool, error) {
	due, err := p.q.BlobDeletionDue(ctx, dbsqlc.BlobDeletionDueParams{Sha256: sha256, Scope: scope})
	if err != nil {
		return false, fmt.Errorf("check blob deletion: %w", err)
	}

	return due, nil
}

// DeleteBlobDeletion removes a queued deletion (its bytes are gone, or it no
// longer applies).
func (p *BlobRefStore) DeleteBlobDeletion(ctx context.Context, sha256, scope string) error {
	if err := p.q.DeleteBlobDeletion(ctx, dbsqlc.DeleteBlobDeletionParams{Sha256: sha256, Scope: scope}); err != nil {
		return fmt.Errorf("delete queued blob deletion: %w", err)
	}

	return nil
}

// BlobDeletionBacklog returns how many deletions are queued and the bytes they
// wait to remove (rows queued before sizes were recorded count 0 bytes).
func (p *BlobRefStore) BlobDeletionBacklog(ctx context.Context) (models.PendingDeletion, error) {
	r, err := p.q.BlobDeletionBacklog(ctx)
	if err != nil {
		return models.PendingDeletion{}, fmt.Errorf("blob deletion backlog: %w", err)
	}

	return models.PendingDeletion{Blobs: r.BlobCount, Bytes: r.SizeBytes}, nil
}

// BlobDeletionBacklogByScope returns the queue per scope (BlobDeletionScope*, or
// the id of the tier backend whose copy is retired).
func (p *BlobRefStore) BlobDeletionBacklogByScope(ctx context.Context) (map[string]models.PendingDeletion, error) {
	rows, err := p.q.BlobDeletionBacklogByScope(ctx)
	if err != nil {
		return nil, fmt.Errorf("blob deletion backlog by scope: %w", err)
	}

	out := make(map[string]models.PendingDeletion, len(rows))
	for _, r := range rows {
		out[r.Scope] = models.PendingDeletion{Blobs: r.BlobCount, Bytes: r.SizeBytes}
	}

	return out, nil
}
