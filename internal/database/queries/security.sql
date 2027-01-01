-- Cross-type security findings (view security_results, migration 084).

-- name: ListSecurityFindings :many
-- One keyset page of findings, worst first: sort_rank DESC, scanned_at DESC,
-- id ASC. sort_rank is the severity rank, or with sort_priority the exploit
-- rank (kev_count > 0: 6, max_epss >= epss_threshold: 5, else the severity
-- rank); priority_rank is always the exploit rank (the priority filter).
-- Non-vuln kinds have kev_count 0, max_epss NULL and metadata_only false. The caller asks for one row more than the page size. Titles are read
-- for the page rows only.
--
-- Findings of an artifact that is trashed, purged or garbage-collected are left
-- out (artifact_ref_is_live); the scan rows stay for audit.
--
-- Docker image scan results are keyed by manifest digest; resolve their
-- displayed package name and version after paging: from a live tag, else (the
-- tag moved or was removed) the image of a live manifest with that digest, with
-- the digest as version. Manifests are read only when no live tag has the digest.
--
-- A result of a scan started from a package page is
-- recorded against the package row id, so the view's package_name is that id.
-- The text filter (q) then matches the package's resolved name and version:
-- q_candidates are the row ids of such results, q_match those whose resolved
-- "name@version" matches (the names are packages.name and
-- package_versions.version, as ResolveComponentNames reports them). q_image_match
-- are the image results, keyed by digest, whose displayed "name@version" (the
-- same live tag or manifest as below) matches. All read nothing without a filter.
WITH q_candidates AS MATERIALIZED (
    SELECT array_agg(DISTINCT sr.artifact_id::uuid) AS ids
    FROM security_results sr
    WHERE sqlc.narg('q')::text IS NOT NULL
      AND sr.is_finding
      AND sr.package_name = sr.artifact_id
      AND sr.artifact_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
), q_match AS MATERIALIZED (
    SELECT p.repository_id, p.id
    FROM (
        SELECT f.repository_id::uuid AS repository_id, f.id::uuid AS id, pk.name::text AS name, v.version::text AS version
        FROM package_files f
        JOIN package_versions v ON v.id = f.version_id
        JOIN packages pk ON pk.id = v.package_id
        WHERE f.id IN (SELECT unnest(ids) FROM q_candidates)
        UNION ALL
        SELECT t.repository_id, t.id, t.cache_key::text, ''::text
        FROM proxy_cache_entries t WHERE t.id IN (SELECT unnest(ids) FROM q_candidates)
        UNION ALL
        SELECT t.repository_id, t.id, (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END)::text, t.name::text
        FROM docker_tags t JOIN repositories r ON r.id = t.repository_id WHERE t.id IN (SELECT unnest(ids) FROM q_candidates)
    ) AS p
    WHERE (p.name || '@' || p.version) ILIKE sqlc.narg('q')::text
), q_image_match AS MATERIALIZED (
    SELECT i.repository_id, i.artifact_id
    FROM (
        SELECT DISTINCT sr.repository_id, sr.artifact_id, r.name AS repository_name
        FROM security_results sr
        JOIN repositories r ON r.id = sr.repository_id
        WHERE sqlc.narg('q')::text IS NOT NULL
          AND sr.is_finding
          AND r.format = 'docker'
          AND sr.package_name = sr.artifact_id
          AND sr.artifact_id ~ '^sha256:[0-9a-f]{64}$'
    ) i
    LEFT JOIN LATERAL (
        SELECT t.image, t.name
        FROM docker_tags t
        WHERE t.repository_id = i.repository_id
          AND t.manifest_digest = i.artifact_id
          AND t.deleted_at IS NULL
        ORDER BY t.updated_at DESC, t.name, t.id
        LIMIT 1
    ) tag ON true
    LEFT JOIN LATERAL (
        SELECT m.image
        FROM docker_manifests m
        WHERE tag.name IS NULL
          AND m.repository_id = i.repository_id
          AND m.digest = i.artifact_id
          AND m.deleted_at IS NULL
        ORDER BY m.updated_at DESC, m.image, m.id
        LIMIT 1
    ) manifest ON true
    -- NULL, so no match, when neither a tag nor a manifest has the digest.
    WHERE (CASE WHEN COALESCE(tag.image, manifest.image) = '' THEN i.repository_name
                ELSE i.repository_name || '/' || COALESCE(tag.image, manifest.image) END
           || '@' || COALESCE(tag.name, i.artifact_id)) ILIKE sqlc.narg('q')::text
)
SELECT p.kind, p.id, p.repository_id, p.repository_name, p.repository_format, p.artifact_id,
       CASE WHEN docker_tag.package_name IS NOT NULL THEN docker_tag.package_name
            WHEN docker_manifest.package_name IS NOT NULL THEN docker_manifest.package_name
            WHEN p.repository_format = 'docker' AND p.package_name = p.artifact_id
                 AND p.artifact_id ~ '^sha256:[0-9a-f]{64}$' THEN ''
            ELSE p.package_name END::text AS package_name,
       CASE WHEN docker_tag.package_name IS NOT NULL THEN docker_tag.package_version
            WHEN docker_manifest.package_name IS NOT NULL THEN p.artifact_id
            WHEN p.repository_format = 'docker' AND p.package_name = p.artifact_id
                 AND p.artifact_id ~ '^sha256:[0-9a-f]{64}$' THEN ''
            ELSE p.package_version END::text AS package_version,
       p.scanner, p.scan_status, p.critical, p.high, p.medium, p.low,
       p.quarantined, p.status, p.vex_rank, p.severity_rank, p.kev_count, p.max_epss, p.metadata_only,
       (p.repository_format = 'docker' AND docker_artifact_is_untagged(p.repository_id, p.artifact_id))::boolean AS untagged,
       p.sort_rank, p.scanned_at,
       COALESCE((CASE p.kind
            WHEN 'vuln' THEN (SELECT v ->> 'id'
                              FROM vuln_results vr, jsonb_array_elements(vr.vulnerabilities) AS v
                              WHERE vr.id = p.id
                              ORDER BY CASE upper(v ->> 'severity') WHEN 'CRITICAL' THEN 0 WHEN 'HIGH' THEN 1 WHEN 'MEDIUM' THEN 2 WHEN 'LOW' THEN 3 ELSE 4 END,
                                       COALESCE(NULLIF(v ->> 'cvss', '')::numeric, 0) DESC, v ->> 'id'
                              LIMIT 1)
            WHEN 'license' THEN (SELECT array_to_string(CASE WHEN cardinality(lr.unresolved_licenses) > 0 THEN lr.unresolved_licenses ELSE lr.licenses END, ', ')
                                 FROM license_results lr WHERE lr.id = p.id)
            WHEN 'secret' THEN (SELECT COALESCE(NULLIF(f ->> 'description', ''), f ->> 'type')
                                FROM secret_results sr, jsonb_array_elements(sr.findings) AS f
                                WHERE sr.id = p.id
                                ORDER BY CASE lower(f ->> 'severity') WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END, f ->> 'type'
                                LIMIT 1)
            ELSE (SELECT left(split_part(COALESCE(NULLIF(air.security_notes, ''), air.summary), E'\n', 1), 160)
                  FROM ai_results air WHERE air.id = p.id)
        END)::text, ''::text)::text AS title
FROM (
    SELECT sr.kind, sr.id, sr.repository_id, r.name AS repository_name, r.format AS repository_format, sr.artifact_id,
           sr.package_name, sr.package_version, sr.scanner, sr.scan_status, sr.critical, sr.high, sr.medium, sr.low,
           sr.quarantined, sr.status, COALESCE(sr.vex_rank, 0)::int AS vex_rank, sr.severity_rank, sr.kev_count, sr.max_epss, sr.metadata_only, k.sort_rank, sr.scanned_at
    FROM security_results sr
    JOIN repositories r ON r.id = sr.repository_id
    JOIN projects pr ON pr.id = r.project_id
    CROSS JOIN LATERAL (
        SELECT CASE WHEN sr.kev_count > 0 THEN 6
                    WHEN sr.max_epss >= @epss_threshold::float8 THEN 5
                    ELSE sr.severity_rank END::int AS priority_rank
    ) pk
    CROSS JOIN LATERAL (
        SELECT CASE WHEN @sort_priority::boolean THEN pk.priority_rank ELSE sr.severity_rank END::int AS sort_rank
    ) k
    WHERE sr.is_finding
      AND artifact_ref_is_live(sr.repository_id, sr.artifact_id)
      AND sr.kind = ANY(@kinds::text[])
      AND (@scope_all::boolean OR r.project_id = ANY(@scope_projects::uuid[]) OR r.id = ANY(@scope_repos::uuid[]))
      AND (sqlc.narg('repo')::text IS NULL OR r.name = sqlc.narg('repo')::text)
      AND (sqlc.narg('project')::text IS NULL OR pr.name = sqlc.narg('project')::text)
      AND (sqlc.narg('severity_rank')::int IS NULL OR sr.severity_rank = sqlc.narg('severity_rank')::int)
      AND (sqlc.narg('status')::text IS NULL OR sr.status = sqlc.narg('status')::text)
      AND (sqlc.narg('kev')::boolean IS NULL OR (sr.kev_count > 0) = sqlc.narg('kev')::boolean)
      AND (sqlc.narg('epss_min')::float8 IS NULL OR sr.max_epss >= sqlc.narg('epss_min')::float8)
      AND (sqlc.narg('metadata_only')::boolean IS NULL OR sr.metadata_only = sqlc.narg('metadata_only')::boolean)
      AND (sqlc.narg('untagged')::boolean IS NULL
           OR (r.format = 'docker' AND docker_artifact_is_untagged(sr.repository_id, sr.artifact_id)) = sqlc.narg('untagged')::boolean)
      AND (sqlc.narg('priority_rank')::int IS NULL OR pk.priority_rank = sqlc.narg('priority_rank')::int)
      AND (sqlc.narg('pulled_in')::boolean IS NULL
           OR (r.format = 'maven' AND EXISTS (
                   SELECT 1
                   FROM (SELECT maven_finding_coordinates(sr.repository_id, sr.artifact_id, sr.package_name, sr.package_version) AS coords) c
                   JOIN maven_pulled_in mp ON mp.dependency_name = split_part(c.coords, '@', 1)
                                          AND mp.version IN (split_part(c.coords, '@', 2), '')
                   WHERE mp.repos <@ @readable::uuid[] AND (mp.unless_repos = '{}' OR NOT mp.unless_repos <@ @readable::uuid[]))) = sqlc.narg('pulled_in')::boolean)
      AND (sqlc.narg('pulled_in_keys')::text[] IS NULL
           OR (r.format = 'maven' AND EXISTS (
                   SELECT 1
                   FROM (SELECT maven_finding_coordinates(sr.repository_id, sr.artifact_id, sr.package_name, sr.package_version) AS coords) c
                   WHERE c.coords = ANY(sqlc.narg('pulled_in_keys')::text[])
                      OR split_part(c.coords, '@', 1) = ANY(sqlc.narg('pulled_in_names')::text[]))))
      AND (sqlc.narg('q')::text IS NULL
           OR (sr.package_name || '@' || sr.package_version) ILIKE sqlc.narg('q')::text
           OR r.name ILIKE sqlc.narg('q')::text
           OR EXISTS (SELECT 1 FROM q_match m WHERE m.repository_id = sr.repository_id AND m.id::text = sr.artifact_id)
           OR EXISTS (SELECT 1 FROM q_image_match m WHERE m.repository_id = sr.repository_id AND m.artifact_id = sr.artifact_id))
      AND (NOT @has_cursor::boolean
           OR k.sort_rank < @after_rank::int
           OR (k.sort_rank = @after_rank::int
               AND (sr.scanned_at < @after_at::timestamptz
                    OR (sr.scanned_at = @after_at::timestamptz AND sr.id > @after_id::uuid))))
    ORDER BY k.sort_rank DESC, sr.scanned_at DESC, sr.id
    LIMIT @page_limit::int
) p
LEFT JOIN LATERAL (
    SELECT CASE WHEN t.image = '' THEN p.repository_name ELSE p.repository_name || '/' || t.image END AS package_name,
           t.name AS package_version
    FROM docker_tags t
    WHERE p.repository_format = 'docker'
      AND p.package_name = p.artifact_id
      AND t.repository_id = p.repository_id
      AND t.manifest_digest = p.artifact_id
      AND t.deleted_at IS NULL
    ORDER BY t.updated_at DESC, t.name, t.id
    LIMIT 1
) docker_tag ON true
LEFT JOIN LATERAL (
    SELECT CASE WHEN m.image = '' THEN p.repository_name ELSE p.repository_name || '/' || m.image END AS package_name
    FROM docker_manifests m
    WHERE docker_tag.package_name IS NULL
      AND p.repository_format = 'docker'
      AND p.package_name = p.artifact_id
      AND m.repository_id = p.repository_id
      AND m.digest = p.artifact_id
      AND m.deleted_at IS NULL
    ORDER BY m.updated_at DESC, m.image, m.id
    LIMIT 1
) docker_manifest ON true
ORDER BY p.sort_rank DESC, p.scanned_at DESC, p.id;

-- name: SecurityFindingsSummary :many
-- Findings per type: total, by highest severity and quarantined, narrowed by
-- the untagged filter. The untagged column counts the findings of untagged
-- images whatever that filter is.
SELECT sr.kind,
       (count(*) FILTER (WHERE c.counted))::bigint AS total,
       (count(*) FILTER (WHERE c.counted AND sr.severity_rank = 4))::bigint AS critical,
       (count(*) FILTER (WHERE c.counted AND sr.severity_rank = 3))::bigint AS high,
       (count(*) FILTER (WHERE c.counted AND sr.severity_rank = 2))::bigint AS medium,
       (count(*) FILTER (WHERE c.counted AND sr.severity_rank = 1))::bigint AS low,
       (count(*) FILTER (WHERE c.counted AND sr.quarantined))::bigint AS quarantined,
       (count(*) FILTER (WHERE u.untagged))::bigint AS untagged
FROM security_results sr
JOIN repositories r ON r.id = sr.repository_id
JOIN projects pr ON pr.id = r.project_id
CROSS JOIN LATERAL (
    SELECT r.format = 'docker' AND docker_artifact_is_untagged(sr.repository_id, sr.artifact_id) AS untagged
    OFFSET 0 -- evaluate the function once per row, not once per count
) u
CROSS JOIN LATERAL (
    SELECT sqlc.narg('untagged')::boolean IS NULL OR u.untagged = sqlc.narg('untagged')::boolean AS counted
) c
WHERE sr.is_finding
  AND artifact_ref_is_live(sr.repository_id, sr.artifact_id)
  AND (@scope_all::boolean OR r.project_id = ANY(@scope_projects::uuid[]) OR r.id = ANY(@scope_repos::uuid[]))
  AND (sqlc.narg('repo')::text IS NULL OR r.name = sqlc.narg('repo')::text)
  AND (sqlc.narg('project')::text IS NULL OR pr.name = sqlc.narg('project')::text)
  AND (sqlc.narg('pulled_in')::boolean IS NULL
       OR (r.format = 'maven' AND EXISTS (
               SELECT 1
               FROM (SELECT maven_finding_coordinates(sr.repository_id, sr.artifact_id, sr.package_name, sr.package_version) AS coords) c
               JOIN maven_pulled_in mp ON mp.dependency_name = split_part(c.coords, '@', 1)
                                      AND mp.version IN (split_part(c.coords, '@', 2), '')
               WHERE mp.repos <@ @readable::uuid[] AND (mp.unless_repos = '{}' OR NOT mp.unless_repos <@ @readable::uuid[]))) = sqlc.narg('pulled_in')::boolean)
  AND (sqlc.narg('pulled_in_keys')::text[] IS NULL
       OR (r.format = 'maven' AND EXISTS (
               SELECT 1
               FROM (SELECT maven_finding_coordinates(sr.repository_id, sr.artifact_id, sr.package_name, sr.package_version) AS coords) c
               WHERE c.coords = ANY(sqlc.narg('pulled_in_keys')::text[])
                  OR split_part(c.coords, '@', 1) = ANY(sqlc.narg('pulled_in_names')::text[]))))
GROUP BY sr.kind;

-- name: SecurityScanCoverage :one
-- How many repositories of the scope that hold artifacts (repo_stats, as in the
-- repository list) have a completed scan of any finding type, and when the last
-- one finished.
WITH scoped AS (
    SELECT r.id
    FROM repositories r
    JOIN projects pr ON pr.id = r.project_id
    JOIN repo_stats st ON st.repository_id = r.id AND st.package_count > 0
    WHERE r.repo_type <> 'group'
      AND (@scope_all::boolean OR r.project_id = ANY(@scope_projects::uuid[]) OR r.id = ANY(@scope_repos::uuid[]))
      AND (sqlc.narg('repo')::text IS NULL OR r.name = sqlc.narg('repo')::text)
      AND (sqlc.narg('project')::text IS NULL OR pr.name = sqlc.narg('project')::text)
), scanned AS (
    SELECT ref.repository_id, max(COALESCE(sj.completed_at, sj.updated_at)) AS last_at
    FROM artifact_refs ref
    JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
    WHERE ref.repository_id IN (SELECT id FROM scoped)
      AND sj.scan_type IN ('vuln', 'license', 'secret', 'ai')
      AND sj.status IN ('completed', 'partial')
    GROUP BY ref.repository_id
)
SELECT (SELECT count(*) FROM scoped)::bigint AS total_repositories,
       (SELECT count(*) FROM scanned)::bigint AS scanned_repositories,
       COALESCE((SELECT max(last_at) FROM scanned), 'epoch'::timestamptz)::timestamptz AS last_scan_at;

-- name: SecurityHealthStats :one
-- Instance-wide scan queue and coverage numbers for the security health page.
SELECT (SELECT count(*) FROM scan_jobs
        WHERE scan_type IN ('vuln', 'license', 'secret', 'ai') AND status IN ('pending', 'running'))::bigint AS scans_pending,
       (SELECT count(*) FROM scan_jobs
        WHERE scan_type IN ('vuln', 'license', 'secret', 'ai') AND status = 'failed'
          AND updated_at >= now() - interval '24 hours')::bigint AS scans_failed_24h,
       COALESCE((SELECT max(latest.at)
                 FROM unnest(ARRAY['vuln', 'license', 'secret', 'ai']::text[]) AS t(scan_type)
                 CROSS JOIN LATERAL (SELECT COALESCE(sj.completed_at, sj.updated_at) AS at
                                     FROM scan_jobs sj
                                     WHERE sj.scan_type = t.scan_type AND sj.status IN ('completed', 'partial')
                                     ORDER BY COALESCE(sj.completed_at, sj.updated_at) DESC LIMIT 1) latest),
                'epoch'::timestamptz)::timestamptz AS last_scan_at,
       (SELECT count(*) FROM repositories r
        JOIN repo_stats st ON st.repository_id = r.id AND st.package_count > 0
        WHERE r.repo_type <> 'group'
          AND NOT EXISTS (SELECT 1 FROM artifact_refs ref
                          JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
                          WHERE ref.repository_id = r.id
                            AND sj.scan_type IN ('vuln', 'license', 'secret', 'ai')
                            AND sj.status IN ('completed', 'partial')))::bigint AS unscanned_repositories;

-- name: LatestFinishedDependencyTrackPush :one
SELECT state, updated_at
FROM dependency_track_pushes
WHERE state IN ('done', 'failed')
ORDER BY updated_at DESC
LIMIT 1;

-- name: RepoSecuritySummary :one
-- Counts only, never finding details: the numbers of one repository, narrowed
-- to a package (and version) when given. The results of the docker manifest
-- digests in artifact_ids (an image's SBOM scans, keyed by digest rather than
-- by package and version) are counted with them. A scan started from a package
-- page is stored under the package row id, and only vulnerability and AI results
-- record the name and version next to it: the row ids of the package version are
-- matched too, with the names and versions of the package listing.
SELECT COALESCE(max(sr.scanned_at) FILTER (WHERE sr.scan_status IN ('completed', 'partial')), 'epoch'::timestamptz)::timestamptz AS scanned_at,
       COALESCE(sum(sr.critical) FILTER (WHERE sr.kind = 'vuln'), 0)::bigint AS vuln_critical,
       COALESCE(sum(sr.high) FILTER (WHERE sr.kind = 'vuln'), 0)::bigint AS vuln_high,
       COALESCE(sum(sr.medium) FILTER (WHERE sr.kind = 'vuln'), 0)::bigint AS vuln_medium,
       COALESCE(sum(sr.low) FILTER (WHERE sr.kind = 'vuln'), 0)::bigint AS vuln_low,
       (count(*) FILTER (WHERE sr.kind = 'license' AND sr.is_finding AND sr.status <> 'suppressed'))::bigint AS license_violations,
       COALESCE(sum(sr.critical + sr.high + sr.medium + sr.low) FILTER (WHERE sr.kind = 'secret'), 0)::bigint AS secret_count,
       (count(*) FILTER (WHERE sr.kind = 'ai' AND sr.high > 0))::bigint AS ai_quarantine_recommended,
       (count(*) FILTER (WHERE sr.kind = 'ai' AND sr.medium > 0))::bigint AS ai_review_required,
       (count(*) FILTER (WHERE sr.quarantined))::bigint AS quarantined
FROM security_results sr
WHERE sr.repository_id = @repository_id::uuid
  AND (
        ((sqlc.narg('package_name')::text IS NULL OR sr.package_name = sqlc.narg('package_name')::text)
         AND (sqlc.narg('package_version')::text IS NULL OR sr.package_version = sqlc.narg('package_version')::text))
        OR sr.artifact_id = ANY(sqlc.arg(artifact_ids)::text[])
        OR sr.artifact_id = ANY(ARRAY(
            SELECT f.id::text
            FROM packages pk
            JOIN package_versions v ON v.package_id = pk.id AND v.deleted_at IS NULL
            JOIN package_files f ON f.version_id = v.id AND f.deleted_at IS NULL
            WHERE pk.repository_id = @repository_id::uuid AND pk.name = sqlc.narg('package_name')::text
              AND (sqlc.narg('package_version')::text IS NULL OR v.version = sqlc.narg('package_version')::text)
            UNION ALL
            SELECT t.id::text
            FROM proxy_cache_entries t
            WHERE t.repository_id = @repository_id::uuid AND t.cache_key = sqlc.narg('package_name')::text
              AND COALESCE(sqlc.narg('package_version')::text, '') = ''
            UNION ALL
            SELECT t.id::text
            FROM docker_tags t
            JOIN repositories r ON r.id = t.repository_id
            WHERE t.repository_id = @repository_id::uuid AND t.deleted_at IS NULL
              AND (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END) = sqlc.narg('package_name')::text
              AND (sqlc.narg('package_version')::text IS NULL OR t.name = sqlc.narg('package_version')::text)
        ))
      );

-- name: ListSecurityRepositories :many
-- The id and name of every repository not in the trash, for matching the
-- repository filters of permission targets.
SELECT id, name FROM repositories WHERE deleted_at IS NULL;
