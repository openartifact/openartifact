// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import UserSsoLogin from '../UserSsoLogin.vue'

async function show(login: unknown, status = 200) {
  spyOn(globalThis, 'fetch').mockImplementation((async () => new Response(JSON.stringify({ login }), { status })) as never)
  const wrapper = mount(UserSsoLogin, { props: { userId: 'u1' } })
  await flushPromises()
  return wrapper
}

const login = { provider_slug: 'entra', signed_in_at: '2026-12-22T10:00:00Z', claim_present: true, total: 2, groups: [{ name: 'guid-1', local_group: 'devs' }, { name: 'CORP-ops' }] }

describe('UserSsoLogin', () => {
  it('shows what each group was mapped to', async () => {
    const rows = (await show(login)).findAll('li').map((li) => li.text())
    expect(rows[0]).toContain('devs')
    expect(rows[1]).toContain('Not mapped')
  })

  it('says when no group matched, when none was sent and how many are not listed', async () => {
    const none = await show({ ...login, total: 300, groups: [{ name: 'CORP-ops' }] })
    expect(none.text()).toContain('None of these groups is mapped')
    expect(none.text()).toContain('+299')
    expect((await show({ ...login, claim_present: false, total: 0, groups: [] })).text()).toContain('sent no groups')
  })

  it('is empty for a user who never signed in through SSO, and reports a failure', async () => {
    expect((await show(null)).text()).toBe('')
    expect((await show(null, 500)).get('[role="alert"]').text()).toContain('Failed')
  })
})
