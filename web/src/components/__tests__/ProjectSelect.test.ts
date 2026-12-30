// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import ProjectSelect from '../ProjectSelect.vue'
import { useSessionStore, type User } from '../../stores/session'

describe('ProjectSelect', () => {
  it('reports a failed project list instead of saying the user maintains none', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    useSessionStore().user = { id: 'u', username: 'ann' } as User
    spyOn(globalThis, 'fetch').mockImplementation((async () => new Response('{"error":"boom"}', { status: 500 })) as unknown as typeof fetch)
    const w = mount(ProjectSelect, { props: { id: 'p' }, global: { plugins: [pinia] } })
    await flushPromises()

    expect(w.find('[data-testid="projects-failed"]').text()).toContain('boom')
    expect(w.text()).not.toContain('You do not maintain any project')
  })
})
