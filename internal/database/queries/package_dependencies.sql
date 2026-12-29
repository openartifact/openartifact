-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Reverse dependencies of Maven packages (migrations 041 and 058): the poms that were read
-- (package_dependency_sources) and the direct dependencies each declares
-- (package_dependencies).

-- Records that the pom of a hosted file was read, or reads it again. The row is
-- written only while pom_sha256 is the digest of the file's blob right now (the
-- file is held against a concurrent overwrite until the transaction ends), so a
-- reader that finished late cannot replace the edges of a newer pom. Nothing is
-- returned when the file is gone or has another digest, or when its pom was
-- already read at this sha256 by this reader: the edges are current. A pom that
-- names a parent or a BOM is left to be resolved.
-- name: UpsertPackageDependencySourceFile :one
INSERT INTO package_dependency_sources AS s (repository_id, file_id, dependent_name, dependent_version, pom_sha256,
    incomplete, parser, model, refs, revision, resolved_revision, announced)
SELECT f.repository_id, f.id, sqlc.arg(dependent_name)::text, sqlc.arg(dependent_version)::text, b.sha256,
       sqlc.arg(incomplete)::boolean, sqlc.arg(parser)::int, sqlc.narg(model)::jsonb, COALESCE(sqlc.arg(refs)::text[], '{}'),
       1, CASE WHEN sqlc.arg(unresolved)::boolean THEN 0 ELSE 1 END, false
FROM package_files f
JOIN blobs b ON b.id = f.blob_id
WHERE f.id = sqlc.arg(file_id)::uuid AND f.deleted_at IS NULL AND b.sha256 = sqlc.arg(pom_sha256)::text
FOR SHARE OF f
ON CONFLICT (file_id) WHERE file_id IS NOT NULL DO UPDATE
SET dependent_name = EXCLUDED.dependent_name, dependent_version = EXCLUDED.dependent_version,
    pom_sha256 = EXCLUDED.pom_sha256, incomplete = EXCLUDED.incomplete, resolve_incomplete = false, scanned_at = now(),
    parser = EXCLUDED.parser, model = EXCLUDED.model, refs = EXCLUDED.refs, revision = s.revision + 1,
    resolved_revision = CASE WHEN sqlc.arg(unresolved)::boolean THEN s.resolved_revision ELSE s.revision + 1 END,
    announced = false
WHERE s.pom_sha256 IS DISTINCT FROM EXCLUDED.pom_sha256 OR s.parser < EXCLUDED.parser
RETURNING s.id;

-- The same for the cache entry of a proxy repository, whose blob_key is the digest.
-- name: UpsertPackageDependencySourceCacheEntry :one
INSERT INTO package_dependency_sources AS s (repository_id, cache_entry_id, dependent_name, dependent_version, pom_sha256,
    incomplete, parser, model, refs, revision, resolved_revision, announced)
SELECT c.repository_id, c.id, sqlc.arg(dependent_name)::text, sqlc.arg(dependent_version)::text, c.blob_key,
       sqlc.arg(incomplete)::boolean, sqlc.arg(parser)::int, sqlc.narg(model)::jsonb, COALESCE(sqlc.arg(refs)::text[], '{}'),
       1, CASE WHEN sqlc.arg(unresolved)::boolean THEN 0 ELSE 1 END, false
FROM proxy_cache_entries c
WHERE c.id = sqlc.arg(cache_entry_id)::uuid AND c.status_code = 200 AND c.blob_key = sqlc.arg(pom_sha256)::text
FOR SHARE OF c
ON CONFLICT (cache_entry_id) WHERE cache_entry_id IS NOT NULL DO UPDATE
SET dependent_name = EXCLUDED.dependent_name, dependent_version = EXCLUDED.dependent_version,
    pom_sha256 = EXCLUDED.pom_sha256, incomplete = EXCLUDED.incomplete, resolve_incomplete = false, scanned_at = now(),
    parser = EXCLUDED.parser, model = EXCLUDED.model, refs = EXCLUDED.refs, revision = s.revision + 1,
    resolved_revision = CASE WHEN sqlc.arg(unresolved)::boolean THEN s.resolved_revision ELSE s.revision + 1 END,
    announced = false
WHERE s.pom_sha256 IS DISTINCT FROM EXCLUDED.pom_sha256 OR s.parser < EXCLUDED.parser
RETURNING s.id;

-- name: DeletePackageDependencies :exec
DELETE FROM package_dependencies WHERE source_id = sqlc.arg(source_id)::uuid;

-- name: InsertPackageDependencies :exec
INSERT INTO package_dependencies (source_id, repository_id, dependency_name, declared_version, resolved_version, scope,
    optional, via, own, own_declared, own_scope, own_optional)
SELECT sqlc.arg(source_id)::uuid, sqlc.arg(repository_id)::uuid, d.name, d.declared, d.resolved, d.scope,
       d.optional, d.via::uuid[], d.own, d.own_declared, d.own_scope, d.own_optional
FROM jsonb_to_recordset(sqlc.arg(dependencies)::jsonb) AS d(
    name text, declared text, resolved text, scope text, optional boolean, via text, own boolean,
    own_declared text, own_scope text, own_optional boolean)
ON CONFLICT DO NOTHING;

-- The packages whose stored or cached poms declare a dependency on
-- dependency_name, in the readable repositories, one row per repository,
-- dependent version, declared version and scope. A row derived from a repository
-- outside readable shows only what the pom itself states. A pom file in the
-- trash and an uncached proxy entry do not count. version restricts the rows to
-- those declaring that version or an unresolved one ('' = any). id is the listing
-- row id of a pom that declares the dependency (the newest, of a snapshot's
-- builds), and cache_key the upstream path of that pom for a proxy repository.
-- name: ListPackageDependents :many
SELECT s.repository_name, s.repository_type, s.dependent_name::text AS dependent_name,
       s.dependent_version::text AS dependent_version, x.declared::text AS declared_version,
       x.version::text AS resolved_version, x.scope::text AS scope, x.optional::boolean AS optional,
       (array_agg(s.row_id ORDER BY s.scanned_at DESC, s.id))[1]::uuid AS id,
       (array_agg(s.cache_key ORDER BY s.scanned_at DESC, s.id))[1]::text AS cache_key
FROM package_dependencies d
CROSS JOIN LATERAL (
    SELECT CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.resolved_version
                WHEN d.own_declared !~ '[][(),]' THEN d.own_declared ELSE '' END AS version,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.declared_version ELSE d.own_declared END AS declared,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.scope ELSE d.own_scope END AS scope,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.optional ELSE d.own_optional END AS optional
) AS x
JOIN maven_dependency_sources s ON s.id = d.source_id
WHERE d.dependency_name = sqlc.arg(dependency_name)::text
  AND d.repository_id = ANY(sqlc.arg(readable)::uuid[])
  AND (d.own OR d.via <@ sqlc.arg(readable)::uuid[])
  AND (sqlc.arg(version)::text = '' OR x.version IN (sqlc.arg(version)::text, ''))
GROUP BY s.repository_name, s.repository_type, s.dependent_name, s.dependent_version, x.declared, x.version, x.scope, x.optional
ORDER BY s.dependent_name, s.dependent_version, s.repository_name, x.declared, x.scope, x.optional
LIMIT sqlc.arg(max_rows)::int OFFSET sqlc.arg(skip_rows)::int;

-- One step up from a set of package versions (a version '' means any): the poms
-- of the readable repositories that declare one of them, resolved links first,
-- then hosted poms.
-- name: ListMavenDependentEdges :many
SELECT s.repository_name, s.repository_type, s.dependent_name::text AS dependent_name,
       s.dependent_version::text AS dependent_version, s.row_id::uuid AS id, s.cache_key::text AS cache_key,
       d.dependency_name::text AS dependency_name, t.version::text AS target_version,
       x.declared::text AS declared_version, x.version::text AS resolved_version, x.scope::text AS scope, x.optional::boolean AS optional
FROM (SELECT unnest(sqlc.arg(names)::text[]) AS name, unnest(sqlc.arg(versions)::text[]) AS version) AS t
JOIN package_dependencies d ON d.dependency_name = t.name
CROSS JOIN LATERAL (
    SELECT CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.resolved_version
                WHEN d.own_declared !~ '[][(),]' THEN d.own_declared ELSE '' END AS version,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.declared_version ELSE d.own_declared END AS declared,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.scope ELSE d.own_scope END AS scope,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.optional ELSE d.own_optional END AS optional
) AS x
JOIN maven_dependency_sources s ON s.id = d.source_id
WHERE d.repository_id = ANY(sqlc.arg(readable)::uuid[])
  AND (d.own OR d.via <@ sqlc.arg(readable)::uuid[])
  AND (t.version = '' OR x.version IN (t.version, ''))
ORDER BY (x.version = ''), (s.repository_type <> 'hosted'), s.dependent_name, s.dependent_version, s.repository_name, x.scope
LIMIT sqlc.arg(max_rows)::int;

-- One step down from a set of package versions (a version '' means any): what
-- their poms in the readable repositories declare. hosted_only starts a walk at
-- the poms of hosted repositories.
-- name: ListMavenDependencyNodes :many
SELECT DISTINCT d.dependency_name::text AS dependency_name, x.version::text AS resolved_version,
       x.scope::text AS scope, x.optional::boolean AS optional
FROM (SELECT unnest(sqlc.arg(names)::text[]) AS name, unnest(sqlc.arg(versions)::text[]) AS version) AS t
JOIN maven_dependency_sources s ON s.dependent_name = t.name AND (t.version = '' OR s.dependent_version = t.version)
JOIN package_dependencies d ON d.source_id = s.id
CROSS JOIN LATERAL (
    SELECT CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.resolved_version
                WHEN d.own_declared !~ '[][(),]' THEN d.own_declared ELSE '' END AS version,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.scope ELSE d.own_scope END AS scope,
           CASE WHEN d.via <@ sqlc.arg(readable)::uuid[] THEN d.optional ELSE d.own_optional END AS optional
) AS x
WHERE s.repository_id = ANY(sqlc.arg(readable)::uuid[])
  AND (NOT sqlc.arg(hosted_only)::boolean OR s.repository_type = 'hosted')
  AND (d.own OR d.via <@ sqlc.arg(readable)::uuid[])
LIMIT sqlc.arg(max_rows)::int;

-- How many of the poms of the repositories that count as dependents were read
-- incompletely, so the dependents listed may miss some.
-- name: CountIncompletePackageDependencySources :one
SELECT count(*)::int AS incomplete
FROM maven_dependency_sources s
WHERE s.repository_id = ANY(sqlc.arg(readable)::uuid[]) AND s.incomplete;

-- The hosted maven poms (a pom without classifier) that no source row names yet,
-- or whose source was read at another digest than the blob has now or by an
-- older reader, in id order after the given id, for the backfill.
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
  AND NOT EXISTS (SELECT 1 FROM package_dependency_sources s
                  WHERE s.file_id = f.id AND s.pom_sha256 = b.sha256 AND s.parser >= sqlc.arg(parser)::int)
ORDER BY f.id
LIMIT sqlc.arg(max_rows)::int;

-- The cached poms of the maven proxy repositories that no source row names yet,
-- or whose source was read at another digest than the cache entry has now or by
-- an older reader, in id order after the given id, for the backfill.
-- name: ListCachedPOMsWithoutDependencies :many
SELECT c.id::uuid AS cache_entry_id, c.repository_id::uuid AS repository_id, c.cache_key::text AS cache_key, c.blob_key::text AS sha256
FROM proxy_cache_entries c
JOIN repositories r ON r.id = c.repository_id AND r.deleted_at IS NULL AND r.format = 'maven' AND r.repo_type = 'proxy'
WHERE c.status_code = 200 AND c.blob_key IS NOT NULL AND c.cache_key LIKE '%.pom' AND c.id > sqlc.arg(after_id)::uuid
  AND NOT EXISTS (SELECT 1 FROM package_dependency_sources s
                  WHERE s.cache_entry_id = c.id AND s.pom_sha256 = c.blob_key AND s.parser >= sqlc.arg(parser)::int)
ORDER BY c.id
LIMIT sqlc.arg(max_rows)::int;

-- Marks the poms that refer to one of up to max_rows newly read poms to be
-- resolved again. Run with AnnouncePackageDependencySources in one transaction,
-- for the same ids.
-- name: ListUnannouncedPackageDependencySources :many
SELECT id FROM package_dependency_sources WHERE NOT announced ORDER BY id LIMIT sqlc.arg(max_rows)::int FOR UPDATE;

-- name: AnnouncePackageDependencySources :exec
UPDATE package_dependency_sources SET announced = true WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: MarkPackageDependencySourcesReferringTo :exec
UPDATE package_dependency_sources SET revision = revision + 1
WHERE refs && ARRAY(
        SELECT n.dependent_name || ':' || n.dependent_version
        FROM package_dependency_sources n WHERE n.id = ANY(sqlc.arg(ids)::uuid[]))
  AND model IS NOT NULL;

-- Marks the poms for which another pom, or none, now stands for one of their
-- parents or BOMs than the last resolution read, to be resolved again. The state
-- is computed as MarkPackageDependencySourceResolved records it, but for all poms
-- at once: one lookup per pom is far slower.
-- name: MarkPackageDependencySourcesWithChangedRefs :execrows
WITH want AS (
    SELECT p.id, p.repository_id, p.refs_state, ref,
           split_part(ref, ':', 1) || ':' || split_part(ref, ':', 2) AS name, split_part(ref, ':', 3) AS version
    FROM package_dependency_sources p
    CROSS JOIN LATERAL unnest(p.refs) AS ref
    WHERE p.model IS NOT NULL AND p.revision = p.resolved_revision
), choices AS (
    SELECT dependent_name, dependent_version, repository_id, id, pom_sha256 FROM maven_pom_choices
), firsts AS (
    SELECT DISTINCT ON (dependent_name, dependent_version) dependent_name, dependent_version, id, pom_sha256
    FROM choices
    ORDER BY dependent_name, dependent_version, repository_id
), states AS (
    SELECT w.id, w.refs_state,
           md5(string_agg(w.ref || '=' || COALESCE(o.id::text || o.pom_sha256, f.id::text || f.pom_sha256, ''), ',' ORDER BY w.ref)) AS state
    FROM want w
    LEFT JOIN choices o ON o.dependent_name = w.name AND o.dependent_version = w.version AND o.repository_id = w.repository_id
    LEFT JOIN firsts f ON f.dependent_name = w.name AND f.dependent_version = w.version
    GROUP BY w.id, w.refs_state
)
UPDATE package_dependency_sources s SET revision = s.revision + 1
FROM states
WHERE s.id = states.id AND states.state <> states.refs_state AND s.revision = s.resolved_revision;

-- The poms to resolve again, in id order after the given id.
-- name: ListStalePackageDependencySources :many
SELECT id, repository_id, revision, model
FROM package_dependency_sources
WHERE revision <> resolved_revision AND id > sqlc.arg(after_id)::uuid
ORDER BY id
LIMIT sqlc.arg(max_rows)::int;

-- The stored pom of a package version, as maven_pom_source picks it, and what
-- identifies it in refs_state.
-- name: GetMavenPOMModel :one
SELECT s.repository_id, s.model, (p.id::text || p.pom_sha256)::text AS fingerprint
FROM maven_dependency_sources s
JOIN package_dependency_sources p ON p.id = s.id
WHERE s.id = maven_pom_source(sqlc.arg(name)::text, sqlc.arg(version)::text, sqlc.arg(preferred_repository)::uuid);

-- Records the resolution of a pom read at revision; no row when it changed since.
-- seen maps each ref looked up to the pom it read ('' none), so that a parent
-- deleted since is noticed; a ref that was not looked up gets the current one.
-- name: MarkPackageDependencySourceResolved :one
UPDATE package_dependency_sources s
SET resolved_revision = revision, refs = COALESCE(sqlc.arg(refs)::text[], '{}'),
    refs_state = (
        SELECT COALESCE(md5(string_agg(r.ref || '=' || COALESCE(sqlc.arg(seen)::jsonb ->> r.ref, p.id::text || p.pom_sha256, ''), ',' ORDER BY r.ref)), '')
        FROM unnest(COALESCE(sqlc.arg(refs)::text[], '{}')) AS r(ref)
        LEFT JOIN package_dependency_sources p
          ON (sqlc.arg(seen)::jsonb ->> r.ref) IS NULL
         AND p.id = maven_pom_source(split_part(r.ref, ':', 1) || ':' || split_part(r.ref, ':', 2),
                                     split_part(r.ref, ':', 3), s.repository_id)
    ),
    resolve_incomplete = sqlc.arg(incomplete)::boolean
WHERE s.id = sqlc.arg(id)::uuid AND s.revision = sqlc.arg(revision)::bigint
RETURNING s.repository_id;

-- name: ClearMavenPulledInBuild :exec
DELETE FROM maven_pulled_in_build;

-- What the hosted poms declare, the first level of maven_pulled_in, at most
-- max_rows rows.
-- name: SeedMavenPulledInBuild :execrows
INSERT INTO maven_pulled_in_build
SELECT DISTINCT ON (c.dependency_name, c.version, c.exact, c.repos, c.unless_repos) c.*
FROM (
    SELECT e.dependency_name, e.version, e.version <> '' AS exact,
           ARRAY(SELECT DISTINCT u FROM unnest(s.repository_id || e.needs) AS u ORDER BY u) AS repos,
           ARRAY(SELECT DISTINCT u FROM unnest(e.unless_repos) AS u ORDER BY u) AS unless_repos,
           s.repository_id AS root_repository_id, s.dependent_name AS root_name, s.dependent_version AS root_version,
           e.scope AS root_scope, e.optional AS root_optional, 1 AS depth
    FROM maven_dependency_sources s
    JOIN maven_dependency_edges e ON e.source_id = s.id
    WHERE s.repository_type = 'hosted'
) AS c
WHERE c.unless_repos = '{}' OR NOT c.unless_repos <@ c.repos
ORDER BY c.dependency_name, c.version, c.exact, c.repos, c.unless_repos,
         (c.root_scope IN ('test', 'provided', 'system') OR c.root_optional), c.root_name, c.root_version DESC
LIMIT sqlc.arg(max_rows)::int
ON CONFLICT DO NOTHING;

-- The next level: what the poms of the packages reached at depth pass on, at
-- most max_rows new rows. A row carries one condition unless_repos, so a chain
-- that would need two different ones is left out.
-- name: ExpandMavenPulledInBuild :execrows
INSERT INTO maven_pulled_in_build
SELECT DISTINCT ON (c.dependency_name, c.version, c.exact, c.repos, c.unless_repos) c.*
FROM (
    SELECT e.dependency_name, e.version, n.exact AND e.version <> '' AS exact,
           ARRAY(SELECT DISTINCT u FROM unnest(n.repos || s.repository_id || e.needs) AS u ORDER BY u) AS repos,
           ARRAY(SELECT DISTINCT u FROM unnest(n.unless_repos || e.unless_repos) AS u ORDER BY u) AS unless_repos,
           n.root_repository_id, n.root_name, n.root_version, n.root_scope, n.root_optional, n.depth + 1 AS depth
    FROM maven_pulled_in_build n
    JOIN maven_dependency_sources s ON s.dependent_name = n.dependency_name AND (n.version = '' OR s.dependent_version = n.version)
    JOIN maven_dependency_edges e ON e.source_id = s.id
    WHERE n.depth = sqlc.arg(depth)::int AND e.scope IN ('compile', 'runtime') AND NOT e.optional
      AND (n.unless_repos = '{}' OR e.unless_repos = '{}'
           OR (n.unless_repos @> e.unless_repos AND n.unless_repos <@ e.unless_repos))
) AS c
WHERE (c.unless_repos = '{}' OR NOT c.unless_repos <@ c.repos)
  AND NOT EXISTS (SELECT 1 FROM maven_pulled_in_build b
                  WHERE b.dependency_name = c.dependency_name AND b.version = c.version AND b.exact = c.exact
                    AND b.repos = c.repos AND b.unless_repos = c.unless_repos)
ORDER BY c.dependency_name, c.version, c.exact, c.repos, c.unless_repos
LIMIT sqlc.arg(max_rows)::int
ON CONFLICT DO NOTHING;

-- name: DeleteStaleMavenPulledIn :exec
DELETE FROM maven_pulled_in p
WHERE NOT EXISTS (SELECT 1 FROM maven_pulled_in_build b
                  WHERE b.dependency_name = p.dependency_name AND b.version = p.version AND b.exact = p.exact AND b.repos = p.repos
                    AND b.unless_repos = p.unless_repos);

-- name: UpsertMavenPulledIn :exec
INSERT INTO maven_pulled_in AS p
SELECT dependency_name, version, exact, repos, unless_repos, root_repository_id, root_name, root_version, root_scope, root_optional
FROM maven_pulled_in_build
ON CONFLICT (dependency_name, version, exact, repos, unless_repos) DO UPDATE
SET root_repository_id = EXCLUDED.root_repository_id, root_name = EXCLUDED.root_name, root_version = EXCLUDED.root_version,
    root_scope = EXCLUDED.root_scope, root_optional = EXCLUDED.root_optional
WHERE (p.root_repository_id, p.root_name, p.root_version, p.root_scope, p.root_optional)
      IS DISTINCT FROM (EXCLUDED.root_repository_id, EXCLUDED.root_name, EXCLUDED.root_version, EXCLUDED.root_scope, EXCLUDED.root_optional);

-- One hosted package that pulls in each finding's version, among those whose
-- whole chain is readable. The arguments are parallel arrays of findings.
-- name: ListFindingPulledIn :many
SELECT DISTINCT ON (f.idx) f.idx::int AS idx, r.name AS repository_name, p.root_name, p.root_version,
       p.root_scope, p.root_optional, p.exact
FROM (
    SELECT t.idx, maven_finding_coordinates(t.repository_id, t.artifact_id, t.package_name, t.package_version) AS coords
    FROM (SELECT generate_series(1, cardinality(sqlc.arg(artifact_ids)::text[])) AS idx,
                 unnest(sqlc.arg(repository_ids)::uuid[]) AS repository_id, unnest(sqlc.arg(artifact_ids)::text[]) AS artifact_id,
                 unnest(sqlc.arg(package_names)::text[]) AS package_name, unnest(sqlc.arg(package_versions)::text[]) AS package_version) AS t
) AS f
JOIN maven_pulled_in p ON p.dependency_name = split_part(f.coords, '@', 1) AND p.version IN (split_part(f.coords, '@', 2), '')
JOIN repositories r ON r.id = p.root_repository_id AND r.deleted_at IS NULL
WHERE p.repos <@ sqlc.arg(readable)::uuid[] AND (p.unless_repos = '{}' OR NOT p.unless_repos <@ sqlc.arg(readable)::uuid[])
ORDER BY f.idx, p.exact DESC, p.root_optional, (p.root_scope IN ('test', 'provided', 'system')), p.root_name, p.root_version DESC;
