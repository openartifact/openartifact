-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Whether the artifact a scan was recorded against can still be fetched, so the
-- security inbox and the repository security counts stop listing findings of
-- trashed, purged or garbage-collected artifacts. The stored scan rows stay for
-- audit; restoring a trashed artifact brings its findings back.
--
-- artifact_refs.artifact_path is one of:
--   a uuid          a package file, a proxy cache entry or a docker tag row id;
--   sha256:<hex>    a docker image (manifest digest);
--   anything else   a name@version coordinate that cannot be checked: live.
-- A digest is live while a live tag or a live manifest of the repository has it.
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION public.artifact_ref_is_live(p_repository_id uuid, p_artifact_path text)
RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN p_artifact_path ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' THEN
            EXISTS (SELECT 1 FROM public.package_files f
                    WHERE f.id = p_artifact_path::uuid AND f.repository_id = p_repository_id AND f.deleted_at IS NULL)
            OR EXISTS (SELECT 1 FROM public.docker_tags t
                       WHERE t.id = p_artifact_path::uuid AND t.repository_id = p_repository_id AND t.deleted_at IS NULL)
            OR EXISTS (SELECT 1 FROM public.proxy_cache_entries c
                       WHERE c.id = p_artifact_path::uuid AND c.repository_id = p_repository_id)
        WHEN p_artifact_path ~ '^sha256:[0-9a-f]{64}$' THEN
            EXISTS (SELECT 1 FROM public.docker_tags t
                    WHERE t.repository_id = p_repository_id AND t.manifest_digest = p_artifact_path AND t.deleted_at IS NULL)
            OR EXISTS (SELECT 1 FROM public.docker_manifests m
                       WHERE m.repository_id = p_repository_id AND m.digest = p_artifact_path AND m.deleted_at IS NULL)
            OR NOT EXISTS (SELECT 1 FROM public.repositories r WHERE r.id = p_repository_id AND r.format = 'docker')
        ELSE true
    END
$$;

COMMENT ON FUNCTION public.artifact_ref_is_live(uuid, text) IS 'True while the artifact of an artifact_refs row (package file, cache entry, docker tag or manifest digest) is neither trashed nor purged; name@version paths are always live';
