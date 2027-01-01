// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import UpstreamKeyCheck from '../UpstreamKeyCheck.vue'

const URL_12 = 'https://example.org/12.asc'
const URL_13 = 'https://example.org/13.asc'
const FINGERPRINT = '9DC858229FC7DD38854AE2D88D81803C0EBFCD88'

async function check(body: unknown, status = 200) {
  const paths: string[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
    paths.push(new URL(String(input), 'http://localhost').pathname)
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
  }) as unknown as typeof fetch)
  const w = mount(UpstreamKeyCheck, { props: { repo: 'debian', urls: [URL_12, URL_13] } })
  await flushPromises()
  return { w, paths }
}

const file = (url: string, status = 'valid', keys: unknown[] = [{ fingerprint: FINGERPRINT, user_id: 'Debian', status }]) => ({ url, status, keys })

describe('UpstreamKeyCheck', () => {
  it('shows valid keys under their URL and who signed each release, without a warning', async () => {
    const { w, paths } = await check({ status: 'valid', files: [file(URL_12), file(URL_13)], suites: [{ suite: 'bookworm', status: 'valid', signed_by: ['AB12'], missing_keys: ['CD34'] }] })
    expect(paths).toEqual(['/api/v1/repositories/debian/upstream-key'])
    expect(w.findAll('[data-testid="key-file"]').map((f) => f.text().includes(FINGERPRINT))).toEqual([true, true])
    expect(w.find('[data-testid="key-suite"]').text()).toContain('AB12')
    expect(w.text()).not.toContain('CD34')
    expect(w.find('[role="alert"]').exists()).toBe(false)
  })

  it('does not warn about keys that have nothing to be checked against yet', async () => {
    const { w } = await check({ status: 'unchecked', files: [file(URL_12), file(URL_13)], suites: [] })
    expect(w.find('[role="alert"]').exists()).toBe(false)
  })

  it.each(['expired', 'mismatch', 'unsupported', 'not_a_key', 'not_found', 'unreachable'])('warns when the result is %s', async (status) => {
    const { w } = await check({ status, files: [], suites: [] })
    expect(w.find('[role="alert"]').text()).toContain('Warning')
    expect(w.find('[role="alert"]').attributes('data-severity')).toBe('warning')
  })

  it('reports a revoked key as an error, and marks the key itself', async () => {
    const { w } = await check({ status: 'revoked', files: [file(URL_12), file(URL_13, 'revoked')], suites: [] })
    const alert = w.find('[role="alert"]')
    expect(alert.attributes('data-severity')).toBe('error')
    expect(alert.text()).toContain('Error')
    expect(w.findAll('[data-testid="key-file"]').map((f) => f.find('.text-danger').exists())).toEqual([false, true])
  })

  it('names the URL that has no key', async () => {
    const { w } = await check({ status: 'not_found', files: [file(URL_12), file(URL_13, 'not_found', [])], suites: [] })
    expect(w.findAll('[data-testid="key-file"]').map((f) => f.text().includes('404'))).toEqual([false, true])
  })

  it('names the keys a release is signed with when none is configured', async () => {
    const { w } = await check({
      status: 'mismatch',
      files: [file(URL_12)],
      suites: [{ suite: 'bookworm', status: 'valid', signed_by: ['AB12'] }, { suite: 'trixie', status: 'mismatch', missing_keys: ['CD34'] }],
    })
    expect(w.findAll('[data-testid="key-suite"]')[1]!.text()).toContain('CD34')
  })

  it('labels each release with its own status, also when no signer is known', async () => {
    const { w } = await check({
      status: 'revoked',
      files: [file(URL_12), file(URL_13, 'revoked')],
      suites: [
        { suite: 'bookworm', status: 'valid', signed_by: ['AB12'] },
        { suite: 'bullseye', status: 'expired' },
        { suite: 'trixie', status: 'mismatch' },
        { suite: 'buster', status: 'revoked' },
      ],
    })
    const labels = w.findAll('[data-testid="key-suite-status"]')
    expect(labels.map((l) => l.text())).toEqual(['valid', 'expired', 'no matching key', 'key revoked'])
    expect(labels.map((l) => l.attributes('data-severity'))).toEqual(['ok', 'warning', 'warning', 'error'])
    // The row itself takes no colour from the overall result.
    expect(w.findAll('[data-testid="key-suite"]').map((li) => li.classes('text-muted'))).toEqual([true, true, true, true])
    expect(w.findAll('[data-testid="key-suite"]')[0]!.text()).toContain('signed by AB12')
  })

  it.each([['incomplete', 'valid', false], ['mismatch', 'mismatch', true]])('says that releases were left out when the result is %s', async (status, suite, warns) => {
    const { w } = await check({ status, files: [file(URL_12)], suites: [{ suite: 'bookworm', status: suite }], incomplete: true })
    expect(w.find('[data-testid="key-incomplete"]').text()).toContain('Not every cached release')
    expect(w.find('[role="alert"]').exists()).toBe(warns)
    expect(w.text()).not.toContain('Every cached release')
  })

  it('still lists the URLs when the check itself failed', async () => {
    const { w } = await check({ error: { code: 'internal_error', message: 'x' } }, 500)
    expect(w.text()).toContain('could not be checked')
    expect(w.text()).toContain(URL_13)
  })
})
