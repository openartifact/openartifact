-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Debian proxy repositories can name the URL of the OpenPGP key their upstream
-- signs with; the proxy then serves that key as public.key. Metadata-only
-- addition: nothing changes on upgrade (the setting defaults to empty).
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN upstream_key_url text NOT NULL DEFAULT '',
    ADD CONSTRAINT repositories_upstream_key_url_check CHECK (upstream_key_url = '' OR (format = 'deb' AND repo_type = 'proxy'));

COMMENT ON COLUMN public.repositories.upstream_key_url IS 'Debian proxy repositories only: where the upstream publishes its OpenPGP signing key, served as public.key.';
