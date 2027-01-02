// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, JSON_HEADERS } from './client'
import type { CacheRemoval, ProxyImage, ProxyImageList } from './generated'

export type { CacheRemoval, ProxyImage }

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

export interface ListProxyImagesParams {
  q?: string
  sort?: 'name' | 'last_pulled'
  order?: 'asc' | 'desc'
  page?: number
  limit?: number
}

/** The images a docker proxy has cached, one row per image. */
export function listProxyImages(repo: string, params: ListProxyImagesParams = {}): Promise<ProxyImageList> {
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) if (value) query.set(key, String(value))
  return request<ProxyImageList>(`/api/v1/repositories/${encodeURIComponent(repo)}/proxy-images?${query}`)
}
