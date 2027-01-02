// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { listByArtifact } from '../lib/artifactFilter'
import { severityPriority } from '../lib/exploitPriority'
import { tp } from '../i18n'
import { request, downloadAttachment, JSON_HEADERS } from './client'
import type {
  ExploitAnnotation,
  ExploitFeed,
  ExploitFeedsResponse,
  ExploitPriority,
  LicensePolicyViolation,
  LicenseScanResult,
  LicenseScanRunResult,
  OsvMirrorStatus,
  SecurityFinding,
  SecurityFindingCounts,
  SecurityHealth,
  SecuritySummary,
  VulnGateResponse,
  VulnScanSummary,
  VulnScanner as VulnScannerInfo,
  VulnScanRequest,
  VulnScanResult,
} from './generated/types.gen'

// Scan endpoints are admin-only and keyed by repository name. Every scan is
// recorded against an `artifact_id`, which for packages listed by
// GET /repositories/{name}/packages is the package `id`.

const repoBase = (repo: string): string => `/api/v1/repositories/${encodeURIComponent(repo)}`

const jsonPost = (body: unknown): RequestInit => ({
  method: 'POST',
  headers: JSON_HEADERS,
  body: JSON.stringify(body),
})

/** Ecosystems (= format ids) the vulnerability scanners can map to OSV; generated from the Go registry. */
export { VULN_ECOSYSTEMS } from '../lib/formats.generated'

export type VulnScanner = 'osv' | 'trivy' | 'grype'

/** The scanners a vulnerability scan can run, in the order they are offered. */
export const VULN_SCANNERS: readonly VulnScanner[] = ['osv', 'trivy', 'grype']

/**
 * Whether a scanner can run on the server: `ready` is false when its binary is
 * missing or its vulnerability database is not there yet, and `message` /
 * `docs_url` then say how to fix it.
 */
export type VulnScannerStatus = VulnScannerInfo

export async function listVulnScanners(repo: string): Promise<VulnScannerStatus[]> {
  const res = await request<{ scanners?: VulnScannerStatus[] }>(`${repoBase(repo)}/vuln/scanners`)
  return res.scanners ?? []
}

/**
 * A vulnerability scan row. `scan_status` is pending | scanning | completed |
 * partial | failed; `scan_error` is a sanitized summary and `failed_scanners`
 * names the scanners that produced no result (failed and partial scans).
 */
export type VulnScan = VulnScanResult

/** Reads every page of a scan list; the server clamps `per_page` to 100. */
async function allScans<T>(path: string, params: Array<[string, string]> = []): Promise<T[]> {
  const scans: T[] = []
  for (let page = 1; ; page++) {
    const query = new URLSearchParams([...params, ['per_page', '100'], ['page', String(page)]])
    const res = await request<{ scans?: T[]; page?: number; has_more?: boolean }>(`${path}?${query}`)
    // Another page than the one asked for never ends and repeats rows.
    if (res.page !== undefined && res.page !== page) throw new Error(tp('security.common.scanPageMismatch', { got: res.page, want: page }))
    scans.push(...(res.scans ?? []))
    if (!res.has_more || !res.scans?.length) return scans
  }
}

/** The repository's scans, or only those of `artifactIds`, without their findings (see {@link getVulnScan}). */
export function listVulnScans(repo: string, artifactIds?: readonly string[]): Promise<VulnScan[]> {
  return listByArtifact(artifactIds, (params) => allScans<VulnScan>(`${repoBase(repo)}/vuln/scans`, params))
}

export type VulnSeverity = 'critical' | 'high' | 'medium' | 'low'

export type { VulnScanSummary }

function queryString(params: Record<string, string | number | boolean | undefined>): string {
  const q = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') q.set(key, String(value))
  }
  const s = q.toString()
  return s ? `?${s}` : ''
}

/** Admin only: scan totals, optionally for one repository. */
export function getVulnScanSummary(repo?: string): Promise<VulnScanSummary> {
  return request<VulnScanSummary>(`/api/v1/vuln/scans/summary${queryString({ repo })}`)
}

/** One scan with its full findings. */
export function getVulnScan(repo: string, scanId: string): Promise<VulnScan> {
  return request<VulnScan>(`${repoBase(repo)}/vuln/scans/${encodeURIComponent(scanId)}`)
}

export type { ExploitAnnotation, ExploitFeed, ExploitFeedsResponse, ExploitPriority }

/** One finding of a scan, as stored by the scanners, with what the KEV and EPSS feeds say about it. */
export interface VulnFinding {
  id: string
  summary: string
  severity: string
  cvss: number
  fixed_in: string
  /** The CVE id the signals were looked up by; '' when the finding has none. */
  cve: string
  kev: boolean
  kev_date_added: string
  kev_due_date: string
  kev_ransomware: boolean
  epss: number | null
  epss_percentile: number | null
  epss_date: string | null
  priority: ExploitPriority
  /** Other ids of the vulnerability. */
  aliases: string[]
  /** Weakness ids (`CWE-79`). */
  cwes: string[]
  /** Links the scanner gave; not checked, so never used as an address unfiltered. */
  references: string[]
  published_at: string
  /** Affected package in the scan of an image; '' in the scan of one package. */
  package: string
}

/** The findings of a full scan, with missing fields normalised (a server without exploitation data sends none of the signals). */
export function vulnFindings(scan: VulnScan): VulnFinding[] {
  return (scan.vulnerabilities ?? []).map((v) => {
    const severity = String(v.severity ?? '')
    return {
      id: String(v.id ?? ''),
      summary: String(v.summary ?? ''),
      severity,
      cvss: Number(v.cvss ?? 0),
      fixed_in: String(v.fixed_in ?? ''),
      cve: String(v.cve ?? ''),
      kev: v.kev === true,
      kev_date_added: String(v.kev_date_added ?? ''),
      kev_due_date: String(v.kev_due_date ?? ''),
      kev_ransomware: v.kev_ransomware === true,
      epss: v.epss ?? null,
      epss_percentile: v.epss_percentile ?? null,
      epss_date: v.epss_date ?? null,
      priority: v.priority ?? severityPriority(severity),
      aliases: v.aliases ?? [],
      cwes: v.cwes ?? [],
      references: v.references ?? [],
      published_at: String(v.published_at ?? ''),
      package: String(v.package ?? ''),
    }
  })
}

export function deleteVulnScan(repo: string, scanId: string): Promise<void> {
  return request<void>(`${repoBase(repo)}/vuln/scans/${encodeURIComponent(scanId)}`, { method: 'DELETE' })
}

export function startVulnScan(
  repo: string,
  body: Omit<VulnScanRequest, 'scanner' | 'scanners'> & { scanners: VulnScanner[] },
): Promise<VulnScan> {
  return request<VulnScan>(`${repoBase(repo)}/vuln/scan`, jsonPost(body))
}

/** With `ifUpdatedAt` (the scan's `updated_at`) the decision is refused with a 409 when the scan changed since. */
export function setVulnQuarantine(repo: string, scanId: string, quarantined: boolean, ifUpdatedAt?: string): Promise<VulnScan> {
  return request<VulnScan>(
    `${repoBase(repo)}/vuln/scans/${encodeURIComponent(scanId)}/quarantine`,
    jsonPost({ quarantined, if_updated_at: ifUpdatedAt }),
  )
}

export type { VulnGateResponse }

/** Conditions of the exploitation gate; a scan fails it when any one holds for a finding. */
export interface GateCriteria {
  /** A finding in the CISA KEV catalog fails. */
  kev?: boolean
  /** A finding whose EPSS score is at least this (0..1) fails. */
  epss_min?: number
}

/** Evaluates one scan against exploitation criteria (the verdict a CI job uses to fail a pipeline). Admin only; nothing is changed. */
export function getVulnGate(repo: string, scanId: string, criteria: GateCriteria): Promise<VulnGateResponse> {
  const query = queryString({ kev: criteria.kev ? true : undefined, epss_min: criteria.epss_min })
  return request<VulnGateResponse>(`${repoBase(repo)}/vuln/scans/${encodeURIComponent(scanId)}/gate${query}`)
}

/** `quarantined` blocks downloads (403 ARTIFACT_QUARANTINED) until an admin approves the artifact. */
export type LicenseScan = LicenseScanResult
export type { LicensePolicyViolation, LicenseScanRunResult }

/** The repository's scans, or only those of `artifactIds`. */
export function listLicenseScans(repo: string, artifactIds?: readonly string[]): Promise<LicenseScan[]> {
  return listByArtifact(artifactIds, (params) => allScans<LicenseScan>(`${repoBase(repo)}/license/scans`, params))
}

/** Licenses are derived server-side from the stored package file and the artifact's license properties. */
export function triggerLicenseScan(repo: string, artifactId: string): Promise<LicenseScanRunResult> {
  return request<LicenseScanRunResult>(`${repoBase(repo)}/license/scan`, jsonPost({ artifact_id: artifactId }))
}

/** Admin only: `false` approves a quarantined artifact, `true` quarantines it. */
export function setLicenseQuarantine(repo: string, scanId: string, quarantined: boolean, ifUpdatedAt?: string): Promise<LicenseScan> {
  return request<LicenseScan>(
    `${repoBase(repo)}/license/scans/${encodeURIComponent(scanId)}/quarantine`,
    jsonPost({ quarantined, if_updated_at: ifUpdatedAt }),
  )
}

export interface SecretFinding {
  type: string
  description: string
  severity: string
  redacted_value: string
  line_hint: string
}

export interface SecretScan {
  id: string
  artifact_id: string
  scan_status: string
  findings?: SecretFinding[] | null
  finding_count: number
  quarantined: boolean
  created_at: string
  updated_at: string
  scanned_at?: string | null
  scan_error?: string | null
}

/** The repository's scans, or only those of `artifactIds`. */
export function listSecretScans(repo: string, artifactIds?: readonly string[]): Promise<SecretScan[]> {
  return listByArtifact(artifactIds, async (params) => {
    const query = params.length > 0 ? `?${new URLSearchParams(params)}` : ''
    const res = await request<{ scans?: SecretScan[] }>(`${repoBase(repo)}/secrets/scans${query}`)
    return res.scans ?? []
  })
}

/** Scans the supplied text; the server does not read artifact bytes itself. */
export function triggerSecretScan(repo: string, artifactId: string, content: string): Promise<SecretScan> {
  return request<SecretScan>(`${repoBase(repo)}/secrets/scan`, jsonPost({ artifact_id: artifactId, content }))
}

export function setSecretQuarantine(repo: string, scanId: string, quarantined: boolean, ifUpdatedAt?: string): Promise<SecretScan> {
  return request<SecretScan>(
    `${repoBase(repo)}/secrets/scans/${encodeURIComponent(scanId)}/quarantine`,
    jsonPost({ quarantined, if_updated_at: ifUpdatedAt }),
  )
}

export function getLicenseScan(repo: string, scanId: string): Promise<LicenseScan> {
  return request<LicenseScan>(`${repoBase(repo)}/license/scans/${encodeURIComponent(scanId)}`)
}

export function getSecretScan(repo: string, scanId: string): Promise<SecretScan> {
  return request<SecretScan>(`${repoBase(repo)}/secrets/scans/${encodeURIComponent(scanId)}`)
}

export function deleteSecretScan(repo: string, scanId: string): Promise<void> {
  return request<void>(`${repoBase(repo)}/secrets/scans/${encodeURIComponent(scanId)}`, { method: 'DELETE' })
}

// ── Findings inbox ────────────────────────────────────────────────────────────

export type FindingType = 'vuln' | 'license' | 'secret' | 'ai'
export const FINDING_TYPES: readonly FindingType[] = ['vuln', 'license', 'secret', 'ai']

export type FindingSeverity = 'critical' | 'high' | 'medium' | 'low' | 'none'
export type FindingStatus = 'open' | 'quarantined' | 'suppressed'

export type FindingCounts = SecurityFindingCounts

/** One stored scan result (a package version of one type) that reports something. */
export type { SecurityFinding }

/** Filters the findings list, summary and export share. `type` is a comma-separated list; empty means every type. */
export interface FindingFilters {
  type?: string
  repo?: string
  severity?: Exclude<FindingSeverity, 'none'>
  status?: FindingStatus
  q?: string
  /** `severity` (the server's default) or `priority`: KEV first, then high EPSS, then the severity. A cursor is only valid under the sort it was issued for. */
  sort?: 'severity' | 'priority'
  /** `true`: only findings with a vulnerability in the KEV catalog; `false`: only those without. */
  kev?: boolean
  /** Only findings whose highest EPSS score is at least this (0..1). */
  epss_min?: number
  /** Only findings with exactly this priority. */
  priority?: Exclude<ExploitPriority, 'none'>
  /** `true`: only findings of proxy versions cached as metadata files only; `false`: only the others. */
  metadata_only?: boolean
  /** `true`: only findings of Docker images no tag points to; `false`: only the others. */
  untagged?: boolean
  /** `true`: only findings of Maven versions a hosted package pulls in; `false`: only the others. */
  pulled_in?: boolean
  /** `group:artifact` of a hosted package: only findings of the versions it pulls in. */
  pulled_in_by?: string
}

interface FindingsPage {
  findings: SecurityFinding[]
  has_more: boolean
  next_cursor?: string
  /** The `pulled_in_by` walk hit a bound: findings may be missing. */
  pulled_in_truncated?: boolean
}

export type { SecuritySummary, SecurityHealth }

export type FindingTypeSummary = SecuritySummary['by_type'][FindingType]

/** The findings the caller may triage, worst first, keyset-paginated. Admins see every repository; project maintainers their own. */
export async function listFindings(params: FindingFilters & { limit?: number; cursor?: string }): Promise<FindingsPage> {
  const res = await request<Partial<FindingsPage>>(`/api/v1/security/findings${queryString({ ...params })}`)
  return { findings: res.findings ?? [], has_more: res.has_more ?? false, next_cursor: res.next_cursor, ...(res.pulled_in_truncated ? { pulled_in_truncated: true } : {}) }
}

/** Counts per type and severity; follows the repository and the untagged filter only. */
export function getFindingsSummary(filters: Pick<FindingFilters, 'repo' | 'untagged'> = {}): Promise<SecuritySummary> {
  return request<SecuritySummary>(`/api/v1/security/findings/summary${queryString({ ...filters })}`)
}

/** State of the KEV and EPSS feeds and the EPSS score from which a finding has priority `epss`. */
export function getExploitFeeds(): Promise<ExploitFeedsResponse> {
  return request<ExploitFeedsResponse>('/api/v1/security/exploit-feeds')
}

/** Admin only: scanner readiness and scan backlog. */
export function getSecurityHealth(): Promise<SecurityHealth> {
  return request<SecurityHealth>('/api/v1/security/health')
}

/** `vex` is a CycloneDX VEX document of the vulnerability findings. */
export type FindingsExportFormat = 'csv' | 'json' | 'vex'
export const FINDINGS_EXPORT_FORMATS: readonly FindingsExportFormat[] = ['csv', 'json', 'vex']

/** Export of the findings the inbox filters select, not only the loaded pages. */
export function findingsExportUrl(filters: FindingFilters, format: FindingsExportFormat): string {
  return `/api/v1/security/findings/export${queryString({ ...filters, format })}`
}

/** SARIF 2.1.0 (GitHub code scanning, DefectDojo), CSV or JSON export of one vulnerability scan. */
export type ScanExportFormat = 'sarif' | 'csv' | 'json'
export const SCAN_EXPORT_FORMATS: readonly ScanExportFormat[] = ['sarif', 'csv', 'json']

export function vulnScanExportUrl(repo: string, scanId: string, format: ScanExportFormat): string {
  return `${repoBase(repo)}/vuln/scans/${encodeURIComponent(scanId)}/export${queryString({ format })}`
}

/**
 * Downloads an export route through the shared authenticated path: a refusal
 * (forbidden, invalid filter) surfaces as an ApiError, then the browser saves the file.
 */
export function downloadScanExport(url: string, fallbackName: string): Promise<void> {
  return downloadAttachment(url, fallbackName)
}

/** Admin only: state of the local OSV advisory mirror. */
export function getOsvMirrorStatus(): Promise<OsvMirrorStatus> {
  return request<OsvMirrorStatus>('/api/v1/vuln/osv-mirror')
}
