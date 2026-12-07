-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Raw proxy repositories can keep every file they fetched: a cached copy is
-- served without asking the upstream again, survives an upstream 404/410 and
-- is never evicted by the proxy cache worker. Metadata-only addition: nothing
-- changes on upgrade (the setting defaults to off).
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN retain_cached_files boolean DEFAULT false NOT NULL,
    ADD CONSTRAINT repositories_retain_cached_files_check CHECK (NOT retain_cached_files OR (format = 'raw' AND repo_type = 'proxy'));

COMMENT ON COLUMN public.repositories.retain_cached_files IS 'Raw proxy repositories only: cached files are permanent (never revalidated, kept when the upstream drops them, not evicted by the proxy cache worker).';
