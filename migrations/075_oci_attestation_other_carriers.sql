-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The other docker manifests that carried an attachment besides manifest_id (a
-- cosign tag replaced by a manifest with another signature of the same payload),
-- so that reverification can judge them too. No foreign key: an id whose
-- manifest is gone is ignored and dropped at the next write of the row.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.oci_attestations ADD COLUMN other_manifest_ids uuid[] DEFAULT '{}' NOT NULL;

COMMENT ON COLUMN public.oci_attestations.other_manifest_ids IS 'Other docker manifests that carried the envelope';
