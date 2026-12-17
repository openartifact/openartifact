// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { listPermissionAssignments, listPermissions, type PermissionItem } from '../api/admin'
import { ApiError } from '../api/client'
import type { PermissionAssignment } from '../api/generated/types.gen'

/** Every permission target with the users and groups it is assigned to, keyed by target id. */
export interface PermissionOverview {
  targets: PermissionItem[]
  /** The assignments of each target; null when they could not be read, which is not the same as nobody holding it. */
  assignments: Record<string, PermissionAssignment[] | null>
  /** False when the targets or the assignments of any target could not be read: what a user or group holds is then unknown. */
  complete: boolean
}

/** What an overview that failed to load looks like: nothing is known, and no page treats that as "nothing is assigned". */
export const UNAVAILABLE_PERMISSION_OVERVIEW: PermissionOverview = { targets: [], assignments: {}, complete: false }

/** Assignment requests in flight at once: a deployment with rate limiting on answers 429 to a burst of one per target. */
const CONCURRENCY = 4
/** Retries of a request answered 429, each after the Retry-After the server sent (one second when it sent none). */
const MAX_RETRIES = 5
const MAX_WAIT_SECONDS = 10

export interface PermissionOverviewOptions {
  concurrency?: number
  /** Waits between retries; replaced in tests. */
  sleep?: (ms: number) => Promise<void>
}

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))

/** The assignments of a target, or null when they cannot be read (a missing target, a refusal, retries exhausted). */
async function assignmentsOf(id: string, sleep: (ms: number) => Promise<void>): Promise<PermissionAssignment[] | null> {
  for (let attempt = 0; ; attempt++) {
    try {
      return await listPermissionAssignments(id)
    } catch (err) {
      if (!(err instanceof ApiError) || err.status !== 429 || attempt >= MAX_RETRIES) return null
      await sleep(Math.min(err.retryAfter ?? 1, MAX_WAIT_SECONDS) * 1000)
    }
  }
}

/** Runs `fn` over every item with at most `limit` calls in flight; results keep the order of `items`. */
async function mapLimited<T, R>(items: readonly T[], limit: number, fn: (item: T) => Promise<R>): Promise<R[]> {
  const out = new Array<R>(items.length)
  let next = 0
  const worker = async () => {
    while (next < items.length) {
      const i = next++
      out[i] = await fn(items[i]!)
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker))
  return out
}

/**
 * There is no per-principal endpoint: the targets are listed, then the assignments of each one, a few at a time.
 * A target whose assignments cannot be read gets `null` instead of failing the overview; only a failure to list
 * the targets rejects.
 */
export async function loadPermissionOverview({ concurrency = CONCURRENCY, sleep = wait }: PermissionOverviewOptions = {}): Promise<PermissionOverview> {
  const { items } = await listPermissions()
  const lists = await mapLimited(items, concurrency, (p) => assignmentsOf(String(p.id), sleep))
  return {
    targets: items,
    assignments: Object.fromEntries(items.map((p, i) => [String(p.id), lists[i]!])),
    complete: lists.every((l) => l !== null),
  }
}

/** Like `loadPermissionOverview` for the pages whose own list matters more: a failure yields the unavailable overview. */
export async function tryLoadPermissionOverview(opts?: PermissionOverviewOptions): Promise<PermissionOverview> {
  try {
    return await loadPermissionOverview(opts)
  } catch {
    return UNAVAILABLE_PERMISSION_OVERVIEW
  }
}

/**
 * Names of the targets assigned directly to the given user or group (a user's group grants are not included).
 * `undefined` while the overview is still loading, `null` when it is incomplete and so cannot say.
 */
export function targetNamesHeldBy(overview: PermissionOverview | null, type: 'user' | 'group', id: string | undefined): string[] | null | undefined {
  if (!overview) return undefined
  if (!overview.complete) return null
  if (!id) return []
  return overview.targets
    .filter((p) => overview.assignments[String(p.id)]?.some((a) => a.principal_type === type && a.principal_id === id))
    .map((p) => p.name ?? String(p.id))
}

/** Targets the migrations seed; the server refuses to change or delete them. */
const BUILT_IN_TARGETS = ['admin-all', 'anonymous-read']
export const isBuiltInTarget = (p: PermissionItem): boolean => BUILT_IN_TARGETS.includes(p.name ?? '')
