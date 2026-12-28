// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { createDemoBackend, DEMO_UNAVAILABLE } from '../backend'

const json = { 'Content-Type': 'application/json' }

describe('createDemoBackend', () => {
  it('answers a call it has no route for with the demo error and records it', async () => {
    const backend = createDemoBackend()
    const res = await backend.transport('/api/v1/admin/webhooks?page=1', { method: 'GET' })
    expect(res.status).toBe(501)
    expect((await res.json()).code).toBe(DEMO_UNAVAILABLE)
    expect(backend.unhandled).toEqual(['GET /api/v1/admin/webhooks'])
  })

  it('keeps writes in memory, per backend', async () => {
    const backend = createDemoBackend()
    const created = await backend.transport('/api/v1/groups', { method: 'POST', headers: json, body: JSON.stringify({ name: 'sre' }) })
    expect(created.status).toBe(200)
    const names = async (b: typeof backend) =>
      ((await (await b.transport('/api/v1/groups', { method: 'GET' })).json()).data as { name: string }[]).map((g) => g.name)
    expect(await names(backend)).toContain('sre')
    expect(await names(createDemoBackend())).not.toContain('sre')
  })

  it('decodes path parameters and answers unknown names with 404', async () => {
    const backend = createDemoBackend()
    const scoped = await backend.transport('/api/v1/repositories/npm-internal/packages?package_name=%40acme%2Fui-kit&limit=100', { method: 'GET' })
    expect(((await scoped.json()).packages as { name: string }[]).every((p) => p.name === '@acme/ui-kit')).toBe(true)
    expect((await backend.transport('/api/v1/repository/nope', { method: 'GET' })).status).toBe(404)
    expect(backend.unhandled).toEqual([])
  })

  it('applies the untagged filter to the findings list and the summary alike', async () => {
    const backend = createDemoBackend()
    const get = async (path: string) => (await backend.transport(path, { method: 'GET' })).json()
    for (const untagged of ['true', 'false']) {
      const { findings } = (await get(`/api/v1/security/findings?limit=200&untagged=${untagged}`)) as { findings: unknown[] }
      const { by_type } = (await get(`/api/v1/security/findings/summary?untagged=${untagged}`)) as { by_type: Record<string, { total: number }> }
      expect(Object.values(by_type).reduce((n, t) => n + t.total, 0)).toBe(findings.length)
    }
  })

  describe('permission targets', () => {
    type Assignment = { principal_type: string; principal_id: string; principal_name: string }
    const get = async (b: ReturnType<typeof createDemoBackend>, path: string) => (await (await b.transport(path, { method: 'GET' })).json()) as { data: never }
    const targetId = async (b: ReturnType<typeof createDemoBackend>, name: string) =>
      ((await get(b, '/api/v1/permission-targets')).data as { id: string; name: string }[]).find((t) => t.name === name)!.id
    const principalId = async (b: ReturnType<typeof createDemoBackend>, kind: 'users' | 'groups', name: string) =>
      ((await get(b, `/api/v1/${kind}`)).data as { id: string; username?: string; name?: string }[]).find((p) => (p.username ?? p.name) === name)!.id

    it('edits a target and refuses the built-in ones', async () => {
      const backend = createDemoBackend()
      const id = await targetId(backend, 'platform-publish')
      const patched = await backend.transport(`/api/v1/permission-targets/${id}`, { method: 'PATCH', headers: json, body: JSON.stringify({ name: 'platform-ci', actions: ['read'] }) })
      expect(patched.status).toBe(200)
      expect(await patched.json()).toMatchObject({ id, name: 'platform-ci', actions: ['read'], path_pattern: '.*' })
      expect(await targetId(backend, 'platform-ci')).toBe(id)

      const builtIn = await backend.transport(`/api/v1/permission-targets/${await targetId(backend, 'admin-all')}`, { method: 'PATCH', headers: json, body: JSON.stringify({ name: 'x' }) })
      expect(builtIn.status).toBe(409)
      expect(backend.unhandled).toEqual([])
    })

    it('assigns and unassigns a user or group, matching the principal type', async () => {
      const backend = createDemoBackend()
      const id = await targetId(backend, 'security-review')
      const assignments = async () => (await get(backend, `/api/v1/permission-targets/${id}/assignments`)).data as Assignment[]
      const bob = await principalId(backend, 'users', 'bob.martin')
      const payments = await principalId(backend, 'groups', 'payments')

      for (const [principal_type, principal_id] of [['user', bob], ['group', payments]]) {
        const res = await backend.transport(`/api/v1/permission-targets/${id}/assignments`, { method: 'POST', headers: json, body: JSON.stringify({ principal_type, principal_id }) })
        expect(res.status).toBe(204)
      }
      expect((await assignments()).map((a) => `${a.principal_type}:${a.principal_name}`)).toEqual(['group:security', 'user:bob.martin', 'group:payments'])

      const removed = await backend.transport(`/api/v1/permission-targets/${id}/assignments?principal_type=group&principal_id=${payments}`, { method: 'DELETE' })
      expect(removed.status).toBe(204)
      expect((await assignments()).map((a) => a.principal_name)).toEqual(['security', 'bob.martin'])

      const unknown = await backend.transport(`/api/v1/permission-targets/${id}/assignments`, { method: 'POST', headers: json, body: JSON.stringify({ principal_type: 'user', principal_id: 'nope' }) })
      expect(unknown.status).toBe(404)
    })

    it('refuses to remove the last admin assignment', async () => {
      const backend = createDemoBackend()
      const id = await targetId(backend, 'admin-all')
      const admin = await principalId(backend, 'users', 'admin')
      const res = await backend.transport(`/api/v1/permission-targets/${id}/assignments?principal_type=user&principal_id=${admin}`, { method: 'DELETE' })
      expect(res.status).toBe(409)
    })

    it('drops the assignments of a deleted user or group, so a recreated name starts with none', async () => {
      const backend = createDemoBackend()
      const id = await targetId(backend, 'payments-write')
      const held = async () => ((await get(backend, `/api/v1/permission-targets/${id}/assignments`)).data as Assignment[]).map((a) => `${a.principal_type}:${a.principal_name}`)
      expect(await held()).toEqual(['group:payments', 'user:bob.martin'])

      await backend.transport(`/api/v1/groups/${await principalId(backend, 'groups', 'payments')}`, { method: 'DELETE' })
      expect(await held()).toEqual(['user:bob.martin'])
      await backend.transport('/api/v1/groups', { method: 'POST', headers: json, body: JSON.stringify({ name: 'payments' }) })
      await backend.transport(`/api/v1/users/${await principalId(backend, 'users', 'bob.martin')}`, { method: 'DELETE' })
      expect(await held()).toEqual([])
    })
  })
})
