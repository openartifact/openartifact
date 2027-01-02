// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request } from './client'
import type { PackageContents } from './generated/types.gen'

export type { PackageContents }
export type ContentFile = PackageContents['files'][number]

/** The files inside one stored package file. */
export function getPackageContents(repo: string, fileId: string): Promise<PackageContents> {
  return request<PackageContents>(`/api/v1/repositories/${encodeURIComponent(repo)}/packages/${encodeURIComponent(fileId)}/contents`)
}
