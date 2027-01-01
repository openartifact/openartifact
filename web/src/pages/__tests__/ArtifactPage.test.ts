// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, beforeEach, afterEach, spyOn, type Mock } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import ArtifactPage from '../ArtifactPage.vue'
import { useSessionStore } from '../../stores/session'
import { useToastStore } from '../../stores/toast'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const SHA = 'b'.repeat(64)
const PACKAGES = [
  { id: 'f-new-amd64', name: '@acme/widget', version: '2.0.0', format: 'npm', size: 2048, created_at: '2026-02-01T00:00:00Z', security: { critical: 2, high: 0, medium: 0, low: 0 }, scanned_at: '2026-02-02T00:00:00Z' },
  { id: 'f-new-arm64', name: '@acme/widget', version: '2.0.0', format: 'npm', size: 1024, created_at: '2026-02-01T00:00:00Z' },
  { id: 'f-old', name: '@acme/widget', version: '1.0.0', format: 'npm', size: 512, created_at: '2026-01-01T00:00:00Z' },
]
const SUMMARY = {
  scanned_at: '2026-02-02T00:00:00Z',
  vuln: { critical: 2, high: 0, medium: 0, low: 0 },
  license: { violations: 0 },
  secret: { count: 0 },
  ai: { quarantine_recommended: 0, review_required: 0 },
  quarantined: false,
}

let fetchSpy: Mock<typeof fetch>
const sent = (): string[] => fetchSpy.mock.calls.map((c) => `${(c[1] as RequestInit | undefined)?.method ?? 'GET'} ${decodeURIComponent(String(c[0]))}`)

function serve(permissions: Record<string, boolean>, packages: unknown[] = PACKAGES, summary: unknown = SUMMARY): void {
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    if (method === 'DELETE') return new Response(null, { status: 204 })
    if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'npm', repo_type: 'hosted', permissions })
    if (url.startsWith('/api/v1/repositories/web/packages?')) return json({ packages, total: packages.length })
    if (url.includes('/artifacts/f-new-amd64/properties')) return json({ channel: 'stable' })
    if (url.includes('/packages/f-')) {
      return json({ id: 'f-new-amd64', filename: 'widget-2.0.0.tgz', sha256: SHA, license: 'MIT', summary: 'A widget', files: [{ id: 'f-new-amd64', filename: 'widget-2.0.0.tgz', size: 2048, sha256: SHA }], metadata: [{ key: 'engines', value: 'node>=20' }], dependencies: [{ name: 'left-pad', version: '^1.0.0', kind: 'runtime' }], version_count: 2, latest_version: '2.0.0' })
    }
    if (url.startsWith('/api/v1/repositories/web/security/summary')) return json(summary)
    if (url.includes('/vuln/scans')) return json({ scans: [] })
    if (url.includes('/activity')) return json({ data: [], has_more: false })
    return json({}, 404)
  })
}

/** A proxy npm repository whose cached packument row has an empty version, with `packages` listed and nothing listed from cached metadata. */
function serveProxy(packages: unknown[]): void {
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'npm', repo_type: 'proxy', permissions: {} })
    if (url.startsWith('/api/v1/repositories/web/packages?')) return json({ packages, total: packages.length })
    if (url.startsWith('/api/v1/repositories/web/proxy-versions')) return json({ supported: true, cache_known: true, versions: [] })
    if (url.includes('/packages/f-')) return json({ id: 'f-new-amd64', filename: 'w.tgz', sha256: SHA, files: [], metadata: [], dependencies: [], version_count: 2, latest_version: '2.0.0' })
    if (url.startsWith('/api/v1/repositories/web/security/summary')) return json(SUMMARY)
    return json({}, 404)
  })
}

async function mountAt(path: string, admin = false) {
  setActivePinia(createPinia())
  useSessionStore().user = { id: 'u1', username: 'jo', is_admin: admin } as never
  const stub = { template: '<div/>' }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/repos/:repo/packages/:pkg(.+)/versions/:v(.+)', component: ArtifactPage },
      { path: '/repos/:repo/packages/:pkg(.+)', component: ArtifactPage },
      { path: '/:rest(.*)*', component: stub },
    ],
  })
  await router.push(path)
  await router.isReady()
  const wrapper = mount(ArtifactPage, { global: { plugins: [router] }, attachTo: document.body })
  await flushPromises()
  return { wrapper, router }
}

const tabNames = (w: { findAll: (s: string) => Array<{ text: () => string }> }): string[] => w.findAll('[role=tab]').map((t) => t.text())

describe('ArtifactPage', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })
  afterEach(() => fetchSpy?.mockRestore())

  it('shows the latest version of a scoped package with its install command and facts', async () => {
    serve({ write: false, delete: false, manage: false, admin: false })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    expect(wrapper.get('h1').text()).toBe('@acme/widget')
    expect((wrapper.get('[data-testid=version-select]').element as HTMLSelectElement).value).toBe('2.0.0')
    expect(wrapper.get('[data-testid=install-command]').text()).toContain('@acme/widget')
    expect(wrapper.get('[data-testid=artifact-aside]').text()).toContain('MIT')
    expect(wrapper.text()).toContain('A widget')
    expect(wrapper.get('[data-testid=install-critical]').text()).toContain('2 critical')
    // Both files of the version count; the other version is only in the select.
    expect(wrapper.text()).toContain('3.0 KB')
    wrapper.unmount()
  })

  it('shows zero and non-primary file downloads in the Files tab', async () => {
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'pypi', repo_type: 'hosted', permissions: {} })
      if (url.startsWith('/api/v1/repositories/web/packages?')) {
        return json({ packages: PACKAGES.slice(0, 2).map(p => ({ ...p, name: 'demo', format: 'pypi' })), total: 2 })
      }
      if (url.includes('/packages/f-')) return json({
        id: 'f-new-amd64', files: [
          { id: 'f-new-amd64', filename: 'demo.whl', size: 2048, sha256: SHA, download_count: 0 },
          { id: 'f-new-arm64', filename: 'demo.tar.gz', size: 1024, sha256: SHA, download_count: 17 },
        ], metadata: [], dependencies: [],
      })
      if (url.includes('/security/summary')) return json(SUMMARY)
      return json({}, 404)
    })
    const { wrapper } = await mountAt('/repos/web/packages/demo?tab=files')
    const table = wrapper.get('[aria-labelledby="artifact-files"]')
    expect(table.text()).toContain('Downloads')
    const rows = table.findAll('tbody tr')
    expect(rows.map(row => row.findAll('td').map(cell => cell.text()))).toEqual([
      expect.arrayContaining(['demo.whl', '0']),
      expect.arrayContaining(['demo.tar.gz', '17']),
    ])
    wrapper.unmount()
  })

  it('omits the Downloads column for untracked files', async () => {
    serve({})
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget?tab=files')
    const table = wrapper.get('[aria-labelledby="artifact-files"]')
    expect(table.text()).toContain('widget-2.0.0.tgz')
    expect(table.text()).not.toContain('Downloads')
    wrapper.unmount()
  })

  it('shows the version download total and last download in the aside', async () => {
    const serveDownloads = (extra: Record<string, unknown>): void => {
      fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = String(input)
        if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'cargo', repo_type: 'hosted', permissions: {} })
        if (url.startsWith('/api/v1/repositories/web/packages?')) {
          return json({ packages: [{ ...PACKAGES[0], name: 'demo', format: 'cargo' }], total: 1 })
        }
        if (url.includes('/packages/f-')) return json({ id: 'f-new-amd64', files: [], metadata: [], dependencies: [], ...extra })
        if (url.includes('/security/summary')) return json(SUMMARY)
        return json({}, 404)
      })
    }
    serveDownloads({ download_count: 1234, last_downloaded_at: '2026-03-04T05:06:07Z' })
    let mounted = await mountAt('/repos/web/packages/demo')
    expect(mounted.wrapper.get('[data-testid=aside-downloads]').text()).toBe('1,234')
    expect(mounted.wrapper.get('[data-testid=aside-last-downloaded]').text()).toMatch(/2026/)
    mounted.wrapper.unmount()
    fetchSpy.mockRestore()

    // Tracked but never downloaded: a zero total, not a missing one.
    serveDownloads({ download_count: 0 })
    mounted = await mountAt('/repos/web/packages/demo')
    expect(mounted.wrapper.get('[data-testid=aside-downloads]').text()).toBe('0')
    expect(mounted.wrapper.get('[data-testid=aside-last-downloaded]').text()).toBe('Never downloaded')
    mounted.wrapper.unmount()
  })

  it('omits download facts from the aside where downloads are not counted', async () => {
    serve({})
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    expect(wrapper.find('[data-testid=aside-downloads]').exists()).toBe(false)
    expect(wrapper.find('[data-testid=aside-last-downloaded]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('never shows the cached upstream metadata row of a proxy package as a version', async () => {
    const meta = { id: 'f-meta', name: '@acme/widget', version: '', format: 'npm', size: 9, created_at: '2026-03-01T00:00:00Z' }
    serveProxy([meta, ...PACKAGES])
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    const select = wrapper.get('[data-testid=version-select]').element as HTMLSelectElement
    expect(select.value).toBe('2.0.0')
    expect([...select.options].map((o) => o.value)).toEqual(['2.0.0', '1.0.0'])
    wrapper.unmount()
  })

  it('explains a proxy package that is known only from cached metadata', async () => {
    const meta = { id: 'f-meta', name: '@acme/widget', version: '', format: 'npm', size: 9, created_at: '2026-03-01T00:00:00Z' }
    serveProxy([meta])
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    expect(wrapper.get('[data-testid=metadata-only]').text()).toContain('Proxied package')
    expect(wrapper.find('[data-testid=version-select]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('lists the versions of a proxy package with no stored row from its cached metadata', async () => {
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'pypi', repo_type: 'proxy', permissions: {} })
      if (url.startsWith('/api/v1/repositories/web/packages?')) return json({ packages: [], total: 0 })
      if (url.startsWith('/api/v1/repositories/web/proxy-versions')) {
        return json({
          supported: true,
          cache_known: true,
          versions: [
            { version: '2.0.0', status: 'held', cached: false, reasons: [{ source: 'min_age', detail: 'too new', until: '2099-01-01T00:00:00Z' }] },
            { version: '1.5.0', status: 'available', cached: true, reasons: [] },
            { version: '1.0.0', status: 'available', cached: false, reasons: [] },
          ],
        })
      }
      return json({}, 404)
    })
    const { wrapper } = await mountAt('/repos/web/packages/widget')
    expect(wrapper.find('[data-testid=metadata-only]').exists()).toBe(false)
    expect(wrapper.get('[data-testid=proxy-versions]').text()).toContain('2.0.0')
    // The install command is the newest version a client can install, not the held one.
    expect(wrapper.get('[data-testid=install-command]').text()).toContain('widget==1.5.0')
    expect(wrapper.text()).not.toContain('Package not found')
    wrapper.unmount()
  })

  it.each([
    ['openssl@3', 'brew install openssl@3'],
    ['', null],
  ])('offers the install command of a cached homebrew file only for its recorded formula (%p)', async (formula, command) => {
    const name = `v2/homebrew/core/openssl/3/blobs/sha256:${SHA}`
    fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/v1/repository/web') return json({ name: 'web', format: 'homebrew', repo_type: 'proxy', permissions: {} })
      if (url.startsWith('/api/v1/repositories/web/packages?')) return json({ packages: [{ id: 'f-b', name, version: '', format: 'homebrew', filename: name, size: 1, created_at: '2026-01-01T00:00:00Z' }], total: 1 })
      if (url.startsWith('/api/v1/repositories/web/proxy-versions')) return json({ supported: false, cache_known: false, versions: [] })
      if (url.includes('/packages/f-')) return json({ id: 'f-b', filename: name, sha256: SHA, files: [], metadata: formula ? [{ key: 'release_name', value: formula }] : [], dependencies: [], version_count: 1, latest_version: '' })
      return json({}, 404)
    })
    const { wrapper } = await mountAt(`/repos/web/packages/${name}`)
    const shown = wrapper.find('[data-testid=install-command]')
    expect(shown.exists() ? shown.text() : null).toBe(command)
    expect(wrapper.find('[data-testid=registry-url]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('hides the activity tab from readers and shows only counts on the security tab', async () => {
    serve({ write: false, delete: false, manage: false, admin: false })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget?tab=security')
    expect(tabNames(wrapper).some((n) => n.startsWith('Activity'))).toBe(false)
    expect(wrapper.get('[data-testid=sec-restricted]').text()).toContain('administrators')
    expect(sent().some((c) => c.includes('/vuln/scans'))).toBe(false)
    wrapper.unmount()
  })

  it('lets a project maintainer read the activity but requests no scan results or SBOMs', async () => {
    serve({ write: true, delete: true, manage: false, admin: true })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget?tab=security')
    expect(tabNames(wrapper).some((n) => n.startsWith('Activity'))).toBe(true)
    expect(tabNames(wrapper).some((n) => n.startsWith('SBOM'))).toBe(false)
    expect(wrapper.get('[data-testid=sec-inbox-link]').attributes('href')).toContain('/security?repo=web')
    expect(sent().some((c) => c.includes('/vuln/scans') || c.includes('/sbom'))).toBe(false)
    wrapper.unmount()
  })

  it('offers activity and loads findings for an admin', async () => {
    serve({ write: true, delete: true, manage: true, admin: true })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget?tab=security', true)
    expect(tabNames(wrapper).some((n) => n.startsWith('Activity'))).toBe(true)
    expect(sent().some((c) => c.startsWith('GET /api/v1/repositories/web/vuln/scans'))).toBe(true)
    expect(wrapper.find('[data-testid=sec-no-scans]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('shows no finding count for a version nobody scanned', async () => {
    serve({ write: false, delete: false, manage: false, admin: false }, PACKAGES, { ...SUMMARY, scanned_at: null, vuln: { critical: 0, high: 0, medium: 0, low: 0 } })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    const glance = wrapper.get('[aria-label="At a glance"]').text()
    expect(glance).toContain('–')
    expect(glance).not.toContain('0Open findings')
    wrapper.unmount()
  })

  it('opens a requested older version and switches versions from the header', async () => {
    serve({ write: false, delete: false, manage: false, admin: false })
    const { wrapper, router } = await mountAt('/repos/web/packages/@acme/widget/versions/1.0.0')
    expect((wrapper.get('[data-testid=version-select]').element as HTMLSelectElement).value).toBe('1.0.0')
    const select = wrapper.get('[data-testid=version-select]')
    ;(select.element as HTMLSelectElement).value = '2.0.0'
    await select.trigger('change')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/repos/web/packages/@acme/widget')
    wrapper.unmount()
  })

  describe('of an image opened from a finding', () => {
    const SCANNED = `sha256:${'c'.repeat(64)}`
    const NOW = `sha256:${'d'.repeat(64)}`

    function serveImage(digest: string): void {
      const row = { id: 'tag-1', name: 'oci/api', version: 'stable', format: 'docker', filename: digest, sha256: '', created_at: '2026-02-01T00:00:00Z' }
      fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = String(input)
        if (url === '/api/v1/repository/oci') return json({ name: 'oci', format: 'docker', repo_type: 'hosted', permissions: { write: true, delete: true, manage: true, admin: true } })
        if (url.startsWith('/api/v1/repositories/oci/packages?')) return json({ packages: [row], total: 1 })
        if (url.includes('/packages/tag-1')) return json({ id: 'tag-1', filename: digest, sha256: '', files: [], metadata: [], dependencies: [], version_count: 1, latest_version: 'stable' })
        if (url.includes('/security/summary')) return json({ ...SUMMARY, quarantined: true })
        if (url.includes('/vuln/scans')) return json({ scans: [] })
        return json({}, 404)
      })
    }

    const menuHas = async (w: Awaited<ReturnType<typeof mountAt>>['wrapper'], id: string): Promise<boolean> => {
      await w.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      const found = document.body.querySelector(`[data-testid=${id}]`) !== null
      await w.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      return found
    }
    const openTab = async (w: Awaited<ReturnType<typeof mountAt>>['wrapper'], name: string): Promise<void> => {
      await w.findAll('[role=tab]').find((b) => b.text().startsWith(name))!.trigger('click')
      await flushPromises()
    }
    const url = `/repos/oci/packages/oci/api/versions/stable?tab=security&digest=${SCANNED}`

    it('shows and quarantines nothing of the image its tag was moved to, on any tab', async () => {
      serveImage(NOW)
      const { wrapper, router } = await mountAt(url, true)
      const withheld = async (): Promise<void> => {
        expect(wrapper.find('[data-testid=badge-tag-moved]').exists()).toBe(true)
        expect(wrapper.find('[data-testid=badge-quarantined]').exists()).toBe(false)
        expect(wrapper.get('[role=tablist]').text()).not.toContain('2 critical')
        expect(await menuHas(wrapper, 'action-quarantine')).toBe(false)
        expect(await menuHas(wrapper, 'action-delete')).toBe(true)
      }
      await withheld()
      // What pulling the tag gives is still told.
      expect(wrapper.find('[data-testid=install-quarantined]').exists()).toBe(true)

      await openTab(wrapper, 'Versions')
      expect(router.currentRoute.value.query).toEqual({ tab: 'versions', digest: SCANNED })
      await withheld()

      // Through the overview's tiles as well as the tab bar.
      await openTab(wrapper, 'Overview')
      await withheld()
      const tile = wrapper.findAll('[aria-label="At a glance"] a').find((a) => a.attributes('href')!.includes('tab=security'))!
      expect(tile.text()).toContain('–')
      await router.push(tile.attributes('href')!)
      await flushPromises()
      expect(wrapper.find('[data-testid=sec-tag-moved]').exists()).toBe(true)

      await router.push(wrapper.get('[data-testid=sec-moved-current]').attributes('href')!)
      await flushPromises()
      expect(wrapper.find('[data-testid=badge-tag-moved]').exists()).toBe(false)
      expect(wrapper.find('[data-testid=badge-quarantined]').exists()).toBe(true)
      expect(await menuHas(wrapper, 'action-quarantine')).toBe(true)
      wrapper.unmount()
    })

    it('says that no tag points to an image none of whose tags is left, and leads back to its finding', async () => {
      serveImage(NOW)
      const base = fetchSpy.getMockImplementation()!
      fetchSpy.mockImplementation((async (input: string, init?: RequestInit) =>
        String(input).startsWith('/api/v1/repositories/oci/packages?') ? json({ packages: [], total: 0 }) : base(input, init)) as typeof fetch)
      const { wrapper } = await mountAt(`/repos/oci/packages/oci/api?tab=security&digest=${SCANNED}`, true)
      expect(wrapper.get('[data-testid=image-untagged]').text()).toContain(SCANNED)
      const href = new URL(wrapper.get('[data-testid=untagged-finding]').attributes('href')!, 'http://localhost')
      expect([href.pathname, href.searchParams.get('q'), href.searchParams.get('tags')]).toEqual(['/security', SCANNED, 'all'])
      wrapper.unmount()
    })

    it('says so too when the image has other tags, whose scans it does not show', async () => {
      serveImage(NOW)
      const { wrapper } = await mountAt(`/repos/oci/packages/oci/api?tab=security&digest=${SCANNED}`, true)
      const notice = wrapper.get('[data-testid=sec-tag-moved]').text()
      expect(notice).toContain('No tag points to this image')
      expect(notice).toContain(SCANNED)
      expect(wrapper.text()).not.toContain('now points to another image')
      expect(wrapper.text()).not.toContain('Tag moved')
      expect(wrapper.find('[data-testid=badge-quarantined]').exists()).toBe(false)
      wrapper.unmount()
    })

    it('opens the tag that points to the digest when the link names none', async () => {
      serveImage(SCANNED)
      const base = fetchSpy.getMockImplementation()!
      const tag = { name: 'oci/api', format: 'docker', sha256: '' }
      fetchSpy.mockImplementation((async (input: string, init?: RequestInit) =>
        String(input).startsWith('/api/v1/repositories/oci/packages?')
          ? json({
              packages: [
                { ...tag, id: 'tag-2', version: 'newer', filename: NOW, created_at: '2026-03-01T00:00:00Z' },
                { ...tag, id: 'tag-1', version: 'stable', filename: SCANNED, created_at: '2026-02-01T00:00:00Z' },
              ],
              total: 2,
            })
          : base(input, init)) as typeof fetch)
      const { wrapper } = await mountAt(`/repos/oci/packages/oci/api?tab=security&digest=${SCANNED}`, true)
      expect((wrapper.get('[data-testid=version-select]').element as HTMLSelectElement).value).toBe('stable')
      expect(wrapper.find('[data-testid=sec-tag-moved]').exists()).toBe(false)
      expect(wrapper.find('[data-testid=badge-tag-moved]').exists()).toBe(false)
      expect(wrapper.find('[data-testid=badge-quarantined]').exists()).toBe(true)
      wrapper.unmount()
    })

    it('promises no working pull after a release, as another tag of the manifest can still hold it', async () => {
      serveImage(SCANNED)
      const base = fetchSpy.getMockImplementation()!
      let laterDecision = false
      const held = [{ id: 's-own', artifact_id: SCANNED, quarantined: true }, { id: 's-sibling', artifact_id: 'tag-2', quarantined: true }]
      fetchSpy.mockImplementation((async (input: string, init?: RequestInit) => {
        if (init?.method === 'POST') {
          if (laterDecision) return json({ error: 'changed', code: 'scan_changed' }, 409)
          return json({ ...held[0], quarantined: false, updated_at: 'released' })
        }
        if (String(input).includes('/vuln/scans?')) return json({ scans: held })
        if (/\/(license|secrets)\/scans(\?|$)/.test(String(input))) return json({ scans: [] })
        return base(input, init)
      }) as typeof fetch)
      const { wrapper } = await mountAt(url, true)
      await wrapper.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      document.body.querySelector<HTMLElement>('[data-testid=action-quarantine]')!.click()
      await flushPromises()

      const writes = sent().filter((c) => c.startsWith('POST'))
      expect(writes).toHaveLength(1)
      expect(writes[0]).toContain('s-own')
      const toast = useToastStore().queue.at(-1)!
      expect(toast.title).toBe('Scan quarantine of version stable lifted')
      expect(toast.description).toContain('another tag of the same image')

      // Undo takes back this release only, and not once someone decided on the scan again.
      laterDecision = true
      toast.action!.run()
      await flushPromises()
      const undo = fetchSpy.mock.calls.filter(([, init]) => init?.method === 'POST')
      expect(undo).toHaveLength(2)
      expect(String(undo[1]![0])).toContain('s-own')
      expect(JSON.parse(String(undo[1]![1]!.body))).toEqual({ quarantined: true, if_updated_at: 'released' })
      expect(useToastStore().queue.at(-1)).toMatchObject({ level: 'warning', title: 'Undo left newer changes in place' })
      wrapper.unmount()
    })

    it('offers Undo for the releases that landed when others failed', async () => {
      serveImage(SCANNED)
      const base = fetchSpy.getMockImplementation()!
      const held = [{ id: 's-ok', artifact_id: SCANNED, quarantined: true }, { id: 's-raced', artifact_id: SCANNED, quarantined: true }]
      fetchSpy.mockImplementation((async (input: string, init?: RequestInit) => {
        if (init?.method === 'POST') {
          if (String(input).includes('s-raced')) return json({ error: 'changed', code: 'scan_changed' }, 409)
          return json({ ...held[0], quarantined: false, updated_at: 'released' })
        }
        if (String(input).includes('/vuln/scans?')) return json({ scans: held })
        if (/\/(license|secrets)\/scans(\?|$)/.test(String(input))) return json({ scans: [] })
        return base(input, init)
      }) as typeof fetch)
      const { wrapper } = await mountAt(url, true)
      await wrapper.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      document.body.querySelector<HTMLElement>('[data-testid=action-quarantine]')!.click()
      await flushPromises()

      const toast = useToastStore().queue.at(-1)!
      expect(toast.level).toBe('error')
      expect(toast.action?.label).toBe('Undo')

      // Undo puts back only the release that landed.
      toast.action!.run()
      await flushPromises()
      const undo = fetchSpy.mock.calls.filter(([, init]) => init?.method === 'POST').slice(2)
      expect(undo).toHaveLength(1)
      expect(String(undo[0]![0])).toContain('s-ok')
      expect(JSON.parse(String(undo[0]![1]!.body))).toEqual({ quarantined: true, if_updated_at: 'released' })
      wrapper.unmount()
    })

    it('reports what an Undo left alone when some of its writes also failed', async () => {
      serveImage(SCANNED)
      const base = fetchSpy.getMockImplementation()!
      const held = ['s-back', 's-decided', 's-broken'].map((id) => ({ id, artifact_id: SCANNED, quarantined: true }))
      let undoing = false
      fetchSpy.mockImplementation((async (input: string, init?: RequestInit) => {
        if (init?.method === 'POST') {
          const id = held.find((s) => String(input).includes(s.id))!.id
          if (undoing && id === 's-decided') return json({ error: 'changed', code: 'scan_changed' }, 409)
          if (undoing && id === 's-broken') return json({ error: 'boom', code: 'internal' }, 500)
          return json({ id, artifact_id: SCANNED, quarantined: undoing, updated_at: `released-${id}` })
        }
        if (String(input).includes('/vuln/scans?')) return json({ scans: held })
        if (/\/(license|secrets)\/scans(\?|$)/.test(String(input))) return json({ scans: [] })
        return base(input, init)
      }) as typeof fetch)
      const { wrapper } = await mountAt(url, true)
      await wrapper.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      document.body.querySelector<HTMLElement>('[data-testid=action-quarantine]')!.click()
      await flushPromises()

      undoing = true
      useToastStore().queue.at(-1)!.action!.run()
      await flushPromises()
      const toasts = useToastStore().queue
      expect(toasts.at(-1)).toMatchObject({
        level: 'error',
        title: 'Quarantine changed for 1 scan results, 1 failed, 1 left alone because they changed since',
      })
      // The error path still ends the report: no kept warning or success after it.
      expect(toasts.filter((t) => t.title === 'Undo left newer changes in place')).toHaveLength(0)
      wrapper.unmount()
    })

    it('is the normal page while the tag still points to the digest', async () => {
      serveImage(SCANNED)
      const { wrapper } = await mountAt(url, true)
      expect(wrapper.find('[data-testid=badge-tag-moved]').exists()).toBe(false)
      expect(wrapper.find('[data-testid=badge-quarantined]').exists()).toBe(true)
      expect(await menuHas(wrapper, 'action-quarantine')).toBe(true)
      wrapper.unmount()
    })
  })

  it('says so when the package or the version does not exist', async () => {
    serve({ write: false, delete: false, manage: false, admin: false })
    const missingVersion = await mountAt('/repos/web/packages/@acme/widget/versions/9.9.9')
    expect(missingVersion.wrapper.text()).toContain('Version not found')
    missingVersion.wrapper.unmount()
    fetchSpy.mockRestore()
    serve({ write: false, delete: false, manage: false, admin: false }, [])
    const missingPackage = await mountAt('/repos/web/packages/@acme/widget')
    expect(missingPackage.wrapper.text()).toContain('Package not found')
    missingPackage.wrapper.unmount()
  })

  it('deletes every file of the version after confirmation', async () => {
    serve({ write: true, delete: true, manage: true, admin: true })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget', true)
    await wrapper.get('[data-testid=artifact-menu]').trigger('click')
    await flushPromises()
    document.body.querySelector<HTMLElement>('[data-testid=action-delete]')!.click()
    await flushPromises()
    expect(sent().some((c) => c.startsWith('DELETE'))).toBe(false)
    const confirm = [...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Delete version').pop()!
    confirm.click()
    await flushPromises()
    const deletes = sent().filter((c) => c.startsWith('DELETE'))
    expect(deletes.sort()).toEqual(['DELETE /api/v1/repositories/web/packages/f-new-amd64', 'DELETE /api/v1/repositories/web/packages/f-new-arm64'])
    wrapper.unmount()
  })

  it('can finish a delete after one of its requests failed', async () => {
    serve({ write: true, delete: true, manage: true, admin: true })
    const answer = fetchSpy.getMockImplementation()!
    const gone = new Set<string>()
    let failing = true
    fetchSpy.mockImplementation(async (input, init) => {
      const url = String(input)
      if (init?.method === 'DELETE') {
        const id = url.split('/').at(-1)!
        if (gone.has(id)) return json({ error: 'not found' }, 404)
        if (failing && id === 'f-new-arm64') return json({ error: 'boom' }, 500)
        gone.add(id)
        return new Response(null, { status: 204 })
      }
      if (url.startsWith('/api/v1/repositories/web/packages?')) {
        const packages = PACKAGES.filter((p) => !gone.has(p.id))
        return json({ packages, total: packages.length })
      }
      return answer(input, init)
    })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget', true)
    const removeVersion = async (): Promise<string[]> => {
      const before = sent().length
      await wrapper.get('[data-testid=artifact-menu]').trigger('click')
      await flushPromises()
      document.body.querySelector<HTMLElement>('[data-testid=action-delete]')!.click()
      await flushPromises()
      ;[...document.body.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Delete version').pop()!.click()
      await flushPromises()
      return sent().slice(before)
    }
    const first = await removeVersion()
    expect(first.filter((c) => c.startsWith('DELETE'))).toHaveLength(2)
    // The list is read again, so the retry knows what is left.
    expect(first.some((c) => c.startsWith('GET /api/v1/repositories/web/packages?'))).toBe(true)
    failing = false
    const second = await removeVersion()
    expect(second.filter((c) => c.startsWith('DELETE'))).toEqual(['DELETE /api/v1/repositories/web/packages/f-new-arm64'])
    wrapper.unmount()
  })

  it('lets a writer edit properties in a drawer and saves only the change', async () => {
    serve({ write: true, delete: false, manage: false, admin: false })
    const { wrapper } = await mountAt('/repos/web/packages/@acme/widget')
    expect(wrapper.text()).toContain('stable')
    await wrapper.get('[data-testid=props-edit]').trigger('click')
    await flushPromises()
    const value = document.body.querySelector('input[aria-label="Property 1 value"]') as HTMLInputElement
    value.value = 'beta'
    value.dispatchEvent(new Event('input'))
    const save = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Save properties')!
    save.click()
    await flushPromises()
    const patch = fetchSpy.mock.calls.find((c) => (c[1] as RequestInit | undefined)?.method === 'PATCH')
    expect(String(patch![0])).toBe('/api/v1/repositories/web/artifacts/f-new-amd64/properties')
    expect(JSON.parse(String((patch![1] as RequestInit).body))).toEqual({ properties: { channel: 'beta' } })
    expect(wrapper.text()).toContain('beta')
    wrapper.unmount()
  })
})
