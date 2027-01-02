// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import type { ImageAttachment } from '../../api/images'
import type { SbomItem } from '../../api/sbom'
import type { VexRecord } from '../../api/vex'
import { attachedRows } from '../imageAttachments'

const attachment = (over: Partial<ImageAttachment>): ImageAttachment => ({
  digest: 'd', subject: 'amd', platform: 'linux/amd64', kind: 'sbom', predicate_type: 'https://spdx.dev/Document', signed: false, verified: false, created_at: null, provenance: null, ...over,
})
const report = (id: string, artifact_id: string, format: string) => ({ id, artifact_id, format, component_count: 3 }) as SbomItem
const decision = (artifact_id: string) => ({ artifact_id }) as VexRecord
const platforms = [{ digest: 'amd', platform: 'linux/amd64' }, { digest: 'arm', platform: 'linux/arm64' }]

describe('attachedRows', () => {
  it('shows an SBOM pushed with the image once, with its stored report', () => {
    const rows = attachedRows({ platforms, attachments: [attachment({})] }, [report('r1', 'amd', 'spdx'), report('r2', 'amd', 'cyclonedx'), report('r3', 'file', 'spdx')], [])
    expect(rows.map((r) => [r.platform, r.status, r.report?.id])).toEqual([
      ['', 'stored', 'r3'],
      ['linux/amd64', 'unsigned', 'r1'],
      ['linux/amd64', 'stored', 'r2'],
    ])
  })

  it('tells signed, verified and unsigned attachments apart', () => {
    const attachments = [attachment({ kind: 'signature', signed: true }), attachment({ kind: 'provenance', signed: true, verified: true }), attachment({ kind: 'vex' })]
    expect(attachedRows({ platforms, attachments }, [], []).map((r) => [r.kind, r.status])).toEqual([
      ['provenance', 'verified'],
      ['vex', 'unsigned'],
      ['signature', 'unverified'],
    ])
  })

  it('counts the recorded VEX decisions per platform', () => {
    const rows = attachedRows({ platforms, attachments: [] }, [], [decision('file'), decision('index'), decision('arm')])
    expect(rows.map((r) => [r.kind, r.platform, r.decisions])).toEqual([['vex', '', 2], ['vex', 'linux/arm64', 1]])
  })
})
