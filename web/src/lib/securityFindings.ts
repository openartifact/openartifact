// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import {
  FINDING_TYPES,
  type FindingCounts,
  type FindingFilters,
  type FindingSeverity,
  type FindingType,
  type SecurityFinding,
  type SecuritySummary,
} from '../api/security'
import { boolParam, enumParam, strParam } from '../composables/useUrlState'
import { artifactPath } from './artifactPath'
import { EPSS_MIN_OPTIONS, PRIORITY_FILTERS, type EpssMin, type PriorityFilter } from './exploitPriority'
import { vulnScannerLabel } from './vulnScanners'
import type { BadgeVariant } from './scanStatus'

export const TYPE_FILTERS = ['all', ...FINDING_TYPES] as const
export type TypeFilter = (typeof TYPE_FILTERS)[number]

export const SEVERITY_FILTERS = ['critical', 'high', 'medium', 'low'] as const
export type SeverityFilter = (typeof SEVERITY_FILTERS)[number]

export const STATUS_FILTERS = ['open', 'quarantined', 'suppressed'] as const
export type StatusFilter = (typeof STATUS_FILTERS)[number]

/** `only`: the findings of versions cached as metadata files only; `hide`: all the others. */
export const CACHE_FILTERS = ['only', 'hide'] as const
export type CacheFilter = (typeof CACHE_FILTERS)[number]

/** Whether a tag points to the image: `tagged` (the default) leaves out the findings of untagged images, `untagged` keeps only those. */
export const TAG_FILTERS = ['tagged', 'all', 'untagged'] as const
export type TagFilter = (typeof TAG_FILTERS)[number]

/** `yes`: the findings of Maven versions a hosted package pulls in; `no`: all the others. */
export const PULLED_FILTERS = ['yes', 'no'] as const
export type PulledFilter = (typeof PULLED_FILTERS)[number]

/** A complete `group:artifact`; anything else is still being typed and filters nothing. */
export const isPackageName = (value: string): boolean => /^[^:\s]+:[^:\s]+$/.test(value)

export const SORTS = ['severity', 'priority'] as const
export type InboxSort = (typeof SORTS)[number]

/**
 * The inbox's URL state: `?type=vuln|license|secret|ai&severity=&status=&repo=&q=&sort=priority&kev=1&epss_min=0.1&priority=kev&cache=only&tags=all`.
 * An absent parameter means "no filter" (and the severity order), except `tags`: untagged images are left out by default.
 */
export const INBOX_FILTERS = {
  type: enumParam<TypeFilter>(TYPE_FILTERS, 'all'),
  severity: enumParam<SeverityFilter | ''>(['', ...SEVERITY_FILTERS], ''),
  status: enumParam<StatusFilter | ''>(['', ...STATUS_FILTERS], ''),
  repo: strParam(),
  q: strParam(),
  sort: enumParam<InboxSort>(SORTS, 'severity'),
  kev: boolParam(),
  epss_min: enumParam<EpssMin | ''>(['', ...EPSS_MIN_OPTIONS], ''),
  priority: enumParam<PriorityFilter | ''>(['', ...PRIORITY_FILTERS], ''),
  cache: enumParam<CacheFilter | ''>(['', ...CACHE_FILTERS], ''),
  tags: enumParam<TagFilter>(TAG_FILTERS, 'tagged'),
  pulled: enumParam<PulledFilter | ''>(['', ...PULLED_FILTERS], ''),
  by: strParam(),
}

export interface InboxFilters {
  type: TypeFilter
  severity: SeverityFilter | ''
  status: StatusFilter | ''
  repo: string
  q: string
  sort: InboxSort
  kev: boolean
  epss_min: EpssMin | ''
  priority: PriorityFilter | ''
  cache: CacheFilter | ''
  tags: TagFilter
  pulled: PulledFilter | ''
  by: string
}

/** The `untagged` parameter of the list, the summary and the export for a tag filter. */
export const untaggedParam = (tags: TagFilter): boolean | undefined => (tags === 'all' ? undefined : tags === 'untagged')

/** Request parameters of the inbox filters: only the set ones, `all` becoming "every type". */
export function toFindingFilters(f: InboxFilters): FindingFilters {
  return {
    type: f.type === 'all' ? undefined : f.type,
    repo: f.repo || undefined,
    severity: f.severity || undefined,
    status: f.status || undefined,
    q: f.q.trim() || undefined,
    sort: f.sort === 'severity' ? undefined : f.sort,
    kev: f.kev || undefined,
    epss_min: f.epss_min ? Number(f.epss_min) : undefined,
    priority: f.priority || undefined,
    metadata_only: f.cache ? f.cache === 'only' : undefined,
    untagged: untaggedParam(f.tags),
    pulled_in: f.pulled ? f.pulled === 'yes' : undefined,
    pulled_in_by: isPackageName(f.by.trim()) ? f.by.trim() : undefined,
  }
}

/** A filter beyond the type switch narrows the list: an empty result is then "no matches", not "all clear". The sort order does not. */
export function hasNarrowingFilters(f: InboxFilters): boolean {
  return f.severity !== '' || f.status !== '' || f.q.trim() !== '' || f.kev || f.epss_min !== '' || f.priority !== '' || f.cache !== '' || f.tags === 'untagged' || f.pulled !== '' || isPackageName(f.by.trim())
}

const EMPTY_COUNTS = { total: 0, critical: 0, high: 0, medium: 0, low: 0, quarantined: 0, untagged: 0 }

/** What the summary strip shows: the counts of the selected type, or the sum of every type. */
export function summaryTotals(summary: SecuritySummary, type: TypeFilter): typeof EMPTY_COUNTS {
  const types = type === 'all' ? FINDING_TYPES : [type]
  const sum = { ...EMPTY_COUNTS }
  for (const ty of types) {
    const part = summary.by_type[ty]
    if (!part) continue
    for (const key of Object.keys(sum) as (keyof typeof sum)[]) sum[key] += part[key] ?? 0
  }
  return sum
}

/** Findings of one type in the scope, for the type switch badge. */
export function typeTotal(summary: SecuritySummary | null, type: TypeFilter): number | undefined {
  return summary ? summaryTotals(summary, type).total : undefined
}

/**
 * The strip cell a click on `cell` toggles: severities set `severity`, the
 * quarantine cell sets `status=quarantined`; clicking the active cell clears it.
 */
export function stripPatch(
  filters: Pick<InboxFilters, 'severity' | 'status'>,
  cell: SeverityFilter | 'quarantined',
): Partial<Pick<InboxFilters, 'severity' | 'status'>> {
  if (cell === 'quarantined') return { status: filters.status === 'quarantined' ? '' : 'quarantined', severity: '' }
  return { severity: filters.severity === cell ? '' : cell, status: '' }
}

export function isCellActive(filters: Pick<InboxFilters, 'severity' | 'status'>, cell: SeverityFilter | 'quarantined'): boolean {
  return cell === 'quarantined' ? filters.status === 'quarantined' : filters.severity === cell
}

/** ["2 critical,", "1 high"], so that a cell can wrap between the counts only; the counts that are zero are left out. */
export function countLabels(counts: FindingCounts, label: (severity: SeverityFilter) => string): string[] {
  return SEVERITY_FILTERS.filter((s) => counts[s] > 0).map((s, i, shown) => `${counts[s]} ${label(s)}${i < shown.length - 1 ? ',' : ''}`)
}

export function statusVariant(status: SecurityFinding['status']): BadgeVariant {
  if (status === 'quarantined') return 'danger'
  if (status === 'suppressed') return 'neutral'
  return 'warning'
}

/** Scanner names of a vulnerability finding as displayed; the other types have no scanner. */
export function scannerLabels(f: Pick<SecurityFinding, 'type' | 'scanner'>): string[] {
  if (f.type !== 'vuln') return []
  return f.scanner
    .split(',')
    .filter(Boolean)
    .map(vulnScannerLabel)
}

export interface FindingRow {
  id: string
  type: FindingType
  repository: string
  format: string
  severity: FindingSeverity
  title: string
  /** `name@version`: names, never ids; '' when the package no longer exists. */
  artifact: string
  scanners: string[]
  status: SecurityFinding['status']
  vexStatus?: SecurityFinding['vex_status']
  scannedAt: string
  /** Vulnerabilities in the CISA KEV catalog. */
  kevCount: number
  /** Highest EPSS score (0..1), null when none is scored. */
  maxEpss: number | null
  priority: SecurityFinding['priority']
  /** The package version is cached by a proxy as metadata files only. */
  metadataOnly: boolean
  /** No tag points to the image, neither directly nor through a multi-platform image. */
  untagged: boolean
  /** The quarantine toggle exists for this type (AI analyses only recommend). */
  canQuarantine: boolean
  quarantined: boolean
  /** One hosted package that pulls a Maven version in, `name@version`; '' when none is known. */
  pulledInBy: string
  source: SecurityFinding
}

/** The version of an image finding no tag points to directly is its manifest digest, the finding's artifact id. */
function isDigestVersion(f: Pick<SecurityFinding, 'package_version' | 'artifact_id'>): boolean {
  return f.package_version.startsWith('sha256:') && f.package_version === f.artifact_id
}

/**
 * `name@version`, the bare name for formats without versions, '' when the package is gone (the API never sends an id as the name).
 * The digest of an untagged image is cut to 12 hex digits.
 */
export function findingArtifact(f: Pick<SecurityFinding, 'package_name' | 'package_version' | 'artifact_id'>): string {
  if (!f.package_version) return f.package_name
  const version = isDigestVersion(f) ? f.package_version.slice(0, 'sha256:'.length + 12) : f.package_version
  return `${f.package_name}@${version}`
}

/**
 * Where a finding's package is reviewed: its Security tab, or the repository's when the package no longer exists.
 * An image finding is of a manifest digest but is named by a tag, which can move: the link carries the digest, so
 * the tab can tell when the tag points to another image by now. An untagged image has no version page (those are
 * tags), so its finding links to the image's page.
 * A proxy lists a cached file by its path and without a version, whatever name and version its scan recorded.
 */
export function findingLink(f: Pick<SecurityFinding, 'repository' | 'package_name' | 'package_version' | 'artifact_id' | 'path'>): string {
  if (f.path) return `${artifactPath(f.repository, f.path)}?tab=security`
  if (!f.package_name) return `/repos/${encodeURIComponent(f.repository)}?tab=security`
  const version = isDigestVersion(f) ? undefined : f.package_version
  const link = `${artifactPath(f.repository, f.package_name, version)}?tab=security`
  return f.artifact_id.startsWith('sha256:') ? `${link}&digest=${encodeURIComponent(f.artifact_id)}` : link
}

/** One table row per finding; what differs per type is the title text, the scanner list and whether quarantine can be toggled. */
export function toFindingRow(f: SecurityFinding): FindingRow {
  return {
    id: f.id,
    type: f.type,
    repository: f.repository,
    format: f.format,
    severity: f.severity,
    title: f.title,
    artifact: findingArtifact(f),
    scanners: scannerLabels(f),
    status: f.status,
    vexStatus: f.vex_status,
    scannedAt: f.scanned_at,
    kevCount: f.kev_count ?? 0,
    maxEpss: f.max_epss ?? null,
    priority: f.priority,
    metadataOnly: f.metadata_only === true,
    untagged: f.untagged === true,
    canQuarantine: f.type !== 'ai',
    quarantined: f.quarantined,
    pulledInBy: f.pulled_in_by ? `${f.pulled_in_by.name}@${f.pulled_in_by.version}` : '',
    source: f,
  }
}
