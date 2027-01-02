// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pure logic of the trust policy form: the condition rows (a claim and its patterns as one text),
// the CI presets, and the mapping between the form and the API body.

import type { OidcCondition, OidcDiscovery, OidcPolicy, OidcPolicyInput, OidcTokenKind } from '../api/serviceAccounts'

/** The server accepts 1-16 conditions of 1-8 patterns each. */
export const MAX_CONDITIONS = 16
export const MAX_PATTERNS = 8

/** Exchanged tokens live 60 to 3600 seconds; the form speaks minutes, with decimals for a lifetime set through the API. */
export const MIN_TTL_MINUTES = 1
export const MAX_TTL_MINUTES = 60
export const DEFAULT_TTL_MINUTES = 15

export const NAME_PATTERN = /^[A-Za-z0-9._-]{1,64}$/

/** A claim name or a dotted path into nested claims (`kubernetes.io.namespace`): no empty segment. */
export const CLAIM_PATTERN = /^[A-Za-z0-9_:-]+(\.[A-Za-z0-9_:-]+)*$/
export const MAX_CLAIM_LENGTH = 64

/** How the issuer's signing keys are found; the server defines the three modes. */
export type DiscoveryMode = OidcDiscovery['mode']
export const DISCOVERY_MODES: readonly DiscoveryMode[] = ['anonymous', 'static', 'serviceaccount']

/** The kinds of token a policy can issue; deploy is the default and what a policy without a kind issues. */
export const TOKEN_KINDS: readonly OidcTokenKind[] = ['deploy', 'access']

/** One row of the conditions editor: the patterns stay free text until the form is submitted. */
export interface ConditionRow {
  claim: string
  patterns: string
  /** Patterns of the stored policy: a line that equals one is that pattern, also when it contains a comma. */
  stored?: readonly string[]
}

export type PresetId = 'github' | 'gitlab'

export interface Preset {
  id: PresetId
  issuer: string
  /** The claim that names the repository or project: a shared issuer is only accepted with a pattern on it. */
  claim: string
}

export const PRESETS: readonly Preset[] = [
  { id: 'github', issuer: 'https://token.actions.githubusercontent.com', claim: 'repository' },
  { id: 'gitlab', issuer: 'https://gitlab.com', claim: 'project_path' },
]

/** The preset an issuer URL belongs to, for the hint under the issuer field. */
export function presetOfIssuer(issuer: string): Preset | undefined {
  const url = issuer.trim().replace(/\/+$/, '')
  return PRESETS.find((p) => p.issuer === url)
}

/** Splits a pattern list typed one per line or separated by commas; blanks and repeats go. A line that is a `stored` pattern stays whole. */
export function parsePatterns(text: string, stored: readonly string[] = []): string[] {
  const seen = new Set<string>()
  for (const line of text.split('\n')) {
    for (const part of stored.includes(line.trim()) ? [line] : line.split(',')) {
      const pattern = part.trim()
      if (pattern) seen.add(pattern)
    }
  }
  return [...seen]
}

/** Patterns as the editor shows them: comma separated, or one per line when a pattern contains a comma itself. */
export function formatPatterns(patterns: readonly string[]): string {
  return patterns.join(patterns.some((p) => p.includes(',')) ? '\n' : ', ')
}

export const emptyRow = (): ConditionRow => ({ claim: '', patterns: '' })

export const rowsOf = (conditions: readonly OidcCondition[]): ConditionRow[] =>
  conditions.map((c) => ({ claim: c.claim, patterns: formatPatterns(c.patterns), stored: c.patterns }))

/** The row a preset starts with: its identity claim, pattern still to be filled in. */
export const presetRows = (preset: Preset): ConditionRow[] => [{ claim: preset.claim, patterns: '' }]

/** API conditions of the rows; a row with neither claim nor patterns is an unused blank and is dropped. */
export function conditionsOf(rows: readonly ConditionRow[]): OidcCondition[] {
  return rows
    .filter((r) => r.claim.trim() !== '' || r.patterns.trim() !== '')
    .map((r) => ({ claim: r.claim.trim(), patterns: parsePatterns(r.patterns, r.stored) }))
}

export interface PolicyForm {
  name: string
  issuer: string
  audience: string
  serviceAccountId: string
  ttlMinutes: number
  enabled: boolean
  rows: ConditionRow[]
  discoveryMode: DiscoveryMode
  /** The JWKS of the static mode, as typed. */
  jwks: string
  allowPrivateIssuer: boolean
  tokenKind: OidcTokenKind
}

export const blankForm = (serviceAccountId = ''): PolicyForm => ({
  name: '',
  issuer: '',
  audience: '',
  serviceAccountId,
  ttlMinutes: DEFAULT_TTL_MINUTES,
  enabled: true,
  rows: [emptyRow()],
  discoveryMode: 'anonymous',
  jwks: '',
  allowPrivateIssuer: false,
  tokenKind: 'deploy',
})

/** The form pre-filled for a preset: its issuer and identity claim row. */
export function presetForm(preset: Preset, serviceAccountId = ''): PolicyForm {
  return { ...blankForm(serviceAccountId), issuer: preset.issuer, rows: presetRows(preset) }
}

/** Two decimals tell every whole second apart, so an unchanged lifetime is sent back as it was stored. */
const secondsToMinutes = (seconds: number): number => Math.round((seconds / 60) * 100) / 100

export function formOf(policy: OidcPolicy): PolicyForm {
  return {
    name: policy.name ?? '',
    issuer: policy.issuer ?? '',
    audience: policy.audience ?? '',
    serviceAccountId: policy.service_account_id ?? '',
    ttlMinutes: secondsToMinutes(policy.token_ttl_seconds ?? DEFAULT_TTL_MINUTES * 60),
    enabled: policy.enabled ?? true,
    rows: policy.conditions?.length ? rowsOf(policy.conditions) : [emptyRow()],
    discoveryMode: policy.discovery?.mode ?? 'anonymous',
    jwks: policy.discovery?.jwks ? JSON.stringify(policy.discovery.jwks, null, 2) : '',
    allowPrivateIssuer: policy.allow_private_issuer ?? false,
    tokenKind: policy.token_kind ?? 'deploy',
  }
}

/** The JWKS text as an object, or null when it is not a JSON object. */
export function parseJwks(text: string): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(text)
    return parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null
  } catch {
    return null
  }
}

/** The discovery object of the body: the key set belongs to the static mode alone. */
function discoveryOf(form: PolicyForm): OidcDiscovery {
  if (form.discoveryMode !== 'static') return { mode: form.discoveryMode }
  return { mode: 'static', jwks: parseJwks(form.jwks) ?? {} }
}

export function inputOf(form: PolicyForm): OidcPolicyInput {
  return {
    name: form.name.trim(),
    issuer: form.issuer.trim(),
    audience: form.audience.trim(),
    conditions: conditionsOf(form.rows),
    service_account_id: form.serviceAccountId,
    token_ttl_seconds: Math.round(form.ttlMinutes * 60),
    enabled: form.enabled,
    discovery: discoveryOf(form),
    // The static mode contacts nobody, so the server refuses the switch there.
    allow_private_issuer: form.discoveryMode !== 'static' && form.allowPrivateIssuer,
    token_kind: form.tokenKind,
  }
}

export type PolicyProblem =
  | 'name'
  | 'issuer'
  | 'audience'
  | 'account'
  | 'ttl'
  | 'noConditions'
  | 'claim'
  | 'patterns'
  | 'tooManyPatterns'
  | 'jwks'

/**
 * The first thing wrong with the form that can be told without the server. Identity rules (a shared
 * issuer needs a pinned repository or project) stay with the server, whose message is shown as is.
 */
export function policyProblem(form: PolicyForm): PolicyProblem | null {
  const input = inputOf(form)
  if (!NAME_PATTERN.test(input.name)) return 'name'
  if (!/^https:\/\/\S+$/.test(input.issuer)) return 'issuer'
  if (!input.audience) return 'audience'
  if (!input.service_account_id) return 'account'
  if (!Number.isFinite(form.ttlMinutes) || form.ttlMinutes < MIN_TTL_MINUTES || form.ttlMinutes > MAX_TTL_MINUTES) return 'ttl'
  if (form.discoveryMode === 'static' && parseJwks(form.jwks) === null) return 'jwks'
  if (input.conditions.length === 0) return 'noConditions'
  for (const c of input.conditions) {
    if (!c.claim || c.claim.length > MAX_CLAIM_LENGTH || !CLAIM_PATTERN.test(c.claim)) return 'claim'
    if (c.patterns.length === 0) return 'patterns'
    if (c.patterns.length > MAX_PATTERNS) return 'tooManyPatterns'
  }
  return null
}
