-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- When the proxy cache size of a repo_stats row was measured. During a rolling
-- upgrade a replica of the previous release can claim the marks of migration 037:
-- it moves refreshed_at and leaves cache_size_bytes alone, so the row looks fresh
-- with a size nobody measured. A proxy whose two timestamps differ is measured by
-- the next pass of a worker that knows this column.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repo_stats ADD COLUMN cache_measured_at timestamp with time zone;

COMMENT ON COLUMN public.repo_stats.cache_measured_at IS 'When cache_size_bytes was measured: equal to refreshed_at when the last recompute measured it, otherwise (or null) the size of a proxy repository is still to be measured.';
