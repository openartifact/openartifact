// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import type { ImagePackage, ImageStep } from '../../api/images'
import type { VulnScan } from '../../api/security'
import { commandLines, countByLayer, imageFindings, layerNumbers, pickPlatform, stepCommand, stepGroups, storedImagePath } from '../imageLayers'

const pkg = (name: string, layer: string): ImagePackage => ({ name, version: '1', purl: '', licenses: [], scan_package: '', layer })
const scan = (...vulnerabilities: object[]): VulnScan => ({ vulnerabilities }) as unknown as VulnScan
const step = (digest: string): ImageStep => ({ digest, media_type: '', size: 0, created_by: '', created_at: null })

describe('image layers', () => {
  it.each([
    ['RUN /bin/sh -c apt-get update # buildkit', 'RUN apt-get update'],
    ['RUN |1 VERSION=2 /bin/sh -c make # buildkit', 'RUN make'],
    ['/bin/sh -c #(nop)  CMD ["bash"]', 'CMD ["bash"]'],
    ['/bin/sh -c yarn install', 'RUN yarn install'],
    ['COPY a b # buildkit', 'COPY a b'],
    ['', ''],
  ])('shows %p as %p', (raw, shown) => {
    expect(stepCommand(raw)).toBe(shown)
  })

  it.each([
    ['RUN apt-get update     && apt-get install -y curl || true', ['RUN apt-get update', '&& apt-get install -y curl', '|| true']],
    ['RUN set -eux; \tcd /src;  make', ['RUN set -eux;', 'cd /src;', 'make']],
    [`RUN echo "a && b;  c" 'd || e; f' \\; && x`, [`RUN echo "a && b;  c" 'd || e; f' \\;`, '&& x']],
    ["RUN echo it's && x", ["RUN echo it's", '&& x']],
    ['RUN a\n  && b', ['RUN a', '  && b']],
    ['COPY a && b', ['COPY a && b']],
    ['', ['']],
  ])('breaks %p into lines', (command, lines) => {
    expect(commandLines(command)).toEqual(lines)
  })

  it('links a tag, and the manifest a proxy cached', () => {
    expect(storedImagePath({ repository: 'oci', package: 'oci/team/base', version: '1.0' }, 'linux/arm64')).toBe('/repos/oci/packages/oci/team/base/versions/1.0?platform=linux%2Farm64')
    expect(storedImagePath({ repository: 'hub', package: 'library/debian/manifests/13', version: '' }, '')).toBe('/repos/hub/packages/library/debian/manifests/13')
  })

  it.each([
    ['linux/arm64/v8', 'linux/arm64/v8'],
    ['linux/arm64', 'linux/arm64/v8'],
    ['linux/arm/v7', 'linux/arm/v7'],
    ['windows/amd64', 'linux/amd64'],
    [undefined, 'linux/amd64'],
  ])('opens %p on %p', (wanted, shown) => {
    const platforms = ['linux/amd64', 'linux/arm/v6', 'linux/arm/v7', 'linux/arm64/v8'].map((platform) => ({ digest: platform, platform }))
    expect(pickPlatform(platforms, wanted)?.platform).toBe(shown)
  })

  it('ties a finding to the layer of its package, once for several scans', () => {
    const osv = scan({ id: 'CVE-1', severity: 'LOW', package: 'a@1' }, { id: 'CVE-2', severity: 'CRITICAL', package: 'b@1' })
    const trivy = scan({ id: 'CVE-1', severity: 'LOW', package: 'a@1' }, { id: 'CVE-1', severity: 'LOW', package: 'c@1' })
    const findings = imageFindings([osv, trivy], [pkg('a', 'L1'), pkg('b', 'L2')])

    expect(findings.map((f) => [f.id, f.package, f.layer])).toEqual([
      ['CVE-2', 'b@1', 'L2'],
      ['CVE-1', 'a@1', 'L1'],
      ['CVE-1', 'c@1', ''],
    ])
    expect(Object.fromEntries(countByLayer(findings))).toEqual({
      L1: { critical: 0, high: 0, medium: 0, low: 1 },
      L2: { critical: 1, high: 0, medium: 0, low: 0 },
    })
  })

  it('finds the layer by the name the scanner uses, before the one the SBOM shows', () => {
    const maven = { ...pkg('log4j-core', 'L1'), scan_package: 'org.apache.logging.log4j:log4j-core@1' }
    const scoped = { ...pkg('core', 'L2'), scan_package: '@acme/core@1' }
    const plain = { ...pkg('core', 'L3'), scan_package: 'core@1' }
    const names = [maven.scan_package, scoped.scan_package, plain.scan_package, 'log4j-core@1']
    const found = imageFindings([scan(...names.map((name) => ({ id: 'CVE-1', severity: 'LOW', package: name })))], [maven, scoped, plain])

    expect(Object.fromEntries(found.map((f) => [f.package, f.layer]))).toEqual({
      [maven.scan_package]: 'L1',
      [scoped.scan_package]: 'L2',
      [plain.scan_package]: 'L3',
      'log4j-core@1': 'L1',
    })
  })

  it('counts a layer that occurs more than once only in the first group that has it', () => {
    const count = (critical: number) => ({ critical, high: 0, medium: 0, low: 0 })
    const base = { name: 'alpine', digest: '', steps: 3, stored: null }
    const steps = ['A', 'B', 'A', 'B', 'C', 'C'].map(step)
    const groups = stepGroups({ steps, base }, new Map([['A', count(1)], ['B', count(2)], ['C', count(4)]]))

    expect(groups.map((g) => [g.start, g.steps.length, g.counts.critical])).toEqual([[0, 3, 3], [3, 3, 4]])
  })

  it('numbers a layer by its first step', () => {
    expect([...layerNumbers([step('A'), step(''), step('B'), step('A')])]).toEqual([['A', 0], ['B', 2]])
  })
})
