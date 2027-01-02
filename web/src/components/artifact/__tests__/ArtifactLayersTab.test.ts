// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import ArtifactPage from '../../../pages/ArtifactPage.vue'
import { useSessionStore } from '../../../stores/session'

const json = (body: unknown, status = 200): Response => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const digest = (c: string): string => `sha256:${c.repeat(64)}`

const INDEX = digest('a')
const AMD = digest('b')
const ARM = digest('c')
const LAYERS = [digest('1'), digest('2')]
const step = (d: string, created_by: string) => ({ digest: d, media_type: '', size: d ? 2048 : 0, created_by, created_at: null })
const image = (d: string, platform: string) => ({
  digest: d, platforms: [], platform, created_at: null, size: 4096, history: true, base: d === AMD ? { name: 'docker.io/library/debian:13-slim', digest: '', steps: 1 } : null,
  steps: [step(LAYERS[0]!, 'base'), step('', 'USER nobody'), step(LAYERS[1]!, 'RUN /bin/sh -c apt-get install curl # buildkit')],
})
const PACKAGES = [
  { name: 'bash', version: '5', purl: '', licenses: ['GPL-3.0'], layer: LAYERS[0] },
  { name: 'curl', version: '8', purl: '', licenses: [], layer: LAYERS[1] },
]
const FOUND = [
  { id: 'CVE-1', severity: 'HIGH', summary: '', package: 'bash@5', fixed_in: '' },
  { id: 'CVE-2', severity: 'CRITICAL', summary: '', package: 'curl@8', fixed_in: '8.1' },
]

describe('ArtifactLayersTab', () => {
  let fetchSpy: Mock<typeof fetch>
  let wrapper: VueWrapper
  let router: Router
  const asked = (part: string): boolean => fetchSpy.mock.calls.some((c) => decodeURIComponent(String(c[0])).includes(part))

  async function open(options: { admin?: boolean; sbom?: boolean; repoType?: string; missing?: string[]; broken?: string[]; query?: string } = {}): Promise<void> {
    const { admin = true, sbom = true, repoType = 'hosted', missing = [], broken = [], query = '' } = options
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = decodeURIComponent(String(input))
      if (url === '/api/v1/repository/oci') return json({ name: 'oci', format: 'docker', repo_type: repoType, permissions: {} })
      if (broken.some((d) => url.endsWith(`/images/${d}/packages`))) return json({ error: 'no packages', code: 'internal_error' }, 500)
      if (url.endsWith('/packages') && url.includes('/images/')) return json({ sbom, packages: sbom ? PACKAGES : [] })
      if (missing.some((d) => url.endsWith(`/images/${d}`))) return json({ error: 'no image', code: 'not_found' }, 404)
      if (url.endsWith(`/images/${INDEX}`)) return json({ ...image(INDEX, ''), steps: [], platforms: [{ digest: AMD, platform: 'linux/amd64' }, { digest: ARM, platform: 'linux/arm64' }] })
      if (url.endsWith(`/images/${AMD}`)) return json(image(AMD, 'linux/amd64'))
      if (url.endsWith(`/images/${ARM}`)) return json(image(ARM, 'linux/arm64'))
      if (url.includes('/vuln/scans/s1')) return json({ id: 's1', scan_status: 'completed', vulnerabilities: FOUND })
      if (url.includes('/vuln/scans')) return json({ scans: sbom ? [{ id: 's1', scan_status: 'completed' }] : [] })
      if (url.startsWith('/api/v1/repositories/oci/packages?')) {
        return json({ packages: [{ id: 't', name: 'oci/api', version: '1', format: 'docker', filename: INDEX, sha256: '', created_at: '2026-02-01T00:00:00Z' }], total: 1 })
      }
      if (url.includes('/packages/t')) return json({ id: 't', filename: INDEX, sha256: '', files: [], metadata: [], dependencies: [], version_count: 1, latest_version: '1' })
      return json({}, 404)
    })
    setActivePinia(createPinia())
    useSessionStore().user = { id: 'u', username: 'jo', is_admin: admin } as never
    const stub = { template: '<div/>' }
    router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/repos/:repo/packages/:pkg(.+)/versions/:v', component: ArtifactPage },
        { path: '/:rest(.*)', component: stub },
      ],
    })
    await router.push(`/repos/oci/packages/oci/api/versions/1${query}`)
    wrapper = mount(ArtifactPage, { global: { plugins: [router] }, attachTo: document.body })
    // A group has no layers tab: there the page is ready once it shows its tabs.
    const ready = repoType === 'group' ? '[role=tab][aria-selected=true]' : '[data-testid=layer-step], [data-testid=layers-retry], [data-testid=sec-tag-moved]'
    const deadline = Date.now() + 3000
    while (!wrapper.find(ready).exists()) {
      if (Date.now() > deadline) throw new Error(`the page shows neither layers, a load error nor a moved tag: ${wrapper.text()}`)
      await flushPromises()
    }
    await flushPromises()
  }

  const rows = (): string[] => wrapper.findAll('tbody tr').map((r) => r.text()).filter((text) => /bash|curl/.test(text))
  const selectedTab = (): string => wrapper.get('[role=tab][aria-selected=true]').text()

  afterEach(() => {
    wrapper.unmount()
    fetchSpy.mockRestore()
  })

  it('opens an image on its steps, with the findings of each layer', async () => {
    await open()

    expect(selectedTab()).toStartWith('Layers')
    const steps = wrapper.findAll('[data-testid=layer-step]')
    expect(steps.map((s) => s.element.tagName)).toEqual(['BUTTON', 'DIV', 'BUTTON'])
    expect(steps[2]!.text()).toContain('RUN apt-get install curl')
    expect(wrapper.findAll('[data-testid=layer-findings]')).toHaveLength(2)
    expect(rows()).toHaveLength(2)
    expect(rows()[0]).toContain('CVE-2')
  })

  it('sets the layers of the base image apart', async () => {
    await open()

    const groups = wrapper.findAll('[data-testid=layer-group]')
    expect(groups).toHaveLength(2)
    expect(groups[0]!.get('h3').text()).toBe('Base image: debian:13-slim')
    expect(groups[0]!.text()).toContain('1 high')
    expect(groups[1]!.get('h3').text()).toBe('This image')
    expect(groups[1]!.get('[data-testid=layer-step]').text()).toStartWith('1')

    await wrapper.get('#image-platform').setValue(ARM)
    await flushPromises()
    expect(wrapper.findAll('[data-testid=layer-group]')).toHaveLength(1)
    expect(wrapper.find('[data-testid=layer-group] h3').exists()).toBe(false)
  })

  it('filters the contents by layer and by fixable findings', async () => {
    await open()

    await wrapper.findAll('[data-testid=layer-step]')[0]!.trigger('click')
    expect(rows()).toHaveLength(1)
    expect(rows()[0]).toContain('CVE-1')

    await wrapper.findAll('[data-testid=layer-step]')[0]!.trigger('click')
    await wrapper.get('[data-testid=layers-fixable]').setValue(true)
    expect(rows()).toHaveLength(1)
    expect(rows()[0]).toContain('CVE-2')
  })

  it('switches to another platform', async () => {
    await open()
    expect(asked(ARM)).toBe(false)

    await wrapper.get('#image-platform').setValue(ARM)
    await flushPromises()
    expect(asked(`/images/${ARM}/packages`)).toBe(true)
    expect(wrapper.get<HTMLSelectElement>('#image-platform').element.value).toBe(ARM)
  })

  it('still offers the other platforms when the first one is not cached', async () => {
    const missing = [AMD]
    await open({ admin: false, repoType: 'proxy', missing })

    const platform = () => wrapper.get<HTMLSelectElement>('#image-platform')
    expect(wrapper.text()).toContain('Could not load the layers')
    expect(platform().element.value).toBe(AMD)

    await platform().setValue(ARM)
    await flushPromises()
    expect(wrapper.text()).not.toContain('Could not load the layers')
    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
    expect(platform().element.value).toBe(ARM)

    // Retry asks for the platform that failed, not for the first one.
    missing.splice(0, 1, ARM)
    await platform().setValue(AMD)
    await flushPromises()
    await platform().setValue(ARM)
    await flushPromises()
    expect(wrapper.find('[data-testid=layer-step]').exists()).toBe(false)
    missing.length = 0
    await wrapper.get('[data-testid=layers-retry]').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
    expect(platform().element.value).toBe(ARM)
  })

  it('retries the contents of the platform shown', async () => {
    const broken = [ARM]
    await open({ broken })
    await wrapper.get('#image-platform').setValue(ARM)
    await flushPromises()
    expect(wrapper.text()).toContain('no packages')
    expect(rows()).toHaveLength(0)

    broken.length = 0
    const retry = wrapper.findAll('button').filter((b) => b.text() === 'Retry')
    expect(retry).toHaveLength(1)
    await retry[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('no packages')
    expect(rows()).toHaveLength(2)
    expect(wrapper.get<HTMLSelectElement>('#image-platform').element.value).toBe(ARM)
  })

  it('shows a reader the layers and asks for nothing else', async () => {
    await open({ admin: false })

    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
    expect(wrapper.find('button[data-testid=layer-step]').exists()).toBe(false)
    expect(wrapper.find('[data-testid=layers-restricted]').exists()).toBe(true)
    expect(asked(`/images/${AMD}/packages`)).toBe(false)
  })

  it('tells how to get an SBOM when there is none', async () => {
    await open({ sbom: false })

    expect(wrapper.text()).toContain('docker buildx build --sbom=true --push')
    expect(wrapper.find('button[data-testid=layer-step]').exists()).toBe(false)
  })

  it('does not ask for an SBOM where nothing is pushed', async () => {
    await open({ sbom: false, repoType: 'proxy' })

    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
    expect(wrapper.text()).not.toContain('--sbom=true')
  })

  it('shows nothing of the image a moved tag points to now', async () => {
    const old = digest('d')
    await open({ query: `?tab=layers&digest=${old}` })

    expect(selectedTab()).toStartWith('Layers')
    expect(wrapper.get('[data-testid=sec-tag-moved]').text()).toContain(old)
    expect(wrapper.find('[data-testid=layer-step]').exists()).toBe(false)
    expect(asked('/images/')).toBe(false)

    await router.push(wrapper.get('[data-testid=sec-moved-current]').attributes('href')!)
    await flushPromises()
    expect(selectedTab()).toStartWith('Layers')
    expect(wrapper.find('[data-testid=sec-tag-moved]').exists()).toBe(false)
    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
  })

  it('loads the image when the tag still points to the linked digest', async () => {
    await open({ query: `?tab=layers&digest=${INDEX}` })

    expect(wrapper.find('[data-testid=sec-tag-moved]').exists()).toBe(false)
    expect(wrapper.findAll('[data-testid=layer-step]')).toHaveLength(3)
  })

  it('is not offered in a group repository', async () => {
    await open({ repoType: 'group' })

    expect(selectedTab()).toStartWith('Overview')
  })
})
