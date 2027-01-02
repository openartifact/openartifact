// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ImagePackage, ImageStep } from '../api/images'
import { vulnFindings, type VulnFinding, type VulnScan, type VulnSeverity } from '../api/security'
import { compareVulns } from './exploitPriority'

/** One vulnerability of one package of an image. */
export interface ImageFinding extends VulnFinding {
  /** Unique in the image: a vulnerability can affect several packages. */
  key: string
  /** Digest of the layer that brought the package in; empty when unknown. */
  layer: string
}

export type SeverityCounts = Record<VulnSeverity, number>

/** The command of a build step without the wrapping the builders add. */
export function stepCommand(createdBy: string): string {
  const text = createdBy.replace(/\s+# buildkit$/, '').trim()
  // The classic builder: "#(nop)" marks an instruction, anything else ran in the shell.
  const nop = /^\/bin\/sh -c #\(nop\)\s*/
  if (nop.test(text)) return text.replace(nop, '')
  const shell = /^(?:RUN )?(?:\|\d+ .*?)?\/bin\/sh -c /
  return shell.test(text) ? text.replace(shell, 'RUN ') : text
}

const packageKey = (p: Pick<ImagePackage, 'name' | 'version'>): string => `${p.name}@${p.version}`

/** The findings of the image's scans, most urgent first, each tied to the layer of its package. */
export function imageFindings(scans: readonly VulnScan[], packages: readonly ImagePackage[]): ImageFinding[] {
  const layers = new Map<string, string>()
  for (const p of packages) if (p.layer && !layers.has(packageKey(p))) layers.set(packageKey(p), p.layer)
  const found = new Map<string, ImageFinding>()
  for (const scan of scans) {
    for (const f of vulnFindings(scan)) {
      const key = `${f.id} ${f.package}`
      if (!found.has(key)) found.set(key, { ...f, key, layer: layers.get(f.package) ?? '' })
    }
  }
  return [...found.values()].sort(compareVulns)
}

/** Findings per layer digest, by severity. A finding of no known layer or severity is not counted. */
export function countByLayer(findings: readonly ImageFinding[]): Map<string, SeverityCounts> {
  const out = new Map<string, SeverityCounts>()
  for (const f of findings) {
    const severity = f.severity.toLowerCase()
    if (!f.layer || !(severity === 'critical' || severity === 'high' || severity === 'medium' || severity === 'low')) continue
    const counts = out.get(f.layer) ?? { critical: 0, high: 0, medium: 0, low: 0 }
    counts[severity]++
    out.set(f.layer, counts)
  }
  return out
}

/** The position of each layer in the list of steps, as the page numbers them (from 0). */
export function layerNumbers(steps: readonly ImageStep[]): Map<string, number> {
  const out = new Map<string, number>()
  steps.forEach((s, i) => {
    if (s.digest && !out.has(s.digest)) out.set(s.digest, i)
  })
  return out
}
