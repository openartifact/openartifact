// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { latestOnly } from '../latest'

describe('latestOnly', () => {
  it('accepts only the most recently started load', () => {
    const start = latestOnly()
    const first = start()
    expect(first()).toBe(true)
    const second = start()
    expect(first()).toBe(false)
    expect(second()).toBe(true)
  })
})
