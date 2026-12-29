// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Shared by the repository and the project cleanup screens: the UI view of a
// policy, the edit form and the request body. The two scopes use the same
// wire shape.

/** A policy as the API returns it (repository or project scope). */
export interface ApiCleanupPolicy {
  id: string
  name: string
  enabled: boolean
  keep_last_n?: number | null
  keep_since_days?: number | null
  keep_downloaded_since_days?: number | null
  name_pattern?: string | null
  last_run_at?: string | null
  last_run_deleted?: number | null
  last_run_error?: string | null
  created_at: string
}

export type CleanupPolicyType = 'keep-last-n' | 'keep-by-age' | 'keep-downloaded'

export interface CleanupPolicyView {
  id: string
  name: string
  type: CleanupPolicyType
  keep_count?: number
  keep_days?: number
  /** Versions downloaded in the last N days are kept; combines with the rule of the type. */
  download_days?: number
  name_pattern: string
  enabled: boolean
  last_run_at?: string
  /** Versions the last run removed; it may have removed some and failed on others. */
  last_run_deleted?: number
  last_run_error?: string
  created_at: string
}

export interface CleanupPolicyForm {
  name: string
  type: CleanupPolicyType
  keep_count: number | undefined
  keep_days: number | undefined
  /** Required for `keep-downloaded`, optional (also keep) for the other types. */
  download_days: number | undefined
  /** Optional age rule of a count policy: versions created in the last N days are kept too. Ignored for the other types. */
  combined_days?: number
  /** Regular expression a package name must match for the rule to apply; empty means every package. */
  name_pattern: string
  enabled: boolean
}

export function cleanupPolicyFromApi(p: ApiCleanupPolicy): CleanupPolicyView {
  return {
    id: p.id,
    name: p.name,
    type: p.keep_last_n != null ? 'keep-last-n' : p.keep_since_days == null && p.keep_downloaded_since_days != null ? 'keep-downloaded' : 'keep-by-age',
    keep_count: p.keep_last_n ?? undefined,
    keep_days: p.keep_since_days ?? undefined,
    download_days: p.keep_downloaded_since_days ?? undefined,
    name_pattern: p.name_pattern ?? '',
    enabled: p.enabled,
    last_run_at: p.last_run_at ?? undefined,
    last_run_deleted: p.last_run_deleted ?? undefined,
    last_run_error: p.last_run_error || undefined,
    created_at: p.created_at,
  }
}

export function emptyCleanupForm(): CleanupPolicyForm {
  return { name: '', type: 'keep-last-n', keep_count: 10, keep_days: 30, download_days: undefined, name_pattern: '', enabled: true }
}

export function cleanupFormFrom(p: CleanupPolicyView): CleanupPolicyForm {
  return {
    name: p.name,
    type: p.type,
    keep_count: p.keep_count,
    keep_days: p.keep_days,
    download_days: p.download_days,
    combined_days: p.type === 'keep-last-n' ? p.keep_days : undefined,
    name_pattern: p.name_pattern,
    enabled: p.enabled,
  }
}

/**
 * True when `pattern` compiles as a regular expression. The server compiles it with
 * Go's RE2 (`regexp.Compile`), the browser with JavaScript's engine; the few RE2-only
 * spellings (leading inline flags, `(?P<name>`, `\A`, `\z`, POSIX classes) are
 * rewritten first so a pattern the server accepts is not refused here, and lookaround
 * and backreferences, which only JavaScript accepts, are refused.
 */
export function cleanupPatternValid(pattern: string): boolean {
  if (pattern === '') return true
  // RE2 has no lookaround and no backreferences; JavaScript accepts both.
  if (/\(\?<?[=!]|(^|[^\\])(\\\\)*\\[1-9]/.test(pattern)) return false
  const js = pattern
    .replace(/^\(\?[imsU]+\)/, '')
    .replace(/\(\?P</g, '(?<')
    .replace(/\\A/g, '^')
    .replace(/\\z/g, '$')
    .replace(/\[:\^?\w+:\]/g, 'a-z')
  try {
    new RegExp(js)
    return true
  } catch {
    return false
  }
}

/** The value of an optional number field; null when left empty (a cleared number input holds ''). */
function optionalDays(days: number | undefined): number | null {
  return typeof days === 'number' ? days : null
}

/** The age rule the form sends: required for `keep-by-age`, optional next to a count. */
function ageDays(f: CleanupPolicyForm): number | null {
  if (f.type === 'keep-downloaded') return null
  return optionalDays(f.type === 'keep-by-age' ? f.keep_days : f.combined_days)
}

/** True when the rule of the selected type has a usable value and the name pattern compiles (what the server evaluates). */
export function cleanupRuleValid(f: CleanupPolicyForm): boolean {
  const age = ageDays(f)
  const downloads = optionalDays(f.download_days)
  const positive = (n: number | null | undefined) => Number.isInteger(n) && (n as number) > 0
  const value = f.type === 'keep-downloaded' ? downloads !== null : f.type === 'keep-by-age' ? age !== null : positive(f.keep_count)
  return value && [age, downloads].every((n) => n === null || positive(n)) && cleanupPatternValid(f.name_pattern)
}

export function cleanupFormValid(f: CleanupPolicyForm): boolean {
  return f.name.trim() !== '' && cleanupRuleValid(f)
}

/**
 * Request body for create and update: the rule of the selected type is sent and the others are sent as
 * null, which makes an update clear them (an absent key keeps the stored value), with the name pattern.
 * The download window goes along with every type, an age rule also with a count.
 */
export function cleanupPayload(f: CleanupPolicyForm): Record<string, unknown> {
  // name_pattern is always sent: an update replaces it, so an empty one clears it.
  return {
    name: f.name,
    enabled: f.enabled,
    name_pattern: f.name_pattern,
    keep_last_n: f.type === 'keep-last-n' ? f.keep_count : null,
    keep_since_days: ageDays(f),
    keep_downloaded_since_days: optionalDays(f.download_days),
  }
}
