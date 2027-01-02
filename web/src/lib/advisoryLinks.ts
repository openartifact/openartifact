// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { safeUrl } from './branding'

/** The public page of an advisory, by the form of its id; the first match wins. */
const SOURCES: readonly (readonly [RegExp, (id: string) => string])[] = [
  [/^CVE-\d{4}-\d{4,}$/i, (id) => `https://nvd.nist.gov/vuln/detail/${id.toUpperCase()}`],
  // The last three groups of a GHSA id are lower case.
  [/^GHSA(-[0-9a-z]{4}){3}$/i, (id) => `https://github.com/advisories/GHSA${id.slice(4).toLowerCase()}`],
  [/^GO-\d{4}-\d+$/, (id) => `https://pkg.go.dev/vuln/${id}`],
  [/^RUSTSEC-\d{4}-\d+$/, (id) => `https://rustsec.org/advisories/${id}.html`],
  [/^(DSA|DLA)-\d+(-\d+)?$/, (id) => `https://security-tracker.debian.org/tracker/${id}`],
  [/^USN-\d+-\d+$/, (id) => `https://ubuntu.com/security/notices/${id}`],
  [/^RH[SBE]A-\d{4}:\d+$/, (id) => `https://access.redhat.com/errata/${id}`],
  [/^(PYSEC|MAL|OSV|RSEC|HSEC|PSF|ALPINE-CVE|DEBIAN-CVE|UBUNTU-CVE|ALSA|RLSA)-[\w.:-]+$/, (id) => `https://osv.dev/vulnerability/${encodeURIComponent(id)}`],
]

/** Where the advisory of a vulnerability id is published; '' for an id of an unknown source. */
export function advisoryUrl(id: string): string {
  const source = SOURCES.find(([form]) => form.test(id))
  return source ? source[1](id) : ''
}

/** The page of a weakness id ("CWE-79"); '' for anything else. */
export function weaknessUrl(cwe: string): string {
  const number = /^CWE-(\d+)$/i.exec(cwe)?.[1]
  return number ? `https://cwe.mitre.org/data/definitions/${number}.html` : ''
}

/** The web links a scanner gave, once each, without those in `shown`. They come from outside: anything but http(s) is dropped. */
export function referenceLinks(references: readonly string[], shown: readonly string[]): string[] {
  return [...new Set(references.map((r) => safeUrl(r)))].filter((url) => url !== '' && !shown.includes(url))
}
