-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- What an exchanged CI OIDC token may do.
--
-- token_kind: deploy (a repository credential that never reaches the management
-- API; what every policy issued until now) or access (a token with every right
-- of the service account, the management API included, so a Kubernetes
-- controller or a pipeline can manage repositories and access without a stored
-- secret). Only administrators write trust policies. Existing rows keep issuing
-- deploy tokens.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.oidc_trust_policies
    ADD COLUMN token_kind text DEFAULT 'deploy' NOT NULL,
    ADD CONSTRAINT oidc_trust_policies_token_kind_check
        CHECK (token_kind = ANY (ARRAY['deploy'::text, 'access'::text]));

COMMENT ON COLUMN public.oidc_trust_policies.token_kind IS 'deploy or access: the kind of token an exchange through this policy issues';
