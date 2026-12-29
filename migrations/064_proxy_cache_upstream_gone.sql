-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The upstream answered 404 for a file that is still cached: it is served and
-- listed until it expires, and never as a stale copy. The next fill clears it.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.proxy_cache_entries ADD COLUMN upstream_gone boolean NOT NULL DEFAULT false;
