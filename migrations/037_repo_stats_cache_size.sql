-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The size of a proxy repository's cache, next to the other derived figures of
-- the repository list. Proxy caches are not metered, so storage_quotas never
-- holds it. The repo_stats_mark trigger of proxy_cache_entries already marks a
-- repository whose cached files change. What is already cached is measured
-- without marks: migration 038 leaves cache_measured_at null, and the worker
-- measures every proxy whose cache_measured_at differs from refreshed_at
-- (ListDriftedRepoStats). Nothing is seeded here, so the exclusive lock the
-- ALTER takes on repo_stats is held only for the metadata change.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repo_stats ADD COLUMN cache_size_bytes bigint DEFAULT 0 NOT NULL;

COMMENT ON COLUMN public.repo_stats.cache_size_bytes IS 'Bytes of the live proxy cache files, a blob cached under several keys counted once. Not part of any quota.';
