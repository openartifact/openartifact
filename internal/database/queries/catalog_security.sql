-- Security and quota aggregates of the repository catalog: the stats of
-- GET /api/v1/repositories (stored in repo_stats, see RepoSecurityCounts) and
-- the per-version columns of the package listing.
--
-- A scan of one artifact can exist more than once per type: scan_jobs is unique
-- on (artifact_ref_id, scan_type, scanner) and the scanner column is the
-- configured scanner list, so changing the configuration adds a job. Only the
-- latest job of each type counts, as in the single-artifact scan reads. Quarantine
-- is the exception: any quarantined job blocks the download, so any one counts.
--
-- Counts are raw: VEX statements and ignore rules do not suppress anything here.
-- "Flagged" means a critical or high vulnerability, a secret finding, or a
-- quarantined result of any type; the same rule, as a predicate, is
-- FlaggedArtifactPredicate in internal/database/catalog_sql.go.

-- name: RepoSecurityCounts :many
-- One row per requested repository (all zero for one never scanned): the scan
-- figures the repo stats worker stores in repo_stats. The list endpoint never
-- runs it. Only the latest job of each type counts (scan_jobs.is_latest) - for
-- quarantined, every artifact a vulnerability scan of which is quarantined - and
-- only of an artifact that is not trashed, purged or garbage-collected; the scan
-- rows stay for audit.
--
-- live has the rule of artifact_ref_is_live as joins: PostgreSQL runs that
-- function as a query of its own for every artifact, which took most of the time
-- here. Change the two together.
WITH refs AS MATERIALIZED (
    SELECT ref.id, ref.repository_id, ref.artifact_path,
           CASE WHEN ref.artifact_path ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
                THEN ref.artifact_path::uuid END AS row_id,
           ref.artifact_path ~ '^sha256:[0-9a-f]{64}$' AS is_digest
    FROM artifact_refs ref
    WHERE ref.repository_id = ANY(sqlc.arg(repo_ids)::uuid[])
), digests AS (
    SELECT t.repository_id, t.manifest_digest AS digest
    FROM docker_tags t
    WHERE t.repository_id = ANY(sqlc.arg(repo_ids)::uuid[]) AND t.deleted_at IS NULL
    UNION
    SELECT m.repository_id, m.digest
    FROM docker_manifests m
    WHERE m.repository_id = ANY(sqlc.arg(repo_ids)::uuid[]) AND m.deleted_at IS NULL
), live AS MATERIALIZED (
    SELECT ref.id, ref.repository_id
    FROM refs ref
    JOIN repositories repo ON repo.id = ref.repository_id
    LEFT JOIN package_files f ON f.id = ref.row_id AND f.repository_id = ref.repository_id AND f.deleted_at IS NULL
    LEFT JOIN docker_tags t ON t.id = ref.row_id AND t.repository_id = ref.repository_id AND t.deleted_at IS NULL
    LEFT JOIN proxy_cache_entries c ON c.id = ref.row_id AND c.repository_id = ref.repository_id
    LEFT JOIN digests d ON d.repository_id = ref.repository_id AND d.digest = ref.artifact_path
    WHERE CASE
        WHEN ref.row_id IS NOT NULL THEN f.id IS NOT NULL OR t.id IS NOT NULL OR c.id IS NOT NULL
        WHEN ref.is_digest THEN d.digest IS NOT NULL OR repo.format <> 'docker'
        ELSE true
    END
), latest AS (
    SELECT live.repository_id, sj.id AS job_id, sj.scan_type
    FROM live
    JOIN scan_jobs sj ON sj.artifact_ref_id = live.id AND sj.is_latest
    WHERE sj.scan_type IN ('vuln', 'secret', 'license')
), vuln_agg AS (
    SELECT l.repository_id,
           SUM(vr.critical_count)::bigint AS critical, SUM(vr.high_count)::bigint AS high,
           SUM(vr.medium_count)::bigint AS medium, SUM(vr.low_count)::bigint AS low
    FROM latest l
    JOIN vuln_results vr ON vr.scan_job_id = l.job_id
    WHERE l.scan_type = 'vuln'
    GROUP BY l.repository_id
), vuln_held AS (
    SELECT live.repository_id, COUNT(DISTINCT live.id)::bigint AS quarantined
    FROM live
    JOIN scan_jobs sj ON sj.artifact_ref_id = live.id AND sj.scan_type = 'vuln'
    JOIN vuln_results vr ON vr.scan_job_id = sj.id AND vr.quarantined
    GROUP BY live.repository_id
), secret_agg AS (
    SELECT l.repository_id,
           SUM(sr.finding_count)::bigint AS secrets,
           COUNT(*) FILTER (WHERE sr.quarantined)::bigint AS quarantined
    FROM latest l
    JOIN secret_results sr ON sr.scan_job_id = l.job_id
    WHERE l.scan_type = 'secret'
    GROUP BY l.repository_id
), license_agg AS (
    SELECT l.repository_id,
           COUNT(*) FILTER (WHERE lr.quarantined)::bigint AS quarantined
    FROM latest l
    JOIN license_results lr ON lr.scan_job_id = l.job_id
    WHERE l.scan_type = 'license'
    GROUP BY l.repository_id
), scanned AS (
    SELECT live.repository_id, MAX(sj.completed_at)::timestamptz AS scanned_at
    FROM live
    JOIN scan_jobs sj ON sj.artifact_ref_id = live.id
    WHERE sj.scan_type IN ('vuln', 'secret', 'license')
      AND sj.status IN ('completed', 'partial')
      AND sj.completed_at IS NOT NULL
    GROUP BY live.repository_id
)
SELECT r.id::uuid AS repository_id,
       COALESCE(v.critical, 0)::bigint AS critical,
       COALESCE(v.high, 0)::bigint AS high,
       COALESCE(v.medium, 0)::bigint AS medium,
       COALESCE(v.low, 0)::bigint AS low,
       COALESCE(s.secrets, 0)::bigint AS secrets,
       COALESCE(l.quarantined, 0)::bigint AS license_violations,
       (COALESCE(vh.quarantined, 0) + COALESCE(s.quarantined, 0) + COALESCE(l.quarantined, 0))::bigint AS quarantined,
       sc.scanned_at AS scanned_at
FROM repositories r
LEFT JOIN vuln_agg v ON v.repository_id = r.id
LEFT JOIN vuln_held vh ON vh.repository_id = r.id
LEFT JOIN secret_agg s ON s.repository_id = r.id
LEFT JOIN license_agg l ON l.repository_id = r.id
LEFT JOIN scanned sc ON sc.repository_id = r.id
WHERE r.id = ANY(sqlc.arg(repo_ids)::uuid[]);

-- name: RepoCatalogStats :many
-- What the repository list shows per repository: the metered size and quota (the
-- counters kept up to date on every upload) and the figures of repo_stats, the
-- size of the proxy cache among them (see the repo stats worker; a repository it
-- has not reached yet reads as zeros).
SELECT r.id::uuid AS repository_id,
       COALESCE(q.max_size_bytes, 0)::bigint AS max_size_bytes,
       COALESCE(q.current_size_bytes, 0)::bigint AS current_size_bytes,
       COALESCE(s.cache_size_bytes, 0)::bigint AS cache_size_bytes,
       COALESCE(s.package_count, 0)::bigint AS package_count,
       s.last_published_at AS last_published_at,
       COALESCE(s.vuln_critical, 0)::bigint AS critical,
       COALESCE(s.vuln_high, 0)::bigint AS high,
       COALESCE(s.vuln_medium, 0)::bigint AS medium,
       COALESCE(s.vuln_low, 0)::bigint AS low,
       COALESCE(s.secrets, 0)::bigint AS secrets,
       COALESCE(s.license_violations, 0)::bigint AS license_violations,
       COALESCE(s.quarantined, 0)::bigint AS quarantined,
       s.scanned_at AS scanned_at
FROM repositories r
LEFT JOIN storage_quotas q ON q.repository_id = r.id
LEFT JOIN repo_stats s ON s.repository_id = r.id
WHERE r.id = ANY(sqlc.arg(repo_ids)::uuid[]);

-- name: ArtifactSecurityByPath :many
-- The scan state of the artifacts of one repository, by listing row id. Docker
-- scans are keyed by manifest digest, so a live tag maps its listing id to the
-- artifact_ref for that digest. The counts are those of the newest scan over
-- both refs; quarantine holds when any scan of either ref has it, as for a
-- download: a later clean scan does not lift it.
WITH requested AS (
    SELECT artifact_path,
           CASE
               WHEN artifact_path ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
               THEN artifact_path::uuid
           END AS docker_tag_id
    FROM unnest(sqlc.arg(artifact_paths)::text[]) AS paths(artifact_path)
), target_refs AS (
    SELECT requested.artifact_path, ref.id AS artifact_ref_id
    FROM requested
    JOIN artifact_refs ref
      ON ref.repository_id = sqlc.arg(repo_id)::uuid
     AND ref.artifact_path = requested.artifact_path

    UNION

    SELECT requested.artifact_path, ref.id AS artifact_ref_id
    FROM requested
    JOIN docker_tags tag
      ON tag.id = requested.docker_tag_id
     AND tag.repository_id = sqlc.arg(repo_id)::uuid
     AND tag.deleted_at IS NULL
    JOIN artifact_refs ref
      ON ref.repository_id = tag.repository_id
     AND ref.artifact_path = tag.manifest_digest
), targets AS (
    SELECT DISTINCT artifact_path FROM target_refs
)
SELECT target.artifact_path::text AS artifact_path,
       COALESCE(v.critical_count, 0)::int AS critical,
       COALESCE(v.high_count, 0)::int AS high,
       COALESCE(v.medium_count, 0)::int AS medium,
       COALESCE(v.low_count, 0)::int AS low,
       COALESCE(s.finding_count, 0)::int AS secrets,
       COALESCE(q.quarantined, false)::boolean AS quarantined,
       sc.scanned_at AS scanned_at
FROM targets target
LEFT JOIN LATERAL (
    SELECT vr.critical_count, vr.high_count, vr.medium_count, vr.low_count
    FROM target_refs tr
    JOIN scan_jobs sj ON sj.artifact_ref_id = tr.artifact_ref_id
    JOIN vuln_results vr ON vr.scan_job_id = sj.id
    WHERE tr.artifact_path = target.artifact_path AND sj.scan_type = 'vuln'
    ORDER BY (sj.status = 'failed'), sj.completed_at DESC NULLS LAST, sj.created_at DESC LIMIT 1
) v ON true
LEFT JOIN LATERAL (
    SELECT sr.finding_count
    FROM target_refs tr
    JOIN scan_jobs sj ON sj.artifact_ref_id = tr.artifact_ref_id
    JOIN secret_results sr ON sr.scan_job_id = sj.id
    WHERE tr.artifact_path = target.artifact_path AND sj.scan_type = 'secret'
    ORDER BY (sj.status = 'failed'), sj.completed_at DESC NULLS LAST, sj.created_at DESC LIMIT 1
) s ON true
LEFT JOIN LATERAL (
    SELECT bool_or(COALESCE(vr.quarantined, sr.quarantined, lr.quarantined, false)) AS quarantined
    FROM target_refs tr
    JOIN scan_jobs sj ON sj.artifact_ref_id = tr.artifact_ref_id
    LEFT JOIN vuln_results vr ON vr.scan_job_id = sj.id AND sj.scan_type = 'vuln'
    LEFT JOIN secret_results sr ON sr.scan_job_id = sj.id AND sj.scan_type = 'secret'
    LEFT JOIN license_results lr ON lr.scan_job_id = sj.id AND sj.scan_type = 'license'
    WHERE tr.artifact_path = target.artifact_path
      AND sj.scan_type IN ('vuln', 'secret', 'license')
) q ON true
LEFT JOIN LATERAL (
    SELECT sj.completed_at AS scanned_at
    FROM target_refs tr
    JOIN scan_jobs sj ON sj.artifact_ref_id = tr.artifact_ref_id
    WHERE tr.artifact_path = target.artifact_path
      AND sj.scan_type IN ('vuln', 'secret', 'license')
      AND sj.status IN ('completed', 'partial')
      AND sj.completed_at IS NOT NULL
    ORDER BY sj.completed_at DESC LIMIT 1
) sc ON true;
