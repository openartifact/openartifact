-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The upstream answered 404 for a file that is still cached: it is served and
-- listed until it expires, and never as a stale copy. The column holds the
-- expiry of the fill the answer was about, so a later fill, also by a server
-- that does not know the column, is not concerned: it writes another expiry.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.proxy_cache_entries ADD COLUMN upstream_gone_expires_at timestamptz;
