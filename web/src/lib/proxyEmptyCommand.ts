// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Repository } from '../api/repositories'
import { publicOrigin } from './basePath'
import { clientSetup, repoBaseUrl } from './installCommands'

/**
 * What a proxy with nothing cached yet shows: the first client's configure line for the repository.
 * With a list of upstreams the path starts with the host of one of them.
 */
export function proxyEmptyCommand(repo: Repository): string | undefined {
  const command = clientSetup(repo.format, publicOrigin(), repo.name, 'proxy')[0]?.configure
  const first = repo.upstream_urls?.[0]
  if (!first) return command
  // The host as the server matches it: URL.host would drop a default port.
  const host = first.split('/')[2]
  const base = repoBaseUrl(repo.format, publicOrigin(), repo.name)
  return command?.replace(`${base}/`, () => `${base}/${host}/`)
}

/** The upstream of a proxy as its empty list names it. */
export const proxyUpstreamLabel = (repo: Repository): string => repo.upstream_urls?.join(', ') || (repo.upstream_url ?? '')
