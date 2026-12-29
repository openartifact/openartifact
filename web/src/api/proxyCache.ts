// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, JSON_HEADERS } from './client'
import type { CacheRemoval } from './generated'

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
