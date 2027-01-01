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
})
