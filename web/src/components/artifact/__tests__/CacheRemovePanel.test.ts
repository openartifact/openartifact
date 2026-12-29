// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import CacheRemovePanel from '../CacheRemovePanel.vue'
import ConfirmDialog from '../../ConfirmDialog.vue'

async function mountPanel(cacheVersion?: { package: string; version: string }) {
  const calls: { method: string; url: string }[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ method: init?.method ?? 'GET', url: String(input) })
    return new Response(JSON.stringify({ files: 2, bytes: 10 }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  }) as typeof fetch)
  const pinia = createPinia()
  setActivePinia(pinia)
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { render: () => null } }] })
  await router.push('/start')
  const wrapper = mount(CacheRemovePanel, {
    props: { repo: 'npm-proxy', id: 'f1', fileName: 'a-1.0.0.tgz', cacheVersion },
    global: { plugins: [pinia, router] },
  })
  return { wrapper, calls, router }
}

describe('CacheRemovePanel', () => {
  it('removes the file only after confirming, then returns to the packages', async () => {
    const { wrapper, calls, router } = await mountPanel()
    expect(wrapper.find('[data-testid="cache-remove-version"]').exists()).toBe(false)
    await wrapper.find('[data-testid="cache-remove-file"]').trigger('click')
    expect(calls).toEqual([])
    wrapper.findComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(calls).toEqual([{ method: 'DELETE', url: '/api/v1/repositories/npm-proxy/proxy-cache/f1' }])
    expect(router.currentRoute.value.path).toBe('/repos/npm-proxy')
  })

  it('removes every cached file of the version', async () => {
    const { wrapper, calls } = await mountPanel({ package: '@scope/a', version: '1.0.0' })
    await wrapper.find('[data-testid="cache-remove-version"]').trigger('click')
    wrapper.findComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(calls).toEqual([{ method: 'DELETE', url: '/api/v1/repositories/npm-proxy/proxy-cache?package=%40scope%2Fa&version=1.0.0' }])
  })
})
