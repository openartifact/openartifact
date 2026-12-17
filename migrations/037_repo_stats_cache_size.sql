-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The size of a proxy repository's cache, next to the other derived figures of
-- the repository list. Proxy caches are not metered, so storage_quotas never
-- holds it. The repo_stats_mark trigger of proxy_cache_entries already marks a
-- repository whose cached files change.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repo_stats ADD COLUMN cache_size_bytes bigint DEFAULT 0 NOT NULL;

COMMENT ON COLUMN public.repo_stats.cache_size_bytes IS 'Bytes of the live proxy cache files, a blob cached under several keys counted once. Not part of any quota.';

-- What is already cached is measured by the next pass of the worker.
INSERT INTO public.repo_stats_dirty (repository_id) SELECT id FROM public.repositories WHERE repo_type = 'proxy';
