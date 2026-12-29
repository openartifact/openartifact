-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Known-malicious packages (MAL- advisories) are now rated CRITICAL. A re-match
-- only covers changed advisories and newly stored versions, so the findings
-- already stored would keep the severity UNKNOWN: redo the OSV re-match of
-- every ecosystem in full once.
SET LOCAL lock_timeout = '5s';

UPDATE public.osv_mirror_state SET rematch_pending = true;
