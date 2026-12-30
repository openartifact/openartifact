// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import RepoMembersTab from '../RepoMembersTab.vue'

describe('RepoMembersTab', () => {
  it('keeps a late answer for the previous repository out of the list', async () => {
    let release = () => {}
    const held = new Promise<void>((r) => (release = r))
    const members = (name: string) => new Response(JSON.stringify({ members: [{ id: name, name, repo_type: 'hosted' }] }))
    spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
      if (!String(input).includes('/first/')) return members('of-second')
      await held
      return members('of-first')
    }) as typeof fetch)
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { render: () => null } }] })
    const w = mount(RepoMembersTab, { props: { repo: 'first' }, global: { plugins: [router] } })
    await w.setProps({ repo: 'second' })
    await flushPromises()
    release()
    await flushPromises()

    expect(w.text()).toContain('of-second')
    expect(w.text()).not.toContain('of-first')
  })
})
