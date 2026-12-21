-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Per-repository upstream forward proxy of proxy repositories:
--   inherit  today's behaviour (workers.proxyUpstreamEnvProxy and proxyUpstreamProxyHosts);
--   direct   never a forward proxy;
--   proxy    the process-wide HTTP(S)_PROXY for every host of the repository;
--   custom   the repository's own proxy URL (it must be listed in
--            workers.proxyUpstreamCustomProxies), with optional credentials.
-- Every existing repository stays on inherit, so nothing changes on upgrade.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN upstream_proxy_mode text NOT NULL DEFAULT 'inherit',
    ADD COLUMN upstream_proxy_url text NOT NULL DEFAULT '',
    ADD COLUMN upstream_proxy_username text NOT NULL DEFAULT '',
    ADD COLUMN upstream_proxy_password_enc text NOT NULL DEFAULT '',
    ADD CONSTRAINT repositories_upstream_proxy_mode_check CHECK (upstream_proxy_mode IN ('inherit', 'direct', 'proxy', 'custom'));

COMMENT ON COLUMN public.repositories.upstream_proxy_mode IS 'Proxy repositories only: how upstream requests reach the network (inherit, direct, proxy, custom).';
COMMENT ON COLUMN public.repositories.upstream_proxy_url IS 'Custom mode only: the repository''s forward proxy URL.';
COMMENT ON COLUMN public.repositories.upstream_proxy_username IS 'Custom mode only: the forward proxy username.';
COMMENT ON COLUMN public.repositories.upstream_proxy_password_enc IS 'Custom mode only: the forward proxy password, encrypted.';
