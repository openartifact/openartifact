-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The start of the last re-match done by a server that rates MAL- advisories.
-- Older servers do not know the column, so a re-match one of them completes,
-- during a rolling upgrade or after the request of 062, leaves it behind
-- rematched_at and the ecosystem is matched in full again.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.osv_mirror_state ADD COLUMN rated_rematch_at timestamptz;
