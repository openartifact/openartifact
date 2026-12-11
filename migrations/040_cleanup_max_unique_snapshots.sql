-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Cleanup policies can cap the number of unique snapshot builds a Maven
-- SNAPSHOT version keeps (max_unique_snapshots). NULL keeps the previous behavior.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.cleanup_policies
    ADD COLUMN max_unique_snapshots integer,
    ADD CONSTRAINT cleanup_policies_max_unique_snapshots_check CHECK (max_unique_snapshots IS NULL OR max_unique_snapshots >= 1);

COMMENT ON COLUMN public.cleanup_policies.max_unique_snapshots IS 'Maven only: keep at most this many unique snapshot builds per SNAPSHOT version; older builds are removed.';
