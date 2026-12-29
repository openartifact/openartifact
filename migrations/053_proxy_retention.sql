-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Optional retention of a proxy repository's cached files: delete a file this
-- many days after it was filled, or after this many days without a download.
-- Either one deletes; NULL switches it off. Metadata-only addition: nothing
-- changes on upgrade.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN cache_max_age_days integer,
    ADD COLUMN cache_max_idle_days integer,
    ADD CONSTRAINT repositories_cache_max_age_days_check CHECK (cache_max_age_days BETWEEN 1 AND 36500),
    ADD CONSTRAINT repositories_cache_max_idle_days_check CHECK (cache_max_idle_days BETWEEN 1 AND 36500),
    ADD CONSTRAINT repositories_cache_retention_check CHECK (
        (cache_max_age_days IS NULL AND cache_max_idle_days IS NULL) OR (repo_type = 'proxy' AND NOT retain_cached_files));

COMMENT ON COLUMN public.repositories.cache_max_age_days IS 'Proxy repositories only: the proxy cache worker deletes a cached file this many days after it was first filled.';
COMMENT ON COLUMN public.repositories.cache_max_idle_days IS 'Proxy repositories only: the proxy cache worker deletes a cached file not downloaded for this many days.';
