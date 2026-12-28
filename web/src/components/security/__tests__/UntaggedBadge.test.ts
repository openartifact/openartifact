// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, it } from 'bun:test'
import { mount } from '@vue/test-utils'
import { activeTooltip } from '../../../lib/tooltip'
import UntaggedBadge from '../UntaggedBadge.vue'

it('explains itself on keyboard focus', async () => {
  const w = mount(UntaggedBadge, { attachTo: document.body })
  w.element.matches = () => true // happy-dom has no :focus-visible
  await w.trigger('focusin')
  expect(activeTooltip.value?.text).toContain('No tag points to this image')
  expect(w.attributes('tabindex')).toBe('0')
  w.unmount()
  expect(activeTooltip.value).toBeNull()
})
