-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- What the identity provider said about a user's groups at the last SSO sign-in,
-- with the local group each one was mapped to (models.SSOLoginGroups). NULL until
-- the user signs in through SSO again. Shown to administrators only; it grants nothing.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.auth_users
    ADD COLUMN sso_login_groups jsonb;

COMMENT ON COLUMN public.auth_users.sso_login_groups IS 'Groups claim of the last SSO sign-in and what it was mapped to; diagnostic only.';
