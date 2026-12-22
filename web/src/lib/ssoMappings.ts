// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { SSOProvider } from '../api/sso'

/** One row of a mapping editor: IdP group -> local group, or local group -> permission target. */
export interface MappingRow {
  from: string
  to: string
}

/** Longest local group name the database stores. */
export const LOCAL_GROUP_MAX = 64

/** Every group and target name a provider's mappings hold, as stored. */
export function storedNames(provider: Mappings | null): string[] {
  return [provider?.group_mapping, provider?.permission_mapping].flatMap((map) => Object.entries(map ?? {}).flat())
}

export type MappingError = 'mappingIncomplete' | 'mappingDuplicate'

export function mappingRows(map: Record<string, string> | undefined): MappingRow[] {
  return Object.entries(map ?? {}).map(([from, to]) => ({ from, to }))
}

/**
 * The map the rows describe (blank rows are dropped), or why it cannot be saved.
 * Typed text is trimmed; stored text is kept as it is, because sign-in matches it exactly.
 */
export function mappingFrom(rows: readonly MappingRow[], stored: readonly string[] = []): { map: Record<string, string> } | { error: MappingError } {
  const known = new Set(stored)
  const clean = (text: string) => (known.has(text) ? text : text.trim())
  const map = new Map<string, string>()
  for (const row of rows) {
    const from = clean(row.from)
    const to = clean(row.to)
    if (!from && !to) continue
    if (!from || !to) return { error: 'mappingIncomplete' }
    if (map.has(from)) return { error: 'mappingDuplicate' }
    map.set(from, to)
  }
  return { map: Object.fromEntries(map) }
}

/** Whether two mappings hold the same entries, in any order. */
export function sameMapping(a: Record<string, string>, b: Record<string, string> = {}): boolean {
  const other = new Map(Object.entries(b))
  const entries = Object.entries(a)
  return entries.length === other.size && entries.every(([key, value]) => other.get(key) === value)
}

/** Local groups a permission row names although no IdP group leads to them: the row never applies. */
export function unreachableGroups(groups: readonly MappingRow[], permissions: readonly MappingRow[]): string[] {
  const reached = new Set(groups.map((g) => g.to.trim()))
  return [...new Set(permissions.map((p) => p.from.trim()))].filter((name) => name !== '' && !reached.has(name))
}

export interface MappedGroup {
  idpGroup: string
  localGroup: string
  /** The permission target sign-in grants to the local group, if any. */
  target?: string
}

type Mappings = Pick<SSOProvider, 'group_mapping' | 'permission_mapping'>

/** What a provider maps, end to end. */
export function mappedGroups(provider: Mappings): MappedGroup[] {
  const targets = new Map(Object.entries(provider.permission_mapping ?? {}))
  return Object.entries(provider.group_mapping ?? {}).map(([idpGroup, localGroup]) => ({
    idpGroup,
    localGroup,
    target: targets.get(localGroup),
  }))
}

/** Users are created at sign-in but no group is mapped, so they start without any rights. */
export function provisionsWithoutGroups(provider: Mappings & Pick<SSOProvider, 'auto_provision_users'>): boolean {
  return provider.auto_provision_users && Object.keys(provider.group_mapping ?? {}).length === 0
}

/** "Provider: IdP group" for every mapping that feeds the local group. */
export function groupSources(
  providers: readonly (Mappings & Pick<SSOProvider, 'display_name'>)[],
  localGroup: string | undefined,
): string[] {
  return providers.flatMap((p) =>
    mappedGroups(p)
      .filter((m) => m.localGroup === localGroup)
      .map((m) => `${p.display_name}: ${m.idpGroup}`),
  )
}
