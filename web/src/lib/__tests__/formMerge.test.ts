// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { keepEdits } from '../formMerge'

describe('keepEdits', () => {
  const initial = { name: 'a', members: ['x'], open: false }

  it('takes every value of the new record when nothing was edited', () => {
    const next = { name: 'b', members: ['x', 'y'], open: true }
    expect(keepEdits({ ...initial, members: ['x'] }, initial, next)).toEqual(next)
  })

  it('keeps edited fields only, lists included', () => {
    const next = { name: 'b', members: ['z'], open: true }
    expect(keepEdits({ ...initial, members: ['x', 'y'] }, initial, next)).toEqual({ name: 'b', members: ['x', 'y'], open: true })
  })
})
