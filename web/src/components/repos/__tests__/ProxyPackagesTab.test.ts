// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, spyOn } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import ProxyPackagesTab from '../ProxyPackagesTab.vue'
import type { Repository } from '../../../api/repositories'

const none = { critical: 0, high: 0, medium: 0, low: 0 }
const row = (name: string, more: Record<string, unknown> = {}) => ({
  name, version: '1.0-1', arch: 'amd64', distro: 'debian-12', path: `pool/${name}_1.0-1_amd64.deb`, file_count: 1, size_bytes: 2048,
  cached_at: '2027-01-01T00:00:00Z', security: none, secrets: 0, quarantined: false, flagged: false, ...more,
})

describe('ProxyPackagesTab', () => {
  let w: VueWrapper
  let urls: string[]

  async function open(body: Record<string, unknown>): Promise<void> {
    urls = []
    spyOn(globalThis, 'fetch').mockImplementation((async (input: unknown) => {
      urls.push(String(input))
      const answer = { supported: true, truncated: false, total: 0, page: 1, limit: 20, archs: [], distros: [], packages: [], ...body }
      return new Response(JSON.stringify(answer), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }) as unknown as typeof fetch)
    const pinia = createPinia()
    setActivePinia(pinia)
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { render: () => null } }] })
    await router.push('/')
    w = mount(ProxyPackagesTab, { props: { repo: { id: 'r', name: 'mirror', format: 'deb', repo_type: 'proxy' } as Repository }, global: { plugins: [pinia, router] } })
    await flushPromises()
  }

  afterEach(() => w.unmount())

  it('shows the release, the size and whether each package is clean', async () => {
    await open({
      total: 4, archs: ['amd64'], distros: ['debian-12'],
      packages: [
        row('clean', { scanned_at: '2027-01-02T00:00:00Z' }), row('new'),
        row('bad', { security: { ...none, high: 2 } }), row('held', { quarantined: true, scanned_at: '2027-01-02T00:00:00Z' }),
      ],
    })
    const rows = w.findAll('tbody tr').map((r) => r.text())
    expect(rows[0]).toContain('Debian 12')
    expect(rows[0]).toContain('amd64')
    expect(rows[0]).toContain('2.0 KB')
    expect(rows.map((r) => /Clean|Not scanned|high|Quarantined/.exec(r)?.[0])).toEqual(['Clean', 'Not scanned', 'high', 'Quarantined'])
  })

  it('asks the server for the chosen architecture', async () => {
    await open({ total: 1, archs: ['amd64', 'arm64'], distros: ['debian-12'], packages: [row('a')] })
    await w.get('select[aria-label="Architecture"]').setValue('arm64')
    await flushPromises()
    expect(urls.at(-1)).toContain('/repositories/mirror/proxy-packages?')
    expect(urls.at(-1)).toContain('arch=arm64')
  })

  it('leaves out the columns a format has no values for', async () => {
    await open({ total: 1, packages: [row('a', { arch: '', distro: '' })] })
    expect(w.findAll('th').map((h) => h.text())).not.toContain('Architecture')
    expect(w.find('select').exists()).toBe(false)
  })

  it('says when the files of the format name no packages', async () => {
    await open({ supported: false })
    expect(w.text()).toContain('Cached files of this format do not name packages')
  })
})
