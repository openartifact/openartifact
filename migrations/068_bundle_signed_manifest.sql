-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- signed_manifest keeps the bytes a release bundle's signature covers, when
-- they can no longer be rendered from the bundle's rows (a restored backup
-- gives repositories new ids). NULL means the manifest is rendered from the
-- rows. restore_lineage maps each repository id named in those bytes to the ids
-- the restores since then gave that repository, oldest first.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.release_bundles
    ADD COLUMN signed_manifest text,
    ADD COLUMN restore_lineage jsonb;
