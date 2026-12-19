-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Reverse dependencies of Maven packages (migration 039): the poms that were read
-- (package_dependency_sources) and the direct dependencies each declares
-- (package_dependencies).

-- Records that the pom of a hosted file was read, or reads it again. The row is
-- written only while pom_sha256 is the digest of the file's blob right now (the
-- file is held against a concurrent overwrite until the transaction ends), so a
-- reader that finished late cannot replace the edges of a newer pom. Nothing is
-- returned when the file is gone or has another digest, or when its pom was
-- already read at this sha256: the edges are current.
-- name: UpsertPackageDependencySourceFile :one
INSERT INTO package_dependency_sources (repository_id, file_id, dependent_name, dependent_version, pom_sha256, incomplete)
SELECT f.repository_id, f.id, sqlc.arg(dependent_name)::text, sqlc.arg(dependent_version)::text, b.sha256, sqlc.arg(incomplete)::boolean
FROM package_files f
JOIN blobs b ON b.id = f.blob_id
WHERE f.id = sqlc.arg(file_id)::uuid AND f.deleted_at IS NULL AND b.sha256 = sqlc.arg(pom_sha256)::text
FOR SHARE OF f
ON CONFLICT (file_id) WHERE file_id IS NOT NULL DO UPDATE
SET dependent_name = EXCLUDED.dependent_name, dependent_version = EXCLUDED.dependent_version,
    pom_sha256 = EXCLUDED.pom_sha256, incomplete = EXCLUDED.incomplete, scanned_at = now()
WHERE package_dependency_sources.pom_sha256 IS DISTINCT FROM EXCLUDED.pom_sha256
RETURNING id;

-- The same for the cache entry of a proxy repository, whose blob_key is the digest.
-- name: UpsertPackageDependencySourceCacheEntry :one
INSERT INTO package_dependency_sources (repository_id, cache_entry_id, dependent_name, dependent_version, pom_sha256, incomplete)
SELECT c.repository_id, c.id, sqlc.arg(dependent_name)::text, sqlc.arg(dependent_version)::text, c.blob_key, sqlc.arg(incomplete)::boolean
FROM proxy_cache_entries c
WHERE c.id = sqlc.arg(cache_entry_id)::uuid AND c.status_code = 200 AND c.blob_key = sqlc.arg(pom_sha256)::text
FOR SHARE OF c
ON CONFLICT (cache_entry_id) WHERE cache_entry_id IS NOT NULL DO UPDATE
SET dependent_name = EXCLUDED.dependent_name, dependent_version = EXCLUDED.dependent_version,
    pom_sha256 = EXCLUDED.pom_sha256, incomplete = EXCLUDED.incomplete, scanned_at = now()
WHERE package_dependency_sources.pom_sha256 IS DISTINCT FROM EXCLUDED.pom_sha256
RETURNING id;

-- name: DeletePackageDependencies :exec
DELETE FROM package_dependencies WHERE source_id = sqlc.arg(source_id)::uuid;

-- name: InsertPackageDependencies :exec
INSERT INTO package_dependencies (source_id, repository_id, dependency_name, declared_version, scope)
SELECT sqlc.arg(source_id)::uuid, sqlc.arg(repository_id)::uuid, d.name, d.version, d.scope
FROM (
    SELECT unnest(sqlc.arg(names)::text[]) AS name, unnest(sqlc.arg(versions)::text[]) AS version, unnest(sqlc.arg(scopes)::text[]) AS scope
) AS d
ON CONFLICT DO NOTHING;

-- The packages of a repository whose stored or cached poms declare a dependency
-- on dependency_name, one row per dependent version, declared version and scope.
-- A pom file in the trash and an uncached proxy entry do not count. version
-- restricts the rows to that declared version ('' = any). id is the listing row id of
-- a pom that declares the dependency (the newest, of a snapshot's builds), and
-- cache_key the upstream path of that pom for a proxy repository ('' for a hosted one).
-- name: ListPackageDependents :many
SELECT s.dependent_name::text AS dependent_name, s.dependent_version::text AS dependent_version,
       d.declared_version::text AS declared_version, d.scope::text AS scope,
       (array_agg(COALESCE(s.file_id, s.cache_entry_id) ORDER BY s.scanned_at DESC, s.id))[1]::uuid AS id,
       COALESCE((array_agg(c.cache_key ORDER BY s.scanned_at DESC, s.id))[1], '')::text AS cache_key
FROM package_dependencies d
JOIN package_dependency_sources s ON s.id = d.source_id
LEFT JOIN package_files f ON f.id = s.file_id
LEFT JOIN package_versions v ON v.id = f.version_id
LEFT JOIN proxy_cache_entries c ON c.id = s.cache_entry_id
WHERE d.repository_id = sqlc.arg(repository_id)::uuid AND d.dependency_name = sqlc.arg(dependency_name)::text
  AND (sqlc.arg(version)::text = '' OR d.declared_version = sqlc.arg(version)::text)
  AND ((f.id IS NOT NULL AND f.deleted_at IS NULL AND v.deleted_at IS NULL)
       OR (c.id IS NOT NULL AND c.status_code = 200 AND c.blob_key IS NOT NULL))
GROUP BY s.dependent_name, s.dependent_version, d.declared_version, d.scope
ORDER BY s.dependent_name, s.dependent_version, d.declared_version, d.scope
LIMIT sqlc.arg(max_rows)::int OFFSET sqlc.arg(skip_rows)::int;

-- How many of the poms of a repository that count as dependents were read
-- incompletely, so the dependents listed may miss some.
-- name: CountIncompletePackageDependencySources :one
SELECT count(*)::int AS incomplete
FROM package_dependency_sources s
LEFT JOIN package_files f ON f.id = s.file_id
LEFT JOIN package_versions v ON v.id = f.version_id
LEFT JOIN proxy_cache_entries c ON c.id = s.cache_entry_id
WHERE s.repository_id = sqlc.arg(repository_id)::uuid AND s.incomplete
  AND ((f.id IS NOT NULL AND f.deleted_at IS NULL AND v.deleted_at IS NULL)
       OR (c.id IS NOT NULL AND c.status_code = 200 AND c.blob_key IS NOT NULL));

-- The hosted maven poms (a pom without classifier) that no source row names yet,
-- or whose source was read at another digest than the blob has now, in id order
-- after the given id, for the backfill.
-- name: ListHostedPOMsWithoutDependencies :many
SELECT f.id::uuid AS file_id, f.repository_id::uuid AS repository_id, p.name::text AS dependent_name,
       v.version::text AS dependent_version, b.sha256::text AS sha256
FROM package_files f
JOIN repositories r ON r.id = f.repository_id AND r.deleted_at IS NULL AND r.format = 'maven' AND r.repo_type = 'hosted'
JOIN maven_files m ON m.id = f.id AND m.extension = 'pom' AND m.classifier = ''
JOIN package_versions v ON v.id = f.version_id AND v.deleted_at IS NULL
JOIN packages p ON p.id = v.package_id
JOIN blobs b ON b.id = f.blob_id
WHERE f.deleted_at IS NULL AND f.id > sqlc.arg(after_id)::uuid
  AND NOT EXISTS (SELECT 1 FROM package_dependency_sources s WHERE s.file_id = f.id AND s.pom_sha256 = b.sha256)
ORDER BY f.id
LIMIT sqlc.arg(max_rows)::int;

-- The cached poms of the maven proxy repositories that no source row names yet,
-- or whose source was read at another digest than the cache entry has now, in id
-- order after the given id, for the backfill.
-- name: ListCachedPOMsWithoutDependencies :many
SELECT c.id::uuid AS cache_entry_id, c.repository_id::uuid AS repository_id, c.cache_key::text AS cache_key, c.blob_key::text AS sha256
FROM proxy_cache_entries c
JOIN repositories r ON r.id = c.repository_id AND r.deleted_at IS NULL AND r.format = 'maven' AND r.repo_type = 'proxy'
WHERE c.status_code = 200 AND c.blob_key IS NOT NULL AND c.cache_key LIKE '%.pom' AND c.id > sqlc.arg(after_id)::uuid
  AND NOT EXISTS (SELECT 1 FROM package_dependency_sources s WHERE s.cache_entry_id = c.id AND s.pom_sha256 = c.blob_key)
ORDER BY c.id
LIMIT sqlc.arg(max_rows)::int;
