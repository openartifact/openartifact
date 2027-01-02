// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import type { VulnScan } from '../../api/security'
import { isInside, packageFindings } from '../packageContents'

describe('isInside', () => {
  it.each([
    ['package/node_modules/lodash/index.js', true],
    ['package/node_modules/lodash.merge/index.js', false],
    ['WEB-INF/lib/a-1.jar', true],
    ['WEB-INF/lib/a-1.jar.sha1', false],
  ])('%s: %p', (path, want) => {
    expect(isInside(path, ['package/node_modules/lodash', 'WEB-INF/lib/a-1.jar'])).toBe(want)
  })
})

describe('packageFindings', () => {
  it('lists the findings of the package and of its bundled dependencies once, the most severe first', () => {
    const low = { id: 'CVE-1', severity: 'LOW' }
    const high = { id: 'CVE-2', severity: 'HIGH', package: 'lodash@4.17.20', paths: ['package/node_modules/lodash'] }
    const scan = { vulnerabilities: [low], bundled: { status: 'completed', scanned: 1, truncated: false, vulnerabilities: [high] } } as unknown as VulnScan
    expect(packageFindings([scan, scan]).map((f) => [f.id, f.package, f.paths])).toEqual([
      ['CVE-2', 'lodash@4.17.20', ['package/node_modules/lodash']],
      ['CVE-1', '', []],
    ])
  })

  it('reads a scan made before bundled dependencies were looked up', () => {
    expect(packageFindings([{ vulnerabilities: [] } as unknown as VulnScan])).toEqual([])
  })
})
