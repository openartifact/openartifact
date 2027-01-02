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
const INDEX = `sha256:${'a'.repeat(64)}`
const AMD = `sha256:${'b'.repeat(64)}`

const attached = { subject: AMD, platform: 'linux/amd64', signed: false, verified: false, created_at: null }
const IMAGE = {
  digest: INDEX, platforms: [{ digest: AMD, platform: 'linux/amd64' }], platform: '', created_at: null, size: 0, steps: [], history: false,
  attachments: [
    { ...attached, digest: 's', kind: 'sbom', predicate_type: 'https://spdx.dev/Document', provenance: null },
    {
      ...attached, digest: 'p', kind: 'provenance', predicate_type: 'https://slsa.dev/provenance/v1',
      provenance: { builder: 'my-ci', build_type: '', source: 'https://git.example.com/app', revision: 'abc', started_at: null, finished_at: null },
    },
  ],
}

describe('what is attached to an image', () => {
  let fetchSpy: Mock<typeof fetch>
  let wrapper: VueWrapper

  async function open(admin: boolean, tab: string): Promise<string> {
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = decodeURIComponent(String(input))
      if (url === '/api/v1/repository/oci') return json({ name: 'oci', format: 'docker', repo_type: 'hosted', permissions: {} })
      if (url.endsWith(`/images/${INDEX}`)) return json(IMAGE)
      if (url.includes('/vex/statements')) return json({ statements: admin && url.includes(AMD) ? [{ id: 'v', artifact_id: AMD, vuln_id: 'CVE-1', status: 'fixed' }] : [] })
      if (url.includes('/sbom')) return json({ reports: admin && url.includes(AMD) ? [{ id: 'r', artifact_id: AMD, format: 'spdx', spec_version: '2.3', component_count: 42 }] : [] })
      if (url.includes('/attestations')) return json({ attestations: [] })
      if (url.startsWith('/api/v1/repositories/oci/packages?')) {
        return json({ packages: [{ id: 't', name: 'oci/api', version: '1', format: 'docker', filename: INDEX, sha256: '', created_at: '2026-02-01T00:00:00Z' }], total: 1 })
      }
      if (url.includes('/packages/t')) return json({ id: 't', filename: INDEX, sha256: '', files: [], metadata: [], dependencies: [], version_count: 1, latest_version: '1' })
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
    await router.push(`/repos/oci/packages/oci/api/versions/1?tab=${tab}`)
    wrapper = mount(ArtifactPage, { global: { plugins: [router] }, attachTo: document.body })
    for (let i = 0; i < 100 && !wrapper.text().includes('linux/amd64'); i++) {
      await flushPromises()
      await new Promise((r) => setTimeout(r, 2))
    }
    return wrapper.text()
  }

  afterEach(() => {
    wrapper.unmount()
    fetchSpy.mockRestore()
  })

  for (const tab of ['overview', 'attestations']) {
    it(`lists the SBOM and provenance of each platform on the ${tab} tab`, async () => {
      const text = await open(false, tab)
      expect(text).toContain('linux/amd64')
      expect(text).toContain('https://git.example.com/app@abc')
      expect(text).toContain('my-ci')
      expect(fetchSpy.mock.calls.some((c) => /\/(sbom|vex)/.test(String(c[0])))).toBe(false)
    })
  }

  it('adds the stored report and the VEX decisions for an administrator', async () => {
    const text = await open(true, 'overview')
    expect(text).toContain('spdx 2.3')
    expect(text).toContain('42')
    expect(text).toContain('VEX')
  })

  it('lists the SBOM of a platform on the SBOM tab', async () => {
    expect(await open(true, 'sbom')).toContain('oci/api (linux/amd64)')
  })
})
