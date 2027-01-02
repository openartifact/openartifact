// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, JSON_HEADERS } from './client'
import type { CacheRemoval, ProxyPackageList } from './generated'

export type { CacheRemoval }

const baseUrl = (repo: string): string => `/api/v1/repositories/${encodeURIComponent(repo)}/proxy-cache`

/** Counts the cached files these retention settings (null = off) would delete now; nothing is changed. */
export function previewRetention(repo: string, maxAgeDays: number | null, maxIdleDays: number | null): Promise<CacheRemoval> {
  return request<CacheRemoval>(`${baseUrl(repo)}/retention/dry-run`, {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ cache_max_age_days: maxAgeDays, cache_max_idle_days: maxIdleDays }),
  })
}

export function removeCachedFile(repo: string, id: string): Promise<CacheRemoval> {
  return request<CacheRemoval>(`${baseUrl(repo)}/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function removeCachedVersion(repo: string, pkg: string, version: string): Promise<CacheRemoval> {
  const query = new URLSearchParams({ package: pkg, version })
  return request<CacheRemoval>(`${baseUrl(repo)}?${query}`, { method: 'DELETE' })
}

interface ProxyPackageParams {
  page: number
  limit: number
  q: string
  arch: string
  distro: string
  flagged: boolean
}

/** The packages whose files the proxy has cached. */
export function listProxyPackages(repo: string, params: ProxyPackageParams): Promise<ProxyPackageList> {
  const query = new URLSearchParams({ page: String(params.page), limit: String(params.limit) })
  for (const key of ['q', 'arch', 'distro'] as const) if (params[key]) query.set(key, params[key])
  if (params.flagged) query.set('flagged', 'true')
  return request<ProxyPackageList>(`/api/v1/repositories/${encodeURIComponent(repo)}/proxy-packages?${query}`)
}
