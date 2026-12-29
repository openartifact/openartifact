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
})
