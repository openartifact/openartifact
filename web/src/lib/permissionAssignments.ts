// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { listPermissionAssignments, listPermissions, type PermissionItem } from '../api/admin'
import type { PermissionAssignment } from '../api/generated/types.gen'

/** Every permission target with the users and groups it is assigned to, keyed by target id. */
export interface PermissionOverview {
  targets: PermissionItem[]
  assignments: Record<string, PermissionAssignment[]>
}

export const EMPTY_PERMISSION_OVERVIEW: PermissionOverview = { targets: [], assignments: {} }

/** There is no per-principal endpoint: the targets are listed, then the assignments of each one. */
export async function loadPermissionOverview(): Promise<PermissionOverview> {
  const { items } = await listPermissions()
  const lists = await Promise.all(items.map((p) => listPermissionAssignments(String(p.id))))
  return {
    targets: items,
    assignments: Object.fromEntries(items.map((p, i) => [String(p.id), lists[i]!])),
  }
}

/** Names of the targets assigned directly to the given user or group (a user's group grants are not included). */
export function targetNamesHeldBy(overview: PermissionOverview, type: 'user' | 'group', id: string | undefined): string[] {
  if (!id) return []
  return overview.targets
    .filter((p) => overview.assignments[String(p.id)]?.some((a) => a.principal_type === type && a.principal_id === id))
    .map((p) => p.name ?? String(p.id))
}

/** Targets the migrations seed; the server refuses to change or delete them. */
const BUILT_IN_TARGETS = ['admin-all', 'anonymous-read']
export const isBuiltInTarget = (p: PermissionItem): boolean => BUILT_IN_TARGETS.includes(p.name ?? '')
