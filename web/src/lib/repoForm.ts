// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Form model shared by the repository create drawer and the repository settings
// tab: validation, request bodies and the one-line summaries of the collapsed rows.

import type { Repository } from '../api/repositories'
import { presignModeOf, presignValueOf, type PresignMode } from '../api/repositories'
import { SYSTEM_PROJECT_NAME } from '../api/projects'
import type { FormatId } from './formats'
import { toBytes, splitBytes, formatBytes, type SizeUnit } from './quota'
import { parseRetentionInput } from './trash'
import { federationAvailable, groupDeployAvailable, type RepoType } from './repoTypes'
import { t, tp, tpn } from '../i18n'
import { urlLines } from './proxySettings'
import type { UpstreamProxyFields, UpstreamProxyMode } from './upstreamProxy'

export interface RepoForm {
  name: string
  description: string
  format: FormatId
  type: RepoType
  isPublic: boolean
  /** Project name; '' is the built-in system project. */
  project: string
  upstreamUrl: string
  upstreamUsername: string
  /** Where the upstream publishes its signing keys (deb proxy), one URL per line. */
  upstreamKeyUrls: string
  /** Write-only: empty keeps the stored secret on update. */
  upstreamPassword: string
  /** Upstream forward proxy (global administrators; custom mode carries the URL and credentials). */
  proxyMode: UpstreamProxyMode
  proxyUrl: string
  proxyUsername: string
  proxyPassword: string
  /** Ordered member repository names (group). */
  members: string[]
  /** Hosted member a publish through the group is served by (group); '' is none. */
  deployTarget: string
  /** Trash retention in days as typed; '' is the server default. */
  retentionDays: string
  /** Storage quota as typed (create only); '' is unlimited. */
  quotaValue: string
  quotaUnit: SizeUnit
  immutableReleases: boolean
  signPackages: boolean
  honourQuayExpiry: boolean
  allowFullUnpublish: boolean
  retainCachedFiles: boolean
  /** Proxy cache retention in days as typed; '' is off. */
  cacheMaxAgeDays: string
  cacheMaxIdleDays: string
  skipMetadataOnlyFindings: boolean
  npmAuditUpstream: boolean
  mergeProxyVersions: boolean
  loginChallenge: boolean
  federated: boolean
  presign: PresignMode
}

/** Only a raw proxy can keep every cached file for good. */
export function retainable(type: RepoType, format: string): boolean {
  return type === 'proxy' && format === 'raw'
}

/** Only a Maven proxy can cache a version as a descriptor (.pom) alone, so only there is a finding of one to skip. */
export function metadataOnlyFindable(type: RepoType, format: string): boolean {
  return type === 'proxy' && format === 'maven'
}

/** Only an npm proxy has an upstream registry that answers `npm audit`. */
export function auditForwardable(type: RepoType, format: string): boolean {
  return type === 'proxy' && format === 'npm'
}

/** Only a hosted npm repository can lift the 72-hour unpublish limit. */
export function fullUnpublishable(type: RepoType, format: string): boolean {
  return type === 'hosted' && format === 'npm'
}

export function emptyRepoForm(overrides: Partial<RepoForm> = {}): RepoForm {
  return {
    name: '',
    description: '',
    format: 'docker',
    type: 'hosted',
    isPublic: false,
    project: '',
    upstreamUrl: '',
    upstreamUsername: '',
    upstreamKeyUrls: '',
    upstreamPassword: '',
    proxyMode: 'inherit',
    proxyUrl: '',
    proxyUsername: '',
    proxyPassword: '',
    members: [],
    deployTarget: '',
    retentionDays: '',
    quotaValue: '',
    quotaUnit: 'GB',
    immutableReleases: false,
    signPackages: false,
    honourQuayExpiry: false,
    allowFullUnpublish: false,
    retainCachedFiles: false,
    cacheMaxAgeDays: '',
    cacheMaxIdleDays: '',
    skipMetadataOnlyFindings: false,
    npmAuditUpstream: false,
    mergeProxyVersions: false,
    loginChallenge: false,
    federated: false,
    presign: 'inherit',
    ...overrides,
  }
}

/** Edit form seeded from a repository. */
export function repoFormFrom(r: Repository): RepoForm {
  return emptyRepoForm({
    name: r.name,
    description: r.description ?? '',
    format: r.format as FormatId,
    type: r.repo_type ?? 'hosted',
    isPublic: r.public ?? false,
    project: r.project && r.project !== SYSTEM_PROJECT_NAME ? r.project : '',
    members: [...(r.member_repos ?? [])],
    deployTarget: r.deploy_target ?? '',
    retentionDays: r.trash_retention_days == null ? '' : String(r.trash_retention_days),
    immutableReleases: r.immutable_releases ?? false,
    signPackages: r.sign_packages ?? false,
    honourQuayExpiry: r.honour_quay_expiry ?? false,
    allowFullUnpublish: r.allow_full_unpublish ?? false,
    retainCachedFiles: r.retain_cached_files ?? false,
    cacheMaxAgeDays: r.cache_max_age_days == null ? '' : String(r.cache_max_age_days),
    cacheMaxIdleDays: r.cache_max_idle_days == null ? '' : String(r.cache_max_idle_days),
    skipMetadataOnlyFindings: r.skip_metadata_only_findings ?? false,
    npmAuditUpstream: r.npm_audit_upstream ?? false,
    mergeProxyVersions: r.merge_proxy_versions ?? false,
    loginChallenge: r.login_challenge ?? false,
    federated: r.federated ?? false,
    presign: presignModeOf(r),
  })
}

const NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/

/** Why the name is not acceptable ('' when it is, or while still empty). Mirrors the server rule plus the project prefix. */
export function nameError(name: string, prefix: string): string {
  const n = name.trim()
  if (n === '') return ''
  if (!NAME_RE.test(n)) return t('repos.new.nameHint')
  if (!n.startsWith(prefix)) return `${t('repos.project.prefix')} "${prefix}"`
  return ''
}

export function nameValid(name: string, prefix: string): boolean {
  const n = name.trim()
  return NAME_RE.test(n) && n.startsWith(prefix)
}

/** Retention error text ('' when the input is empty or a whole number of days). */
export function retentionError(raw: string): string {
  return parseRetentionInput(raw) === undefined ? t('repos.settings.trashRetentionInvalid') : ''
}

/** Days of a cache retention input; null when empty (off) or not valid. */
export function cacheDaysOf(raw: string | number): number | null {
  // A number input's v-model yields a number.
  const n = String(raw).trim() === '' ? 0 : Number(raw)
  return Number.isInteger(n) && n >= 1 && n <= 36500 ? n : null
}

/** Cache retention error text ('' when the input is empty or a valid number of days). */
export function cacheDaysError(raw: string | number): string {
  return String(raw).trim() === '' || cacheDaysOf(raw) !== null ? '' : t('repos.settings.cacheDaysInvalid')
}

/** The server refuses cache retention together with keeping cached files for good. */
export function retentionConflicts(form: RepoForm): boolean {
  return (
    retainable(form.type, form.format) &&
    form.retainCachedFiles &&
    (cacheDaysOf(form.cacheMaxAgeDays) !== null || cacheDaysOf(form.cacheMaxIdleDays) !== null)
  )
}

/** Quota in bytes from the typed value; 0 is unlimited. */
export function quotaBytesOf(form: Pick<RepoForm, 'quotaValue' | 'quotaUnit'>): number {
  const n = Number(form.quotaValue)
  return Number.isFinite(n) ? toBytes(n, form.quotaUnit) : 0
}

export function formValid(form: RepoForm, prefix: string, upstreamRequired: boolean): boolean {
  if (!nameValid(form.name, prefix)) return false
  if (retentionError(form.retentionDays) !== '') return false
  if (form.quotaValue !== '' && !(Number(form.quotaValue) >= 0)) return false
  if (form.type === 'proxy' && (cacheDaysError(form.cacheMaxAgeDays) !== '' || cacheDaysError(form.cacheMaxIdleDays) !== '')) return false
  if (retentionConflicts(form)) return false
  if (form.type === 'proxy' && upstreamRequired && form.upstreamUrl.trim() === '') return false
  if (form.type === 'proxy' && form.proxyMode === 'custom' && form.proxyUrl.trim() === '') return false
  return true
}

type CreateBody = Partial<Repository> & { upstream_password?: string } & UpstreamProxyFields

/** Body of POST /repositories (and of the project-scoped create). */
export function buildCreateBody(form: RepoForm, ctx: { isAdmin: boolean }): CreateBody {
  const retention = parseRetentionInput(form.retentionDays)
  return {
    name: form.name.trim(),
    format: form.format,
    public: form.isPublic,
    description: form.description.trim(),
    repo_type: form.type,
    ...(retention !== undefined && retention !== null ? { trash_retention_days: retention } : {}),
    ...(form.immutableReleases ? { immutable_releases: true } : {}),
    ...(form.type === 'hosted' && form.format === 'rpm' && form.signPackages ? { sign_packages: true } : {}),
    ...(form.type === 'hosted' && form.format === 'docker' && form.honourQuayExpiry ? { honour_quay_expiry: true } : {}),
    ...(fullUnpublishable(form.type, form.format) && form.allowFullUnpublish ? { allow_full_unpublish: true } : {}),
    ...(retainable(form.type, form.format) && form.retainCachedFiles ? { retain_cached_files: true } : {}),
    ...(form.type === 'proxy' && cacheDaysOf(form.cacheMaxAgeDays) !== null ? { cache_max_age_days: cacheDaysOf(form.cacheMaxAgeDays) } : {}),
    ...(form.type === 'proxy' && cacheDaysOf(form.cacheMaxIdleDays) !== null ? { cache_max_idle_days: cacheDaysOf(form.cacheMaxIdleDays) } : {}),
    ...(metadataOnlyFindable(form.type, form.format) && form.skipMetadataOnlyFindings ? { skip_metadata_only_findings: true } : {}),
    ...(auditForwardable(form.type, form.format) && form.npmAuditUpstream ? { npm_audit_upstream: true } : {}),
    ...(form.type === 'group' && ctx.isAdmin && form.mergeProxyVersions ? { merge_proxy_versions: true } : {}),
    ...(form.type === 'group' && form.loginChallenge ? { login_challenge: true } : {}),
    ...(federationAvailable(form.type, form.format) && form.federated ? { federated: true } : {}),
    ...(form.project && ctx.isAdmin ? { project: form.project } : {}),
    ...(form.type === 'proxy'
      ? {
          upstream_url: form.upstreamUrl.trim() || undefined,
          upstream_username: form.upstreamUsername || undefined,
          upstream_password: form.upstreamPassword || undefined,
          ...(form.format === 'deb' && urlLines(form.upstreamKeyUrls).length > 0 ? { upstream_key_urls: urlLines(form.upstreamKeyUrls) } : {}),
        }
      : {}),
    // Global administrators only: a delegated actor sending these gets a 403.
    ...(form.type === 'proxy' && ctx.isAdmin && form.proxyMode !== 'inherit'
      ? form.proxyMode === 'custom'
        ? {
            upstream_proxy_mode: 'custom' as const,
            upstream_proxy_url: form.proxyUrl.trim(),
            upstream_proxy_username: form.proxyUsername || undefined,
            upstream_proxy_password: form.proxyPassword || undefined,
          }
        : { upstream_proxy_mode: form.proxyMode }
      : {}),
    ...(form.type === 'group' ? { member_repos: form.members } : {}),
    ...(form.type === 'group' && groupDeployAvailable(form.format) && form.deployTarget !== '' ? { deploy_target: form.deployTarget } : {}),
  }
}

/** Body of PATCH /repository/{name}: only what the repository's type and the caller's role allow. A proxy's upstream is edited by `ProxySettingsForm`. */
export function buildUpdateBody(form: RepoForm, repo: Repository, ctx: { isAdmin: boolean }): CreateBody {
  const type = repo.repo_type ?? 'hosted'
  return {
    description: form.description,
    public: form.isPublic,
    presign_downloads: presignValueOf(form.presign),
    // Explicit null resets to the server default.
    trash_retention_days: parseRetentionInput(form.retentionDays) ?? null,
    immutable_releases: form.immutableReleases,
    // The API answers 403 to non-admins that send these, so only admins send them.
    ...(type === 'hosted' && repo.format === 'rpm' ? { sign_packages: form.signPackages } : {}),
    ...(type === 'hosted' && repo.format === 'docker' ? { honour_quay_expiry: form.honourQuayExpiry } : {}),
    // Only when changed: a form loaded before someone turned it off must not turn it on again.
    ...(fullUnpublishable(type, repo.format) && form.allowFullUnpublish !== (repo.allow_full_unpublish ?? false)
      ? { allow_full_unpublish: form.allowFullUnpublish }
      : {}),
    ...(retainable(type, repo.format) ? { retain_cached_files: form.retainCachedFiles } : {}),
    // Explicit null switches a setting off.
    ...(type === 'proxy' ? { cache_max_age_days: cacheDaysOf(form.cacheMaxAgeDays), cache_max_idle_days: cacheDaysOf(form.cacheMaxIdleDays) } : {}),
    ...(metadataOnlyFindable(type, repo.format) ? { skip_metadata_only_findings: form.skipMetadataOnlyFindings } : {}),
    ...(auditForwardable(type, repo.format) ? { npm_audit_upstream: form.npmAuditUpstream } : {}),
    ...(type === 'group' && ctx.isAdmin ? { merge_proxy_versions: form.mergeProxyVersions } : {}),
    ...(type === 'group' && form.loginChallenge !== (repo.login_challenge ?? false) ? { login_challenge: form.loginChallenge } : {}),
    // '' clears the target.
    ...(type === 'group' && groupDeployAvailable(repo.format) ? { deploy_target: form.deployTarget } : {}),
    ...(ctx.isAdmin && form.project !== (repo.project === SYSTEM_PROJECT_NAME ? '' : (repo.project ?? ''))
      ? { project: form.project || SYSTEM_PROJECT_NAME }
      : {}),
  }
}

// ---- one-line summaries of the collapsed rows ----

export function typeSummary(form: Pick<RepoForm, 'type'>): string {
  return t(`repos.new.type.${form.type}` as 'repos.new.type.hosted')
}

export function visibilitySummary(form: Pick<RepoForm, 'isPublic'>): string {
  return form.isPublic ? t('rl.vis.public') : t('rl.vis.private')
}

export function projectSummary(form: Pick<RepoForm, 'project'>): string {
  return form.project || t('rl.project.system')
}

export function retentionSummary(form: RepoForm, showQuota: boolean): string {
  const days = parseRetentionInput(form.retentionDays)
  const retention =
    days === undefined || days === null
      ? t('rl.retention.default')
      : days === 0
        ? t('rl.retention.none')
        : tpn('rl.retention.days', days)
  const parts = [retention]
  if (showQuota) {
    const bytes = quotaBytesOf(form)
    parts.push(bytes > 0 ? tp('rl.quota.limit', { size: formatBytes(bytes) }) : t('rl.quota.unlimited'))
  }
  if (form.type === 'proxy') {
    const age = cacheDaysOf(form.cacheMaxAgeDays)
    const idle = cacheDaysOf(form.cacheMaxIdleDays)
    if (age !== null) parts.push(tpn('rl.cache.age', age))
    if (idle !== null) parts.push(tpn('rl.cache.idle', idle))
  }
  return parts.join(' · ')
}

export function policiesSummary(form: RepoForm): string {
  const parts: string[] = []
  if (form.type === 'hosted' && form.format === 'rpm') parts.push(form.signPackages ? t('rl.policies.signed') : t('rl.policies.unsigned'))
  if (retainable(form.type, form.format) && form.retainCachedFiles) parts.push(t('rl.policies.retained'))
  if (metadataOnlyFindable(form.type, form.format) && form.skipMetadataOnlyFindings) parts.push(t('rl.policies.skipMetadataOnly'))
  if (auditForwardable(form.type, form.format) && form.npmAuditUpstream) parts.push(t('rl.policies.npmAuditUpstream'))
  if (fullUnpublishable(form.type, form.format) && form.allowFullUnpublish) parts.push(t('rl.policies.fullUnpublish'))
  parts.push(form.immutableReleases ? t('rl.policies.immutable') : t('rl.policies.mutable'))
  if (federationAvailable(form.type, form.format) && form.federated) parts.push(t('rl.policies.federated'))
  return parts.join(' · ')
}

export function upstreamSummary(form: Pick<RepoForm, 'upstreamUrl' | 'upstreamUsername'>, required: boolean): string {
  if (form.upstreamUrl.trim() === '') return t(required ? 'rl.upstream.needed' : 'rl.upstream.default')
  return form.upstreamUsername ? `${form.upstreamUrl.trim()} · ${form.upstreamUsername}` : form.upstreamUrl.trim()
}

export function membersSummary(form: Pick<RepoForm, 'members'>): string {
  return form.members.length === 0 ? t('rl.members.none') : tpn('rl.members.count', form.members.length)
}

/** Quota seeded into an input pair from a byte limit (settings quota editor). */
export function quotaInputOf(bytes: number | undefined): Pick<RepoForm, 'quotaValue' | 'quotaUnit'> {
  if (!bytes || bytes <= 0) return { quotaValue: '', quotaUnit: 'GB' }
  const s = splitBytes(bytes)
  return { quotaValue: String(s.value), quotaUnit: s.unit }
}
