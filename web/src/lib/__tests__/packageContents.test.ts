// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import type { VulnScan } from '../../api/security'
import { bundledBy, packageFindings } from '../packageContents'

const file = (path: string) => ({ path, size: 1, link: '' })

describe('bundledBy', () => {
  it.each([
    ['lodash@4.17.20', 'package/node_modules/lodash/index.js', true],
    ['lodash@4.17.20', 'package/node_modules/lodash.merge/index.js', false],
    ['@babel/core@7.0.0', 'package/node_modules/@babel/core/lib/index.js', true],
    ['org.slf4j:slf4j-api@2.0.1', 'WEB-INF/lib/slf4j-api-2.0.1.jar', true],
    ['org.slf4j:slf4j-api@2.0.1', 'WEB-INF/lib/slf4j-api-2.0.10.jar', false],
    ['typing-extensions@4.1.0', 'pip/_vendor/typing_extensions-4.1.0.dist-info/METADATA', true],
    ['lodash@4.17.20', 'package/src/lodash.js', false],
  ])('%s in %s: %p', (dependency, path, want) => {
    expect(bundledBy(dependency)!(path)).toBe(want)
  })

  it('has nothing to look for without a name', () => {
    expect(bundledBy('')).toBeNull()
  })
})

describe('packageFindings', () => {
  it('lists each vulnerability of a dependency once, the most severe first, and says which are bundled', () => {
    const scan = (...vulnerabilities: Record<string, unknown>[]) => ({ vulnerabilities }) as unknown as VulnScan
    const low = { id: 'CVE-1', severity: 'LOW', package: 'lodash@4.17.20' }
    const high = { id: 'CVE-2', severity: 'HIGH', package: 'axios@1.0.0' }
    const got = packageFindings([scan(low, high), scan(low)], [file('package/node_modules/lodash/index.js')])
    expect(got.map((f) => [f.id, f.bundled])).toEqual([['CVE-2', false], ['CVE-1', true]])
  })
})
