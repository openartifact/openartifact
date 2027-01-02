// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ImageAttachment, ImageDetail } from '../api/images'
import type { SbomItem } from '../api/sbom'
import type { VexRecord } from '../api/vex'

/** `stored`: a report or decision kept by the server, which no one attached to the image. */
export type AttachedStatus = 'verified' | 'unverified' | 'unsigned' | 'stored'

export interface AttachedRow {
  id: string
  kind: ImageAttachment['kind']
  /** Empty for the whole image. */
  platform: string
  status: AttachedStatus
  predicateType: string
  provenance: ImageAttachment['provenance']
  /** The stored SBOM report, for administrators. */
  report?: SbomItem
  /** Number of VEX decisions recorded for the image or platform. */
  decisions?: number
}

const KINDS: readonly ImageAttachment['kind'][] = ['sbom', 'provenance', 'vex', 'signature', 'attestation']

const sameFormat = (report: SbomItem, type: string): boolean => type.toLowerCase().includes(report.format.startsWith('spdx') ? 'spdx' : 'cyclonedx')

const status = (a: ImageAttachment): AttachedStatus => (a.verified ? 'verified' : a.signed ? 'unverified' : 'unsigned')

/** One list of what is known about an image: its attachments, the SBOM reports stored for it and the VEX decisions recorded for it. */
export function attachedRows(image: Pick<ImageDetail, 'attachments' | 'platforms'>, reports: readonly SbomItem[], decisions: readonly VexRecord[]): AttachedRow[] {
  const platforms = new Map(image.platforms.map((p) => [p.digest, p.platform]))
  const left = new Set(reports)
  const rows = image.attachments.map((a, i): AttachedRow => {
    const report = a.kind === 'sbom' ? [...left].find((r) => r.artifact_id === a.subject && sameFormat(r, a.predicate_type)) : undefined
    if (report) left.delete(report)
    return { id: `${a.digest}-${a.subject}-${i}`, kind: a.kind, platform: a.platform, status: status(a), predicateType: a.predicate_type, provenance: a.provenance, report }
  })
  for (const report of left) {
    rows.push({ id: report.id, kind: 'sbom', platform: platforms.get(report.artifact_id) ?? '', status: 'stored', predicateType: '', provenance: null, report })
  }
  const counts = new Map<string, number>()
  for (const d of decisions) {
    const platform = platforms.get(d.artifact_id) ?? ''
    counts.set(platform, (counts.get(platform) ?? 0) + 1)
  }
  for (const [platform, count] of counts) {
    rows.push({ id: `vex-${platform}`, kind: 'vex', platform, status: 'stored', predicateType: '', provenance: null, decisions: count })
  }
  return rows.sort((a, b) => KINDS.indexOf(a.kind) - KINDS.indexOf(b.kind) || a.platform.localeCompare(b.platform))
}
