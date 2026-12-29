-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The bytes a release bundle's signature covers, kept when they can no longer
-- be rendered from the bundle's rows (a restored backup gives repositories new
-- ids). NULL means the manifest is rendered from the rows.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.release_bundles ADD COLUMN signed_manifest text;
