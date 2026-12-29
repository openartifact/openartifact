// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, h } from 'vue'
import ArtifactSecurityTab from '../artifact/ArtifactSecurityTab.vue'
import { useArtifact } from '../../composables/useArtifact'
import { findingLink } from '../../lib/securityFindings'
import { useSessionStore, type User } from '../../stores/session'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const SCANNED = `sha256:${'a'.repeat(64)}`
const REPLACEMENT = `sha256:${'b'.repeat(64)}`
const scanOf = (id: string, digest: string) => ({
  id, artifact_id: digest, package_name: digest, package_version: '', scanner: 'osv', scan_status: 'completed', vulnerabilities: [], vuln_count: 0,
})

const SUMMARY = {
  scanned_at: '2026-02-01T00:00:00Z', quarantined: false, vuln: { critical: 0, high: 1, medium: 0, low: 0 },
  license: { violations: 0 }, secret: { count: 0 }, ai: { quarantine_recommended: 0, review_required: 0 },
}

/** The manifest the tag points to when the page loads. */
let current: string
let fetchSpy: Mock<typeof fetch>
const calls = (): string[] => fetchSpy.mock.calls.map((c) => String(c[0]))

beforeEach(() => {
  current = SCANNED
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    if (url === '/api/v1/repository/oci') return json({ name: 'oci', format: 'docker', repo_type: 'hosted', permissions: { admin: true } })
    if (url.startsWith('/api/v1/repositories/oci/packages?')) {
      const row = { id: 'tag-1', name: 'oci/team/api', version: 'stable', format: 'docker', filename: current, sha256: '', created_at: '2026-02-01T00:00:00Z' }
      return json({ packages: [row], total: 1 })
    }
    if (url.includes('/vuln/scans?')) {
      const ids = new URL(url, 'http://localhost').searchParams.getAll('artifact_id')
      return json({ scans: [scanOf('s-old', SCANNED), scanOf('s-new', REPLACEMENT)].filter((s) => ids.includes(s.artifact_id)) })
    }
    if (url.endsWith('/vuln/scans/s-old')) return json(scanOf('s-old', SCANNED))
    if (url.endsWith('/vuln/scans/s-new')) return json(scanOf('s-new', REPLACEMENT))
    if (url.includes('/security/summary')) return json(SUMMARY)
    return json({})
  })
})
afterEach(() => fetchSpy.mockRestore())

async function open(url: string): Promise<{ w: VueWrapper; go: (to: string) => Promise<void> }> {
  setActivePinia(createPinia())
  useSessionStore().user = { id: 'u', username: 'ada', is_admin: true } as User
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:all(.*)*', component: { template: '<div/>' } }] })
  await router.push(url)
  const Host = defineComponent({
    setup() {
      useArtifact({ repo: () => 'oci', pkg: () => 'oci/team/api', version: () => 'stable', digest: () => router.currentRoute.value.query.digest })
      return () => h(ArtifactSecurityTab)
    },
  })
  const w = mount(Host, { global: { plugins: [router] } })
  await flushPromises()
  return { w, go: async (to) => { await router.push(to); await flushPromises() } }
}

const link = findingLink({ repository: 'oci', package_name: 'oci/team/api', package_version: 'stable', artifact_id: SCANNED })
const moved = '[data-testid=sec-tag-moved]'

describe('ArtifactSecurityTab opened from an image finding', () => {
  it('shows the scan while the tag still points to its digest', async () => {
    const { w } = await open(link)
    expect(w.find(moved).exists()).toBe(false)
    expect(calls().some((c) => c.endsWith('/vuln/scans/s-old'))).toBe(true)
    // Only this artifact's scans are asked for, not the whole repository's.
    const lists = calls().filter((c) => c.includes('/vuln/scans?'))
    expect(lists.length).toBeGreaterThan(0)
    for (const url of lists) {
      const ids = new URL(url, 'http://localhost').searchParams.getAll('artifact_id')
      expect(ids).toContain(SCANNED)
      expect(ids).not.toContain(REPLACEMENT)
    }
    w.unmount()
  })

  it('does not show the scan of the image the tag was moved to', async () => {
    current = REPLACEMENT
    const { w, go } = await open(link)
    expect(w.get(moved).text()).toContain(SCANNED)
    expect(w.find('#artifact-sec-findings').exists()).toBe(false)
    expect(calls().some((c) => c.includes('/vuln/scans/'))).toBe(false)

    const back = new URL(w.get('[data-testid=sec-moved-finding]').attributes('href')!, 'http://localhost')
    expect(back.pathname).toBe('/security')
    expect(Object.fromEntries(back.searchParams)).toEqual({ repo: 'oci', q: SCANNED, tags: 'all' })

    // The current image is shown once the reader asks for it.
    await go(w.get('[data-testid=sec-moved-current]').attributes('href')!)
    expect(w.find(moved).exists()).toBe(false)
    expect(calls().some((c) => c.endsWith('/vuln/scans/s-new'))).toBe(true)
    w.unmount()
  })

  it('ignores a digest parameter that is not one', async () => {
    const { w } = await open('/x?tab=security&digest=latest')
    expect(w.find(moved).exists()).toBe(false)
    w.unmount()
  })
})
