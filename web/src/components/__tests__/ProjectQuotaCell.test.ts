// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { mount } from '@vue/test-utils'
import ProjectQuotaCell from '../ProjectQuotaCell.vue'

const GB = 1024 ** 3

describe('ProjectQuotaCell', () => {
  it('shows the cache size of a project that only has proxies', () => {
    const wrapper = mount(ProjectQuotaCell, { props: { usage: { size_bytes: 0, cache_size_bytes: 3 * GB } } })
    expect(wrapper.text()).toContain('3.0 GB')
  })

  it('keeps the cache out of the quota bar', () => {
    const wrapper = mount(ProjectQuotaCell, { props: { usage: { size_bytes: GB, cache_size_bytes: 3 * GB }, quota: { limit_bytes: 2 * GB } } })
    expect(wrapper.find('[data-testid="project-stored-size"]').text()).toBe('4.0 GB')
    expect(wrapper.text()).toContain('1.0 GB of 2.0 GB')
    expect(wrapper.find('[role="progressbar"]').attributes('aria-valuenow')).toBe('50')
  })
})
