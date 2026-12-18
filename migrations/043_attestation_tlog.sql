-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Outcome of checking the Rekor transparency log entry of an attestation or
-- signature (internal/attestation/rekor), next to its verification result. The
-- per-repository policy (tlog off, warn or require) and the trusted Rekor keys
-- live in the JSON document of repository_attestation_trust, which needs no
-- column.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.oci_attestations
    ADD COLUMN tlog_status text DEFAULT '' NOT NULL,
    ADD COLUMN tlog_log_index bigint,
    ADD COLUMN tlog_integrated_at timestamp with time zone;

COMMENT ON COLUMN public.oci_attestations.tlog_status IS 'Transparency log check: verified (inclusion proof and signed checkpoint), signed_timestamp (signed entry timestamp only), missing, invalid; empty when the repository did not check the log';
COMMENT ON COLUMN public.oci_attestations.tlog_log_index IS 'Global index of the Rekor entry, set when it verified';
COMMENT ON COLUMN public.oci_attestations.tlog_integrated_at IS 'Time the log signed it integrated the entry (signed entry timestamp); the time a Fulcio certificate is judged at';
