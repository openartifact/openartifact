-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Several upstreams behind one raw proxy repository: the first segment of a
-- request path is the host of the upstream it is fetched from. Empty for every
-- existing repository, which keeps its single upstream_url.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN upstream_urls text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT repositories_upstream_urls_check CHECK (
        upstream_urls = '{}'
        OR (upstream_url IS NULL AND upstream_username IS NULL AND upstream_password_enc IS NULL)
    );

COMMENT ON COLUMN public.repositories.upstream_urls IS 'Raw proxy repositories only: the upstream origins, picked by the first path segment (instead of upstream_url, never with credentials).';
