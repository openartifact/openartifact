// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, spyOn, type Mock } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, h } from 'vue'
import ArtifactAttestationsTab from '../artifact/ArtifactAttestationsTab.vue'
import { useArtifact } from '../../composables/useArtifact'
import { t } from '../../i18n'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const HEX = 'c'.repeat(64)
const SUBJECT = `sha256:${HEX}`
const SIGNATURE = `sha256:${'d'.repeat(64)}`

let fetchSpy: Mock<typeof fetch>
/** The `image` and `subject` each attestations request asked for, by method and last path segment. */
let asked: [string, string | null, string | null][]

beforeEach(() => {
  asked = []
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(String(input), 'http://localhost')
    const image = url.searchParams.get('image')
    if (url.pathname === '/api/v1/repository/docker-demo') {
      return json({ name: 'docker-demo', format: 'docker', repo_type: 'hosted', permissions: { admin: true, maintain: true } })
    }
    if (url.pathname === '/api/v1/repositories/docker-demo/packages') {
      const names = ['docker-demo/app', 'docker-demo']
      const packages = names.map((name, i) => ({ id: `img-${i}`, name, version: '1.0', format: 'docker', filename: SUBJECT, sha256: HEX, created_at: '2026-02-01T00:00:00Z' }))
      return json({ packages, total: packages.length })
    }
    if (url.pathname.startsWith('/api/v1/repositories/docker-demo/packages/')) return json({ sha256: HEX })
    if (url.pathname.startsWith('/api/v1/repositories/docker-demo/attestations')) {
      asked.push([`${init?.method ?? 'GET'} ${decodeURIComponent(url.pathname.split('/').pop()!)}`, image, url.searchParams.get('subject')])
      if (url.pathname.endsWith('/reverify')) return json({ reverified: 1 })
      if (url.pathname.endsWith('/attestations')) {
        const rows = ['app', ''].map((name) => ({ digest: SIGNATURE, subject: SUBJECT, image: name, kind: 'signature', verified: true, created_at: '2026-02-01T00:00:00Z' }))
        return json({ attestations: rows.filter((row) => image === null || row.image === image) })
      }
      return json({ _type: 'https://in-toto.io/Statement/v1' })
    }
    return json({})
  })
})
afterEach(() => fetchSpy.mockRestore())

async function mountTab(pkg: string): Promise<VueWrapper> {
  setActivePinia(createPinia())
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: { template: '<div/>' } }] })
  await router.push('/')
  await router.isReady()
  const Host = defineComponent({
    setup() {
      useArtifact({ repo: () => 'docker-demo', pkg: () => pkg, version: () => '1.0' })
      return () => h(ArtifactAttestationsTab)
    },
  })
  const wrapper = mount(Host, { global: { plugins: [router] }, attachTo: document.body })
  await flushPromises()
  return wrapper
}

describe('ArtifactAttestationsTab', () => {
  it.each([
    ['docker-demo/app', 'app'],
    ['docker-demo', ''], // the default image has no name inside the repository
  ])('asks only for the attachments of %s', async (pkg, image) => {
    const w = await mountTab(pkg)
    expect(w.findAll(`button[aria-label^="${t('artifact.attestations.view')}"]`)).toHaveLength(1)
    await w.get('[data-testid=reverify]').trigger('click')
    await flushPromises()
    await w.get(`button[aria-label^="${t('artifact.attestations.view')}"]`).trigger('click')
    await flushPromises()
    expect(asked).toEqual([
      ['GET attestations', image, SUBJECT],
      ['POST reverify', image, SUBJECT],
      ['GET attestations', image, SUBJECT],
      [`GET ${SIGNATURE}`, image, SUBJECT],
    ])
    w.unmount()
  })
})
