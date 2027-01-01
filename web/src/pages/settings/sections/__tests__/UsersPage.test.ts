// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, beforeEach, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import UsersPage from '../UsersPage.vue'

type MockUser = { id: string; username: string; email: string; disabled: boolean; created_at: string; has_local_password?: boolean; must_change_password?: boolean }

const USERS: MockUser[] = [
  { id: 'u1', username: 'alice', email: 'alice@example.com', disabled: false, has_local_password: true, created_at: '2026-01-01T00:00:00Z' },
  { id: 'u2', username: 'bob', email: 'bob@example.com', disabled: true, has_local_password: true, created_at: '2026-01-02T00:00:00Z' },
]

interface Call {
  method: string
  url: string
  body?: unknown
}

function mockApi(opts: { permissionsStatus?: number; users?: MockUser[]; passwordState?: { alice: boolean }; resetWait?: Promise<void> } = {}): Call[] {
  const calls: Call[] = []
  const users = opts.users ?? USERS
  const state = opts.passwordState ?? { alice: users.find((user) => user.id === 'u1')?.must_change_password ?? false }
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    if (method === 'GET') {
      const url = String(input)
      if (opts.permissionsStatus && url.startsWith('/api/v1/permission-targets')) return new Response(JSON.stringify({ error: 'boom' }), { status: opts.permissionsStatus })
      if (url === '/api/v1/permission-targets') return new Response(JSON.stringify({ data: [{ id: 't1', name: 'ci-publish' }, { id: 't2', name: 'group-only' }] }), { status: 200 })
      if (url === '/api/v1/permission-targets/t1/assignments') {
        return new Response(JSON.stringify({ data: [{ principal_type: 'user', principal_id: 'u1', principal_name: 'alice' }] }), { status: 200 })
      }
      if (url.startsWith('/api/v1/permission-targets/')) {
        return new Response(JSON.stringify({ data: [{ principal_type: 'group', principal_id: 'u1', principal_name: 'a group with the id of alice' }] }), { status: 200 })
      }
      if (url.endsWith('/sso-login')) return new Response(JSON.stringify({ login: null }), { status: 200 })
      return new Response(JSON.stringify({ data: users.map((user) => user.id === 'u1' ? { ...user, must_change_password: state.alice } : user), total: users.length, page: 1, per_page: 200 }), { status: 200 })
    }
    const body = init?.body ? JSON.parse(String(init.body)) : undefined
    calls.push({ method, url: String(input), body })
    if (method === 'PATCH' && String(input) === '/api/v1/users/u1' && typeof body?.must_change_password === 'boolean') {
      if (body.must_change_password === true && opts.resetWait) await opts.resetWait
      state.alice = body.must_change_password
    }
    if (method === 'DELETE') return new Response(null, { status: 204 })
    return new Response(JSON.stringify(USERS[0]), { status: 200 })
  }) as never)
  return calls
}

const mountPage = async (path = '/settings/users') => {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { template: '<div />' } }] })
  await router.push(path)
  const wrapper = mount(UsersPage, { attachTo: document.body, global: { plugins: [router] } })
  return Object.assign(wrapper, { router })
}

describe('UsersPage', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    document.body.innerHTML = ''
  })

  it('shows a Disabled badge for disabled users and filters by status', async () => {
    mockApi()
    const wrapper = await mountPage()
    await flushPromises()

    expect(wrapper.findAll('tbody tr')).toHaveLength(2)
    expect(wrapper.findAll('tbody tr')[1]!.text()).toContain('Disabled')

    await wrapper.find('select').setValue('disabled')
    await flushPromises()
    expect(wrapper.router.currentRoute.value.query.status).toBe('disabled')
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.find('tbody tr').text()).toContain('bob')

    await wrapper.find('select').setValue('active')
    await flushPromises()
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.find('tbody tr').text()).toContain('alice')
    wrapper.unmount()
  })

  it('lists the permission targets assigned directly to each user', async () => {
    mockApi()
    const wrapper = await mountPage()
    await flushPromises()

    const [alice, bob] = wrapper.findAll('tbody tr')
    expect(alice!.text()).toContain('ci-publish')
    expect(alice!.text()).not.toContain('group-only')
    expect(bob!.text()).not.toContain('ci-publish')
    wrapper.unmount()
  })

  it('keeps the users and their actions when the permission overview cannot be read', async () => {
    mockApi({ permissionsStatus: 500 })
    const wrapper = await mountPage()
    await flushPromises()

    const [alice, bob] = wrapper.findAll('tbody tr')
    expect(wrapper.findAll('tbody tr')).toHaveLength(2)
    expect(alice!.text()).toContain('Unavailable')
    expect(bob!.text()).toContain('Unavailable')
    expect(alice!.find('button[aria-label="Edit: alice"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('Disable PATCHes disabled=true and never deletes', async () => {
    const calls = mockApi()
    const wrapper = await mountPage()
    await flushPromises()

    await wrapper.find('button[aria-label="Disable: alice"]').trigger('click')
    await flushPromises()

    expect(calls).toEqual([{ method: 'PATCH', url: '/api/v1/users/u1', body: { disabled: true } }])
    wrapper.unmount()
  })

  it('Enable PATCHes disabled=false on a disabled user', async () => {
    const calls = mockApi()
    const wrapper = await mountPage()
    await flushPromises()

    await wrapper.find('button[aria-label="Enable: bob"]').trigger('click')
    await flushPromises()

    expect(calls).toEqual([{ method: 'PATCH', url: '/api/v1/users/u2', body: { disabled: false } }])
    wrapper.unmount()
  })

  it('Delete asks for a destructive confirmation before calling DELETE, also for disabled users', async () => {
    const calls = mockApi()
    const wrapper = await mountPage()
    await flushPromises()

    await wrapper.find('button[aria-label="More actions: bob"]').trigger('click')
    await flushPromises()
    const del = document.body.querySelector<HTMLButtonElement>('[data-testid="row-actions-menu"] [data-testid="action-delete"]')!
    expect(del.disabled).toBe(false)
    del.click()
    await flushPromises()

    expect(calls).toHaveLength(0)
    const dialog = document.body.textContent ?? ''
    expect(dialog).toContain('API tokens, sessions, project memberships, group links and SSO link are removed')

    const confirm = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Delete')
    confirm!.click()
    await flushPromises()

    expect(calls).toEqual([{ method: 'DELETE', url: '/api/v1/users/u2', body: undefined }])
    wrapper.unmount()
  })

  it('restores the search from ?q= (palette links) and opens the create drawer from ?new=1', async () => {
    mockApi()
    const wrapper = await mountPage('/settings/users?q=bob&new=1')
    await flushPromises()
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    expect(wrapper.find('tbody tr').text()).toContain('bob')
    expect((wrapper.find('input[type="search"]').element as HTMLInputElement).value).toBe('bob')
    expect(document.body.querySelector('#user-form')).not.toBeNull()
    wrapper.unmount()
  })

  it('refreshes the password-change checkbox after a force reset and preserves it on a name edit', async () => {
    const passwordState = { alice: false }
    const calls = mockApi({ passwordState })
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.find('button[aria-label="More actions: alice"]').trigger('click')
    await flushPromises()
    document.querySelector<HTMLButtonElement>('[data-testid="row-actions-menu"] [data-testid="action-reset"]')!.click()
    await flushPromises()
    await wrapper.find('button[aria-label="Edit: alice"]').trigger('click')
    await flushPromises()
    expect(document.querySelector<HTMLInputElement>('#user-form input[type="checkbox"]')!.checked).toBe(true)
    const name = document.querySelector<HTMLInputElement>('#user-full-name')!
    name.value = 'Alice Updated'
    name.dispatchEvent(new Event('input', { bubbles: true }))
    document.querySelector<HTMLFormElement>('#user-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(calls).toEqual([
      { method: 'PATCH', url: '/api/v1/users/u1', body: { must_change_password: true } },
      { method: 'PATCH', url: '/api/v1/users/u1', body: { full_name: 'Alice Updated', email: 'alice@example.com' } },
    ])
    expect(passwordState.alice).toBe(true)
    wrapper.unmount()
  })

  for (const initial of [false, true]) {
    it(`omits an unchanged password-change flag even after server state changes (initial ${initial})`, async () => {
      const passwordState = { alice: initial }
      const calls = mockApi({ passwordState })
      const wrapper = await mountPage()
      await flushPromises()
      passwordState.alice = !initial
      await wrapper.find('button[aria-label="Edit: alice"]').trigger('click')
      await flushPromises()
      expect(document.querySelector<HTMLInputElement>('#user-form input[type="checkbox"]')!.checked).toBe(initial)
      document.querySelector<HTMLFormElement>('#user-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()
      expect(calls).toEqual([{ method: 'PATCH', url: '/api/v1/users/u1', body: { full_name: '', email: 'alice@example.com' } }])
      expect(passwordState.alice).toBe(!initial)
      wrapper.unmount()
    })

    it(`sends an explicitly toggled password-change flag (initial ${initial})`, async () => {
      const passwordState = { alice: initial }
      const calls = mockApi({ passwordState })
      const wrapper = await mountPage()
      await flushPromises()
      await wrapper.find('button[aria-label="Edit: alice"]').trigger('click')
      await flushPromises()
      document.querySelector<HTMLInputElement>('#user-form input[type="checkbox"]')!.click()
      document.querySelector<HTMLFormElement>('#user-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()
      expect(calls).toEqual([{ method: 'PATCH', url: '/api/v1/users/u1', body: { full_name: '', email: 'alice@example.com', must_change_password: !initial } }])
      expect(passwordState.alice).toBe(!initial)
      wrapper.unmount()
    })
  }

  it('does not allow editing a row while its force reset and refresh are pending', async () => {
    let release = () => {}
    const resetWait = new Promise<void>((resolve) => { release = resolve })
    const passwordState = { alice: false }
    const calls = mockApi({ passwordState, resetWait })
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.find('button[aria-label="More actions: alice"]').trigger('click')
    await flushPromises()
    document.querySelector<HTMLButtonElement>('[data-testid="row-actions-menu"] [data-testid="action-reset"]')!.click()
    await flushPromises()
    expect(wrapper.find('button[aria-label="Edit: alice"]').attributes('disabled')).toBeDefined()
    release()
    await flushPromises()
    expect(wrapper.find('button[aria-label="Edit: alice"]').attributes('disabled')).toBeUndefined()
    expect(calls).toHaveLength(1)
    expect(passwordState.alice).toBe(true)
    wrapper.unmount()
  })

  it.each([false, undefined])('omits password reset controls when local password presence is %s', async (hasPassword) => {
    const calls = mockApi({ users: [{ ...USERS[0]!, has_local_password: hasPassword, must_change_password: true }, USERS[1]!] })
    const wrapper = await mountPage()
    await flushPromises()

    const alice = wrapper.findAll('tbody tr')[0]!
    const more = alice.find('button[aria-label="More actions: alice"]')
    if (more.exists()) {
      await more.trigger('click')
      await flushPromises()
    }
    expect(document.body.querySelector('[data-testid="action-reset"]')).toBeNull()
    await alice.find('button[aria-label="Edit: alice"]').trigger('click')
    await flushPromises()
    const form = document.body.querySelector<HTMLFormElement>('#user-form')!
    expect(form.querySelector('input[type="checkbox"]')).toBeNull()
    const name = form.querySelector<HTMLInputElement>('#user-full-name')!
    name.value = 'Changed name'
    name.dispatchEvent(new Event('input', { bubbles: true }))
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ full_name: 'Changed name', email: 'alice@example.com' })
    wrapper.unmount()
  })

  it('retains password reset controls for users with a local password', async () => {
    const calls = mockApi()
    const wrapper = await mountPage()
    await flushPromises()
    await wrapper.find('button[aria-label="More actions: alice"]').trigger('click')
    await flushPromises()
    const reset = document.body.querySelector<HTMLButtonElement>('[data-testid="row-actions-menu"] [data-testid="action-reset"]')!
    expect(reset).not.toBeNull()
    reset.click()
    await flushPromises()
    expect(calls).toContainEqual({ method: 'PATCH', url: '/api/v1/users/u1', body: { must_change_password: true } })
    await wrapper.find('button[aria-label="Edit: alice"]').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('#user-form input[type="checkbox"]')).not.toBeNull()
    wrapper.unmount()
  })

  it('counts users from the whole list, not the filtered page', async () => {
    mockApi()
    const wrapper = await mountPage('/settings/users?status=disabled')
    await flushPromises()
    expect(wrapper.get('[data-testid="user-counts"]').text()).toBe('2 users, 1 active, 1 disabled')
    wrapper.unmount()
  })
})
