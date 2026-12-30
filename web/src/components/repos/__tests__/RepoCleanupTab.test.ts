// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach, type Mock } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import RepoCleanupTab from '../RepoCleanupTab.vue'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

let spy: Mock<typeof fetch>

afterEach(() => {
  spy?.mockRestore()
  document.body.innerHTML = ''
})

describe('RepoCleanupTab dry run', () => {
  it('lists what a run would remove without running the policy', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (url) =>
      String(url).endsWith('/dry-run')
        ? json({
            repository: 'r',
            format: 'maven',
            dry_run: true,
            rows: 1,
            truncated: false,
            items: [{ id: 'i1', name: 'org.a:lib', version: '1.0' }],
          })
        : json({ policies: [{ id: 'c1', name: 'keep-1', enabled: true, keep_count: 1, created_at: '2026-01-01T00:00:00Z' }] }),
    )
    const wrapper = mount(RepoCleanupTab, {
      props: { repoName: 'r' },
      global: { plugins: [createPinia()] },
      attachTo: document.body,
    })
    await flushPromises()
    await wrapper.find('[data-testid="action-dry-run"]').trigger('click')
    await flushPromises()

    expect(spy.mock.calls.some((c) => String(c[0]).endsWith('/cleanup-policies/c1/dry-run') && c[1]?.method === 'POST')).toBe(true)
    expect(spy.mock.calls.some((c) => String(c[0]).endsWith('/run'))).toBe(false)
    expect(document.querySelector('[data-testid="dryrun-item"]')?.textContent).toContain('org.a:lib')
  })
})

describe('RepoCleanupTab last run', () => {
  it('shows what the last run removed and its error, and neither for a policy that never ran', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () =>
      json({
        policies: [
          { id: 'c1', name: 'partial', enabled: true, keep_last_n: 1, created_at: '2026-01-01T00:00:00Z', last_run_at: '2026-01-02T00:00:00Z', last_run_deleted: 2, last_run_error: '1 of 3 selected rows could not be removed' },
          { id: 'c2', name: 'new', enabled: true, keep_last_n: 1, created_at: '2026-01-01T00:00:00Z' },
        ],
      }),
    )
    const wrapper = mount(RepoCleanupTab, { props: { repoName: 'r' }, global: { plugins: [createPinia()] }, attachTo: document.body })
    await flushPromises()
    const [partial, fresh] = wrapper.findAll('tbody tr')
    expect(partial.text()).toContain('Removed: 2')
    expect(partial.get('[data-testid="cleanup-run-error"]').text()).toBe('1 of 3 selected rows could not be removed')
    expect(fresh.text()).not.toContain('Removed')
    expect(fresh.find('[data-testid="cleanup-run-error"]').exists()).toBe(false)
  })
})

describe('RepoCleanupTab warning', () => {
  it('says that enabled policies delete on a schedule and point at the dry run and the trash', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ policies: [] }))
    const wrapper = mount(RepoCleanupTab, {
      props: { repoName: 'r' },
      global: { plugins: [createPinia()] },
      attachTo: document.body,
    })
    await flushPromises()
    const warning = wrapper.get('[data-testid="cleanup-warning"]').text()
    expect(warning).toContain('on its schedule')
    expect(warning).toContain('dry run')
    expect(warning).toContain('trash')
  })
})

describe('RepoCleanupTab load failure', () => {
  it('shows the error with a retry instead of "no policies"', async () => {
    let fail = true
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () =>
      fail ? json({ error: 'database error' }, 500) : json({ policies: [{ id: 'c1', name: 'keep-1', enabled: true, created_at: '2026-01-01T00:00:00Z' }] }),
    )
    const wrapper = mount(RepoCleanupTab, { props: { repoName: 'r' }, global: { plugins: [createPinia()] }, attachTo: document.body })
    await flushPromises()
    const block = wrapper.get('[data-state="error"]')
    expect(block.attributes('role')).toBe('alert')
    expect(wrapper.find('table').exists()).toBe(false)

    fail = false
    await block.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-state="error"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('keep-1')
  })
})
