-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Whether the scan of a docker repository was recorded against an image no tag
-- points to any more, so the security inbox can mark and leave out its findings.
-- A platform manifest has no tag of its own: it counts as tagged while a live
-- index that lists it is tagged. Only digests can be untagged; a tag row id and
-- a name@version path are not.
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION public.docker_artifact_is_untagged(p_repository_id uuid, p_artifact_path text)
RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    SELECT p_artifact_path ~ '^sha256:[0-9a-f]{64}$'
       AND NOT EXISTS (SELECT 1 FROM public.docker_tags t
                       WHERE t.repository_id = p_repository_id AND t.manifest_digest = p_artifact_path AND t.deleted_at IS NULL)
       AND NOT EXISTS (SELECT 1
                       FROM public.docker_manifest_refs ref
                       JOIN public.docker_manifests idx ON idx.id = ref.manifest_id AND idx.deleted_at IS NULL
                       JOIN public.docker_tags t ON t.repository_id = idx.repository_id AND t.manifest_digest = idx.digest
                            AND t.deleted_at IS NULL
                       WHERE ref.repository_id = p_repository_id AND ref.kind = 'manifest' AND ref.digest = p_artifact_path)
$$;

COMMENT ON FUNCTION public.docker_artifact_is_untagged(uuid, text) IS 'True for a manifest digest of a docker repository that no live tag points to, neither directly nor through a tagged index';
