// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import SecurityScanDrawer from '../SecurityScanDrawer.vue'

const json = (body: unknown): Response => new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } })

const DIGEST = `sha256:${'a'.repeat(64)}`
const pkg = (over: Record<string, unknown>) => ({ id: 'row', name: 'p', version: '1', format: 'npm', filename: 'f', sha256: 'b'.repeat(64), size: 1, arch: '', ...over })

const PACKAGES: Record<string, unknown[]> = {
  libs: [pkg({ id: 'npm-row', name: 'left-pad', version: '1.0.0' })],
  images: [
    pkg({ id: 'tag-row', name: 'images/api', version: '1.2', format: 'docker', filename: DIGEST }),
    pkg({ id: 'layer-row', name: `nginx/blobs/sha256:${'c'.repeat(64)}`, version: '', format: 'docker' }),
  ],
}

function mockApi() {
  const scans: { path: string; body: unknown }[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: unknown, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://localhost')
    if (pathname.endsWith('/vuln/scan')) {
      scans.push({ path: pathname, body: JSON.parse(String(init?.body)) })
      return json({ id: 's1', scan_status: 'scanning' })
    }
    if (pathname === '/api/v1/repositories') {
      return json({ total: 2, repositories: [{ name: 'libs', format: 'npm' }, { name: 'images', format: 'docker' }] })
    }
    const repo = /^\/api\/v1\/repositories\/([^/]+)\/packages$/.exec(pathname)?.[1]
    if (repo) return json({ total: PACKAGES[repo]?.length, page: 1, limit: 100, has_more: false, packages: PACKAGES[repo] })
    return json({ scanners: [] })
  }) as never)
  return scans
}

const el = <T extends Element>(id: string) => document.querySelector<T>(`[data-testid="${id}"]`)!
const options = (id: string) => [...el<HTMLSelectElement>(id).options].filter((o) => !o.disabled).map((o) => o.value)

async function pick(id: string, value: string) {
  const select = el<HTMLSelectElement>(id)
  select.value = value
  select.dispatchEvent(new Event('change', { bubbles: true }))
  await flushPromises()
}

async function openOn(repo: string) {
  setActivePinia(createPinia())
  const w = mount(SecurityScanDrawer, { attachTo: document.body, props: { open: true, repo: '', initialKind: 'vuln' } })
  await flushPromises()
  await pick('scan-repo', repo)
  return w
}

afterEach(() => {
  document.body.innerHTML = ''
})

describe('SecurityScanDrawer', () => {
  it('scans an image as docker, by its manifest digest', async () => {
    const scans = mockApi()
    const w = await openOn('images')
    expect(options('scan-ecosystem')).toEqual(['docker'])
    expect(options('scan-package')).toEqual(['tag-row']) // no layer blobs

    await pick('scan-package', 'tag-row')
    expect(el<HTMLSelectElement>('scan-ecosystem').value).toBe('docker')
    expect(el<HTMLButtonElement>('scan-run').disabled).toBe(false)

    document.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(scans).toEqual([
      {
        path: '/api/v1/repositories/images/vuln/scan',
        body: { artifact_id: DIGEST, package_name: 'images/api', package_version: '1.2', ecosystem: 'docker', scanners: ['osv'] },
      },
    ])
    w.unmount()
  })

  it('scans a package by its file id and does not offer docker', async () => {
    const scans = mockApi()
    const w = await openOn('libs')
    expect(options('scan-ecosystem')).toContain('npm')
    expect(options('scan-ecosystem')).not.toContain('docker')

    await pick('scan-package', 'npm-row')
    document.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(scans.map((s) => s.body)).toEqual([
      { artifact_id: 'npm-row', package_name: 'left-pad', package_version: '1.0.0', ecosystem: 'npm', scanners: ['osv'] },
    ])
    w.unmount()
  })
})
