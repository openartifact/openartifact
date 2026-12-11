-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Traceable proxy findings:
--   * vuln_results.metadata_only marks a finding of a proxy package version whose
--     cache holds only metadata files (a Maven .pom), no artifact; a proxy
--     repository can skip those findings (skip_metadata_only_findings);
--   * proxy_cache_entries records who caused the upstream fetch of a cached file
--     (the first fill only) and, throttled, when it was last served.
-- Nothing visible changes on upgrade, except that the OSV re-match of the Maven
-- ecosystem is redone in full once (the only one whose findings can be metadata
-- only), which flags the existing findings; files cached before this migration
-- have no recorded origin.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN skip_metadata_only_findings boolean DEFAULT false NOT NULL,
    ADD CONSTRAINT repositories_skip_metadata_only_findings_check CHECK (NOT skip_metadata_only_findings OR repo_type = 'proxy');

COMMENT ON COLUMN public.repositories.skip_metadata_only_findings IS 'Proxy repositories only: the OSV re-match records no finding for a package version whose cache holds only metadata files (a Maven .pom without the artifact).';

ALTER TABLE public.vuln_results
    ADD COLUMN metadata_only boolean DEFAULT false NOT NULL;

COMMENT ON COLUMN public.vuln_results.metadata_only IS 'The finding is for a proxy package version whose cache holds only metadata files (a Maven .pom), not the artifact itself.';

ALTER TABLE public.proxy_cache_entries
    ADD COLUMN filled_at timestamp with time zone,
    ADD COLUMN filled_actor_type text,
    ADD COLUMN filled_by text,
    ADD COLUMN filled_token_id text,
    ADD COLUMN filled_ip text,
    ADD COLUMN filled_user_agent text,
    ADD COLUMN last_downloaded_at timestamp with time zone,
    ADD CONSTRAINT proxy_cache_entries_filled_actor_type_check CHECK (filled_actor_type IN ('user', 'token', 'anonymous', 'system'));

COMMENT ON COLUMN public.proxy_cache_entries.filled_at IS 'When the file was first cached; NULL for a file cached before the origin was recorded.';
COMMENT ON COLUMN public.proxy_cache_entries.filled_actor_type IS 'Who caused the first fill: user (session), token (API/access token), anonymous, or system (no request: a worker).';
COMMENT ON COLUMN public.proxy_cache_entries.filled_by IS 'Username of the principal of the first fill; empty when anonymous or system.';
COMMENT ON COLUMN public.proxy_cache_entries.filled_token_id IS 'Id of the token of the first fill, when the actor is a token.';
COMMENT ON COLUMN public.proxy_cache_entries.filled_ip IS 'Client IP of the request that first filled the cache (X-Forwarded-For honored from trusted proxies only).';
COMMENT ON COLUMN public.proxy_cache_entries.filled_user_agent IS 'User-Agent of the request that first filled the cache, truncated.';
COMMENT ON COLUMN public.proxy_cache_entries.last_downloaded_at IS 'When the cached file was last served; refreshed at most once per throttle window, so it can lag by that window.';

UPDATE public.osv_mirror_state SET rematch_pending = true WHERE ecosystem = 'Maven';

-- Same columns as before plus metadata_only (last: CREATE OR REPLACE VIEW can
-- only append). Only the vuln branch has the flag.
CREATE OR REPLACE VIEW public.security_results AS
SELECT u.kind, u.id, u.repository_id, u.artifact_id, u.package_name::text AS package_name,
       u.package_version::text AS package_version, u.scanner,
       u.scan_status, u.critical, u.high, u.medium, u.low, u.quarantined, u.suppressed, u.vex_rank,
       u.is_finding, u.scanned_at,
       CASE WHEN u.critical > 0 THEN 4 WHEN u.high > 0 THEN 3 WHEN u.medium > 0 THEN 2 WHEN u.low > 0 THEN 1 ELSE 0 END AS severity_rank,
       CASE WHEN u.quarantined THEN 'quarantined' WHEN u.suppressed THEN 'suppressed' ELSE 'open' END AS status,
       u.kev_count, u.max_epss, u.metadata_only
FROM (
    SELECT 'vuln'::text AS kind, vr.id, ref.repository_id, ref.artifact_path AS artifact_id,
           COALESCE(NULLIF(vr.package_name, ''), substring(ref.artifact_path FROM '^(.+)@[^@]*$'), ref.artifact_path) AS package_name,
           COALESCE(NULLIF(vr.package_version, ''), substring(ref.artifact_path FROM '^.+@([^@]*)$'), '') AS package_version,
           COALESCE(sj.scanner, '')::text AS scanner, sj.status::text AS scan_status,
           vr.critical_count AS critical, vr.high_count AS high, vr.medium_count AS medium, vr.low_count AS low,
           vr.quarantined,
           (vr.vuln_count > 0 AND jsonb_array_length(vr.vulnerabilities) > 0
               AND COALESCE(vx.resolved, 0) >= jsonb_array_length(vr.vulnerabilities)) AS suppressed,
           vx.worst AS vex_rank,
           (vr.vuln_count > 0) AS is_finding,
           COALESCE(sj.completed_at, sj.updated_at) AS scanned_at,
           vr.kev_count, vr.max_epss, vr.metadata_only
    FROM vuln_results vr
    JOIN scan_jobs sj ON sj.id = vr.scan_job_id
    JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
    LEFT JOIN LATERAL (
        SELECT count(*) FILTER (WHERE vs.status IN ('not_affected', 'fixed'))::int AS resolved,
               min(CASE vs.status WHEN 'affected' THEN 1 WHEN 'under_investigation' THEN 2 WHEN 'fixed' THEN 3 ELSE 4 END)::int AS worst
        FROM jsonb_array_elements(vr.vulnerabilities) AS v
        JOIN vex_statements vs ON vs.repository_id = ref.repository_id AND vs.artifact_id = ref.artifact_path
                              AND upper(vs.vuln_id) = upper(v ->> 'id')
        WHERE vr.vuln_count > 0
          AND EXISTS (SELECT 1 FROM vex_statements x WHERE x.repository_id = ref.repository_id AND x.artifact_id = ref.artifact_path)
    ) vx ON true
    WHERE jsonb_typeof(vr.vulnerabilities) = 'array'
      AND sj.is_latest

    UNION ALL

    SELECT 'license'::text, lr.id, ref.repository_id, ref.artifact_path,
           COALESCE(substring(ref.artifact_path FROM '^(.+)@[^@]*$'), ref.artifact_path),
           COALESCE(substring(ref.artifact_path FROM '^.+@([^@]*)$'), ''),
           ''::text, sj.status::text,
           0, CASE WHEN lr.quarantined THEN 1 ELSE 0 END, 0, cardinality(lr.unresolved_licenses),
           lr.quarantined,
           (NOT lr.quarantined AND lr.quarantine_approved),
           NULL::int,
           (lr.quarantined OR lr.quarantine_approved OR cardinality(lr.unresolved_licenses) > 0),
           COALESCE(sj.completed_at, sj.updated_at),
           0, NULL::double precision, false
    FROM license_results lr
    JOIN scan_jobs sj ON sj.id = lr.scan_job_id
    JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id

    UNION ALL

    SELECT 'secret'::text, sr.id, ref.repository_id, ref.artifact_path,
           COALESCE(substring(ref.artifact_path FROM '^(.+)@[^@]*$'), ref.artifact_path),
           COALESCE(substring(ref.artifact_path FROM '^.+@([^@]*)$'), ''),
           ''::text, sj.status::text,
           COALESCE(sv.critical, 0), COALESCE(sv.high, 0), COALESCE(sv.medium, 0), COALESCE(sv.total - sv.critical - sv.high - sv.medium, 0),
           sr.quarantined,
           false,
           NULL::int,
           (sr.finding_count > 0 OR sr.quarantined),
           COALESCE(sj.completed_at, sj.updated_at),
           0, NULL::double precision, false
    FROM secret_results sr
    JOIN scan_jobs sj ON sj.id = sr.scan_job_id
    JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
    LEFT JOIN LATERAL (
        SELECT count(*)::int AS total,
               count(*) FILTER (WHERE lower(f ->> 'severity') = 'critical')::int AS critical,
               count(*) FILTER (WHERE lower(f ->> 'severity') = 'high')::int AS high,
               count(*) FILTER (WHERE lower(f ->> 'severity') = 'medium')::int AS medium
        FROM jsonb_array_elements(sr.findings) AS f
        WHERE sr.finding_count > 0
    ) sv ON true
    WHERE jsonb_typeof(sr.findings) = 'array'

    UNION ALL

    SELECT 'ai'::text, air.id, ref.repository_id, ref.artifact_path,
           COALESCE(NULLIF(air.artifact_name, ''), substring(ref.artifact_path FROM '^(.+)@[^@]*$'), ref.artifact_path),
           COALESCE(NULLIF(air.artifact_version, ''), substring(ref.artifact_path FROM '^.+@([^@]*)$'), ''),
           ''::text, sj.status::text,
           0, CASE WHEN air.quarantine_recommended THEN 1 ELSE 0 END, CASE WHEN air.license_status = 'REVIEW_REQUIRED' THEN 1 ELSE 0 END, 0,
           false,
           false,
           NULL::int,
           (air.quarantine_recommended OR air.license_status = 'REVIEW_REQUIRED'),
           COALESCE(sj.completed_at, sj.updated_at),
           0, NULL::double precision, false
    FROM ai_results air
    JOIN scan_jobs sj ON sj.id = air.scan_job_id
    JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
) u;
