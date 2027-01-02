// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { compareTimestamps, formatDate, formatDateTime, formatTimestamp, formatUtc, isExpired, timeAgo, timeUntil } from '../datetime'
import { formatDuration } from '../duration'

describe('datetime', () => {
  it('returns fallback for nullish/invalid', () => {
    expect(formatDate(null)).toBe('—')
    expect(formatDate(undefined, 'n/a')).toBe('n/a')
    expect(formatDate('garbage', 'x')).toBe('x')
    expect(formatDateTime('garbage')).toBe('—')
    expect(formatDateTime(null, 'never')).toBe('never')
  })
  it('formats valid ISO like Intl medium', () => {
    const iso = '2026-10-21T13:45:00Z'
    const d = new Date(iso)
    expect(formatDate(iso)).toBe(d.toLocaleDateString('en', { dateStyle: 'medium' }))
    expect(formatDateTime(iso)).toBe(d.toLocaleString('en', { dateStyle: 'medium', timeStyle: 'short' }))
  })
})

describe('formatDate with a plain date', () => {
  it.each(['America/New_York', 'UTC', 'Pacific/Auckland'])('keeps the calendar day in %s', (zone) => {
    const orig = process.env.TZ
    process.env.TZ = zone
    try {
      expect(formatDate('2026-12-24')).toBe('Dec 24, 2026')
      // An instant still reads in the viewer's zone.
      expect(formatDate('2026-12-24T03:00:00Z')).toBe(zone === 'America/New_York' ? 'Dec 23, 2026' : 'Dec 24, 2026')
    } finally {
      if (orig === undefined) delete process.env.TZ
      else process.env.TZ = orig
    }
  })
})

describe('formatting locale', () => {
  it('stays English when the browser language is it-IT', () => {
    const orig = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
    Object.defineProperty(globalThis, 'navigator', { value: { language: 'it-IT', languages: ['it-IT'] }, configurable: true })
    try {
      expect(formatDate('2026-10-21T13:45:00Z')).toBe('Oct 21, 2026')
      expect(formatDuration(3600)).toBe('1 hour')
      expect(formatDuration(60)).toBe('1 minute')
    } finally {
      if (orig) Object.defineProperty(globalThis, 'navigator', orig)
      else delete (globalThis as { navigator?: unknown }).navigator
    }
  })
})

describe('compareTimestamps', () => {
  it('orders RFC 3339 values by time when fractional seconds differ in length', () => {
    expect(compareTimestamps('2027-01-01T00:00:00.5Z', '2027-01-01T00:00:00Z')).toBeGreaterThan(0)
    expect(compareTimestamps('2027-01-01T00:00:00Z', '2027-01-01T00:00:00.5Z')).toBeLessThan(0)
    expect(compareTimestamps(undefined, '2027-01-01T00:00:00Z')).toBeLessThan(0)
  })
})

describe('formatTimestamp', () => {
  it('includes seconds and falls back like the other formatters', () => {
    const iso = '2026-10-21T13:45:12Z'
    expect(formatTimestamp(iso)).toBe(new Date(iso).toLocaleString('en', { dateStyle: 'medium', timeStyle: 'medium' }))
    expect(formatTimestamp(null)).toBe('—')
    expect(formatTimestamp('garbage', 'x')).toBe('x')
  })
})

describe('timeAgo', () => {
  const ago = (ms: number) => new Date(Date.now() - ms).toISOString()

  it('renders compact units', () => {
    expect(timeAgo(ago(10_000))).toBe('just now')
    expect(timeAgo(ago(5 * 60_000))).toBe('5m')
    expect(timeAgo(ago(3 * 3_600_000))).toBe('3h')
    expect(timeAgo(ago(2 * 86_400_000))).toBe('2d')
  })
  it('falls back for a missing or invalid value', () => {
    expect(timeAgo(undefined)).toBe('—')
    expect(timeAgo('garbage', { fallback: 'n/a' })).toBe('n/a')
  })
  it('switches to a date past maxDays', () => {
    const old = ago(10 * 86_400_000)
    expect(timeAgo(old, { maxDays: 7 })).toBe(formatDate(old))
    expect(timeAgo(ago(3 * 86_400_000), { maxDays: 7 })).toBe('3d')
  })
})

describe('isExpired', () => {
  it('is true only for a valid past timestamp', () => {
    expect(isExpired(new Date(Date.now() - 1000).toISOString())).toBe(true)
    expect(isExpired(new Date(Date.now() + 60_000).toISOString())).toBe(false)
    expect(isExpired(undefined)).toBe(false)
    expect(isExpired('')).toBe(false)
    expect(isExpired('garbage')).toBe(false)
  })
})

describe('formatUtc', () => {
  it('renders the instant in UTC whatever the offset it was written with', () => {
    expect(formatUtc('2026-03-05T23:30:00+02:00')).toBe('2026-03-05 21:30:00')
    expect(formatUtc('2026-03-05T21:30:00Z')).toBe('2026-03-05 21:30:00')
  })

  it('falls back for missing or invalid values', () => {
    expect(formatUtc(undefined)).toBe('—')
    expect(formatUtc('nope', 'n/a')).toBe('n/a')
  })
})

describe('timeUntil', () => {
  const from = (ms: number): string => new Date(Date.now() + ms).toISOString()
  it('counts down in the narrow unit of the span, rounding up', () => {
    expect(timeUntil(from(30 * 60_000 + 5_000))).toBe('in 31m')
    expect(timeUntil(from(3 * 3_600_000 - 5_000))).toBe('in 3h')
    expect(timeUntil(from(50 * 3_600_000))).toBe('in 3d')
  })
  it('is "any moment now" under a minute and once passed', () => {
    expect(timeUntil(from(20_000))).toBe('any moment now')
    expect(timeUntil(from(-3_600_000))).toBe('any moment now')
  })
  it('falls back for nothing', () => {
    expect(timeUntil(null)).toBe('—')
    expect(timeUntil('garbage', 'n/a')).toBe('n/a')
  })
})
