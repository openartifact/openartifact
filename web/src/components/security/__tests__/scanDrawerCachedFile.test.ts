// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, expect, it, mock, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import SecurityScanDrawer from '../SecurityScanDrawer.vue'

const PATH = 'pool/main/c/curl/curl_8.5.0-2_amd64.deb'
const json = (body: unknown): Response => new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } })

async function pick(id: string, value: string) {
  const select = document.querySelector<HTMLSelectElement>(`[data-testid="${id}"]`)!
  select.value = value
  select.dispatchEvent(new Event('change', { bubbles: true }))
  await flushPromises()
}

afterEach(() => {
  mock.restore()
  document.body.innerHTML = ''
})

// The server reads the package name and version from the cached file.
it('scans a file a proxy has cached by its id, without a version', async () => {
  const scans: unknown[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: unknown, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://localhost')
    if (pathname.endsWith('/vuln/scan')) {
      scans.push(JSON.parse(String(init?.body)))
      return json({ id: 's1', scan_status: 'scanning' })
    }
    if (pathname === '/api/v1/repositories') return json({ total: 1, repositories: [{ name: 'debian', format: 'deb', type: 'proxy' }] })
    if (pathname.endsWith('/packages')) {
      return json({
        total: 1, page: 1, limit: 100, has_more: false,
        packages: [{ id: 'row', name: PATH, version: '', format: 'deb', filename: PATH, sha256: 'b'.repeat(64), size: 1, arch: '' }],
      })
    }
    return json({ scanners: [] })
  }) as never)

  setActivePinia(createPinia())
  const w = mount(SecurityScanDrawer, { attachTo: document.body, props: { open: true, repo: '', initialKind: 'vuln' } })
  await flushPromises()
  await pick('scan-repo', 'debian')

  const option = document.querySelector<HTMLOptionElement>('[data-testid="scan-package"] option[value="row"]')
  expect(option?.textContent?.trim()).toBe(PATH)

  await pick('scan-package', 'row')
  document.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await flushPromises()

  expect(scans).toEqual([{ artifact_id: 'row', package_name: PATH, package_version: '', ecosystem: 'deb', scanners: ['osv'] }])
  w.unmount()
})
