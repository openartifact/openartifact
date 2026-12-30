-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Predicates the workers that delete artifacts (registry GC, expiry, cleanup)
-- share: quarantined content is kept.

-- Whether a scan or license result holds any artifact of the repository. A
-- cheap guard in front of the per-row predicates.
CREATE OR REPLACE FUNCTION public.repository_has_quarantine(p_repo uuid) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT EXISTS (
        SELECT 1
        FROM public.artifact_refs ar
        JOIN public.scan_jobs sj ON sj.artifact_ref_id = ar.id
        WHERE ar.repository_id = p_repo
          AND (
            EXISTS (SELECT 1 FROM public.vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
            OR EXISTS (SELECT 1 FROM public.secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
            OR EXISTS (SELECT 1 FROM public.license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
          )
    )
$$;

-- Whether a docker manifest, or a child of it when it is an index, is
-- quarantined under any name the registry refuses it by: manifest id or digest,
-- blob digest, tag id, or manifest path.
CREATE OR REPLACE FUNCTION public.docker_manifest_quarantined(p_repo uuid, p_image text, p_digest text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    WITH idx AS (
        SELECT id, image, digest FROM public.docker_manifests
        WHERE repository_id = p_repo AND image = p_image AND digest = p_digest
    ), m AS (
        SELECT id, image, digest FROM idx
        UNION
        SELECT c.id, c.image, c.digest
        FROM idx
        JOIN public.docker_manifest_refs r ON r.manifest_id = idx.id AND r.kind = 'manifest'
        JOIN public.docker_manifests c ON c.repository_id = p_repo AND c.image = r.image AND c.digest = r.digest
    ), refs AS (
        SELECT m.image, m.digest AS ref FROM m
        UNION
        SELECT m.image, t.name
        FROM m JOIN public.docker_tags t ON t.repository_id = p_repo AND t.image = m.image AND t.manifest_digest = m.digest
    ), ids AS (
        SELECT m.id::text AS k FROM m
        UNION SELECT m.digest FROM m
        UNION SELECT r.digest FROM m JOIN public.docker_manifest_refs r ON r.manifest_id = m.id AND r.kind = 'blob'
        UNION
        SELECT t.id::text
        FROM m JOIN public.docker_tags t ON t.repository_id = p_repo AND t.image = m.image AND t.manifest_digest = m.digest
    ), names AS (
        -- A record names an id with or without a leading slash.
        SELECT slash.p || ids.k AS k FROM ids CROSS JOIN (VALUES (''), ('/')) AS slash(p)
        UNION
        SELECT prefix.p || repo.name || CASE WHEN refs.image = '' THEN '' ELSE '/' || refs.image END || '/manifests/' || refs.ref
        FROM refs
        JOIN public.repositories repo ON repo.id = p_repo
        CROSS JOIN (VALUES (''), ('/'), ('v2/'), ('/v2/')) AS prefix(p)
    )
    SELECT EXISTS (
        SELECT 1
        FROM public.artifact_refs ar
        JOIN public.scan_jobs sj ON sj.artifact_ref_id = ar.id
        WHERE ar.repository_id = p_repo
          AND ar.artifact_path = ANY (ARRAY(SELECT k FROM names))
          AND (
            EXISTS (SELECT 1 FROM public.vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
            OR EXISTS (SELECT 1 FROM public.secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
            OR EXISTS (SELECT 1 FROM public.license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
          )
    )
$$;
