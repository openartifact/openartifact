// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { mount } from '@vue/test-utils'
import BundleChecksTable from '../BundleChecksTable.vue'
import type { BundleCheck } from '../../../api/bundles'
import { formatDateTime } from '../../../lib/datetime'

const DAY_MS = 86_400_000
const at = (ms: number): string => new Date(Date.now() + ms).toISOString()
const check = (name: string, expires_at?: string): BundleCheck =>
  ({ name, status: 'success', summary: '', reported_by: 'ci', updated_at: at(-5 * DAY_MS), expires_at }) as BundleCheck

describe('BundleChecksTable', () => {
  it('counts down to a coming expiry and shows how long ago a past one was', () => {
    const coming = at(30 * DAY_MS)
    const wrapper = mount(BundleChecksTable, {
      props: { checks: [check('scan', coming), check('license', at(-2 * DAY_MS)), check('tests')] },
    })
    const row = (name: string) => wrapper.findAll('tbody tr').find((r) => r.text().includes(name))!

    expect(row('scan').text()).toContain('in 30d')
    expect(row('scan').text()).not.toContain('just now')
    expect(row('scan').find(`time[datetime="${coming}"]`).attributes('title')).toBe(formatDateTime(coming))

    expect(row('license').text()).toContain('2d')
    expect(row('license').text()).not.toContain('in 2d')
    expect(row('tests').text()).toContain('—')
  })
})
