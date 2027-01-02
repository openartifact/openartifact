// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, it, expect, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import AppButton from '../../AppButton.vue'
import BundleItemsDrawer from '../BundleItemsDrawer.vue'
import type { Repository } from '../../../api/repositories'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const APP = 'a'.repeat(64)
const WORKER = 'b'.repeat(64)
/** A docker hit of GET /api/v1/search: one per tag, named after it, without a path. */
const tag = (name: string, sha256: string) => ({ repository: 'images', format: 'docker', name, version: '', path: '', sha256, size: 856 })

let fetchSpy: Mock<typeof fetch>
let wrapper: VueWrapper

beforeEach(async () => {
  setActivePinia(createPinia())
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === 'POST') return json({ items: [] }, 201)
    if (String(input).startsWith('/api/v1/search')) return json({ packages: [tag('1.4.0', APP), tag('latest', APP), tag('1.4.0', WORKER)] })
    return json({})
  }) as never)
  wrapper = mount(BundleItemsDrawer, {
    props: { open: true, name: 'shop', version: '1.4.0', repos: [{ id: 'r1', name: 'images' } as Repository], existing: [] },
    attachTo: document.body,
  })
  await flushPromises()
  const search = document.querySelector<HTMLInputElement>('#bundle-item-search')!
  search.value = '1.4.0'
  search.dispatchEvent(new Event('input'))
  search.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }))
  await flushPromises()
})

afterEach(() => {
  wrapper.unmount()
  fetchSpy.mockRestore()
  document.body.innerHTML = ''
})

const rows = () => [...document.querySelectorAll('[data-testid=item-candidates] li')]
const box = (row: Element) => row.querySelector<HTMLInputElement>('input[type=checkbox]')!

describe('BundleItemsDrawer', () => {
  it('offers each docker image once, told apart by its digest', () => {
    expect(rows()).toHaveLength(2)
    expect(rows().map((r) => box(r).disabled)).toEqual([false, false])
    expect(rows()[0]!.textContent).toContain(`sha256:${APP}`)
    expect(rows()[1]!.textContent).toContain(`sha256:${WORKER}`)
  })

  it('adds a docker image by its manifest digest', async () => {
    box(rows()[1]!).click()
    await flushPromises()
    wrapper.findAllComponents(AppButton).find((b) => b.props('variant') === 'primary')!.vm.$el.click()
    await flushPromises()
    const post = fetchSpy.mock.calls.find(([, init]) => init?.method === 'POST')!
    expect(String(post[0])).toBe('/api/v1/bundles/shop/1.4.0/items')
    expect(JSON.parse(String(post[1]!.body))).toEqual({
      items: [{ source_repo_id: 'r1', sha256: WORKER, artifact_path: `sha256:${WORKER}`, format: 'docker', size_bytes: 856 }],
    })
  })

  describe('a search that is dropped while it runs', () => {
    const input = () => document.querySelector<HTMLInputElement>('#bundle-item-search')!
    async function search(text: string): Promise<void> {
      input().value = text
      input().dispatchEvent(new Event('input'))
      input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }))
      await flushPromises()
    }

    beforeEach(async () => {
      fetchSpy.mockImplementation(((_url: RequestInfo | URL, init?: RequestInit) =>
        new Promise((_resolve, reject) => {
          init!.signal!.addEventListener('abort', () => reject(init!.signal!.reason))
        })) as never)
      await search('app')
    })

    it('shows no error after the field is emptied', async () => {
      await search('')
      expect(document.body.textContent).not.toContain('abort')
      expect(rows()).toHaveLength(0)
    })

    it('shows no error after the drawer is closed and opened again', async () => {
      await wrapper.setProps({ open: false })
      await wrapper.setProps({ open: true })
      await flushPromises()
      expect(input().value).toBe('')
      expect(document.body.textContent).not.toContain('abort')
    })
  })
})
