// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import ArtifactPage from '../../../pages/ArtifactPage.vue'
import { useSessionStore } from '../../../stores/session'

const json = (body: unknown, status = 200): Response => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const FILES = ['package/index.js', 'package/node_modules/lodash/lodash.js'].map((path) => ({ path, size: 10, link: '' }))
const FOUND = [{ id: 'CVE-2', severity: 'LOW', summary: '', fixed_in: '' }]
const BUNDLED = {
  status: 'completed', scanned: 1, truncated: false,
  vulnerabilities: [{ id: 'CVE-1', severity: 'HIGH', summary: '', package: 'lodash@4.17.20', fixed_in: '4.17.21', paths: ['package/node_modules/lodash'] }],
}

describe('ArtifactContentsTab', () => {
  let fetchSpy: Mock<typeof fetch>
  let wrapper: VueWrapper

  async function open(options: { admin?: boolean; supported?: boolean; bundled?: unknown } = {}): Promise<void> {
    const { admin = true, supported = true, bundled = BUNDLED } = options
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = decodeURIComponent(String(input))
      if (url === '/api/v1/repository/js') return json({ name: 'js', format: 'npm', repo_type: 'hosted', permissions: {} })
      if (url.endsWith('/packages/f1/contents')) return json({ supported, files: supported ? FILES : [], truncated: false })
      if (url.includes('/vuln/scans/s1')) return json({ id: 's1', scan_status: 'completed', vulnerabilities: FOUND, bundled })
      if (url.includes('/vuln/scans')) return json({ scans: [{ id: 's1', scan_status: 'completed' }] })
      if (url.startsWith('/api/v1/repositories/js/packages?')) {
        return json({ packages: [{ id: 'f1', name: 'app', version: '1', format: 'npm', filename: 'app-1.tgz', sha256: '', created_at: '2026-02-01T00:00:00Z' }], total: 1 })
      }
      if (url.includes('/packages/f1')) return json({ id: 'f1', filename: 'app-1.tgz', sha256: '', files: [], metadata: [], dependencies: [], version_count: 1, latest_version: '1' })
      return json({}, 404)
    })
    setActivePinia(createPinia())
    useSessionStore().user = { id: 'u', username: 'jo', is_admin: admin } as never
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/repos/:repo/packages/:pkg(.+)/versions/:v', component: ArtifactPage },
        { path: '/:rest(.*)', component: { template: '<div/>' } },
      ],
    })
    await router.push('/repos/js/packages/app/versions/1?tab=contents')
    wrapper = mount(ArtifactPage, { global: { plugins: [router] }, attachTo: document.body })
    for (let i = 0; i < 50 && !/index\.js|not an archive/.test(wrapper.text()); i++) {
      await flushPromises()
      await new Promise((r) => setTimeout(r, 2))
    }
    await flushPromises()
  }

  const button = (text: string) => wrapper.findAll('button').find((b) => b.text().startsWith(text))
  const rows = (): string[] => wrapper.findAll('tbody tr').map((r) => r.text()).filter((text) => /package\/|CVE/.test(text))

  afterEach(() => {
    wrapper.unmount()
    fetchSpy.mockRestore()
  })

  it('lists the files, and the files of a vulnerable dependency the package bundles', async () => {
    await open()
    expect(rows()).toHaveLength(2)

    await button('Vulnerabilities')!.trigger('click')
    expect(rows().map((r) => r.includes('Show files'))).toEqual([true, false])

    await button('Show files')!.trigger('click')
    expect(rows()).toHaveLength(1)
    expect(rows()[0]).toContain('node_modules/lodash')
    expect(wrapper.get('[data-testid=contents-dependency]').text()).toContain('lodash@4.17.20')
  })

  it.each([
    ['a scan that did not look', null, 'Scan this package again'],
    ['a look-up that failed', { ...BUNDLED, status: 'failed' }, 'Not all dependencies'],
    ['a package read in part', { ...BUNDLED, truncated: true }, 'Not all dependencies'],
    ['a distribution package', { ...BUNDLED, status: 'unsupported' }, 'cannot be checked'],
  ])('says so for %s', async (_, bundled, want) => {
    await open({ bundled })
    await button('Vulnerabilities')!.trigger('click')
    expect(wrapper.findAll('[role=status]').some((p) => p.text().includes(want))).toBe(true)
  })

  it('asks for no scans without administrator rights', async () => {
    await open({ admin: false })
    expect(rows()).toHaveLength(2)
    expect(button('Vulnerabilities')).toBeUndefined()
    expect(wrapper.find('[data-testid=contents-restricted]').exists()).toBe(true)
    expect(fetchSpy.mock.calls.some((c) => String(c[0]).includes('/vuln/'))).toBe(false)
  })

  it('says that a file is no archive', async () => {
    await open({ supported: false })
    expect(wrapper.text()).toContain('This file is not an archive')
  })
})
