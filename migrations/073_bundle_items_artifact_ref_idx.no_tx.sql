-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Deleting an artifact_refs row sets the artifact_ref_id of the bundle items
-- that name it to null. Without an index every deleted row scans the table,
-- which makes the purge of a repository long.
DROP INDEX CONCURRENTLY IF EXISTS public.idx_bundle_items_artifact_ref_id;
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_bundle_items_artifact_ref_id
    ON public.release_bundle_items (artifact_ref_id) WHERE artifact_ref_id IS NOT NULL;
