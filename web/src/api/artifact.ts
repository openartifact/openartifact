// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError, request } from './client'
import type { ActivityEntry, PackageDependent, PackageDependents, PackageDetail as GeneratedPackageDetail, RepoSecuritySummary } from './generated/types.gen'
import { paced } from '../lib/paced'
import { deletePackage } from './repositories'
import { listLicenseScans, listSecretScans, listVulnScans, setLicenseQuarantine, setSecretQuarantine, setVulnQuarantine } from './security'

// Reads behind the artifact page that the package listing cannot give: the
// metadata of one version, its security counts and its activity.

const repoBase = (repo: string): string => `/api/v1/repositories/${encodeURIComponent(repo)}`

/** One package version with the metadata and dependencies its format stores. */
export type PackageDetail = GeneratedPackageDetail
/** One file of a package version (an architecture, classifier or distribution). */
export type PackageFile = PackageDetail['files'][number]

/** `id` is the row id of the package listing. */
export function getPackageDetail(repo: string, id: string): Promise<PackageDetail> {
  return request<PackageDetail>(`${repoBase(repo)}/packages/${encodeURIComponent(id)}`)
}

export type { PackageDependent }

export interface DependentsOptions {
  /** Only dependents that declare exactly this version, or an unresolved one; omitted, every declared version counts. */
  version?: string
  page?: number
  limit?: number
  /** Also the chains from hosted packages down to the package. */
  paths?: boolean
}

function dependentsQueryString(opts: DependentsOptions, pkg?: string): string {
  const qs = new URLSearchParams()
  if (pkg) qs.set('package', pkg)
  if (opts.version) qs.set('version', opts.version)
  if (opts.page) qs.set('page', String(opts.page))
  if (opts.limit) qs.set('limit', String(opts.limit))
  if (opts.paths) qs.set('paths', 'true')
  return qs.size > 0 ? `?${qs}` : ''
}

/**
 * The package versions whose Maven poms declare a direct dependency on the
 * package of listing row `id` of a repository, in every Maven repository the
 * caller may read.
 */
export function listPackageDependents(repo: string, id: string, opts: DependentsOptions = {}): Promise<PackageDependents> {
  return request<PackageDependents>(`${repoBase(repo)}/packages/${encodeURIComponent(id)}/dependents${dependentsQueryString(opts)}`)
}

/** The same for a package named by `group:artifact` or by the path of one of its files, as a finding names it. */
export function listDependentsByName(repo: string, pkg: string, opts: DependentsOptions = {}): Promise<PackageDependents> {
  return request<PackageDependents>(`${repoBase(repo)}/packages/dependents${dependentsQueryString(opts, pkg)}`)
}

/**
 * Counts only: what a reader may see of a package version's scans. It carries
 * no finding ids or titles, so read access to the repository is enough.
 */
export type SecuritySummary = RepoSecuritySummary

/** Counts of one version; `digests` (a docker version's manifest digests) adds the scans of its images. */
export function getSecuritySummary(repo: string, packageName: string, version: string, digests: readonly string[] = []): Promise<SecuritySummary> {
  const qs = new URLSearchParams({ package_name: packageName, version })
  for (const d of digests) qs.append('digest', d)
  return request<SecuritySummary>(`${repoBase(repo)}/security/summary?${qs}`)
}

export type { ActivityEntry }

export interface ActivityPage {
  entries: ActivityEntry[]
  hasMore: boolean
  nextCursor: string | null
}

interface RawActivityPage {
  data?: ActivityEntry[]
  has_more?: boolean
  next_cursor?: string
}

/** Events recording one package version, newest first; keyset paging via `cursor`. */
export async function listArtifactActivity(
  repo: string,
  packageName: string,
  version: string,
  opts: { cursor?: string; action?: string; limit?: number } = {},
): Promise<ActivityPage> {
  const qs = new URLSearchParams({ package_name: packageName, version })
  if (opts.cursor) qs.set('cursor', opts.cursor)
  if (opts.action) qs.set('action', opts.action)
  if (opts.limit) qs.set('limit', String(opts.limit))
  const res = await request<RawActivityPage>(`${repoBase(repo)}/activity?${qs}`)
  const hasMore = res.has_more === true && !!res.next_cursor
  return { entries: res.data ?? [], hasMore, nextCursor: hasMore ? (res.next_cursor ?? null) : null }
}

/** Outcome of {@link deleteVersionFiles}; `error` is the first failure. */
export interface DeleteOutcome {
  failed: number
  error?: unknown
}

/**
 * Deletes the files of a version, a few at a time. Every file is attempted even
 * when another fails, and one that is already gone counts as deleted, so a
 * delete that failed halfway can be repeated.
 */
export async function deleteVersionFiles(repo: string, fileIds: readonly string[]): Promise<DeleteOutcome> {
  const results = await Promise.allSettled(fileIds.map((id) => paced(() => deletePackage(repo, id))))
  const failures = results
    .flatMap((r) => (r.status === 'rejected' ? [r.reason as unknown] : []))
    .filter((e) => !(e instanceof ApiError && e.status === 404))
  return { failed: failures.length, error: failures[0] }
}

/** A scan result a quarantine action changed, with the `updated_at` its decision got. */
export interface QuarantineChange {
  kind: 'vuln' | 'license' | 'secret'
  id: string
  updatedAt: string
}

/** Outcome of {@link setVersionQuarantine}: how many scan results changed and how many writes failed. */
export interface QuarantineOutcome {
  applied: number
  failed: number
  /** The first rejection, when any write failed. */
  error?: unknown
  /** What was changed, for {@link undoVersionQuarantine}. */
  changes: QuarantineChange[]
}

const SET_QUARANTINE = { vuln: setVulnQuarantine, license: setLicenseQuarantine, secret: setSecretQuarantine }

/**
 * Quarantines or releases every scan result of the given files (vulnerability,
 * license and secret scans each keep their own flag). Every write is attempted
 * even when another fails; `applied + failed === 0` means there is nothing
 * scanned to quarantine, or nothing to release. A result someone else changed
 * after it was listed counts as failed, so every change reported is this call's.
 */
export async function setVersionQuarantine(repo: string, artifactIds: readonly string[], quarantined: boolean): Promise<QuarantineOutcome> {
  const ids = new Set(artifactIds)
  const listed = [...ids]
  const [vuln, license, secret] = await Promise.all([
    listVulnScans(repo, listed),
    listLicenseScans(repo, listed),
    listSecretScans(repo, listed),
  ])
  const pending = (kind: QuarantineChange['kind'], scans: Array<{ id: string; artifact_id: string; quarantined: boolean; updated_at: string }>) =>
    scans.filter((s) => ids.has(s.artifact_id) && s.quarantined !== quarantined).map((s) => ({ kind, id: s.id, updatedAt: s.updated_at }))
  const results = await Promise.allSettled(
    [...pending('vuln', vuln), ...pending('license', license), ...pending('secret', secret)].map(async ({ kind, id, updatedAt }) => {
      const scan = await SET_QUARANTINE[kind](repo, id, quarantined, updatedAt)
      return { kind, id, updatedAt: scan.updated_at }
    }),
  )
  const changes = results.flatMap((r) => (r.status === 'fulfilled' ? [r.value] : []))
  const rejected = results.filter((r): r is PromiseRejectedResult => r.status === 'rejected')
  return { applied: changes.length, failed: rejected.length, error: rejected[0]?.reason, changes }
}

/**
 * Releases an artifact from every vulnerability scan that quarantines it. Each set of scanners has a scan of its own and
 * any of them blocks the download, while a finding stands for the latest one.
 */
export async function releaseVulnQuarantine(repo: string, artifactId: string): Promise<void> {
  const held = (await listVulnScans(repo, [artifactId])).filter((s) => s.artifact_id === artifactId && s.quarantined)
  const results = await Promise.allSettled(held.map((s) => setVulnQuarantine(repo, s.id, false, s.updated_at)))
  const rejected = results.find((r) => r.status === 'rejected')
  if (rejected) throw rejected.reason
}

/** Outcome of {@link undoVersionQuarantine}; `kept` counts the results that changed since and were left alone. */
export interface QuarantineUndoOutcome {
  applied: number
  kept: number
  failed: number
  error?: unknown
}

/**
 * Takes a quarantine action back: sets exactly the results it changed to `quarantined`, and only while its decision is
 * still the latest one. A result decided on, scanned again or deleted since keeps its state.
 */
export async function undoVersionQuarantine(repo: string, changes: readonly QuarantineChange[], quarantined: boolean): Promise<QuarantineUndoOutcome> {
  const results = await Promise.allSettled(changes.map((c) => SET_QUARANTINE[c.kind](repo, c.id, quarantined, c.updatedAt)))
  const rejected = results.flatMap((r) => (r.status === 'rejected' ? [r.reason as unknown] : []))
  const failures = rejected.filter((e) => !(e instanceof ApiError && (e.status === 409 || e.status === 404)))
  return { applied: results.length - rejected.length, kept: rejected.length - failures.length, failed: failures.length, error: failures[0] }
}
