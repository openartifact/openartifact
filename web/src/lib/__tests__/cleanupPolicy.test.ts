// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import {
  cleanupFormFrom,
  cleanupFormValid,
  cleanupPayload,
  cleanupPolicyFromApi,
  emptyCleanupForm,
  cleanupPatternValid,
} from '../cleanupPolicy'

describe('cleanup policy helpers', () => {
  it('derives the type from which rule is set', () => {
    const byCount = cleanupPolicyFromApi({ id: '1', name: 'a', enabled: true, keep_last_n: 5, keep_since_days: null, created_at: 't' })
    expect(byCount).toMatchObject({ type: 'keep-last-n', keep_count: 5, keep_days: undefined })
    const byAge = cleanupPolicyFromApi({ id: '2', name: 'b', enabled: false, keep_last_n: null, keep_since_days: 30, last_run_at: null, created_at: 't' })
    expect(byAge).toMatchObject({ type: 'keep-by-age', keep_days: 30, keep_count: undefined, last_run_at: undefined })
  })

  it('validates the rule of the selected type only', () => {
    const f = emptyCleanupForm()
    expect(cleanupFormValid(f)).toBe(false)
    f.name = 'x'
    expect(cleanupFormValid(f)).toBe(true)
    f.keep_count = 0
    expect(cleanupFormValid(f)).toBe(false)
    f.type = 'keep-by-age'
    expect(cleanupFormValid(f)).toBe(true)
    f.keep_days = undefined
    expect(cleanupFormValid(f)).toBe(false)
    expect(cleanupFormValid({ ...f, name: '  ', keep_days: 3 })).toBe(false)
  })

  it('sends the rule of the selected type and null for the other, so an update clears it', () => {
    const f = { ...emptyCleanupForm(), name: 'n', keep_count: 4, keep_days: 9 }
    expect(cleanupPayload(f)).toEqual({ name: 'n', enabled: true, name_pattern: '', keep_last_n: 4, keep_since_days: null, keep_downloaded_since_days: null })
    expect(cleanupPayload({ ...f, type: 'keep-by-age', enabled: false })).toEqual({ name: 'n', enabled: false, name_pattern: '', keep_since_days: 9, keep_last_n: null, keep_downloaded_since_days: null })
  })

  it('round-trips a policy into a form', () => {
    const view = cleanupPolicyFromApi({ id: '1', name: 'a', enabled: true, keep_last_n: 5, created_at: 't' })
    expect(cleanupFormFrom(view)).toEqual({ name: 'a', type: 'keep-last-n', keep_count: 5, keep_days: undefined, name_pattern: '', enabled: true })
  })

  it('keeps the name pattern of a stored policy through an edit', () => {
    const view = cleanupPolicyFromApi({ id: '1', name: 'a', enabled: true, keep_last_n: 5, name_pattern: '^app-', created_at: 't' })
    const form = cleanupFormFrom(view)
    expect(form.name_pattern).toBe('^app-')
    expect(cleanupPayload(form)).toMatchObject({ name_pattern: '^app-' })
  })

  it('validates the pattern like the server (RE2): compiles, no lookaround or backreference', () => {
    for (const ok of ['', '^app-', '(?i)^App', '(?P<n>a+)', '[[:alpha:]]+', '^a\\.b$', '\\Aabc\\z', 'a\\\\1']) {
      expect(cleanupPatternValid(ok)).toBe(true)
    }
    for (const bad of ['(unclosed', '[a-', '*a', 'a(?=b)', '(?<!x)y', '(a)\\1']) {
      expect(cleanupPatternValid(bad)).toBe(false)
    }
    expect(cleanupFormValid({ ...emptyCleanupForm(), name: 'x', name_pattern: '(' })).toBe(false)
  })

  it('keeps the download window of a policy through an edit, alone or combined', () => {
    const only = cleanupFormFrom(cleanupPolicyFromApi({ id: '1', name: 'a', enabled: true, keep_downloaded_since_days: 90, created_at: 't' }))
    expect(only.type).toBe('keep-downloaded')
    expect(cleanupPayload(only)).toMatchObject({ keep_last_n: null, keep_since_days: null, keep_downloaded_since_days: 90 })

    const combined = cleanupFormFrom(
      cleanupPolicyFromApi({ id: '2', name: 'b', enabled: true, keep_last_n: 3, keep_downloaded_since_days: 30, created_at: 't' }),
    )
    expect(cleanupPayload(combined)).toMatchObject({ keep_last_n: 3, keep_downloaded_since_days: 30 })
    expect(cleanupPayload({ ...combined, download_days: '' as unknown as number })).toMatchObject({ keep_downloaded_since_days: null })
  })

  it('requires the window for a download policy and rejects a non-positive one anywhere', () => {
    const f = { ...emptyCleanupForm(), name: 'x', type: 'keep-downloaded' as const }
    expect(cleanupFormValid(f)).toBe(false)
    expect(cleanupFormValid({ ...f, download_days: 7 })).toBe(true)
    expect(cleanupFormValid({ ...f, type: 'keep-last-n', download_days: 0 })).toBe(false)
  })
})

describe('cleanup form edge cases', () => {
  it('keeps the age rule of a policy that combines it with a count', () => {
    const form = cleanupFormFrom(
      cleanupPolicyFromApi({ id: 'p', name: 'p', enabled: true, keep_last_n: 3, keep_since_days: 60, keep_downloaded_since_days: 30, created_at: '' })
    )
    expect(cleanupPayload(form)).toMatchObject({ keep_last_n: 3, keep_since_days: 60, keep_downloaded_since_days: 30 })
  })

  it('lets the age rule of a count policy be changed or cleared, and refuses an unusable one', () => {
    const form = cleanupFormFrom(cleanupPolicyFromApi({ id: 'p', name: 'p', enabled: true, keep_last_n: 3, keep_since_days: 60, created_at: '' }))
    expect(cleanupPayload({ ...form, combined_days: 90 })).toMatchObject({ keep_last_n: 3, keep_since_days: 90 })
    // A cleared number input holds ''.
    const cleared = { ...form, combined_days: '' as unknown as number }
    expect(cleanupFormValid(cleared)).toBe(true)
    expect(cleanupPayload(cleared)).toMatchObject({ keep_last_n: 3, keep_since_days: null })
    for (const bad of [0, -1, 1.5]) {
      expect(cleanupFormValid({ ...form, combined_days: bad })).toBe(false)
      expect(cleanupFormValid({ ...form, type: 'keep-by-age', combined_days: bad })).toBe(true)
    }
  })

  it('refuses fractional values', () => {
    const form = { ...emptyCleanupForm(), name: 'p', type: 'keep-downloaded' as const, download_days: 1.5 }
    expect(cleanupFormValid(form)).toBe(false)
  })
})
