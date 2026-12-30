-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- When each keyless signature of an attachment was first seen: one payload can
-- be signed several times, and every signature is judged at its own time. NULL
-- for rows that hold no keyless signature or were indexed before the column.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.oci_attestations ADD COLUMN signature_seen jsonb;

COMMENT ON COLUMN public.oci_attestations.signature_seen IS 'First seen time of each keyless signature of the payload, keyed by sha256 of signature and certificate';
