-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Debian proxy repositories can name the URLs of the OpenPGP keys their upstream
-- signs with; the proxy then serves those keys together as public.key. A list,
-- because a Debian archive signs each release with several keys of its own.
-- Metadata-only addition: nothing changes on upgrade (the setting defaults to
-- empty).
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN upstream_key_urls text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT repositories_upstream_key_urls_check CHECK (upstream_key_urls = '{}' OR (format = 'deb' AND repo_type = 'proxy'));

COMMENT ON COLUMN public.repositories.upstream_key_urls IS 'Debian proxy repositories only: where the upstream publishes its OpenPGP signing keys, served together as public.key.';
