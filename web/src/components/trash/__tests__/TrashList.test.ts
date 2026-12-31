// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach, type Mock } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import TrashList from '../TrashList.vue'
import { useSessionStore } from '../../../stores/session'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const item = (id: string, kind = 'npm_version') => ({
  id,
  kind,
  repository_id: 'r1',
  repository: 'web',
  format: 'npm',
  name: `pkg-${id}`,
  version: '1.0.0',
  size_bytes: 2048,
  deleted_at: '2026-01-02T03:04:05Z',
  deleted_by: 'alice',
  deleted_by_name: 'alice',
  expires_at: '2999-01-01T00:00:00Z',
})

let spy: Mock<typeof fetch>
afterEach(() => spy?.mockRestore())

async function mountList(props: Record<string, unknown>, admin: boolean, respond: (url: string, init?: RequestInit) => Response, path = '/') {
  spy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => respond(String(input), init))
  const pinia = createPinia()
  setActivePinia(pinia)
  useSessionStore().user = { id: '1', username: 'u', is_admin: admin } as never
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: { render: () => null } }] })
  await router.push(path)
  const wrapper = mount(TrashList as never, { props, global: { plugins: [pinia, router] } } as never)
  await flushPromises()
  return wrapper
}

describe('TrashList', () => {
  it('lists the trash of one repository without a repository column and lets a delete-permission user restore', async () => {
    const w = await mountList({ repo: 'web', permissions: { delete: true } }, false, () => json({ items: [item('a')], total: 1, page: 1, limit: 25 }))
    expect(String(spy.mock.calls[0]![0])).toContain('/api/v1/repositories/web/trash?')
    const headers = w.findAll('thead th').map((th) => th.text())
    expect(headers).not.toContain('Repository')
    expect(w.text()).toContain('pkg-a')
    const buttons = w.findAll('tbody button').map((b) => b.attributes('aria-label'))
    expect(buttons).toContain('Restore: pkg-a')
    expect(buttons).not.toContain('Purge: pkg-a')
  })

  it('shows the repository column and purge action in the global admin view', async () => {
    const w = await mountList({}, true, () => json({ items: [item('a')], total: 1, page: 1, limit: 25 }))
    expect(String(spy.mock.calls[0]![0])).toContain('/api/v1/trash?')
    expect(w.findAll('thead th').map((th) => th.text())).toContain('Repository')
    expect(w.findAll('tbody button').map((b) => b.attributes('aria-label'))).toContain('Purge: pkg-a')
  })

  it('offers emptying only with the manage permission and shows an empty state', async () => {
    const empty = await mountList({ repo: 'web', permissions: { delete: true } }, false, () => json({ items: [], total: 0 }))
    expect(empty.text()).toContain('The trash is empty')
    const full = await mountList({ repo: 'web', permissions: { delete: true, manage: true } }, false, () => json({ items: [item('a')], total: 1 }))
    expect(full.text()).toContain('Empty trash')
    const noManage = await mountList({ repo: 'web', permissions: { delete: true } }, false, () => json({ items: [item('a')], total: 1 }))
    expect(noManage.text()).not.toContain('Empty trash')
  })

  it('empties the whole trash from the global admin view only', async () => {
    const respond = (url: string, init?: RequestInit): Response =>
      init?.method === 'DELETE' ? json({ purged: 2, remaining: 0 }) : json({ items: [item('a')], total: 1, page: 1, limit: 25 })
    const w = await mountList({}, true, respond)
    const button = w.findAll('button').find((b) => b.text().includes('Empty trash'))
    expect(button).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
    const confirm = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent?.includes('Empty trash') && b !== button!.element)
    expect(confirm).toBeDefined()
    confirm!.click()
    await flushPromises()
    const del = spy.mock.calls.find(([, init]) => init?.method === 'DELETE')
    expect(String(del![0])).toMatch(/\/api\/v1\/trash$/)

    const page2 = await mountList({}, true, respond, '/?page=2&kind=npm_version')
    spy.mockClear()
    await page2.findAll('button').find((b) => b.text().includes('Empty trash'))!.trigger('click')
    await flushPromises()
    Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent?.includes('Empty trash') && b.closest('table, form') === null && !page2.element.contains(b))!.click()
    await flushPromises()
    const reloaded = String(spy.mock.calls.filter(([, init]) => init?.method !== 'DELETE').at(-1)![0])
    expect(reloaded).toContain('page=1')
    expect(reloaded).toContain('kind=npm_version')

    const nonEmpty = await mountList({}, true, () => json({ items: [], total: 0 }))
    expect(nonEmpty.text()).not.toContain('Empty trash')
  })

  for (const scoped of [false, true]) {
    it(`labels and filters Swift and XBPS trash (repository scope: ${scoped})`, async () => {
      const rows = [
        { ...item('swift', 'swift_release'), format: 'swift' },
        { ...item('xbps', 'xbps_package'), format: 'xbps' },
        { ...item('future', 'future_kind'), format: 'npm' },
      ]
      const w = await mountList(scoped ? { repo: 'web' } : {}, true, (url) => {
        const kind = new URL(url, 'http://localhost').searchParams.get('kind')
        const items = kind ? rows.filter((r) => r.kind === kind) : rows
        return json({ items, total: items.length, page: 1, limit: 25 })
      })
      expect(w.find('tbody').text()).toContain('Swift release')
      expect(w.find('tbody').text()).toContain('XBPS package')
      expect(w.find('tbody').text()).toContain('future_kind')
      const select = w.find('select[aria-label="Type"]')
      expect(select.find('option[value="swift_release"]').text()).toBe('Swift release')
      expect(select.find('option[value="xbps_package"]').text()).toBe('XBPS package')
      expect(select.find('option[value="repository"]').exists()).toBe(!scoped)
      const values = select.findAll<HTMLOptionElement>('option').map((o) => o.element.value)
      expect(values).toHaveLength(scoped ? 29 : 30)
      expect(new Set(values).size).toBe(values.length)
      for (const kind of ['swift_release', 'xbps_package']) {
        await select.setValue(kind)
        await flushPromises()
        expect(String(spy.mock.calls.at(-1)![0])).toContain('kind=' + kind)
        expect(w.findAll('tbody tr')).toHaveLength(1)
        expect(w.find('tbody').text()).toContain(kind === 'swift_release' ? 'Swift release' : 'XBPS package')
      }
      w.unmount()
    })
  }

  it('says so when the caller may not view the trash', async () => {
    const w = await mountList({ repo: 'web' }, false, () => json({ error: 'forbidden' }, 403))
    expect(w.find('[role=alert]').text()).toContain('permission')
  })
})
