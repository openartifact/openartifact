// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import SecurityScanDrawer from '../security/SecurityScanDrawer.vue'

const json = (body: unknown): Response => new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } })

let fetchSpy: Mock<typeof fetch>
let wrapper: VueWrapper

beforeEach(async () => {
  setActivePinia(createPinia())
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({}))
  wrapper = mount(SecurityScanDrawer, {
    props: { open: true, repo: '', initialKind: 'vuln' },
    global: { stubs: { Drawer: { template: '<div><slot /><slot name="footer" /></div>' } } },
  })
  await flushPromises()
})

afterEach(() => {
  wrapper.unmount()
  fetchSpy.mockRestore()
})

const checked = (name: string): boolean => (wrapper.get(`[data-testid="scanner-${name}"]`).element as HTMLInputElement).checked

describe('SecurityScanDrawer', () => {
  it('scans a Helm chart with Trivy, the only scanner that checks charts', async () => {
    expect([checked('osv'), checked('trivy')]).toEqual([true, false])
    await wrapper.get('#scan-eco').setValue('helm')
    expect([checked('osv'), checked('trivy')]).toEqual([false, true])
    await wrapper.get('#scan-eco').setValue('npm')
    expect([checked('osv'), checked('trivy')]).toEqual([true, false])
  })

  it('starts the scan of a chart a proxy cached, listed by its path and without a version', async () => {
    const row = { id: 'c-1', name: 'charts/app-1.0.0.tgz', version: '', format: 'helm', filename: 'charts/app-1.0.0.tgz' }
    const scans: unknown[] = []
    fetchSpy.mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : String(input)
      if (url.endsWith('/vuln/scan')) scans.push(JSON.parse(String(init?.body)))
      return json(url.includes('/packages') ? { packages: [row], total: 1, has_more: false } : {})
    }) as typeof fetch)
    await wrapper.setProps({ open: false })
    await wrapper.setProps({ open: true, repo: 'charts' })
    await flushPromises()

    await wrapper.get('[data-testid="scan-package"]').setValue(row.id)
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    // The server reads the chart's name and version from the listed file name.
    expect(scans).toEqual([{ artifact_id: 'c-1', package_name: row.name, package_version: '', ecosystem: 'helm', scanners: ['trivy'] }])
    expect(wrapper.emitted('started')).toHaveLength(1)
  })

  it.each([
    ['without its vulnerability database', true],
    ['without its program', false],
  ])('offers Trivy %s for Helm only when the program is there', async (_, available) => {
    fetchSpy.mockImplementation((async (input: RequestInfo | URL) => {
      const url = input instanceof Request ? input.url : String(input)
      const osv = { name: 'osv', available: true, ready: true }
      return json(url.endsWith('/vuln/scanners') ? { scanners: [osv, { name: 'trivy', available, ready: false }] } : {})
    }) as typeof fetch)
    await wrapper.setProps({ open: false })
    await wrapper.setProps({ open: true, repo: 'charts' })
    await flushPromises()

    const offered = (): boolean => !(wrapper.get('[data-testid="scanner-trivy"]').element as HTMLInputElement).disabled
    const noted = (): boolean => wrapper.find('[data-testid="scanner-note-trivy"]').exists()

    await wrapper.get('#scan-eco').setValue('npm')
    expect([offered(), noted(), checked('trivy')]).toEqual([false, true, false])
    await wrapper.get('#scan-eco').setValue('helm')
    expect([offered(), noted(), checked('trivy')]).toEqual([available, !available, available])
    await wrapper.get('#scan-eco').setValue('npm')
    expect([offered(), noted(), checked('osv')]).toEqual([false, true, true])
  })
})
