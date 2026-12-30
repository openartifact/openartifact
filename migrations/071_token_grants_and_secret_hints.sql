-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Secret findings keep no line hint that may quote the scanned text. Only the
-- rows with findings are rewritten.
UPDATE secret_results sr
SET findings = (
    SELECT jsonb_agg(f.value || '{"line_hint": ""}'::jsonb ORDER BY f.ord)
    FROM jsonb_array_elements(sr.findings) WITH ORDINALITY AS f(value, ord)
)
WHERE sr.finding_count > 0
  AND jsonb_typeof(sr.findings) = 'array'
  AND jsonb_path_exists(sr.findings, '$[*] ? (@.line_hint != "")');
