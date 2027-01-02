// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import PermissionsPage from '../PermissionsPage.vue'
import { useToastStore } from '../../../../stores/toast'

interface Target {
  id: string
  name: string
  repository_filter: string
  path_pattern: string
  actions: string[]
}
interface Assignment {
  principal_type: 'user' | 'group'
  principal_id: string
  principal_name: string
}
interface Call {
  method: string
  url: string
  body?: unknown
}
interface Server {
  calls: Call[]
  targets: Target[]
  assignments: Record<string, Assignment[]>
  /** Fails the next mutating request whose URL matches. */
  failNext?: { match: RegExp; status: number; error: string }
}

const USERS = [
  { id: 'u1', username: 'alice' },
  { id: 'u2', username: 'bob' },
]
const GROUPS = [
  { id: 'g1', name: 'devs' },
  { id: 'g2', name: 'ops' },
]

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

function startServer(): Server {
  const server: Server = {
    calls: [],
    targets: [
      { id: 't1', name: 'ci-publish', repository_filter: '^releases-.*$', path_pattern: '.*', actions: ['read', 'write'] },
      { id: 't2', name: 'admin-all', repository_filter: '.*', path_pattern: '.*', actions: ['read', 'write', 'delete', 'manage'] },
    ],
    assignments: {
      t1: [
        { principal_type: 'group', principal_id: 'g1', principal_name: 'devs' },
        { principal_type: 'user', principal_id: 'u1', principal_name: 'alice' },
      ],
      t2: [],
    },
  }
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    const body = init?.body ? JSON.parse(String(init.body)) : undefined
    if (method !== 'GET') {
      server.calls.push({ method, url, body })
      const fail = server.failNext
      if (fail && fail.match.test(url)) {
        server.failNext = undefined
        return json({ error: fail.error }, fail.status)
      }
    }
    if (url === '/api/v1/permission-targets') {
      if (method === 'POST') {
        const created = { id: `t${server.targets.length + 1}`, ...body } as Target
        server.targets.push(created)
        server.assignments[created.id] = []
        return json(created, 201)
      }
      return json({ data: server.targets })
    }
    const assign = /^\/api\/v1\/permission-targets\/([^/]+)\/assignments(?:\?(.*))?$/.exec(url)
    if (assign) {
      const id = assign[1]!
      const list = (server.assignments[id] ??= [])
      if (method === 'POST') {
        const b = body as { principal_type: 'user' | 'group'; principal_id: string }
        const pool: { id: string; username?: string; name?: string }[] = b.principal_type === 'user' ? USERS : GROUPS
        const found = pool.find((p) => p.id === b.principal_id)
        list.push({ ...b, principal_name: found?.username ?? found?.name ?? '' })
        return new Response(null, { status: 204 })
      }
      if (method === 'DELETE') {
        const q = new URLSearchParams(assign[2])
        server.assignments[id] = list.filter((a) => !(a.principal_type === q.get('principal_type') && a.principal_id === q.get('principal_id')))
        return new Response(null, { status: 204 })
      }
      return json({ data: list })
    }
    const one = /^\/api\/v1\/permission-targets\/([^/]+)$/.exec(url)
    if (one) {
      const target = server.targets.find((p) => p.id === one[1])
      if (!target) return json({ error: 'not found' }, 404)
      if (method === 'PATCH') {
        Object.assign(target, body)
        return json(target)
      }
      if (method === 'DELETE') {
        server.targets = server.targets.filter((p) => p !== target)
        return new Response(null, { status: 204 })
      }
    }
    if (url.startsWith('/api/v1/users')) return json({ data: USERS, total: USERS.length })
    if (url === '/api/v1/groups') return json({ data: GROUPS })
    return json({ error: `unexpected ${method} ${url}` }, 500)
  }) as never)
  return server
}

async function mountPage(path = '/settings/permissions') {
  const pinia = createPinia()
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { template: '<div />' } }] })
  await router.push(path)
  const wrapper = mount(PermissionsPage, { attachTo: document.body, global: { plugins: [pinia, router] } })
  await flushPromises()
  return Object.assign(wrapper, { toasts: useToastStore(pinia) })
}

const byId = (id: string) => document.getElementById(id) as HTMLInputElement
const buttonByLabel = (label: string) => document.querySelector(`button[aria-label="${label}"]`) as HTMLButtonElement | null
const row = (w: { findAll: (s: string) => { text: () => string }[] }, name: string) => w.findAll('tbody tr').find((r) => r.text().includes(name))!

async function typeInto(el: HTMLInputElement, value: string) {
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

// The drawer leaves through a transition: poll instead of sleeping.
async function waitFor(cond: () => boolean, timeoutMs = 3000) {
  const deadline = Date.now() + timeoutMs
  while (!cond() && Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 10))
    await flushPromises()
  }
  expect(cond()).toBe(true)
}

async function submitForm() {
  ;(document.getElementById('permission-form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true }))
  await flushPromises()
}

async function pickAndAdd(value: string) {
  const select = document.querySelector('select[aria-label="Assign to a user or group"]') as HTMLSelectElement
  select.value = value
  select.dispatchEvent(new Event('change'))
  await flushPromises()
  ;(select.closest('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true }))
  await flushPromises()
}

describe('PermissionsPage list', () => {
  it('shows who each target is assigned to', async () => {
    startServer()
    const wrapper = await mountPage()

    const ci = row(wrapper, 'ci-publish').text()
    expect(ci).toContain('devs')
    expect(ci).toContain('alice')
    expect(row(wrapper, 'admin-all').text()).not.toContain('devs')
    wrapper.unmount()
  })
})

describe('PermissionsPage refresh', () => {
  const revoke = async (name: string) => {
    buttonByLabel(`Revoke: ${name}`)!.click()
    await flushPromises()
    ;[...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Revoke')!.click()
    await flushPromises()
  }

  it('ignores the assignments of a refresh that was superseded while it ran', async () => {
    const server = startServer()
    server.targets.push({ id: 't3', name: 'scratch', repository_filter: '.*', path_pattern: '.*', actions: ['read'] })
    server.assignments.t3 = []
    const wrapper = await mountPage()

    // The first refresh reads ci-publish's assignments now (devs and alice) but delivers them only when released.
    const inner = globalThis.fetch
    let release = () => {}
    let armed = true
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const res = await inner(input, init)
      if (armed && String(input) === '/api/v1/permission-targets/t1/assignments') {
        armed = false
        await new Promise<void>((resolve) => (release = resolve))
      }
      return res
    }) as never
    try {
      await revoke('scratch')
      // Before it lands, a second refresh (an edit) sees ci-release held by alice alone and wins.
      server.assignments.t1 = [{ principal_type: 'user', principal_id: 'u1', principal_name: 'alice' }]
      buttonByLabel('Edit: ci-publish')!.click()
      await flushPromises()
      await typeInto(byId('perm-name'), 'ci-release')
      await submitForm()
      expect(row(wrapper, 'ci-release').text()).toContain('alice')
      expect(row(wrapper, 'ci-release').text()).not.toContain('devs')

      release()
      await flushPromises()
      expect(wrapper.findAll('tbody tr')).toHaveLength(2)
      expect(row(wrapper, 'ci-release').text()).toContain('alice')
      expect(row(wrapper, 'ci-release').text()).not.toContain('devs')
    } finally {
      globalThis.fetch = inner
      wrapper.unmount()
    }
  })

  it('keeps the table and its actions when the assignments of a target cannot be read', async () => {
    startServer()
    const inner = globalThis.fetch
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) =>
      String(input) === '/api/v1/permission-targets/t1/assignments' ? json({ error: 'permission target not found' }, 404) : inner(input, init)) as never
    try {
      const wrapper = await mountPage()

      expect(wrapper.findAll('tbody tr')).toHaveLength(2)
      expect(row(wrapper, 'ci-publish').text()).toContain('Unavailable')
      expect(row(wrapper, 'admin-all').text()).not.toContain('Unavailable')
      expect(buttonByLabel('Revoke: ci-publish')).not.toBeNull()
      wrapper.unmount()
    } finally {
      globalThis.fetch = inner
    }
  })
})

describe('PermissionsPage edit', () => {
  it('opens the form filled with the target and PATCHes only what changed', async () => {
    const server = startServer()
    const wrapper = await mountPage()

    buttonByLabel('Edit: ci-publish')!.click()
    await flushPromises()
    expect(byId('perm-name').value).toBe('ci-publish')
    expect(byId('perm-repos').value).toBe('^releases-.*$')
    expect(byId('perm-paths').value).toBe('.*')
    expect(document.getElementById('permission-form')!.textContent).not.toContain('Assign to')

    await typeInto(byId('perm-paths'), '^app/.*$')
    const del = [...document.querySelectorAll('#permission-form input[type=checkbox]')].find((c) => (c as HTMLInputElement).value === 'delete') as HTMLInputElement
    del.click()
    await flushPromises()
    await submitForm()

    expect(server.calls).toEqual([
      { method: 'PATCH', url: '/api/v1/permission-targets/t1', body: { path_pattern: '^app/.*$', actions: ['read', 'write', 'delete'] } },
    ])
    await waitFor(() => document.getElementById('permission-form') === null)
    expect(row(wrapper, 'ci-publish').text()).toContain('delete')
    expect(wrapper.toasts.visible.some((x) => x.level === 'success')).toBe(true)
    wrapper.unmount()
  })

  it('renames a target and sends nothing when the form is unchanged', async () => {
    const server = startServer()
    const wrapper = await mountPage()

    buttonByLabel('Edit: ci-publish')!.click()
    await flushPromises()
    await submitForm()
    expect(server.calls).toEqual([])

    buttonByLabel('Edit: ci-publish')!.click()
    await flushPromises()
    await typeInto(byId('perm-name'), '  ci-release ')
    await submitForm()
    expect(server.calls).toEqual([{ method: 'PATCH', url: '/api/v1/permission-targets/t1', body: { name: 'ci-release' } }])
    expect(row(wrapper, 'ci-release')).toBeDefined()
    wrapper.unmount()
  })

  it('keeps the form open and shows the server error when the update is refused', async () => {
    const server = startServer()
    const wrapper = await mountPage()
    server.failNext = { match: /permission-targets\/t1$/, status: 400, error: 'invalid path_pattern regex' }

    buttonByLabel('Edit: ci-publish')!.click()
    await flushPromises()
    await typeInto(byId('perm-paths'), '(')
    await submitForm()

    expect(document.getElementById('permission-form')).not.toBeNull()
    expect(wrapper.toasts.visible.find((x) => x.level === 'error')?.title).toBe('invalid path_pattern regex')
    expect(row(wrapper, 'ci-publish').text()).not.toContain('(')
    wrapper.unmount()
  })

  it('offers no edit for the built-in targets', async () => {
    startServer()
    const wrapper = await mountPage()

    expect(buttonByLabel('Edit: ci-publish')).not.toBeNull()
    expect(buttonByLabel('Edit: admin-all')).toBeNull()
    wrapper.unmount()
  })
})

describe('PermissionsPage create', () => {
  it('creates the target and assigns it to the chosen group', async () => {
    const server = startServer()
    const wrapper = await mountPage('/settings/permissions?new=1')

    await typeInto(byId('perm-name'), 'new-target')
    ;(document.querySelector('input[type=radio][value=group]') as HTMLInputElement).click()
    await flushPromises()
    const select = document.querySelector('select[aria-label="Principal"]') as HTMLSelectElement
    select.value = 'g2'
    select.dispatchEvent(new Event('change'))
    await submitForm()

    expect(server.calls).toEqual([
      { method: 'POST', url: '/api/v1/permission-targets', body: { name: 'new-target', repository_filter: '.*', path_pattern: '.*', actions: ['read'] } },
      { method: 'POST', url: '/api/v1/permission-targets/t3/assignments', body: { principal_type: 'group', principal_id: 'g2' } },
    ])
    expect(row(wrapper, 'new-target').text()).toContain('ops')
    wrapper.unmount()
  })

  it('a retry after a failed assignment saves what changed in the form before it assigns', async () => {
    const server = startServer()
    const wrapper = await mountPage('/settings/permissions?new=1')
    const principal = () => document.querySelector('select[aria-label="Principal"]') as HTMLSelectElement
    const pick = async (id: string) => {
      principal().value = id
      principal().dispatchEvent(new Event('change'))
      await flushPromises()
    }

    await typeInto(byId('perm-name'), 'rel')
    await pick('u1')
    server.failNext = { match: /assignments$/, status: 500, error: 'database error' }
    await submitForm()
    expect(document.getElementById('permission-form')).not.toBeNull()

    server.calls.length = 0
    await typeInto(byId('perm-repos'), '^team-a$')
    ;(document.querySelector('input[type=radio][value=group]') as HTMLInputElement).click()
    await flushPromises()
    // The user picked before is not carried over to the groups.
    expect(principal().value).toBe('')
    await pick('g1')
    await submitForm()

    expect(server.calls).toEqual([
      { method: 'PATCH', url: '/api/v1/permission-targets/t3', body: { repository_filter: '^team-a$' } },
      { method: 'POST', url: '/api/v1/permission-targets/t3/assignments', body: { principal_type: 'group', principal_id: 'g1' } },
    ])
    expect(row(wrapper, 'rel').text()).toContain('devs')
    wrapper.unmount()
  })

  it('assigns nobody when the type changed and no principal was picked again', async () => {
    const server = startServer()
    const wrapper = await mountPage('/settings/permissions?new=1')

    await typeInto(byId('perm-name'), 'rel')
    const select = document.querySelector('select[aria-label="Principal"]') as HTMLSelectElement
    select.value = 'u1'
    select.dispatchEvent(new Event('change'))
    ;(document.querySelector('input[type=radio][value=group]') as HTMLInputElement).click()
    await flushPromises()
    await submitForm()

    expect(server.calls.map((c) => c.url)).toEqual(['/api/v1/permission-targets'])
    wrapper.unmount()
  })
})

describe('PermissionsPage assignments', () => {
  it('lists the current assignments and offers only principals not yet assigned', async () => {
    startServer()
    const wrapper = await mountPage()

    buttonByLabel('Manage assignments: ci-publish')!.click()
    await flushPromises()

    expect(document.querySelector('[data-testid="access-row-group:g1"]')!.textContent).toContain('devs')
    expect(document.querySelector('[data-testid="access-row-user:u1"]')!.textContent).toContain('alice')
    const options = [...document.querySelectorAll('select[aria-label="Assign to a user or group"] option')].map((o) => (o as HTMLOptionElement).value)
    expect(options).toEqual(['', 'user:u2', 'group:g2'])
    wrapper.unmount()
  })

  it('assigns a user and a group with their own principal type and refreshes the column', async () => {
    const server = startServer()
    const wrapper = await mountPage()

    buttonByLabel('Manage assignments: admin-all')!.click()
    await flushPromises()
    expect(document.querySelector('[data-testid="access-empty"]')).not.toBeNull()
    await pickAndAdd('user:u2')
    await pickAndAdd('group:g2')

    expect(server.calls).toEqual([
      { method: 'POST', url: '/api/v1/permission-targets/t2/assignments', body: { principal_type: 'user', principal_id: 'u2' } },
      { method: 'POST', url: '/api/v1/permission-targets/t2/assignments', body: { principal_type: 'group', principal_id: 'g2' } },
    ])
    expect(document.querySelector('[data-testid="access-row-user:u2"]')!.textContent).toContain('bob')
    expect(document.querySelector('[data-testid="access-row-group:g2"]')!.textContent).toContain('ops')
    expect(row(wrapper, 'admin-all').text()).toContain('bob')
    wrapper.unmount()
  })

  it('unassigns one principal and leaves the others', async () => {
    const server = startServer()
    const wrapper = await mountPage()

    buttonByLabel('Manage assignments: ci-publish')!.click()
    await flushPromises()
    buttonByLabel('Unassign: alice')!.click()
    await flushPromises()

    expect(server.calls).toEqual([
      { method: 'DELETE', url: '/api/v1/permission-targets/t1/assignments?principal_type=user&principal_id=u1', body: undefined },
    ])
    expect(document.querySelector('[data-testid="access-row-user:u1"]')).toBeNull()
    expect(document.querySelector('[data-testid="access-row-group:g1"]')).not.toBeNull()
    expect(row(wrapper, 'ci-publish').text()).not.toContain('alice')
    wrapper.unmount()
  })

  it('shows the server error and keeps the assignment when removal is refused', async () => {
    const server = startServer()
    const wrapper = await mountPage()
    server.failNext = { match: /assignments\?/, status: 409, error: 'cannot remove the last enabled admin' }

    buttonByLabel('Manage assignments: ci-publish')!.click()
    await flushPromises()
    buttonByLabel('Unassign: alice')!.click()
    await flushPromises()

    expect(wrapper.toasts.visible.find((x) => x.level === 'error')?.title).toBe('cannot remove the last enabled admin')
    expect(document.querySelector('[data-testid="access-row-user:u1"]')).not.toBeNull()
    wrapper.unmount()
  })
})
