// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"time"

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

// supersededGrace is how long an index file that is named after its checksum
// stays after the generation that replaced it. It exceeds the 5 minutes for which
// caches may reuse the repomd.xml that names it.
const supersededGrace = 15 * time.Minute

// checksumNamed matches the index files of rpm repositories that are named after
// their checksum: a new generation writes them next to the old ones.
var checksumNamed = regexp.MustCompile(`(^|/)repodata/[0-9a-f]{64}-[^/]+$`)

// dropSuperseded removes the rows of stalePaths, the paths a generation (newSHA)
// no longer has. Those named after their checksum are only marked; a later
// generation removes them once supersededGrace has passed. The blobs of the rows
// that stay are not reclaimed, because reclaim keeps what a row references.
func dropSuperseded(ctx context.Context, tx sq.Transaction, repoID string, stalePaths []string, newSHA map[string]string) error {
	var gone, retired, current []string

	for _, path := range stalePaths {
		if checksumNamed.MatchString(path) {
			retired = append(retired, path)
		} else {
			gone = append(gone, path)
		}
	}

	for path := range newSHA {
		if checksumNamed.MatchString(path) {
			current = append(current, path)
		}
	}

	for _, step := range []struct {
		query string
		paths []string
		args  []any
	}{
		{query: `DELETE FROM repository_metadata WHERE repository_id = $1 AND path = ANY($2::text[])`, paths: gone},
		{
			query: `DELETE FROM repository_metadata WHERE repository_id = $1 AND path = ANY($2::text[])
				AND superseded_at < now() - make_interval(secs => $3)`,
			paths: retired, args: []any{supersededGrace.Seconds()},
		},
		{
			// clock_timestamp, not now(): the grace time counts from here, after
			// the generation has written its blobs, not from the transaction start.
			query: `UPDATE repository_metadata SET superseded_at = clock_timestamp()
				WHERE repository_id = $1 AND path = ANY($2::text[]) AND superseded_at IS NULL`,
			paths: retired,
		},
		{
			// The same content as before an earlier change has the same name.
			query: `UPDATE repository_metadata SET superseded_at = NULL
				WHERE repository_id = $1 AND path = ANY($2::text[]) AND superseded_at IS NOT NULL`,
			paths: current,
		},
	} {
		if len(step.paths) == 0 {
			continue
		}

		if _, err := tx.ExecContext(ctx, step.query, append([]any{repoID, step.paths}, step.args...)...); err != nil {
			return fmt.Errorf("dropping superseded repository_metadata: %w", err)
		}
	}

	return nil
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

// generatedMetadataStore is the part of the database publishGenerated needs.
type generatedMetadataStore interface {
	metadataBlobsStore
	BeginTx(ctx context.Context) (sq.Transaction, error)
}

// publishGenerated makes blobs (by repository_metadata path) the generated
// metadata of a repository: it stores them, points the repository_metadata rows
// at them, drops the rows of paths that are no longer generated and reclaims
// the superseded blobs. The rows are written under the locks of all the blobs,
// the unchanged ones included, so every committed row has its object: a reclaim
// of another repository cannot remove one in between, and an object that went
// missing is stored again. listOld is a query over repository_metadata, with
// the repository id as $1, selecting (path, blob_sha256) of the rows this
// generation owns. who labels errors and logs.
func publishGenerated(
	ctx context.Context,
	db generatedMetadataStore,
	store storage.BlobStore,
	log *logger.Logger,
	who, format, repoID, listOld string,
	blobs map[string][]byte,
) error {
	newSHA := make(map[string]string, len(blobs))
	stored := make([]storage.Blob, 0, len(blobs))

	for path, data := range blobs {
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		newSHA[path] = sum
		stored = append(stored, storage.BytesBlob(sum, data, map[string]string{"path": path, "format": format, "repo_id": repoID}))
	}

	var (
		reclaim []string
		oldSize map[string]int64
	)

	err := storage.CommitBlobs(ctx, db, store, stored, func(ctx context.Context, _ []string) error {
		var err error

		reclaim, oldSize, err = replaceMetadataRows(ctx, db, who, repoID, listOld, blobs, newSHA)

		return err
	})
	if err != nil {
		return fmt.Errorf("%s: publishing metadata: %w", who, err)
	}

	metadataBlobs{db: db, store: store, log: log, who: who}.reclaim(ctx, reclaim, oldSize)

	return nil
}

// replaceMetadataRows points the repository_metadata rows of a repository at
// blobs in one transaction and removes the rows of paths that are no longer
// generated. It returns the checksums that were superseded and the sizes their
// rows recorded. It runs under blob locks and takes none itself.
func replaceMetadataRows(
	ctx context.Context,
	db generatedMetadataStore,
	who, repoID, listOld string,
	blobs map[string][]byte,
	newSHA map[string]string,
) ([]string, map[string]int64, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	oldSHA, oldSize, err := snapshotMetadata(ctx, tx, who, func() (map[string]string, error) {
		return queryMetadataSums(ctx, tx, who, "repo_metadata", listOld, repoID)
	})
	if err != nil {
		return nil, nil, err
	}

	for path, data := range blobs {
		if oldSHA[path] == newSHA[path] {
			continue
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO repository_metadata (id, repository_id, path, blob_sha256, blob_size, last_generated)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, now())
			ON CONFLICT (repository_id, path) DO UPDATE
			SET blob_sha256 = $3, blob_size = $4, last_generated = now()
		`, repoID, path, newSHA[path], int64(len(data))); err != nil {
			return nil, nil, fmt.Errorf("updating repo_metadata for %s: %w", path, err)
		}
	}

	stalePaths, reclaim := supersededMetadata(oldSHA, newSHA)

	for _, path := range stalePaths {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM repository_metadata WHERE repository_id = $1 AND path = $2`, repoID, path); err != nil {
			return nil, nil, fmt.Errorf("deleting stale repo_metadata %s: %w", path, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit: %w", err)
	}

	return reclaim, oldSize, nil
}
