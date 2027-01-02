// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { advisoryUrl, referenceLinks, weaknessUrl } from '../advisoryLinks'

describe('advisoryUrl', () => {
  it.each([
    ['CVE-2021-23337', 'https://nvd.nist.gov/vuln/detail/CVE-2021-23337'],
    ['GHSA-35JH-R3H4-6JHM', 'https://github.com/advisories/GHSA-35jh-r3h4-6jhm'],
    ['GO-2024-2687', 'https://pkg.go.dev/vuln/GO-2024-2687'],
    ['RUSTSEC-2021-0003', 'https://rustsec.org/advisories/RUSTSEC-2021-0003.html'],
    ['DSA-5532-1', 'https://security-tracker.debian.org/tracker/DSA-5532-1'],
    ['USN-6450-1', 'https://ubuntu.com/security/notices/USN-6450-1'],
    ['RHSA-2024:1234', 'https://access.redhat.com/errata/RHSA-2024:1234'],
    ['PYSEC-2023-62', 'https://osv.dev/vulnerability/PYSEC-2023-62'],
    ['DEBIAN-CVE-2024-2511', 'https://osv.dev/vulnerability/DEBIAN-CVE-2024-2511'],
    ['TEMP-0841856-B18BAF', ''],
    ['CVE-2021-1/../../evil', ''],
    ['', ''],
  ])('%s', (id, url) => {
    expect(advisoryUrl(id)).toBe(url)
  })
})

it('links a weakness to its definition', () => {
  expect(weaknessUrl('CWE-79')).toBe('https://cwe.mitre.org/data/definitions/79.html')
  expect(weaknessUrl('NVD-CWE-noinfo')).toBe('')
})

it('keeps each web link once and drops other schemes', () => {
  const links = ['https://a.example/1', 'https://a.example/1', 'javascript:alert(1)', 'not a url', 'https://shown.example/']
  expect(referenceLinks(links, ['https://shown.example/'])).toEqual(['https://a.example/1'])
})
