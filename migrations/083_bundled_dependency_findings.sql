-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- What a scan found in the dependencies bundled inside a package. Kept apart
-- from vulnerabilities and its counts, which gates, quarantine, webhooks and the
-- findings list read: a finding here blocks nothing. NULL: not looked for.
ALTER TABLE vuln_results ADD COLUMN IF NOT EXISTS bundled jsonb;
