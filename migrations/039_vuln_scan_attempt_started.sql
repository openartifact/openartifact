-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- When the running attempt of a vulnerability scan started: its lease counts
-- from here. updated_at moves with every write of the row (a rescan request
-- among them), so it cannot tell a scan still running from one whose process
-- stopped. NULL for rows written before this column, whose lease counts from
-- updated_at; no backfill, which would itself move updated_at.
ALTER TABLE public.scan_jobs
    ADD COLUMN attempt_started_at timestamptz;
