// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"fmt"
	"sort"

	"database/sql"

	sq "github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// metadataBlobsStore is the part of the database metadataBlobs needs.
type metadataBlobsStore interface {
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	GetDB() *sql.DB
}

// metadataBlobs keeps the blob-store objects behind generated
// repository_metadata rows consistent. Identical metadata content (the empty
// Packages/.gz/.xz of two repositories, say) is one blob shared across
// repositories, so
//
//   - a superseded blob may only be deleted after re-checking, under the
//     per-blob lock shared with uploaders, that no metadata row of any
//     repository and no package row still references it, and
//   - the freshly committed set is verified afterwards: a concurrent reclaim
//     from another repository can have removed an object this run had only
//     referenced from still-uncommitted rows.
//
// storage.SafeDeleteBlob is not used because it only counts package-table
// rows, not repository_metadata.
type metadataBlobs struct {
	db    metadataBlobsStore
	store storage.BlobStore
	log   *logger.Logger
	who   string // log prefix, e.g. "rpm worker"
}

// ensure re-stores any blob of the committed set that is missing from the blob
// store. A missing blob is written first, then its presence is checked again
// under the per-blob lock, which serializes with reclaim (the lock covers no
// blob store write; the commit is empty because the rows already exist).
// attrs builds the Put metadata for one path.
func (m metadataBlobs) ensure(
	ctx context.Context,
	repoID string,
	blobs map[string][]byte,
	newSHA map[string]string,
	attrs func(path, sum string) map[string]string,
) {
	for path, data := range blobs {
		sum := newSHA[path]

		err := storage.CommitBlob(ctx, m.db, m.store, storage.BytesBlob(sum, data, attrs(path, sum)), func(context.Context, string) error {
			return nil
		})
		if err != nil {
			m.log.Errorw(m.who+": failed to verify metadata blob", "repo_id", repoID, "path", path, "sha256", sum, "error", err)
		}
	}
}

// reclaim deletes superseded metadata blobs that nothing references any more.
// sizes maps a checksum to the size its row recorded before the generation
// replaced it (see metadataSizes); a missing entry counts as unknown (0).
func (m metadataBlobs) reclaim(ctx context.Context, shas []string, sizes map[string]int64) {
	for _, sum := range shas {
		if err := m.reclaimOne(ctx, sum, sizes[sum]); err != nil {
			m.log.Warnw(m.who+": failed to delete superseded metadata blob", "sha256", sum, "error", err)
		}
	}
}

func (m metadataBlobs) reclaimOne(ctx context.Context, sum string, size int64) error {
	if err := storage.ValidateBlobID(sum); err != nil {
		return fmt.Errorf("invalid blob id: %w", err)
	}

	return storage.WithBlobLock(ctx, m.db, sum, func(ctx context.Context) error {
		var refs int
		if err := m.db.GetDB().
			QueryRowContext(ctx, `SELECT COUNT(*) FROM repository_metadata WHERE blob_sha256 = $1`, sum).
			Scan(&refs); err != nil {
			return fmt.Errorf("count metadata references: %w", err)
		}

		if refs > 0 {
			return nil
		}

		pkgRefs, err := m.db.BlobReferenceCount(ctx, sum)
		if err != nil {
			return fmt.Errorf("count package references: %w", err)
		}

		if pkgRefs > 0 {
			return nil
		}

		return storage.DiscardUnreferencedBytes(ctx, m.db, m.store, sum, size)
	})
}

// supersededMetadata compares the previous and the freshly generated metadata
// set. stalePaths are previous paths that are no longer generated (their rows
// must go); reclaim are blob checksums that were referenced by a previous row
// that was removed or re-pointed and that the new set no longer uses (candidates
// for deletion once nothing else references them).
func supersededMetadata(oldSHA, newSHA map[string]string) ([]string, []string) {
	var stalePaths, reclaim []string

	stillUsed := make(map[string]struct{}, len(newSHA))
	for _, sum := range newSHA {
		stillUsed[sum] = struct{}{}
	}

	seen := make(map[string]struct{})

	for path, old := range oldSHA {
		cur, kept := newSHA[path]
		if !kept {
			stalePaths = append(stalePaths, path)
		}

		if old == "" || (kept && cur == old) {
			continue
		}

		if _, ok := stillUsed[old]; ok {
			continue
		}

		if _, dup := seen[old]; dup {
			continue
		}

		seen[old] = struct{}{}

		reclaim = append(reclaim, old)
	}

	sort.Strings(stalePaths)
	sort.Strings(reclaim)

	return stalePaths, reclaim
}

// metadataSizes reads, inside the generation's transaction and before any row
// is replaced or removed, the sizes of the blobs the old rows point to
// (checksum -> bytes). The reclaim after the commit has no row left to ask, and
// the pending-deletion accounting needs the size.
func metadataSizes(ctx context.Context, tx sq.Transaction, oldSHA map[string]string) (map[string]int64, error) {
	shas := make([]string, 0, len(oldSHA))
	for _, sum := range oldSHA {
		shas = append(shas, sum)
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT blob_sha256, max(blob_size) FROM repository_metadata WHERE blob_sha256 = ANY($1::text[]) GROUP BY blob_sha256`,
		shas)
	if err != nil {
		return nil, fmt.Errorf("reading metadata blob sizes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	sizes := make(map[string]int64, len(shas))

	for rows.Next() {
		var sum string

		var size int64
		if err := rows.Scan(&sum, &size); err != nil {
			return nil, fmt.Errorf("scanning metadata blob sizes: %w", err)
		}

		sizes[sum] = size
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading metadata blob sizes: %w", err)
	}

	return sizes, nil
}

// snapshotMetadata lists the old rows with list and reads their blob sizes in
// the same transaction (see metadataSizes); who only labels the error.
func snapshotMetadata(
	ctx context.Context, tx sq.Transaction, who string, list func() (map[string]string, error),
) (map[string]string, map[string]int64, error) {
	oldSHA, err := list()
	if err != nil {
		return nil, nil, err
	}

	sizes, err := metadataSizes(ctx, tx, oldSHA)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", who, err)
	}

	return oldSHA, sizes, nil
}

// queryMetadataSums runs a query selecting (path, blob_sha256) from
// repository_metadata and returns path -> blob sha256. who and table only label
// the errors.
func queryMetadataSums(ctx context.Context, tx sq.Transaction, who, table, query string, args ...any) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: listing %s: %w", who, table, err)
	}
	defer func() { _ = rows.Close() }()

	old := make(map[string]string)

	for rows.Next() {
		var path, sum string
		if err := rows.Scan(&path, &sum); err != nil {
			return nil, fmt.Errorf("%s: scanning %s: %w", who, table, err)
		}

		old[path] = sum
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: listing %s: %w", who, table, err)
	}

	return old, nil
}
