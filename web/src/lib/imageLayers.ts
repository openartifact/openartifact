// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ImageDetail, ImagePackage, ImageStep } from '../api/images'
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

/** The findings of the image's scans, most urgent first, each tied to the layer of its package. */
export function imageFindings(scans: readonly VulnScan[], packages: readonly ImagePackage[]): ImageFinding[] {
  const layers = new Map<string, string>()
  const add = (key: string, layer: string): void => {
    if (key && layer && !layers.has(key)) layers.set(key, layer)
  }
  for (const p of packages) add(p.scan_package, p.layer)
  // An imported report names packages its own way, often as the SBOM does.
  for (const p of packages) add(`${p.name}@${p.version}`, p.layer)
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

/** A part of an image: what its base image brought in, or what was added to it. */
export interface StepGroup {
  /** The base image; null for the image's own steps, and when the base is unknown. */
  base: ImageDetail['base']
  /** Number of the group's first step in the image. */
  start: number
  steps: ImageStep[]
  counts: SeverityCounts
}

/** The steps of an image, the base image's apart from its own when the base is known. */
export function stepGroups(image: Pick<ImageDetail, 'steps' | 'base'>, counts: ReadonlyMap<string, SeverityCounts>): StepGroup[] {
  const split = image.base?.steps ?? 0
  // A layer can occur in both groups: its findings count in the first, the one that brought it in.
  const seen = new Set<string>()
  return [
    { base: image.base, start: 0, steps: image.steps.slice(0, split) },
    { base: null, start: split, steps: image.steps.slice(split) },
  ]
    .filter((g) => g.steps.length > 0)
    .map((g) => {
      const sum: SeverityCounts = { critical: 0, high: 0, medium: 0, low: 0 }
      for (const { digest } of g.steps) {
        if (seen.has(digest)) continue
        seen.add(digest)
        const c = counts.get(digest)
        if (c) for (const s of ['critical', 'high', 'medium', 'low'] as const) sum[s] += c[s]
      }
      return { ...g, counts: sum }
    })
}

/** An image reference as people write it: Docker Hub's host and "library/" left out. */
export const shortImageName = (name: string): string => name.replace(/^docker\.io\/(library\/)?/, '')

/** The position of each layer in the list of steps, as the page numbers them (from 0). */
export function layerNumbers(steps: readonly ImageStep[]): Map<string, number> {
  const out = new Map<string, number>()
  steps.forEach((s, i) => {
    if (s.digest && !out.has(s.digest)) out.set(s.digest, i)
  })
  return out
}
