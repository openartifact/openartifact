-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Set on a running vulnerability scan when an image SBOM arrived during it: the
-- scan may have read the image's components before that SBOM was committed, so
-- another scan follows it.
ALTER TABLE public.scan_jobs
    ADD COLUMN rescan_requested boolean NOT NULL DEFAULT false;
