// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, afterEach } from 'bun:test'
import {
  listFindings,
  listVulnScans,
  getFindingsSummary,
  findingsExportUrl,
  getExploitFeeds,
  vulnFindings,
  getVulnScanSummary,
  getVulnScan,
  deleteVulnScan,
  listVulnScanners,
  startVulnScan,
  triggerLicenseScan,
  triggerSecretScan,
  setVulnQuarantine,
  setLicenseQuarantine,
  VULN_ECOSYSTEMS,
  downloadScanExport,
} from '../security'
import { triggerAIAnalysis } from '../ai'

const json = (body: unknown): Response =>
  new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })

let spy: ReturnType<typeof spyOn<typeof globalThis, 'fetch'>>
afterEach(() => spy?.mockRestore())

function lastBody(): unknown {
  return JSON.parse((spy.mock.calls.at(-1)![1] as RequestInit).body as string)
}
function lastUrl(): string {
  return String(spy.mock.calls.at(-1)![0])
}

describe('security api', () => {
  it('stops instead of walking on when the server answers another page', async () => {
    let calls = 0
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => {
      // A looping walker fails here instead of running until the test times out.
      if (++calls > 5) throw new Error('walked on')
      return json({ scans: [{ id: 's' }], page: 1, has_more: true })
    })
    await expect(listVulnScans('r')).rejects.toThrow('The server answered page 1 of the scan list instead of page 2.')
  })

  it('lists scanner readiness from the repository-scoped endpoint', async () => {
    const osv = { name: 'osv', available: true, ready: true }
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ scanners: [osv] }))
    expect(await listVulnScanners('my repo')).toEqual([osv as never])
    expect(lastUrl()).toBe('/api/v1/repositories/my%20repo/vuln/scanners')
    spy.mockResolvedValue(json({}))
    expect(await listVulnScanners('r')).toEqual([])
  })

  it('license scans send only artifact_id', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's' }))
    await triggerLicenseScan('my repo', 'art-1')
    expect(lastUrl()).toBe('/api/v1/repositories/my%20repo/license/scan')
    expect(lastBody()).toEqual({ artifact_id: 'art-1' })
  })

  it('secret scans send the content to scan', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's' }))
    await triggerSecretScan('r', 'art-1', 'AKIA...')
    expect(lastBody()).toEqual({ artifact_id: 'art-1', content: 'AKIA...' })
  })

  it('vuln scans carry a real artifact id and an internal ecosystem id', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's' }))
    await startVulnScan('r', {
      artifact_id: 'art-1',
      package_name: 'left-pad',
      package_version: '1.0.0',
      ecosystem: 'npm',
      scanners: ['osv'],
    })
    expect(lastBody()).toEqual({
      artifact_id: 'art-1',
      package_name: 'left-pad',
      package_version: '1.0.0',
      ecosystem: 'npm',
      scanners: ['osv'],
    })
    expect(lastUrl()).toBe('/api/v1/repositories/r/vuln/scan')
    expect(VULN_ECOSYSTEMS).toContain('npm')
    expect(VULN_ECOSYSTEMS).not.toContain('Go')
  })

  it('vuln scans send every selected scanner in the scanners array', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's' }))
    await startVulnScan('r', {
      artifact_id: 'art-1',
      package_name: 'left-pad',
      package_version: '1.0.0',
      ecosystem: 'npm',
      scanners: ['osv', 'trivy', 'grype'],
    })
    expect(lastBody()).toMatchObject({ scanners: ['osv', 'trivy', 'grype'] })
    expect(lastBody()).not.toHaveProperty('scanner')
  })

  it('license quarantine approves with quarantined:false and quarantines with true', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () =>
      json({ id: 's1', quarantined: false, quarantine_approved: true }),
    )
    const approved = await setLicenseQuarantine('my repo', 's/1', false)
    expect(lastUrl()).toBe('/api/v1/repositories/my%20repo/license/scans/s%2F1/quarantine')
    expect((spy.mock.calls.at(-1)![1] as RequestInit).method).toBe('POST')
    expect(lastBody()).toEqual({ quarantined: false })
    expect(approved.quarantine_approved).toBe(true)

    await setLicenseQuarantine('my repo', 's1', true)
    expect(lastBody()).toEqual({ quarantined: true })
  })

  it('quarantine toggles post the new state', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's', quarantined: true }))
    await setVulnQuarantine('r', 's1', true)
    expect(lastUrl()).toBe('/api/v1/repositories/r/vuln/scans/s1/quarantine')
    expect(lastBody()).toEqual({ quarantined: true })
  })

  it('AI trigger posts manifest_text and artifact metadata to the artifact id route', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ status: 'queued', message: '' }))
    await triggerAIAnalysis('r', 'art-1', { manifest_text: 'm', artifact_name: 'n' })
    expect(lastUrl()).toBe('/api/v1/repositories/r/ai-analysis/art-1/trigger')
    expect(lastBody()).toEqual({ manifest_text: 'm', artifact_name: 'n' })
  })

  it('lists findings with only the set filters and the cursor', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ findings: [{ id: 'f1' }], has_more: true, next_cursor: 'c2' }))
    const page = await listFindings({ type: 'vuln', repo: 'my repo', severity: 'high', limit: 25, cursor: 'c1' })
    expect(page).toEqual({ findings: [{ id: 'f1' } as never], has_more: true, next_cursor: 'c2' })
    const url = lastUrl()
    expect(url.startsWith('/api/v1/security/findings?')).toBe(true)
    const q = new URLSearchParams(url.split('?')[1])
    expect(Object.fromEntries(q)).toEqual({ type: 'vuln', repo: 'my repo', severity: 'high', limit: '25', cursor: 'c1' })

    spy.mockResolvedValue(json({}))
    expect(await listFindings({})).toEqual({ findings: [], has_more: false, next_cursor: undefined })
    expect(lastUrl()).toBe('/api/v1/security/findings')
  })

  it('sends the exploitation sort and filters as the server names them', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ findings: [], has_more: false }))
    await listFindings({ type: 'vuln', sort: 'priority', kev: true, epss_min: 0.1, priority: 'epss', limit: 25 })
    const q = new URLSearchParams(lastUrl().split('?')[1])
    expect(Object.fromEntries(q)).toEqual({ type: 'vuln', sort: 'priority', kev: 'true', epss_min: '0.1', priority: 'epss', limit: '25' })

    await listFindings({ kev: false, epss_min: 0.01 })
    expect(lastUrl()).toBe('/api/v1/security/findings?kev=false&epss_min=0.01')
    await listFindings({ sort: 'severity', priority: 'kev' })
    expect(lastUrl()).toBe('/api/v1/security/findings?sort=severity&priority=kev')
  })

  it('reads the state of the exploitation feeds', async () => {
    const body = { feeds: [{ name: 'kev', entry_count: 3 }], epss_threshold: 0.1, enabled: true }
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json(body))
    expect(await getExploitFeeds()).toEqual(body as never)
    expect(lastUrl()).toBe('/api/v1/security/exploit-feeds')
  })

  it('normalises the exploitation signals of a scan\'s vulnerabilities', () => {
    const scan = {
      vulnerabilities: [
        { id: 'CVE-1', package: 'curl@1.2', references: ['https://example.test/advisory'], summary: 's', severity: 'HIGH', cvss: 8, fixed_in: '1.2', cve: 'CVE-1', kev: true, kev_date_added: '2024-01-02', kev_due_date: '2024-01-23', kev_ransomware: true, epss: 0.97, epss_percentile: 0.999, epss_date: '2026-10-27', priority: 'kev' },
        { id: 'GHSA-x', severity: 'CRITICAL' },
      ],
    }
    const [kev, plain] = vulnFindings(scan as never)
    expect(kev).toMatchObject({
      package: 'curl@1.2', references: ['https://example.test/advisory'],
      cve: 'CVE-1', kev: true, kev_date_added: '2024-01-02', kev_due_date: '2024-01-23', kev_ransomware: true,
      epss: 0.97, epss_percentile: 0.999, epss_date: '2026-10-27', priority: 'kev',
    })
    // A server without exploitation data sends none of it: the priority falls back to the severity.
    expect(plain).toMatchObject({
      id: 'GHSA-x', package: '', references: [], cve: '', kev: false, kev_date_added: '', kev_due_date: '', kev_ransomware: false,
      epss: null, epss_percentile: null, epss_date: null, priority: 'critical',
    })
  })

  it('reads the findings summary for an optional repository', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({}))
    await getFindingsSummary({ repo: 'r 1' })
    expect(lastUrl()).toBe('/api/v1/security/findings/summary?repo=r+1')
    await getFindingsSummary()
    expect(lastUrl()).toBe('/api/v1/security/findings/summary')
  })

  it('reads the summary for an optional repository', async () => {
    spy = spyOn(globalThis, 'fetch').mockImplementation(async () => json({ total: 3 }))
    await getVulnScanSummary('r1')
    expect(lastUrl()).toBe('/api/v1/vuln/scans/summary?repo=r1')
    await getVulnScanSummary()
    expect(lastUrl()).toBe('/api/v1/vuln/scans/summary')
  })

  it('reads and deletes a single scan through its repository', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(json({ id: 's/1' }))
    await getVulnScan('my repo', 's/1')
    expect(lastUrl()).toBe('/api/v1/repositories/my%20repo/vuln/scans/s%2F1')
    spy.mockResolvedValue(new Response(null, { status: 204 }))
    await deleteVulnScan('my repo', 's/1')
    expect(lastUrl()).toBe('/api/v1/repositories/my%20repo/vuln/scans/s%2F1')
    expect((spy.mock.calls.at(-1)![1] as RequestInit).method).toBe('DELETE')
  })
})

describe('scan exports', () => {
  it('builds findings export URLs that carry the inbox filters and the format', () => {
    expect(findingsExportUrl({}, 'csv')).toBe('/api/v1/security/findings/export?format=csv')
    const u = findingsExportUrl({ type: 'vuln', repo: 'npm main', status: 'open' }, 'vex')
    const q = new URLSearchParams(u.split('?')[1])
    expect(Object.fromEntries(q)).toEqual({ type: 'vuln', repo: 'npm main', status: 'open', format: 'vex' })
  })

  it('carries the exploitation sort and filters into the export', () => {
    const u = findingsExportUrl({ type: 'vuln', sort: 'priority', kev: true, epss_min: 0.5, priority: 'kev' }, 'csv')
    expect(Object.fromEntries(new URLSearchParams(u.split('?')[1]))).toEqual({
      type: 'vuln', sort: 'priority', kev: 'true', epss_min: '0.5', priority: 'kev', format: 'csv',
    })
  })

  it('downloads through a preflight, then lets the browser stream the file', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response('{}', { status: 200, headers: { 'Content-Disposition': 'attachment; filename="vuln-scans.sarif"' } }),
    )
    const clicked: { href: string; download: string }[] = []
    const click = spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push({ href: this.getAttribute('href') ?? '', download: this.download })
    })
    await downloadScanExport('/api/v1/vuln/scans/export?format=sarif', 'sarif')
    click.mockRestore()
    expect(lastUrl()).toBe('/api/v1/vuln/scans/export?format=sarif')
    expect(clicked).toEqual([{ href: '/api/v1/vuln/scans/export?format=sarif', download: 'vuln-scans.sarif' }])
  })

  it('rejects with the server error and starts no download', async () => {
    spy = spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify({ error: 'admin access required', code: 'forbidden' }), {
        status: 403,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    const click = spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    await expect(downloadScanExport('/x', 'csv')).rejects.toThrow()
    expect(click).not.toHaveBeenCalled()
    click.mockRestore()
  })
})

describe('listVulnScans', () => {
  it('asks for the given artifacts in bounded requests and reads every page', async () => {
    const seen: URLSearchParams[] = []
    const fetching = spyOn(globalThis, 'fetch').mockImplementation((async (input: string) => {
      const q = new URL(String(input), 'http://localhost').searchParams
      seen.push(q)
      const first = q.getAll('artifact_id')[0]
      return new Response(JSON.stringify({ scans: [{ id: `${first}-${q.get('page')}` }], has_more: first === 'a0' && q.get('page') === '1' }), {
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch)
    try {
      const scans = await listVulnScans('r', Array.from({ length: 60 }, (_, i) => `a${i}`))
      expect(scans.map((s) => s.id)).toEqual(['a0-1', 'a0-2', 'a50-1'])
      expect(Math.max(...seen.map((q) => q.getAll('artifact_id').length))).toBe(50)
      seen.length = 0
      // No artifacts means no scans, not every scan of the repository.
      expect(await listVulnScans('r', [])).toEqual([])
      expect(seen).toHaveLength(0)
    } finally {
      fetching.mockRestore()
    }
  })
})
