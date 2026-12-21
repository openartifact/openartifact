-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The size of the bytes a queued blob deletion is waiting to remove, recorded
-- when the deletion is queued (the blobs row, which carries the size, is gone by
-- then). It feeds the pending-deletion figures of the storage backends API and
-- the openartifact_blob_deletions_pending_bytes metric. Rows already queued
-- when this runs count 0 bytes (their size is no longer known); they leave the
-- queue within the grace period.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.blob_deletions
    ADD COLUMN size_bytes bigint NOT NULL DEFAULT 0;

COMMENT ON COLUMN public.blob_deletions.size_bytes IS 'Size of the queued bytes when the deletion was queued; 0 when unknown (rows queued before this column existed, generated blobs without a blobs row).';
