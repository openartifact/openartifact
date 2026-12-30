// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import ArtifactPropertiesDrawer from '../ArtifactPropertiesDrawer.vue'

describe('ArtifactPropertiesDrawer', () => {
  it('keeps the properties that arrived after the form opened', async () => {
    const methods: string[] = []
    spyOn(globalThis, 'fetch').mockImplementation((async (_: RequestInfo | URL, init?: RequestInit) => {
      methods.push(init?.method ?? 'GET')
      return new Response('{}', { status: 200 })
    }) as typeof fetch)
    const w = mount(ArtifactPropertiesDrawer, {
      props: { open: true, repo: 'r', artifactId: 'a', label: 'f', properties: {} },
      attachTo: document.body,
    })
    await w.setProps({ properties: { team: 'core' } })
    document.body.querySelector<HTMLFormElement>('#artifact-props-form')!.dispatchEvent(new Event('submit', { cancelable: true }))
    await flushPromises()

    expect(methods).not.toContain('DELETE')
    expect(w.emitted('saved')![0]).toEqual([{ team: 'core' }])
    w.unmount()
  })
})
