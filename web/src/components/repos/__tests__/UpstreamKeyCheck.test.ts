// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import UpstreamKeyCheck from '../UpstreamKeyCheck.vue'

const FINGERPRINT = '9DC858229FC7DD38854AE2D88D81803C0EBFCD88'

async function check(body: unknown, status = 200) {
  const paths: string[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
    paths.push(new URL(String(input), 'http://localhost').pathname)
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
  }) as unknown as typeof fetch)
  const w = mount(UpstreamKeyCheck, { props: { repo: 'docker-apt', url: 'https://example.org/gpg' } })
  await flushPromises()
  return { w, paths }
}

describe('UpstreamKeyCheck', () => {
  it('shows a valid key with its fingerprint and no warning', async () => {
    const { w, paths } = await check({ status: 'valid', keys: [{ fingerprint: FINGERPRINT, user_id: 'Docker', status: 'valid' }], suites: [{ suite: 'bookworm', status: 'valid' }] })
    expect(paths).toEqual(['/api/v1/repositories/docker-apt/upstream-key'])
    expect(w.text()).toContain(FINGERPRINT)
    expect(w.find('[role="alert"]').exists()).toBe(false)
  })

  it('does not warn about a key that has nothing to be checked against yet', async () => {
    const { w } = await check({ status: 'unchecked', keys: [{ fingerprint: FINGERPRINT, status: 'valid' }], suites: [] })
    expect(w.find('[role="alert"]').exists()).toBe(false)
  })

  it.each(['expired', 'mismatch', 'unsupported', 'not_a_key', 'not_found', 'unreachable'])('warns about a key that is %s', async (status) => {
    const { w } = await check({ status, keys: [], suites: [] })
    expect(w.find('[role="alert"]').text()).toContain('Warning')
    expect(w.find('[role="alert"]').attributes('data-severity')).toBe('warning')
  })

  it('reports a revoked key as an error, and marks the key itself', async () => {
    const { w } = await check({ status: 'revoked', keys: [{ fingerprint: FINGERPRINT, status: 'revoked' }], suites: [] })
    const alert = w.find('[role="alert"]')
    expect(alert.attributes('data-severity')).toBe('error')
    expect(alert.text()).toContain('Error')
    expect(w.findAll('.text-danger')).toHaveLength(2)
  })

  it('names the suites the key did not sign', async () => {
    const { w } = await check({ status: 'mismatch', keys: [], suites: [{ suite: 'bookworm', status: 'valid' }, { suite: 'trixie', status: 'mismatch' }] })
    expect(w.text()).toContain('trixie')
    expect(w.text()).not.toContain('bookworm')
  })

  it('says so when the check itself failed', async () => {
    const { w } = await check({ error: { code: 'internal_error', message: 'x' } }, 500)
    expect(w.text()).toContain('could not be checked')
  })
})
