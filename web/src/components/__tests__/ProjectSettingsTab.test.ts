// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, spyOn } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import ProjectSettingsTab from '../ProjectSettingsTab.vue'
import type { Project } from '../../api/projects'

const project = (over: Partial<Project> = {}): Project =>
  ({ id: 'p1', name: 'shop', display_name: 'Shop', description: 'old', my_role: 'owner', ...over }) as Project

function mountTab(p: Project): VueWrapper {
  const pinia = createPinia()
  setActivePinia(pinia)
  return mount(ProjectSettingsTab, {
    props: { project: p },
    global: {
      plugins: [pinia],
      // These sections have their own tests.
      stubs: { ProjectCleanupDefaults: true, ProjectPolicyDrawer: true, ProjectTokensLink: true, ConfirmDialog: true },
    },
  })
}

const description = (w: VueWrapper) => w.find('#project-description')
const value = (w: VueWrapper) => (description(w).element as HTMLTextAreaElement).value

afterEach(() => {
  document.body.innerHTML = ''
})

describe('ProjectSettingsTab', () => {
  it('keeps an edit when another section saved the same project, and takes the rest', async () => {
    const w = mountTab(project())
    await description(w).setValue('typed')
    await w.setProps({ project: project({ display_name: 'Shop 2' }) })
    expect(value(w)).toBe('typed')
    expect((w.find('#project-display-name').element as HTMLInputElement).value).toBe('Shop 2')
  })

  it('starts over for another project', async () => {
    const w = mountTab(project())
    await description(w).setValue('typed')
    await w.setProps({ project: project({ id: 'p2', name: 'tools', description: 'theirs' }) })
    expect(value(w)).toBe('theirs')
  })

  it('shows the stored value after its own save', async () => {
    const fetchSpy = spyOn(globalThis, 'fetch').mockImplementation((async () =>
      new Response(JSON.stringify(project({ description: 'typed' })), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })) as unknown as typeof fetch)
    const w = mountTab(project())
    await description(w).setValue(' typed ')
    await w.find('form').trigger('submit')
    await flushPromises()
    await w.setProps({ project: w.emitted('saved')![0]![0] as Project })
    expect(value(w)).toBe('typed')
    fetchSpy.mockRestore()
  })
})
