// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach } from 'bun:test'
import { loadPermissionOverview, targetNamesHeldBy, tryLoadPermissionOverview, UNAVAILABLE_PERMISSION_OVERVIEW } from '../permissionAssignments'
import { FAN_OUT_CONCURRENCY } from '../paced'

const json = (body: unknown, status = 200, headers?: Record<string, string>) => new Response(JSON.stringify(body), { status, headers })
const targets = (n: number) => Array.from({ length: n }, (_, i) => ({ id: `t${i}`, name: `target-${i}` }))
const holder = (id: string) => ({ principal_type: 'user', principal_id: id, principal_name: id })

let fetchSpy: ReturnType<typeof spyOn>
afterEach(() => fetchSpy?.mockRestore())

/** Serves the target list and answers each assignments read with `assignments(id, attempt)`; `inFlight` tracks the overlap. */
function serve(n: number, assignments: (id: string, attempt: number) => Response | Promise<Response>) {
  const state = { inFlight: 0, maxInFlight: 0, attempts: new Map<string, number>() }
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url === '/api/v1/permission-targets') return json({ data: targets(n) })
    const id = /^\/api\/v1\/permission-targets\/([^/]+)\/assignments$/.exec(url)![1]!
    const attempt = (state.attempts.get(id) ?? 0) + 1
    state.attempts.set(id, attempt)
    state.inFlight++
    state.maxInFlight = Math.max(state.maxInFlight, state.inFlight)
    try {
      return await assignments(id, attempt)
    } finally {
      state.inFlight--
    }
  }) as never)
  return state
}

const slow = (res: () => Response) => new Promise<Response>((resolve) => setTimeout(() => resolve(res()), 5))

describe('loadPermissionOverview', () => {
  it('never has more than the concurrency cap of assignment reads in flight, and reads every target', async () => {
    const state = serve(12, (id) => slow(() => json({ data: [holder(id)] })))

    const overview = await loadPermissionOverview()

    expect(state.maxInFlight).toBe(FAN_OUT_CONCURRENCY)
    expect(state.attempts.size).toBe(12)
    expect(overview.complete).toBe(true)
    expect(Object.keys(overview.assignments)).toHaveLength(12)
    expect(overview.assignments.t7).toEqual([holder('t7')])
  })

  it('reports the target whose assignments failed as unknown and keeps the others', async () => {
    serve(3, (id) => (id === 't1' ? json({ error: 'permission target not found' }, 404) : json({ data: [holder(id)] })))

    const overview = await loadPermissionOverview()

    expect(overview.complete).toBe(false)
    expect(overview.assignments.t0).toEqual([holder('t0')])
    expect(overview.assignments.t1).toBeNull()
    expect(overview.assignments.t2).toEqual([holder('t2')])
    expect(overview.targets).toHaveLength(3)
  })

  it('retries a 429 after the Retry-After the server sent', async () => {
    const waits: number[] = []
    const state = serve(2, (id, attempt) => (id === 't0' && attempt < 3 ? json({ error: 'rate limit exceeded' }, 429, { 'Retry-After': '2' }) : json({ data: [holder(id)] })))

    const overview = await loadPermissionOverview({ sleep: async (ms) => void waits.push(ms) })

    expect(state.attempts.get('t0')).toBe(3)
    expect(waits).toEqual([2000, 2000])
    expect(overview.complete).toBe(true)
    expect(overview.assignments.t0).toEqual([holder('t0')])
  })

  it('gives up on a target that keeps answering 429 without failing the overview', async () => {
    const waits: number[] = []
    const state = serve(2, (id) => (id === 't1' ? json({ error: 'rate limit exceeded' }, 429) : json({ data: [holder(id)] })))

    const overview = await loadPermissionOverview({ sleep: async (ms) => void waits.push(ms) })

    expect(state.attempts.get('t1')).toBe(6)
    expect(waits).toEqual([1000, 1000, 1000, 1000, 1000])
    expect(overview.assignments.t1).toBeNull()
    expect(overview.assignments.t0).toEqual([holder('t0')])
  })

  it('does not retry other failures', async () => {
    const state = serve(1, () => json({ error: 'boom' }, 500))

    const overview = await loadPermissionOverview({ sleep: async () => {} })

    expect(state.attempts.get('t0')).toBe(1)
    expect(overview.assignments.t0).toBeNull()
  })

  it('rejects when the targets cannot be listed, and the lenient loader answers unavailable', async () => {
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async () => json({ error: 'boom' }, 500)) as never)

    await expect(loadPermissionOverview()).rejects.toThrow('boom')
    expect(await tryLoadPermissionOverview()).toBe(UNAVAILABLE_PERMISSION_OVERVIEW)
  })
})

describe('targetNamesHeldBy', () => {
  const overview = {
    targets: [{ id: 't1', name: 'ci' }, { id: 't2', name: 'ops' }],
    assignments: { t1: [holder('u1')], t2: [{ principal_type: 'group' as const, principal_id: 'u1', principal_name: 'same id, other type' }] },
    complete: true,
  }

  it('matches the principal type as well as the id', () => {
    expect(targetNamesHeldBy(overview, 'user', 'u1')).toEqual(['ci'])
    expect(targetNamesHeldBy(overview, 'group', 'u1')).toEqual(['ops'])
  })

  it('says nothing while loading and when the overview is incomplete', () => {
    expect(targetNamesHeldBy(null, 'user', 'u1')).toBeUndefined()
    expect(targetNamesHeldBy({ ...overview, complete: false }, 'user', 'u1')).toBeNull()
    expect(targetNamesHeldBy(UNAVAILABLE_PERMISSION_OVERVIEW, 'user', 'u1')).toBeNull()
  })
})
