-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Preserve one value per scoped artifact property. Existing duplicates have
-- no reliable commit order; prefer the latest recorded update, then creation
-- time and UUID for deterministic ties. Leave legacy NULL references alone.
-- The cleanup and unique index must be atomic with concurrent property writes.
-- On large tables schedule this migration during a short maintenance window.
SET LOCAL lock_timeout = '5s';
LOCK TABLE artifact_properties IN SHARE ROW EXCLUSIVE MODE;

WITH ranked AS (
    SELECT id, row_number() OVER (
        PARTITION BY repository_id, artifact_ref_id, key
        ORDER BY updated_at DESC, created_at DESC, id DESC
    ) AS rn
    FROM artifact_properties
    WHERE artifact_ref_id IS NOT NULL
)
DELETE FROM artifact_properties ap USING ranked r
WHERE ap.id = r.id AND r.rn > 1;

CREATE UNIQUE INDEX idx_artifact_properties_repo_ref_key
    ON artifact_properties(repository_id, artifact_ref_id, key);
