// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach, type Mock } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import RepoAIAnalysisTab from '../RepoAIAnalysisTab.vue'
import Pagination from '../../Pagination.vue'

const json = (body: unknown): Response =>
  new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })

function analysis(id: string, status: string) {
  return {
    id,
    artifact_id: `art-${id}`,
    artifact_name: `pkg-${id}`,
    artifact_version: '1.0.0',
    status,
    license_status: 'UNKNOWN',
    tags: [],
    updated_at: new Date().toISOString(),
  }
}

const mountTab = () => {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { template: '<div />' } }] })
  return mount(RepoAIAnalysisTab, { props: { repo: 'libs' }, global: { plugins: [router] } })
}

let spy: Mock<typeof fetch> | undefined

afterEach(() => {
  spy?.mockRestore()
  spy = undefined
})

describe('RepoAIAnalysisTab', () => {
  it('starts a status filter on the first page', async () => {
    const urls: string[] = []
    spy = spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
      urls.push(String(input))
      return json({ analyses: [analysis('a', 'completed')], total: 45 })
    }) as never)
    const wrapper = mountTab()
    await flushPromises()

    wrapper.findComponent(Pagination).vm.$emit('change', 2)
    await flushPromises()
    expect(new URL(urls.at(-1)!, 'http://x').searchParams.get('offset')).toBe('20')

    await wrapper.find('[data-status="failed"]').trigger('click')
    await flushPromises()
    const last = new URL(urls.at(-1)!, 'http://x').searchParams
    expect(last.get('status')).toBe('failed')
    expect(last.get('offset')).toBe('0')
    expect(wrapper.find('[data-status="failed"]').attributes('aria-pressed')).toBe('true')
    wrapper.unmount()
  })

  it('shows the answer of the latest filter when an earlier request answers last', async () => {
    const pending: Array<{ status: string | null; resolve: (r: Response) => void }> = []
    spy = spyOn(globalThis, 'fetch').mockImplementation(((input: RequestInfo | URL) => {
      const { promise, resolve } = Promise.withResolvers<Response>()
      pending.push({ status: new URL(String(input), 'http://x').searchParams.get('status'), resolve })
      return promise
    }) as never)
    const wrapper = mountTab()
    await flushPromises()

    await wrapper.find('[data-status="failed"]').trigger('click')
    await flushPromises()
    expect(pending.map((p) => p.status)).toEqual([null, 'failed'])

    pending[1]!.resolve(json({ analyses: [analysis('f', 'failed')], total: 1 }))
    await flushPromises()
    pending[0]!.resolve(json({ analyses: [analysis('a', 'completed'), analysis('b', 'completed')], total: 2 }))
    await flushPromises()

    const rows = wrapper.findAll('[data-testid="ai-row"]')
    expect(rows).toHaveLength(1)
    expect(rows[0]!.text()).toContain('pkg-f')
    wrapper.unmount()
  })

  /** Serves one record per page; offsets in `gone` answer no rows. */
  function servePages(gone: string[]): URL[] {
    const urls: URL[] = []
    spy = spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://x')
      urls.push(url)
      const empty = gone.includes(url.searchParams.get('offset')!)
      return json({ analyses: empty ? [] : [analysis('a', 'completed')], total: 21 })
    }) as never)
    return urls
  }
  const offsets = (urls: URL[]) => urls.map((u) => u.searchParams.get('offset'))

  it('goes back to the first page when a later page is empty', async () => {
    const urls = servePages(['20'])
    const wrapper = mountTab()
    await flushPromises()
    wrapper.findComponent(Pagination).vm.$emit('change', 2)
    await flushPromises()

    expect(offsets(urls)).toEqual(['0', '20', '0'])
    expect(wrapper.findAll('[data-testid="ai-row"]')).toHaveLength(1)
    expect(wrapper.findComponent(Pagination).props('page')).toBe(1)
    wrapper.unmount()
  })

  it('stops at an empty first page', async () => {
    const gone = ['20']
    const urls = servePages(gone)
    const wrapper = mountTab()
    await flushPromises()
    gone.push('0')
    wrapper.findComponent(Pagination).vm.$emit('change', 2)
    await flushPromises()

    expect(offsets(urls)).toEqual(['0', '20', '0'])
    expect(wrapper.find('[data-testid="ai-empty"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('opens another repository on its first page', async () => {
    const urls = servePages([])
    const wrapper = mountTab()
    await flushPromises()
    wrapper.findComponent(Pagination).vm.$emit('change', 2)
    await flushPromises()
    await wrapper.setProps({ repo: 'other' })
    await flushPromises()

    expect(offsets(urls)).toEqual(['0', '20', '0'])
    expect(urls.at(-1)!.pathname).toContain('/other/')
    wrapper.unmount()
  })

  it('ignores an empty later page of the repository shown before', async () => {
    const pending: Array<{ url: URL; resolve: (r: Response) => void }> = []
    spy = spyOn(globalThis, 'fetch').mockImplementation(((input: RequestInfo | URL) => {
      const { promise, resolve } = Promise.withResolvers<Response>()
      pending.push({ url: new URL(String(input), 'http://x'), resolve })
      return promise
    }) as never)
    const wrapper = mountTab()
    pending[0]!.resolve(json({ analyses: [analysis('a', 'completed')], total: 21 }))
    await flushPromises()
    wrapper.findComponent(Pagination).vm.$emit('change', 2)
    await flushPromises()
    await wrapper.setProps({ repo: 'other' })
    await flushPromises()
    pending[2]!.resolve(json({ analyses: [analysis('o', 'completed')], total: 21 }))
    await flushPromises()
    pending[1]!.resolve(json({ analyses: [], total: 2 }))
    await flushPromises()

    expect(pending).toHaveLength(3)
    expect(wrapper.find('[data-testid="ai-row"]').text()).toContain('pkg-o')
    wrapper.unmount()
  })
})
