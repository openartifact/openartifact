// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request } from './client'
import type { ImageDetail, ImagePackages, ImageStep } from './generated/types.gen'

export type { ImageDetail, ImageStep }
export type ImageAttachment = ImageDetail['attachments'][number]
export type ImagePackageList = ImagePackages
export type ImagePackage = ImagePackages['packages'][number]

const imageUrl = (repo: string, digest: string): string => `/api/v1/repositories/${encodeURIComponent(repo)}/images/${encodeURIComponent(digest)}`

/** The build steps and layers of an image, or the platforms of a multi-platform one. */
export function getImage(repo: string, digest: string): Promise<ImageDetail> {
  return request<ImageDetail>(imageUrl(repo, digest))
}

/** The packages the image's SBOMs list, each with the layer it came from; global admins only. */
export function listImagePackages(repo: string, digest: string): Promise<ImagePackageList> {
  return request<ImagePackageList>(`${imageUrl(repo, digest)}/packages`)
}
