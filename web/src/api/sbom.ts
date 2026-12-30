// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, downloadAttachment, JSON_HEADERS } from './client'
import type { SbomReport } from './generated/types.gen'
import { listByArtifact } from '../lib/artifactFilter'

/** One stored SBOM report; `artifact_id` is the package row (file) it describes. */
export type SbomItem = Required<Pick<SbomReport, 'id' | 'artifact_id' | 'format'>> &
  Pick<SbomReport, 'spec_version' | 'component_count' | 'generated_at' | 'created_at'>

/** Document formats a report can be generated in. */
export const SBOM_FORMATS = ['cyclonedx', 'spdx', 'spdx-json', 'spdx3-json'] as const
export type SbomFormat = (typeof SBOM_FORMATS)[number]

/** Subset of a CycloneDX JSON document, as streamed by the /download route. */
export interface CycloneDxDocument {
  components?: Array<{ 'bom-ref'?: string; name: string; version?: string }>
  dependencies?: Array<{ ref: string; dependsOn?: string[] }>
  vulnerabilities?: Array<{ affects?: Array<{ ref: string }> }>
}

const sbomUrl = (repo: string): string => `/api/v1/repositories/${encodeURIComponent(repo)}/sbom`

const downloadUrl = (repo: string, id: string): string => `${sbomUrl(repo)}/${encodeURIComponent(id)}/download`

/** The repository's reports, or only those of `artifactIds`. */
export function listSboms(repo: string, artifactIds?: readonly string[]): Promise<SbomItem[]> {
  return listByArtifact(artifactIds, async (params) => {
    const query = params.length > 0 ? `?${new URLSearchParams(params)}` : ''
    const res = await request<{ reports?: SbomItem[] }>(`${sbomUrl(repo)}${query}`)
    return res?.reports ?? []
  })
}

export function getSbomDocument(repo: string, id: string): Promise<CycloneDxDocument> {
  return request<CycloneDxDocument>(downloadUrl(repo, id))
}

/** Generates (and stores) the report of one package row. */
export function generateSbom(repo: string, artifactId: string, format: SbomFormat): Promise<void> {
  return request<void>(`${sbomUrl(repo)}/generate`, {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ artifact_id: artifactId, format }),
  })
}

/** Saves the stored document; the server names the file. */
export function downloadSbom(repo: string, report: Pick<SbomItem, 'id' | 'format'>): Promise<void> {
  return downloadAttachment(downloadUrl(repo, report.id), `sbom-${report.format}.json`)
}

export function deleteSbom(repo: string, id: string): Promise<void> {
  return request<void>(`${sbomUrl(repo)}/${encodeURIComponent(id)}`, { method: 'DELETE' })
}
