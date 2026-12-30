// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach, type Mock } from 'bun:test'
import { deleteVersionFiles, getSecuritySummary, listArtifactActivity, listPackageDependents, releaseVulnQuarantine, setVersionQuarantine, undoVersionQuarantine } from '../artifact'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

let spy: Mock<typeof fetch>
afterEach(() => spy?.mockRestore())

interface Call {
  url: string
  method: string
}
const calls = (): Call[] => spy.mock.calls.map(([url, init]) => ({ url: String(url), method: init?.method ?? 'GET' }))

describe('artifact api', () => {
  it('asks for the security counts of one package version', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ scanned_at: null }))
    await getSecuritySummary('my repo', '@s/p', '1.0.0')
    expect(calls()[0]!.url).toBe('/api/v1/repositories/my%20repo/security/summary?package_name=%40s%2Fp&version=1.0.0')
  })

  it('pages activity by cursor and reports whether more follows', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ data: [{ id: 'e1' }], has_more: true, next_cursor: 'c2' }))
    const page = await listArtifactActivity('r', 'p', '1.0.0', { cursor: 'c1', action: 'scan', limit: 25 })
    expect(page).toEqual({ entries: [{ id: 'e1' }], hasMore: true, nextCursor: 'c2' })
    expect(calls()[0]!.url).toBe('/api/v1/repositories/r/activity?package_name=p&version=1.0.0&cursor=c1&action=scan&limit=25')
  })

  it('ends paging when the cursor is missing', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ data: [], has_more: true }))
    expect(await listArtifactActivity('r', 'p', '1')).toEqual({ entries: [], hasMore: false, nextCursor: null })
  })
})

describe('listPackageDependents', () => {
  it('asks for every declared version, or one exactly', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ package: 'g:a', version: '', dependents: [], page: 1, limit: 50, has_more: false }))
    await listPackageDependents('my repo', 'row/1')
    await listPackageDependents('r', 'p1', { version: '1.0.0', page: 2, limit: 25 })
    expect(calls().map((c) => c.url)).toEqual([
      '/api/v1/repositories/my%20repo/packages/row%2F1/dependents',
      '/api/v1/repositories/r/packages/p1/dependents?version=1.0.0&page=2&limit=25',
    ])
  })
})

describe('deleteVersionFiles', () => {
  it('sends a few requests at a time, attempts every file and takes a 404 as deleted', async () => {
    let inFlight = 0
    let most = 0
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      most = Math.max(most, ++inFlight)
      await new Promise((resolve) => setTimeout(resolve, 1))
      inFlight--
      const url = String(input)
      if (url.endsWith('/f0')) return json({ error: 'boom' }, 500)
      return url.endsWith('/f1') ? json({ error: 'gone' }, 404) : new Response(null, { status: 204 })
    })
    const out = await deleteVersionFiles('r', Array.from({ length: 12 }, (_, i) => `f${i}`))
    expect(out.failed).toBe(1)
    expect(out.error).toBeInstanceOf(Error)
    expect(calls()).toHaveLength(12)
    expect(most).toBeLessThanOrEqual(4)
    spy.mockRestore()
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ error: 'gone' }, 404))
    expect(await deleteVersionFiles('r', ['f1'])).toEqual({ failed: 0, error: undefined })
  })
})

describe('setVersionQuarantine', () => {
  const scan = (id: string, artifact_id: string, quarantined: boolean) => ({ id, artifact_id, quarantined, updated_at: `${id}-listed` })

  function serve(): void {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if ((init?.method ?? 'GET') !== 'GET') return json({ updated_at: 'decided' })
      if (url.includes('/vuln/scans')) return json({ scans: [scan('v1', 'f1', false), scan('v2', 'other', false), scan('v3', 'f2', true), scan('v4', 'sha256:digest', false)] })
      if (url.includes('/license')) return json({ scans: [scan('l1', 'f1', false)] })
      return json({ scans: [] })
    })
  }

  it('quarantines only unflagged scan results of the version files', async () => {
    serve()
    const changed = await setVersionQuarantine('r', ['f1', 'f2', 'sha256:digest'], true)
    const writes = calls().filter((c) => c.method !== 'GET')
    expect(changed).toMatchObject({ applied: 3, failed: 0, error: undefined })
    expect(changed.changes).toContainEqual({ kind: 'license', id: 'l1', updatedAt: 'decided' })
    // No list is read for the whole repository.
    const listed = calls().filter((c) => c.method === 'GET').map((c) => new URL(c.url, 'http://localhost'))
    expect(listed.map((u) => u.pathname.split('/').at(-2)).sort()).toEqual(['license', 'secrets', 'vuln'])
    for (const u of listed) expect(u.searchParams.getAll('artifact_id')).toEqual(['f1', 'f2', 'sha256:digest'])
    // Each write is bound to the state it was listed in.
    const bodies = spy.mock.calls.filter(([, init]) => init?.method === 'POST').map(([, init]) => JSON.parse(String(init!.body)))
    expect(bodies).toContainEqual({ quarantined: true, if_updated_at: 'v1-listed' })
    const urls = writes.map((w) => w.url)
    expect(urls).toHaveLength(3)
    expect(urls.some((u) => u.includes('/vuln/scans/v1/quarantine'))).toBe(true)
    expect(urls.some((u) => u.includes('/vuln/scans/v4/quarantine'))).toBe(true)
    expect(urls.some((u) => u.includes('/license/scans/l1/quarantine'))).toBe(true)
  })

  it('releases only the quarantined ones and reports zero when nothing matches', async () => {
    serve()
    expect((await setVersionQuarantine('r', ['f2'], false)).applied).toBe(1)
    spy.mockRestore()
    serve()
    expect(await setVersionQuarantine('r', ['nothing'], true)).toEqual({ applied: 0, failed: 0, error: undefined, changes: [] })
  })

  it('attempts every write when one fails and reports both counts', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if ((init?.method ?? 'GET') !== 'GET') {
        return url.includes('/license/') ? new Response(JSON.stringify({ error: 'boom' }), { status: 500 }) : json({})
      }
      if (url.includes('/vuln/scans')) return json({ scans: [scan('v1', 'f1', false)] })
      if (url.includes('/license')) return json({ scans: [scan('l1', 'f1', false)] })
      return json({ scans: [] })
    })
    const out = await setVersionQuarantine('r', ['f1'], true)
    expect(out.applied).toBe(1)
    expect(out.failed).toBe(1)
    expect(out.error).toBeInstanceOf(Error)
  })
})

describe('releaseVulnQuarantine', () => {
  const serve = (reject: string | null): string[] => {
    const released: string[] = []
    const row = (id: string, artifact_id: string, quarantined: boolean) => ({ id, artifact_id, quarantined, updated_at: `t-${id}` })
    spy = spyOn(globalThis, 'fetch').mockImplementation((async (input: string, init?: RequestInit) => {
      const url = String(input)
      if (init?.method !== 'POST') return json({ scans: [row('old', 'f1', true), row('latest', 'f1', false), row('older', 'f1', true)] })
      const id = url.split('/').at(-2)!
      expect(JSON.parse(String(init.body))).toEqual({ quarantined: false, if_updated_at: `t-${id}` })
      if (id === reject) return json({ error: 'changed', code: 'scan_changed' }, 409)
      released.push(id)
      return json(row(id, 'f1', false))
    }) as never)
    return released
  }

  it('releases every quarantined scan of the artifact, not only the latest one', async () => {
    const released = serve(null)
    await releaseVulnQuarantine('r', 'f1')
    expect(released.sort()).toEqual(['old', 'older'])
  })

  it('fails when a scan stays quarantined', async () => {
    serve('old')
    await expect(releaseVulnQuarantine('r', 'f1')).rejects.toThrow('changed')
  })
})

describe('undoVersionQuarantine', () => {
  interface Row { id: string; artifact_id: string; quarantined: boolean; updated_at: string }
  let rows: Row[]
  let clock: number

  /** The server's rule: a decision conditional on `if_updated_at` is refused once the scan changed. */
  function decide(id: string, quarantined: boolean, ifUpdatedAt?: string): Response {
    const row = rows.find((r) => r.id === id)
    if (!row) return json({ error: 'gone' }, 404)
    if (ifUpdatedAt !== undefined && ifUpdatedAt !== row.updated_at) return json({ error: 'changed', code: 'scan_changed' }, 409)
    row.quarantined = quarantined
    row.updated_at = `t${++clock}`
    return json(row)
  }

  function serve(initial: Array<[id: string, quarantined: boolean]>): void {
    clock = 0
    rows = initial.map(([id, quarantined]) => ({ id, artifact_id: 'sha256:d', quarantined, updated_at: 't0' }))
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if (init?.method === 'POST') {
        const body = JSON.parse(String(init.body)) as { quarantined: boolean; if_updated_at?: string }
        return decide(url.split('/').at(-2)!, body.quarantined, body.if_updated_at)
      }
      return json({ scans: url.includes('/vuln/') ? rows.map((r) => ({ ...r })) : [] })
    })
  }
  const held = (): string[] => rows.filter((r) => r.quarantined).map((r) => r.id)

  it('keeps a hold that was there before the action', async () => {
    serve([['before', true], ['mine', false]])
    const { changes } = await setVersionQuarantine('r', ['sha256:d'], true)
    expect(await undoVersionQuarantine('r', changes, false)).toEqual({ applied: 1, kept: 0, failed: 0, error: undefined })
    expect(held()).toEqual(['before'])
  })

  it('keeps what another administrator decided after the action, on the same result or another', async () => {
    serve([['same', false], ['other', false], ['mine', false]])
    rows[1]!.artifact_id = 'elsewhere'
    const { changes } = await setVersionQuarantine('r', ['sha256:d'], true)
    rows[1]!.artifact_id = 'sha256:d'
    decide('same', true)
    decide('other', true)
    expect(await undoVersionQuarantine('r', changes, false)).toMatchObject({ applied: 1, kept: 1, failed: 0 })
    expect(held()).toEqual(['same', 'other'])
  })

  it('leaves a deleted scan alone and still reports a write that failed', async () => {
    serve([['gone', false], ['mine', false]])
    const { changes } = await setVersionQuarantine('r', ['sha256:d'], true)
    rows.shift()
    expect(await undoVersionQuarantine('r', changes, false)).toMatchObject({ applied: 1, kept: 1, failed: 0 })
    spy.mockImplementation(async () => json({ error: 'boom' }, 500))
    expect(await undoVersionQuarantine('r', changes.slice(1), false)).toMatchObject({ applied: 0, kept: 0, failed: 1 })
  })
})
