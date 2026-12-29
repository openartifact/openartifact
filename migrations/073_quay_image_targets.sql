-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The permission targets the Quay-compatible API creates cover the registry
-- resources of their one image (manifests, blobs, tags, referrers), not the
-- images nested under its name.
UPDATE permission_targets
SET path_pattern = left(path_pattern, -3) || '/(manifests|blobs|tags|referrers)(/.*)?',
    updated_at = now()
WHERE name ~ '^quay-.+-(read|write)$'
  AND right(path_pattern, 3) = '/.*';
