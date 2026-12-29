// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach, type Mock } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import RepoDockerGcSection from '../RepoDockerGcSection.vue'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const report = (dryRun: boolean) => ({
  repository: 'r',
  dry_run: dryRun,
  grace_period_seconds: 86400,
  manifests_deleted: 1,
  blob_refs_deleted: 1,
  bytes_freed: 2048,
  failures: 0,
  manifests_missing_body: 0,
  manifests: [
    { image: 'app', digest: 'sha256:aaa', size: 1024 },
    { image: '', digest: 'sha256:ccc', size: 1024 },
  ],
  blobs: [{ digest: 'sha256:bbb', size: 1024 }],
  truncated: false,
})

let spy: Mock<typeof fetch>

afterEach(() => {
  spy?.mockRestore()
  document.body.innerHTML = ''
})

function render() {
  return mount(RepoDockerGcSection, { props: { repoName: 'r' }, global: { plugins: [createPinia()] }, attachTo: document.body })
}

const bodies = () => spy.mock.calls.map((c) => JSON.parse(String(c[1]?.body)) as unknown)

const dialogButton = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === label)

describe('RepoDockerGcSection', () => {
  it('offers the run only after a preview and deletes only once confirmed', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (_url, init) => json(report(String(init?.body).includes('true'))))
    const wrapper = render()
    expect(wrapper.find('[data-testid="gc-run"]').exists()).toBe(false)

    await wrapper.get('[data-testid="gc-preview"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="gc-report"]').text()).toContain('app@sha256:aaa')
    // The default image is listed under the repository name.
    expect(wrapper.find('[title="r@sha256:ccc"]').exists()).toBe(true)

    await wrapper.get('[data-testid="gc-run"]').trigger('click')
    await flushPromises()
    dialogButton('Cancel')!.click()
    await flushPromises()
    expect(bodies()).toEqual([{ dry_run: true }])

    await wrapper.get('[data-testid="gc-run"]').trigger('click')
    await flushPromises()
    dialogButton('Run garbage collection')!.click()
    await flushPromises()

    expect(bodies()).toEqual([{ dry_run: true }, { dry_run: false }])
    expect(wrapper.find('[data-testid="gc-sweeper"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="gc-run"]').exists()).toBe(false)
  })

  it('tells that expired images go too, tagged or not', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ ...report(true), manifests_expired: 1 }))
    const wrapper = render()
    await wrapper.get('[data-testid="gc-preview"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="gc-report"]').text()).toContain('Of these, expired1')

    await wrapper.get('[data-testid="gc-run"]').trigger('click')
    await flushPromises()
    expect(document.querySelector('[role="dialog"]')!.textContent).toContain('past their quay.expires-after time are deleted too, even when tagged')
  })

  it.each([
    ['a 409', async () => json({ error: 'busy', code: 'conflict' }, 409), 'already running'],
    ['a gateway timeout', async () => json({}, 504), 'Nothing was deleted'],
    ['a dropped connection', async () => Promise.reject(new TypeError('Failed to fetch')), 'Nothing was deleted'],
  ])('explains %s on a preview', async (_name, answer, text) => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(answer)
    const wrapper = render()
    await wrapper.get('[data-testid="gc-preview"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="gc-error"]').text()).toContain(text)
  })

  it('says a run without an answer may still be going on', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (_url, init) => {
      if (String(init?.body).includes('true')) return json(report(true))
      throw new TypeError('Failed to fetch')
    })
    const wrapper = render()
    await wrapper.get('[data-testid="gc-preview"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="gc-run"]').trigger('click')
    await flushPromises()
    dialogButton('Run garbage collection')!.click()
    await flushPromises()

    const text = wrapper.get('[data-testid="gc-error"]').text()
    expect(text).toContain('may still be going on')
    expect(text).not.toContain('Nothing was deleted')
  })

  // A preview deletes nothing and skips nothing; only the confirmed run can report skips.
  it.each([
    ['says when a run did not delete selected manifests', 3],
    ['says nothing when a run deleted all selected manifests', 0],
  ])('%s', async (_name, skipped) => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async (_url, init) => {
      const dryRun = String(init?.body).includes('true')
      return json({ ...report(dryRun), manifests_skipped: dryRun ? 0 : skipped })
    })
    const wrapper = render()
    await wrapper.get('[data-testid="gc-preview"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="gc-skipped"]').exists()).toBe(false)

    await wrapper.get('[data-testid="gc-run"]').trigger('click')
    await flushPromises()
    dialogButton('Run garbage collection')!.click()
    await flushPromises()

    expect(bodies()).toEqual([{ dry_run: true }, { dry_run: false }])
    expect(wrapper.get('[data-testid="gc-report"]').text().includes(`Manifests not deleted${skipped}`)).toBe(skipped > 0)
    expect(wrapper.find('[data-testid="gc-skipped"]').exists()).toBe(skipped > 0)
  })
})
