-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Vulnerability scan attempts: a scan owns its row while it runs, and a scan
-- that could not run stays recorded until one does.
--   * scan_attempt_id names the running attempt; only it may complete the row.
--     NULL when no attempt runs, and for a scan queued before this migration,
--     which the worker adopts.
--   * rescan_requested is set when an image SBOM arrived during a running scan,
--     which may have read the components before that SBOM was committed, or when
--     a scan could not start: another scan is owed. The next attempt clears it.
--   * attempt_started_at is when the running attempt started: its lease counts
--     from here. updated_at moves with every write of the row (a rescan request
--     among them), so it cannot tell a scan still running from one whose process
--     stopped. NULL for rows written before this migration, whose lease counts
--     from updated_at; no backfill, which would itself move updated_at.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.scan_jobs
    ADD COLUMN scan_attempt_id uuid,
    ADD COLUMN rescan_requested boolean NOT NULL DEFAULT false,
    ADD COLUMN attempt_started_at timestamptz;
