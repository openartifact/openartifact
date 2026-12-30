-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The permission targets the Quay-compatible API creates cover the registry
-- resources of their one image (manifests, blobs, tags, referrers), not the
-- images nested under its name.
UPDATE permission_targets AS t
SET path_pattern = left(t.path_pattern, -3) || '/((manifests|blobs|tags|referrers)(/[^/]*)?|blobs/uploads/[^/]*)',
    updated_at = now()
FROM quay_repositories q
WHERE t.id IN (q.read_target_id, q.write_target_id)
  AND right(t.path_pattern, 3) = '/.*';
