-- name: AddGroupMember :exec
INSERT INTO repository_group_members (group_repo_id, member_repo_id, priority)
VALUES ($1, $2, $3)
ON CONFLICT (group_repo_id, member_repo_id) DO UPDATE SET priority = $3;

-- name: ListGroupMembers :many
SELECT m.group_repo_id, m.member_repo_id, m.priority, m.created_at
FROM repository_group_members m
JOIN repositories r ON r.id = m.member_repo_id AND r.deleted_at IS NULL
WHERE m.group_repo_id = $1
ORDER BY m.priority ASC, m.created_at, m.member_repo_id;

-- name: GetProxyCacheEntry :one
SELECT id, repository_id, cache_key,
       COALESCE(blob_key, '') AS blob_key,
       COALESCE(content_type, '') AS content_type,
       status_code, size_bytes, hit_count, last_hit_at, expires_at, created_at, updated_at,
       filled_at, filled_actor_type, filled_by, filled_token_id, filled_ip, filled_user_agent, last_downloaded_at,
       COALESCE(release_identity, '') AS release_identity,
       COALESCE(upstream_gone_expires_at = expires_at, false)::boolean AS upstream_gone
FROM proxy_cache_entries
WHERE repository_id = $1 AND cache_key = $2;

-- name: GetProxyCacheOrigin :one
-- Who caused the first fill of one live cached file, by entry id, scoped to its
-- repository. filled_at is NULL for a file cached before the origin was recorded.
SELECT id, cache_key, created_at, filled_at, filled_actor_type, filled_by, filled_token_id, filled_ip, filled_user_agent,
       last_downloaded_at
FROM proxy_cache_entries
WHERE repository_id = sqlc.arg(repo_id)::uuid AND id = sqlc.arg(id)::uuid
  AND status_code = 200 AND blob_key IS NOT NULL;

-- name: ListProxyVersionFiles :many
-- The live cached files of a repository under a key prefix with their ids: the
-- files of one package version directory (the OSV re-match tells a version whose
-- cache holds only metadata from one that holds the artifact).
SELECT id::text AS id, cache_key
FROM proxy_cache_entries
WHERE repository_id = sqlc.arg(repo_id)::uuid
  AND status_code = 200
  AND blob_key IS NOT NULL
  AND starts_with(cache_key, sqlc.arg(prefix)::text)
ORDER BY id
LIMIT sqlc.arg(max_files)::int;

-- name: TouchProxyCacheDownload :exec
-- Records that a cached file was served, at most once per min_age_seconds: a
-- cheap conditional write, so a hot file costs one update per window, not one
-- per request.
UPDATE proxy_cache_entries SET last_downloaded_at = now()
WHERE id = sqlc.arg(id)::uuid
  AND (last_downloaded_at IS NULL OR last_downloaded_at < now() - make_interval(secs => sqlc.arg(min_age_seconds)::int));

-- name: MarkProxyCacheEntryGone :exec
-- The upstream answered 404 for a file that is still cached: it stays served and
-- listed until it expires, and is never a stale copy. A row filled since it was
-- read is left alone: every fill writes a new expiry, also for identical bytes.
UPDATE proxy_cache_entries SET upstream_gone_expires_at = expires_at
WHERE repository_id = sqlc.arg(repo_id)::uuid AND cache_key = sqlc.arg(cache_key)::text
  AND blob_key = sqlc.arg(blob_key)::text AND expires_at = sqlc.arg(expires_at)::timestamptz AND status_code = 200;

-- name: ListCachedProxyKeys :many
-- The cache keys of a repository's live cached files (a body in the blob store)
-- that start with a prefix: which versions of one package are cached.
SELECT cache_key
FROM proxy_cache_entries
WHERE repository_id = sqlc.arg(repo_id)::uuid
  AND status_code = 200
  AND blob_key IS NOT NULL
  AND starts_with(cache_key, sqlc.arg(prefix)::text)
ORDER BY cache_key
LIMIT sqlc.arg(max_keys)::int;

-- name: ListCachedReleaseSignatures :many
-- The live cached files of a Debian proxy that carry the signature of a suite.
-- The other files of dists/ are left out here, so they do not use up the limit.
SELECT cache_key
FROM proxy_cache_entries
WHERE repository_id = sqlc.arg(repo_id)::uuid
  AND status_code = 200
  AND blob_key IS NOT NULL
  AND starts_with(cache_key, 'dists/')
  AND (cache_key LIKE '%/InRelease' OR cache_key LIKE '%/Release.gpg')
ORDER BY cache_key
LIMIT sqlc.arg(max_keys)::int;

-- name: UpsertProxyCacheEntry :one
-- $10..$15 are the origin of the request that caused the fill. They are stored
-- when the row is created, or when it held no file yet (a cached 404): a later
-- fill of a row that already held a file (a renewal, a refetch) keeps the
-- origin of the first one, and a legacy row stays unknown. The file is being
-- served now, so last_downloaded_at starts at the fill.
-- $16..$18 are the upstream the file came from: nothing is written (no row is
-- returned) when the repository has another one by now. The share lock makes a
-- write and an upstream change (updateRepositoryRow) wait for each other, so
-- the change either sees this row and drops it or is seen here.
WITH repo AS (
    SELECT r.id FROM repositories r
    WHERE r.id = $1
      AND COALESCE(r.upstream_url, NULLIF(array_to_string(r.upstream_urls, E'\n') || E'\n', E'\n')) IS NOT DISTINCT FROM NULLIF($16::text, '')
      AND r.upstream_username IS NOT DISTINCT FROM NULLIF($17::text, '')
      AND r.upstream_password_enc IS NOT DISTINCT FROM NULLIF($18::text, '')
    FOR SHARE OF r
)
INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, content_type, status_code, size_bytes, hit_count, last_hit_at, expires_at,
                                 filled_at, filled_actor_type, filled_by, filled_token_id, filled_ip, filled_user_agent, last_downloaded_at, release_identity)
SELECT repo.id, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, now(), NULLIF($19::text, '') FROM repo
ON CONFLICT (repository_id, cache_key) DO UPDATE SET
    blob_key = NULLIF($3, ''),
    content_type = NULLIF($4, ''),
    status_code = $5,
    size_bytes = $6,
    hit_count = proxy_cache_entries.hit_count + 1,
    last_hit_at = now(),
    expires_at = $9,
    filled_at = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_at ELSE proxy_cache_entries.filled_at END,
    filled_actor_type = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_actor_type ELSE proxy_cache_entries.filled_actor_type END,
    filled_by = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_by ELSE proxy_cache_entries.filled_by END,
    filled_token_id = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_token_id ELSE proxy_cache_entries.filled_token_id END,
    filled_ip = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_ip ELSE proxy_cache_entries.filled_ip END,
    filled_user_agent = CASE WHEN proxy_cache_entries.blob_key IS NULL THEN EXCLUDED.filled_user_agent ELSE proxy_cache_entries.filled_user_agent END,
    last_downloaded_at = now(),
    release_identity = NULLIF($19::text, ''),
    updated_at = now()
RETURNING proxy_cache_entries.id, proxy_cache_entries.created_at, proxy_cache_entries.updated_at;

-- name: UpsertNegativeProxyCacheEntry :exec
-- Records a 404 for a missing upstream path, but never lets one repository hold
-- more than $4 live negative rows: a public proxy would otherwise store one
-- row per unique path a reader probes. An existing row is always refreshed.
-- Like UpsertProxyCacheEntry, it writes nothing when the upstream that answered
-- ($5..$7) is no longer the repository's.
WITH repo AS (
    SELECT r.id FROM repositories r
    WHERE r.id = $1
      AND COALESCE(r.upstream_url, NULLIF(array_to_string(r.upstream_urls, E'\n') || E'\n', E'\n')) IS NOT DISTINCT FROM NULLIF($5::text, '')
      AND r.upstream_username IS NOT DISTINCT FROM NULLIF($6::text, '')
      AND r.upstream_password_enc IS NOT DISTINCT FROM NULLIF($7::text, '')
    FOR SHARE OF r
)
INSERT INTO proxy_cache_entries (repository_id, cache_key, status_code, size_bytes, hit_count, last_hit_at, expires_at)
SELECT repo.id, $2, 404, 0, 0, now(), $3
FROM repo
WHERE EXISTS (SELECT 1 FROM proxy_cache_entries e WHERE e.repository_id = $1 AND e.cache_key = $2)
   OR (SELECT count(*) FROM (SELECT 1 FROM proxy_cache_entries e
                             WHERE e.repository_id = $1 AND e.status_code = 404 AND e.expires_at > now()
                             LIMIT $4) n) < $4
ON CONFLICT (repository_id, cache_key) DO UPDATE SET
    blob_key = NULL,
    content_type = NULL,
    status_code = 404,
    size_bytes = 0,
    expires_at = $3,
    filled_at = NULL,
    filled_actor_type = NULL,
    filled_by = NULL,
    filled_token_id = NULL,
    filled_ip = NULL,
    filled_user_agent = NULL,
    last_downloaded_at = NULL,
    updated_at = now();

-- Dropping a cached file keeps the row of a quarantined one, emptied and
-- expired: the quarantine is anchored on the row id, so the next fetch of the
-- same key fills this row again and stays refused.
-- name: DeleteProxyCacheEntry :exec
WITH held AS (
    UPDATE proxy_cache_entries e
    SET blob_key = NULL, content_type = NULL, status_code = 404, size_bytes = 0,
        expires_at = 'epoch', updated_at = now()
    WHERE e.repository_id = $1 AND e.cache_key = $2
      AND EXISTS (
        SELECT 1
        FROM artifact_refs ref
        JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
        WHERE ref.repository_id = e.repository_id
          AND ref.artifact_path = e.id::text
          AND (
            EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
            OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
            OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
          )
      )
)
DELETE FROM proxy_cache_entries e
WHERE e.repository_id = $1 AND e.cache_key = $2
  AND NOT EXISTS (
    SELECT 1
    FROM artifact_refs ref
    JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
    WHERE ref.repository_id = e.repository_id
      AND ref.artifact_path = e.id::text
      AND (
        EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
        OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
        OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
      )
  );

-- name: DeleteProxyCacheEntryByID :exec
WITH held AS (
    UPDATE proxy_cache_entries e
    SET blob_key = NULL, content_type = NULL, status_code = 404, size_bytes = 0,
        expires_at = 'epoch', updated_at = now()
    WHERE e.id = $1
      AND EXISTS (
        SELECT 1
        FROM artifact_refs ref
        JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
        WHERE ref.repository_id = e.repository_id
          AND ref.artifact_path = e.id::text
          AND (
            EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
            OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
            OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
          )
      )
)
DELETE FROM proxy_cache_entries e
WHERE e.id = $1
  AND NOT EXISTS (
    SELECT 1
    FROM artifact_refs ref
    JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
    WHERE ref.repository_id = e.repository_id
      AND ref.artifact_path = e.id::text
      AND (
        EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
        OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
        OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
      )
  );

-- name: DeleteExpiredProxyCacheEntries :execrows
-- Cached files stay past their expiry for the repository's max_stale_seconds so
-- they can still be served when the upstream is down; negative entries do not.
-- A repository with retain_cached_files keeps its cached files for good, and
-- the row of a quarantined file is never evicted (see DeleteProxyCacheEntry).
-- The plain expires_at < now() is the sargable bound every deletable row meets
-- (the CASE only subtracts more): it lets the planner use idx_proxy_cache_expires
-- instead of scanning the whole table.
DELETE FROM proxy_cache_entries e
USING repositories r
WHERE r.id = e.repository_id
  AND r.deleted_at IS NULL
  AND e.expires_at < now()
  AND NOT (e.blob_key IS NOT NULL AND r.retain_cached_files)
  AND e.expires_at < now() - CASE
      WHEN e.blob_key IS NOT NULL THEN COALESCE(r.max_stale_seconds, 0) * interval '1 second'
      ELSE interval '0'
  END
  AND NOT EXISTS (
    SELECT 1
    FROM artifact_refs ref
    JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
    WHERE ref.repository_id = e.repository_id
      AND ref.artifact_path = e.id::text
      AND (
        EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
        OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
        OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
      )
  );

-- A hosted deb repository's package files as a deb group merges them: the
-- columns of ListDebPackageEntries without the control stanza, plus the row
-- version of that stanza (xmin of the deb_files row). The group keeps the
-- Packages stanza it rendered for a file under this key and only reads the
-- controls of the files it has not seen. Same order as ListDebPackageEntries.
-- name: ListDebPackageStamps :many
SELECT f.id, p.name, v.version, f.arch, f.filename,
       d.distribution_id, dd.name AS distribution, dc.name AS component_name,
       COALESCE(b.sha256, '')::text AS sha256,
       COALESCE(b.size_bytes, 0)::bigint AS size,
       COALESCE((f.attrs ->> 'installed_size')::bigint, 0)::bigint AS installed_size,
       d.xmin::text::bigint AS control_rev
FROM package_files f
JOIN deb_files d ON d.id = f.id
JOIN package_versions v ON v.id = f.version_id
JOIN packages p ON p.id = v.package_id
JOIN debian_distributions dd ON dd.id = d.distribution_id
JOIN debian_components dc ON dc.id = d.component_id
LEFT JOIN blobs b ON b.id = f.blob_id
WHERE f.repository_id = $1 AND f.deleted_at IS NULL
ORDER BY dd.name, dc.name, f.arch, p.name, v.version;

-- The package files of ListDebPackageStamps with their control stanzas, for
-- the given file ids (those the group has no rendered stanza for).
-- name: ListDebPackagesWithControls :many
SELECT f.id, p.name, v.version, f.arch, f.filename,
       d.distribution_id, dd.name AS distribution, dc.name AS component_name,
       COALESCE(b.sha256, '')::text AS sha256,
       COALESCE(b.size_bytes, 0)::bigint AS size,
       COALESCE((f.attrs ->> 'installed_size')::bigint, 0)::bigint AS installed_size,
       d.xmin::text::bigint AS control_rev,
       d.control_fields
FROM package_files f
JOIN deb_files d ON d.id = f.id
JOIN package_versions v ON v.id = f.version_id
JOIN packages p ON p.id = v.package_id
JOIN debian_distributions dd ON dd.id = d.distribution_id
JOIN debian_components dc ON dc.id = d.component_id
LEFT JOIN blobs b ON b.id = f.blob_id
WHERE f.repository_id = sqlc.arg(repository_id)::uuid AND f.deleted_at IS NULL
  AND f.id = ANY(sqlc.arg(ids)::uuid[]);
