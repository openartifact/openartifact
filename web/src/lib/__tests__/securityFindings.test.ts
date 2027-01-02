// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import {
  countLabels,
  findingArtifact,
  findingLink,
  hasNarrowingFilters,
  isCellActive,
  stripPatch,
  toFindingRow,
  summaryTotals,
  toFindingFilters,
  typeTotal,
  type InboxFilters,
} from '../securityFindings'
import type { SecurityFinding, SecuritySummary } from '../../api/security'

const base: InboxFilters = { type: 'all', severity: '', status: '', repo: '', q: '', sort: 'severity', kev: false, epss_min: '', priority: '', cache: '', tags: 'tagged', pulled: '', by: '' }
const z = { total: 0, critical: 0, high: 0, medium: 0, low: 0, quarantined: 0, untagged: 0 }
const summary = {
  by_type: { vuln: { ...z, total: 5, critical: 2, high: 3 }, license: { ...z, total: 1, low: 1 }, secret: { ...z, total: 2, high: 2, quarantined: 1 }, ai: { ...z } },
  scanned_repositories: 1,
  total_repositories: 1,
} as SecuritySummary

describe('securityFindings', () => {

  it('maps the cache filter to metadata_only and counts it as a narrowing filter', () => {
    expect(toFindingFilters({ ...base, cache: 'only' }).metadata_only).toBe(true)
    expect(toFindingFilters({ ...base, cache: 'hide' }).metadata_only).toBe(false)
    expect(toFindingFilters(base).metadata_only).toBeUndefined()
    expect(hasNarrowingFilters({ ...base, cache: 'hide' })).toBe(true)
  })
  it('leaves out untagged images by default, which does not count as narrowing', () => {
    expect(toFindingFilters(base).untagged).toBe(false)
    expect(toFindingFilters({ ...base, tags: 'all' }).untagged).toBeUndefined()
    expect(toFindingFilters({ ...base, tags: 'untagged' }).untagged).toBe(true)
    expect(hasNarrowingFilters({ ...base, tags: 'all' })).toBe(false)
    expect(hasNarrowingFilters({ ...base, tags: 'untagged' })).toBe(true)
  })
  it('filters by the hosted package only once group:artifact is complete', () => {
    expect(toFindingFilters({ ...base, by: 'com.acme' }).pulled_in_by).toBeUndefined()
    expect(hasNarrowingFilters({ ...base, by: 'com.acme' })).toBe(false)
    expect(toFindingFilters({ ...base, by: ' com.acme:app ' }).pulled_in_by).toBe('com.acme:app')
    expect(toFindingFilters({ ...base, pulled: 'no' }).pulled_in).toBe(false)
    expect(hasNarrowingFilters({ ...base, pulled: 'yes' })).toBe(true)
  })
  it('sends only the filters that are set; "all" means every type', () => {
    expect(toFindingFilters(base)).toEqual({ type: undefined, repo: undefined, severity: undefined, status: undefined, q: undefined, untagged: false })
    expect(toFindingFilters({ ...base, type: 'vuln', repo: 'r', q: ' x ' })).toMatchObject({ type: 'vuln', repo: 'r', q: 'x' })
  })

  it('treats severity, status and text as narrowing but not the type', () => {
    expect(hasNarrowingFilters(base)).toBe(false)
    expect(hasNarrowingFilters({ ...base, type: 'secret' })).toBe(false)
    expect(hasNarrowingFilters({ ...base, severity: 'high' })).toBe(true)
    expect(hasNarrowingFilters({ ...base, status: 'open' })).toBe(true)
    expect(hasNarrowingFilters({ ...base, q: '  ' })).toBe(false)
  })

  it('sends the exploitation filters and the priority order, never the default sort', () => {
    expect(toFindingFilters({ ...base, sort: 'priority', kev: true, epss_min: '0.1', priority: 'epss' })).toEqual({
      type: undefined, repo: undefined, severity: undefined, status: undefined, q: undefined,
      sort: 'priority', kev: true, epss_min: 0.1, priority: 'epss', untagged: false,
    })
    const plain = toFindingFilters(base)
    expect(plain.sort).toBeUndefined()
    expect(plain.kev).toBeUndefined()
    expect(plain.epss_min).toBeUndefined()
    expect(plain.priority).toBeUndefined()
  })

  it('treats the exploitation filters as narrowing but not the sort order', () => {
    expect(hasNarrowingFilters({ ...base, sort: 'priority' })).toBe(false)
    expect(hasNarrowingFilters({ ...base, kev: true })).toBe(true)
    expect(hasNarrowingFilters({ ...base, epss_min: '0.5' })).toBe(true)
    expect(hasNarrowingFilters({ ...base, priority: 'kev' })).toBe(true)
  })

  it('maps the exploitation signals of a finding onto its row', () => {
    const f = { id: 'f', type: 'vuln', scanner: 'osv', package_name: 'p', package_version: '1', kev_count: 2, max_epss: 0.5, priority: 'kev' } as SecurityFinding
    expect(toFindingRow(f)).toMatchObject({ kevCount: 2, maxEpss: 0.5, priority: 'kev' })
    expect(toFindingRow({ ...f, kev_count: undefined, max_epss: undefined } as never)).toMatchObject({ kevCount: 0, maxEpss: null })
  })

  it('sums the summary over every type or reads one', () => {
    expect(summaryTotals(summary, 'all')).toEqual({ total: 8, critical: 2, high: 5, medium: 0, low: 1, quarantined: 1, untagged: 0 })
    expect(typeTotal(summary, 'secret')).toBe(2)
    expect(typeTotal(null, 'vuln')).toBeUndefined()
  })

  it('toggles strip cells: a click sets the filter, a second releases it', () => {
    expect(stripPatch(base, 'critical')).toEqual({ severity: 'critical', status: '' })
    expect(stripPatch({ severity: 'critical', status: '' }, 'critical')).toEqual({ severity: '', status: '' })
    expect(stripPatch(base, 'quarantined')).toEqual({ status: 'quarantined', severity: '' })
    expect(stripPatch({ severity: '', status: 'quarantined' }, 'quarantined')).toEqual({ status: '', severity: '' })
    expect(isCellActive({ severity: 'high', status: '' }, 'high')).toBe(true)
    expect(isCellActive({ severity: 'high', status: '' }, 'quarantined')).toBe(false)
  })

  it('lists only non-zero counts', () => {
    expect(countLabels({ critical: 2, high: 0, medium: 0, low: 1 }, (s) => s)).toEqual(['2 critical,', '1 low'])
    expect(countLabels({ critical: 0, high: 0, medium: 0, low: 0 }, (s) => s)).toEqual([])
  })

  it('labels a finding with its package and links its Security tab', () => {
    const f = { repository: 'npm-internal', package_name: '@acme/ui-kit', package_version: '1.1.0', artifact_id: 'f3b1' }
    expect(findingArtifact(f)).toBe('@acme/ui-kit@1.1.0')
    expect(findingLink(f)).toBe('/repos/npm-internal/packages/@acme/ui-kit/versions/1.1.0?tab=security')
    expect(findingArtifact({ package_name: 'keys/deploy.env', package_version: '', artifact_id: 'f3b1' })).toBe('keys/deploy.env')
  })

  it('shows an untagged image with a short digest and links its image page, which needs no tag', () => {
    const digest = `sha256:${'a'.repeat(64)}`
    const f = { repository: 'oci', package_name: 'oci/team/api', package_version: digest, artifact_id: digest }
    expect(findingArtifact(f)).toBe(`oci/team/api@sha256:${'a'.repeat(12)}`)
    const url = new URL(findingLink(f), 'http://localhost')
    expect(url.pathname).toBe('/repos/oci/packages/oci/team/api')
    expect(Object.fromEntries(url.searchParams)).toEqual({ tab: 'security', digest })
  })

  it('keeps a version that only looks like a digest', () => {
    const version = `sha256:${'a'.repeat(64)}`
    const f = { repository: 'mvn', package_name: 'org.acme:lib', package_version: version, artifact_id: 'f3b1' }
    expect(findingArtifact(f)).toBe(`org.acme:lib@${version}`)
    expect(decodeURIComponent(findingLink(f))).toContain(`/versions/${version}`)
  })

  it('falls back to the repository when the package is gone', () => {
    const f = { repository: 'raw-assets', package_name: '', package_version: '', artifact_id: 'f3b1' }
    expect(findingArtifact(f)).toBe('')
    expect(findingLink(f)).toBe('/repos/raw-assets?tab=security')
  })

  it('links a cached file of a proxy by its path, not by the name and version its scan recorded', () => {
    const path = 'pool/main/c/curl/curl_7.88.1-10+deb12u5_amd64.deb'
    const f = { repository: 'debian', package_name: 'curl', package_version: '7.88.1-10+deb12u5', artifact_id: 'f3b1', path }
    expect(findingArtifact(f)).toBe('curl@7.88.1-10+deb12u5')
    const url = new URL(findingLink(f), 'http://localhost')
    expect(decodeURIComponent(url.pathname)).toBe(`/repos/debian/packages/${path}`)
    expect(url.search).toBe('?tab=security')
  })

  it('carries the digest of an image finding, as its tag can move', () => {
    const digest = `sha256:${'a'.repeat(64)}`
    const f = { repository: 'oci', package_name: 'oci/team/api', package_version: 'stable', artifact_id: digest }
    const url = new URL(findingLink(f), 'http://localhost')
    expect(url.pathname).toBe('/repos/oci/packages/oci/team/api/versions/stable')
    expect(Object.fromEntries(url.searchParams)).toEqual({ tab: 'security', digest })
  })
})
