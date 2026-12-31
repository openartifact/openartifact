// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pure helpers shared by the quota screens: byte formatting, the size unit
// picker and the usage bar colour.

import { formatNumber } from './intl'

export const SIZE_UNITS = [
  { label: 'MB', bytes: 1024 ** 2 },
  { label: 'GB', bytes: 1024 ** 3 },
  { label: 'TB', bytes: 1024 ** 4 },
] as const

export type SizeUnit = (typeof SIZE_UNITS)[number]['label']

const ONE_DECIMAL = { minimumFractionDigits: 1, maximumFractionDigits: 1 } as const

/** A percentage or ratio with one decimal in the active language ("12.5" / "12,5"). */
export function formatOneDecimal(n: number): string {
  return formatNumber(n, ONE_DECIMAL)
}

/** Human readable size, one decimal from KB upwards, written for the active language. */
export function formatBytes(bytes: number): string {
  if (bytes >= 1024 ** 4) return `${formatOneDecimal(bytes / 1024 ** 4)} TB`
  if (bytes >= 1024 ** 3) return `${formatOneDecimal(bytes / 1024 ** 3)} GB`
  if (bytes >= 1024 ** 2) return `${formatOneDecimal(bytes / 1024 ** 2)} MB`
  if (bytes >= 1024) return `${formatOneDecimal(bytes / 1024)} KB`
  return `${formatNumber(bytes)} B`
}

/** {@link formatBytes}, or an em dash for a missing or zero size. */
export function formatBytesOrDash(bytes: number | null | undefined): string {
  return bytes ? formatBytes(bytes) : '—'
}

/** Prefills editable size fields without changing the byte limit when they are saved. */
export function splitBytes(bytes: number): { value: number; unit: SizeUnit } {
  if (!(bytes > 0)) return { value: 0, unit: 'GB' }
  const units = [...SIZE_UNITS].reverse().filter((u) => bytes >= u.bytes)
  // Prefer a short value in the largest unit that round-trips exactly.
  for (const unit of units) {
    const value = Number((bytes / unit.bytes).toFixed(2))
    if (toBytes(value, unit.label) === bytes) return { value, unit: unit.label }
  }
  // The units are powers of two: keep the exact quotient if a short value would lose bytes.
  const unit = units[0] ?? SIZE_UNITS[0]
  return { value: bytes / unit.bytes, unit: unit.label }
}

/** Inverse of {@link splitBytes}; an empty or non-positive value means unlimited (0). */
export function toBytes(value: number | null | undefined, unit: SizeUnit): number {
  if (!value || value <= 0) return 0
  const u = SIZE_UNITS.find((s) => s.label === unit) ?? SIZE_UNITS[1]
  return Math.round(value * u.bytes)
}

type UsageLevel = 'ok' | 'warn' | 'full'

/**
 * Level of a usage bar: `full` at 100 % or more, `warn` from the warn
 * threshold (0 or missing disables the warning level), otherwise `ok`.
 */
export function usageLevel(percent: number, warnThreshold?: number): UsageLevel {
  if (percent >= 100) return 'full'
  if (warnThreshold && warnThreshold > 0 && percent >= warnThreshold) return 'warn'
  return 'ok'
}

const LEVEL_CLASS: Record<UsageLevel, string> = { ok: 'bg-success', warn: 'bg-warning', full: 'bg-danger' }

/** Tailwind background class of a usage bar. */
export function usageBarClass(percent: number, warnThreshold?: number): string {
  return LEVEL_CLASS[usageLevel(percent, warnThreshold)]
}

/** Percentage of `used` against `limit`; 0 when there is no limit. */
export function percentOf(used: number | undefined, limit: number | undefined): number {
  if (!limit || limit <= 0) return 0
  return ((used ?? 0) / limit) * 100
}
