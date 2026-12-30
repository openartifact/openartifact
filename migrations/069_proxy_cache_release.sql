-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The release a cached package file was fetched as, when its file name does not
-- say it (npm, Helm): JSON naming the package, the version and the blob it is
-- about, so a later fill by a server that does not know the column, which
-- stores another blob, is not concerned. NULL: not recorded.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.proxy_cache_entries ADD COLUMN release_identity text;
