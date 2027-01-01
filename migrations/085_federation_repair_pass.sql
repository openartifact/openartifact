-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- True while a full pass over the log of the peer (a resync) has not reached the
-- end of the log, so a pull that continues an interrupted pass keeps refetching
-- the blobs that are missing here.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.federation_peers ADD COLUMN repair_pass boolean NOT NULL DEFAULT false;
