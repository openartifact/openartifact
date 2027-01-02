// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import type { ProxyImage } from '../../../api/proxyCache'
import RepoDetailPage from '../../../pages/RepoDetailPage.vue'

const json = (body: unknown): Response => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
const DIGEST = `sha256:${'a'.repeat(64)}`

const image = (over: Partial<ProxyImage>): ProxyImage => ({
  name: 'library/alpine', digest: DIGEST, tags: [], tag_count: 0, size_bytes: 2048, last_pulled_at: '2026-02-01T00:00:00Z',
  security: { critical: 0, high: 0, medium: 0, low: 0 }, flagged: false, ...over,
})

describe('images of a docker proxy', () => {
  let fetchSpy: Mock<typeof fetch>
  let wrapper: VueWrapper

  async function open(format: string, repoType: string, images: ProxyImage[], query = '') {
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async (input: unknown) => {
      const url = String(input)
      if (url.includes('/proxy-images')) return json({ images, total: images.length, page: 1, limit: 20 })
      if (url.includes('/packages')) return json({ packages: [], total: 0 })
      return json({ id: 'r', name: 'hub', format, repo_type: repoType, upstream_url: 'https://registry-1.docker.io', permissions: {} })
    }) as unknown as typeof fetch)
    setActivePinia(createPinia())
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/repos/:repo', component: RepoDetailPage }, { path: '/:rest(.*)*', component: { render: () => null } }],
    })
    await router.push(`/repos/hub${query}`)
    wrapper = mount(RepoDetailPage, { global: { plugins: [router] } })
    for (let i = 0; i < 100 && !wrapper.find('tbody tr, [data-testid="state-command"]').exists(); i++) {
      await flushPromises()
      await new Promise((r) => setTimeout(r, 2))
    }
    return wrapper
  }

  afterEach(() => {
    wrapper.unmount()
    fetchSpy.mockRestore()
  })

  const tabs = () => wrapper.findAll('[role=tab]').map((tab) => tab.text())

  it('opens on the images, each linked to the tag pulled last', async () => {
    const tags = ['3.20', '3.19', '3.18', '3.17', '3.16', '3.15'].map((name) => ({ name, digest: DIGEST, last_pulled_at: '2026-02-01T00:00:00Z' }))
    const w = await open('docker', 'proxy', [image({ tags, tag_count: 8, security: { critical: 2, high: 0, medium: 0, low: 0 } })])
    expect(tabs().slice(0, 2)).toEqual(['Images', 'Cached items'])
    const row = w.find('tbody tr')
    expect(row.find('a').text()).toBe('hub/library/alpine')
    expect(row.find('a').attributes('href')).toContain('/repos/hub/packages/library/alpine/manifests/3.20')
    expect(row.findAll('[data-testid="image-tag"]').map((tag) => tag.text())).toEqual(['3.20', '3.19', '3.18', '3.17', '3.16'])
    const more = row.find('[data-testid="image-more-tags"]')
    expect(more.text()).toBe('+3 more')
    expect(decodeURIComponent(more.attributes('href') ?? '')).toContain('tab=packages&q=library/alpine/manifests/')
    expect(row.text()).toContain('2')
  })

  it('links an image cached by digest only to that digest', async () => {
    const w = await open('docker', 'proxy', [image({})])
    expect(decodeURIComponent(w.find('tbody tr a').attributes('href') ?? '')).toContain(`library/alpine/manifests/${DIGEST}`)
    expect(w.find('tbody tr').text()).toContain('sha256:aaaaaaaaaaaa…')
  })

  it('asks the server for the search and order in the URL', async () => {
    await open('docker', 'proxy', [image({})], '?q=alp&sort=last_pulled&dir=desc')
    expect(fetchSpy.mock.calls.map((c) => String(c[0])).find((u) => u.includes('/proxy-images'))).toContain('q=alp&sort=last_pulled&order=desc&page=1&limit=20')
  })

  it('teaches the client command while nothing is cached', async () => {
    const w = await open('docker', 'proxy', [])
    expect(w.text()).toContain('Nothing cached yet')
    expect(w.text()).toContain('https://registry-1.docker.io')
  })

  it.each([['docker', 'hosted'], ['npm', 'proxy']])('has no images tab for %s %s', async (format, repoType) => {
    await open(format, repoType, [])
    expect(tabs()).not.toContain('Images')
  })
})
