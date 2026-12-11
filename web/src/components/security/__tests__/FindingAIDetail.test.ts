// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import FindingAIDetail from '../FindingAIDetail.vue'
import type { SecurityFinding } from '../../../api/security'
import { t } from '../../../i18n'

const FINDING = { id: 'f1', type: 'ai', repository: 'libs', artifact_id: 'a1' } as SecurityFinding

const json = (body: unknown, status: number): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

describe('FindingAIDetail', () => {
  it('words a 501 feature_unavailable as "not part of this build", not as a failed load', async () => {
    spyOn(globalThis, 'fetch').mockImplementation((async () =>
      json({ error: 'AI analysis is not compiled into this build (built with -tags noai)', code: 'feature_unavailable' }, 501)) as never)
    const w = mount(FindingAIDetail, { props: { finding: FINDING, canAct: true }, global: { plugins: [createPinia()] } })
    await flushPromises()
    expect(w.get('[role="alert"]').text()).toBe(t('security.ai.unavailable'))
    w.unmount()
  })

  it('does not refresh a running analysis while the tab is hidden, and refreshes again once shown', async () => {
    const fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async () => json({ artifact_id: 'a1', status: 'processing' }, 200)) as never)
    const timerSpy = spyOn(globalThis, 'setTimeout')
    const w = mount(FindingAIDetail, { props: { finding: FINDING, canAct: true }, global: { plugins: [createPinia()] } })
    await flushPromises()
    const tick = () => (timerSpy.mock.calls.filter((c) => c[1] === 4000).at(-1)![0] as () => void)()
    const loads = fetchSpy.mock.calls.length

    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    tick()
    await flushPromises()
    expect(fetchSpy.mock.calls.length).toBe(loads)

    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' })
    tick()
    await flushPromises()
    expect(fetchSpy.mock.calls.length).toBe(loads + 1)
    w.unmount()
  })

  // A refresh timer left running after unmount fires seconds later, into whichever test runs then, and
  // makes its fetch spy see a request for an artifact it knows nothing about.
  it('leaves no refresh timer behind when a hidden tab reschedules the refresh and the drawer closes', async () => {
    spyOn(globalThis, 'fetch').mockImplementation((async () => json({ artifact_id: 'a1', status: 'processing' }, 200)) as never)
    const started = new Set<unknown>()
    const cleared = new Set<unknown>()
    const realSet = globalThis.setTimeout
    const realClear = globalThis.clearTimeout
    const timerSpy = spyOn(globalThis, 'setTimeout').mockImplementation(((fn: () => void, ms?: number, ...rest: unknown[]) => {
      const handle = realSet(fn, ms, ...rest)
      if (ms === 4000) started.add(handle)
      return handle
    }) as never)
    spyOn(globalThis, 'clearTimeout').mockImplementation(((handle: never) => {
      cleared.add(handle)
      realClear(handle)
    }) as never)

    const w = mount(FindingAIDetail, { props: { finding: FINDING, canAct: true }, global: { plugins: [createPinia()] } })
    await flushPromises()
    expect(started.size).toBe(1)
    const [pending] = [...started]

    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    // The refresh timer fires while the tab is hidden: it asks again after the next interval.
    ;(timerSpy.mock.calls.filter((c) => c[1] === 4000).at(-1)![0] as () => void)()
    await flushPromises()
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' })
    w.unmount()

    expect([...started].filter((h) => !cleared.has(h))).toEqual([])
    realClear(pending as never)
  })

  it('still shows the server message for any other failure', async () => {
    spyOn(globalThis, 'fetch').mockImplementation((async () => json({ error: 'database down', code: 'internal_error' }, 500)) as never)
    const w = mount(FindingAIDetail, { props: { finding: FINDING, canAct: true }, global: { plugins: [createPinia()] } })
    await flushPromises()
    expect(w.get('[role="alert"]').text()).toBe('database down')
    w.unmount()
  })
})
