// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// The upstream forward proxy of a proxy repository (global administrators only): modes and the request fields.

export const UPSTREAM_PROXY_MODES = ['inherit', 'direct', 'proxy', 'custom'] as const
export type UpstreamProxyMode = (typeof UPSTREAM_PROXY_MODES)[number]

export interface UpstreamProxyFields {
  upstream_proxy_mode?: UpstreamProxyMode
  upstream_proxy_url?: string
  upstream_proxy_username?: string
  upstream_proxy_password?: string
}

/** The mode of a repository as the server reports it; an absent one is the default. */
export function modeOf(raw: string | undefined): UpstreamProxyMode {
  return UPSTREAM_PROXY_MODES.find((m) => m === raw) ?? 'inherit'
}
