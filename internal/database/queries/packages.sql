-- Generic package tables (migrations/001_baseline.sql, docs/design/format-plugins.md). These
-- are the write primitives every format store composes in one transaction;
-- format-specific reads live in the per-format query files.

-- The package of a repository by its identity. Every write to a package bumps
-- updated_at (the npm packument ETag), and the attrs of a later write are
-- merged over the stored ones.
-- name: UpsertPackage :one
INSERT INTO packages AS p (repository_id, format, name, name_key, attrs)
VALUES (sqlc.arg(repository_id), sqlc.arg(format), sqlc.arg(name), sqlc.arg(name_key), sqlc.arg(attrs)::jsonb)
ON CONFLICT (repository_id, name_key) DO UPDATE
   SET attrs = p.attrs || EXCLUDED.attrs, updated_at = now()
RETURNING p.id;

-- The live version of a package by its version_key.
-- name: GetLiveVersionID :one
SELECT id FROM package_versions WHERE package_id = $1 AND version_key = $2 AND deleted_at IS NULL;

-- A new live version; no row comes back when a concurrent writer created it
-- first.
-- name: InsertVersion :one
INSERT INTO package_versions (package_id, repository_id, version, version_key, metadata, created_at)
VALUES (sqlc.arg(package_id), sqlc.arg(repository_id), sqlc.arg(version), sqlc.arg(version_key),
        sqlc.arg(metadata)::jsonb, COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT (package_id, version_key) WHERE deleted_at IS NULL DO NOTHING
RETURNING id;

-- name: SetVersionMetadata :exec
UPDATE package_versions SET metadata = sqlc.arg(metadata)::jsonb, updated_at = now()
WHERE id = sqlc.arg(id);

-- name: VersionHasLiveFiles :one
SELECT EXISTS (SELECT 1 FROM package_files WHERE version_id = $1 AND deleted_at IS NULL)::boolean;

-- One file of a version. A live file with the same path in the repository is
-- a duplicate: no row comes back.
-- name: InsertPackageFile :one
INSERT INTO package_files (version_id, repository_id, path, filename, blob_id, size_bytes, role, listed, arch, part,
                           attrs, checksums, unit_key, download_count, created_at)
VALUES (sqlc.arg(version_id), sqlc.arg(repository_id), sqlc.arg(path), sqlc.arg(filename), sqlc.narg(blob_id),
        sqlc.narg(size_bytes), sqlc.arg(role), sqlc.arg(listed), sqlc.arg(arch), sqlc.arg(part),
        sqlc.arg(attrs)::jsonb, sqlc.arg(checksums)::jsonb, sqlc.narg(unit_key), sqlc.arg(download_count),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT (repository_id, path) WHERE deleted_at IS NULL DO NOTHING
RETURNING id, created_at, updated_at;

-- Hard delete of files (the quota trigger releases their usage). The versions
-- they leave empty are pruned by PruneEmptyVersions.
-- name: DeletePackageFilesByID :many
DELETE FROM package_files WHERE repository_id = sqlc.arg(repository_id) AND id = ANY(sqlc.arg(ids)::uuid[])
RETURNING id, version_id, blob_id;

-- The prune statements below decide on emptiness with a snapshot that cannot
-- see a concurrent writer's uncommitted file. Locking the rows first (packages
-- before versions, each in id order: the order writePackageTx takes them)
-- makes the DELETE wait for that writer's commit, and run as a later statement
-- with a snapshot that sees the file.
-- name: LockPackagesOfVersions :exec
SELECT p.id FROM packages p
WHERE p.id IN (SELECT v.package_id FROM package_versions v WHERE v.id = ANY(sqlc.arg(ids)::uuid[]))
ORDER BY p.id
FOR UPDATE OF p;

-- name: LockVersions :exec
SELECT v.id FROM package_versions v
WHERE v.id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY v.id
FOR UPDATE OF v;

-- The same locks for a writer that starts from file ids: taken before the file
-- rows are changed, so it cannot deadlock with an upload, which locks the
-- package first too.
-- name: LockPackagesOfFiles :exec
SELECT p.id FROM packages p
WHERE p.id IN (SELECT v.package_id FROM package_files f JOIN package_versions v ON v.id = f.version_id
               WHERE f.id = ANY(sqlc.arg(file_ids)::uuid[]))
ORDER BY p.id
FOR UPDATE OF p;

-- name: LockVersionsOfFiles :exec
SELECT v.id FROM package_versions v
WHERE v.id IN (SELECT f.version_id FROM package_files f WHERE f.id = ANY(sqlc.arg(file_ids)::uuid[]))
ORDER BY v.id
FOR UPDATE OF v;

-- name: LockPackage :exec
SELECT id FROM packages WHERE id = $1 FOR UPDATE;

-- name: PruneEmptyVersions :many
DELETE FROM package_versions v
WHERE v.id = ANY(sqlc.arg(ids)::uuid[])
  AND NOT EXISTS (SELECT 1 FROM package_files f WHERE f.version_id = v.id)
RETURNING v.package_id;

-- name: PruneEmptyPackages :exec
DELETE FROM packages p
WHERE p.id = ANY(sqlc.arg(ids)::uuid[])
  AND NOT EXISTS (SELECT 1 FROM package_versions v WHERE v.package_id = p.id);

-- name: AddFileDownloads :exec
-- Adds the batched download counts of the flush (ids[i] gained counts[i], the
-- latest at lasts[i]) and moves last_downloaded_at forward to the latest of the
-- stored and the flushed time (replicas flush independently and out of order).
-- The rows are locked in id order so two replicas flushing overlapping sets
-- cannot deadlock each other. A trashed file is skipped, and updated_at is left
-- alone: a download is not a modification (the table trigger agrees).
WITH due AS (
    SELECT f.id, v.n, v.last
    FROM package_files f
    JOIN (
        SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(counts)::bigint[]) AS n,
               unnest(sqlc.arg(lasts)::timestamptz[]) AS last
    ) v ON f.id = v.id
    WHERE f.deleted_at IS NULL
    ORDER BY f.id
    FOR UPDATE OF f
)
UPDATE package_files f SET download_count = f.download_count + due.n,
                           last_downloaded_at = GREATEST(f.last_downloaded_at, due.last)
FROM due WHERE f.id = due.id;

-- name: AddDockerDownloads :exec
-- The docker half of the flush: images[i] of repository_ids[i] had its manifest
-- pulled as refs[i] (tag name or digest), the latest at lasts[i]. A repository
-- deleted meanwhile is skipped. Rows are inserted in key order so two replicas
-- cannot deadlock each other.
INSERT INTO docker_downloads (repository_id, image, reference, last_downloaded_at)
SELECT v.repository_id, v.image, v.reference, v.last
FROM (
    SELECT unnest(sqlc.arg(repository_ids)::uuid[]) AS repository_id, unnest(sqlc.arg(images)::text[]) AS image,
           unnest(sqlc.arg(refs)::text[]) AS reference, unnest(sqlc.arg(lasts)::timestamptz[]) AS last
) v
WHERE EXISTS (SELECT 1 FROM repositories r WHERE r.id = v.repository_id)
ORDER BY v.repository_id, v.image, v.reference
ON CONFLICT (repository_id, image, reference)
DO UPDATE SET last_downloaded_at = GREATEST(docker_downloads.last_downloaded_at, EXCLUDED.last_downloaded_at);

-- The downloads of a package version: the total of its listed live files and the
-- latest download of any of them (NULL when none was counted).

-- name: GetVersionDownloadStats :one
SELECT COALESCE(SUM(f.download_count), 0)::bigint AS downloads, MAX(f.last_downloaded_at) AS last_downloaded_at
FROM package_files f
WHERE f.version_id = sqlc.arg(version_id)::uuid AND f.repository_id = sqlc.arg(repo_id)::uuid
  AND f.deleted_at IS NULL AND f.listed;

-- The packument-style validator of a package: every write that changes what a
-- package page shows bumps it.
-- name: TouchPackage :exec
UPDATE packages SET updated_at = now() WHERE id = $1;
