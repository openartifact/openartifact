// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, it, expect } from 'bun:test'
import { setLocale } from '../../i18n'
import { formatBytes, percentOf, splitBytes, toBytes, usageBarClass, usageLevel } from '../quota'

describe('quota helpers', () => {
  afterEach(() => setLocale('en'))

  it('writes sizes with the decimal separator of the UI language', async () => {
    await setLocale('de')
    expect(formatBytes(2.5 * 1024 ** 2)).toBe('2,5 MB')
    expect(formatBytes(512)).toBe('512 B')
  })

  it('formats byte sizes', () => {
    expect(formatBytes(12)).toBe('12 B')
    expect(formatBytes(2048)).toBe('2.0 KB')
    expect(formatBytes(5 * 1024 ** 2)).toBe('5.0 MB')
    expect(formatBytes(3 * 1024 ** 3)).toBe('3.0 GB')
    expect(formatBytes(2 * 1024 ** 4)).toBe('2.0 TB')
  })

  it('splits a limit into the largest whole unit and back', () => {
    expect(splitBytes(0)).toEqual({ value: 0, unit: 'GB' })
    expect(splitBytes(512 * 1024 ** 2)).toEqual({ value: 512, unit: 'MB' })
    expect(splitBytes(1.5 * 1024 ** 3)).toEqual({ value: 1.5, unit: 'GB' })
    expect(splitBytes(2 * 1024 ** 4)).toEqual({ value: 2, unit: 'TB' })
    expect(toBytes(1.5, 'GB')).toBe(1.5 * 1024 ** 3)
    expect(toBytes(2, 'TB')).toBe(2 * 1024 ** 4)
  })

  it('round-trips byte limits without losing precision', () => {
    const MB = 1024 ** 2
    const GB = 1024 ** 3
    const TB = 1024 ** 4
    expect(splitBytes(1537 * MB)).toEqual({ value: 1537, unit: 'MB' })
    for (const bytes of [1, MB + 123, 1537 * MB, 10 * GB + 123, TB + 1, Number.MAX_SAFE_INTEGER]) {
      const split = splitBytes(bytes)
      expect(toBytes(split.value, split.unit)).toBe(bytes)
    }
  })

  it('treats an empty or non-positive size as unlimited', () => {
    expect(toBytes(0, 'GB')).toBe(0)
    expect(toBytes(undefined, 'GB')).toBe(0)
    expect(toBytes(null, 'GB')).toBe(0)
    expect(toBytes(-3, 'MB')).toBe(0)
  })

  it('levels usage against the warn threshold', () => {
    expect(usageLevel(10, 80)).toBe('ok')
    expect(usageLevel(80, 80)).toBe('warn')
    expect(usageLevel(99.9, 80)).toBe('warn')
    expect(usageLevel(100, 80)).toBe('full')
    expect(usageLevel(150, 0)).toBe('full')
    expect(usageLevel(95, 0)).toBe('ok')
    expect(usageLevel(95, undefined)).toBe('ok')
    expect(usageBarClass(90, 80)).toBe('bg-warning')
    expect(usageBarClass(100, 80)).toBe('bg-danger')
    expect(usageBarClass(1, 80)).toBe('bg-success')
  })

  it('computes a percentage only when a limit is set', () => {
    expect(percentOf(50, 200)).toBe(25)
    expect(percentOf(undefined, 200)).toBe(0)
    expect(percentOf(50, 0)).toBe(0)
    expect(percentOf(50, undefined)).toBe(0)
  })
})
