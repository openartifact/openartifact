// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { mount } from '@vue/test-utils'
import CleanupPolicyForm from '../CleanupPolicyForm.vue'
import { emptyCleanupForm } from '../../lib/cleanupPolicy'

const hasDownloads = (format?: string) =>
  mount(CleanupPolicyForm, { props: { modelValue: emptyCleanupForm(), format } }).find('#cleanup-download-days').exists()

describe('CleanupPolicyForm', () => {
  it('offers the download rule only where downloads are recorded', () => {
    for (const format of ['maven', 'npm', 'docker', 'pypi', undefined]) expect(hasDownloads(format)).toBe(true)
    for (const format of ['raw', 'helm', 'go']) expect(hasDownloads(format)).toBe(false)
  })

  it('shows the age rule of a count policy as an optional field', async () => {
    const modelValue = { ...emptyCleanupForm(), combined_days: 90 }
    const wrapper = mount(CleanupPolicyForm, { props: { modelValue, format: 'raw' } })
    const days = wrapper.find<HTMLInputElement>('#cleanup-combined-days')
    expect(days.element.value).toBe('90')
    await days.setValue('120')
    expect(modelValue.combined_days).toBe(120)

    const byAge = mount(CleanupPolicyForm, { props: { modelValue: { ...emptyCleanupForm(), type: 'keep-by-age' as const } } })
    expect(byAge.find('#cleanup-combined-days').exists()).toBe(false)
  })
})
