-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

ALTER TABLE public.scan_jobs
    ADD COLUMN scan_attempt_id uuid;
