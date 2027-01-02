// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { GetApiV1RepositoriesByNameImagesByDigestPackagesResponses, GetApiV1RepositoriesByNameImagesByDigestResponses, ImageStep } from '../../api/generated/types.gen'
import type { DemoRepository } from '../fixtures/repos'
import { failure, type DemoRequest, type DemoRoute, type Ok } from '../http'
import { repoFiles } from '../query'
import type { DemoFile } from '../state'
import { withRepo } from './repos'

const layer = (n: number): string => `sha256:${String(n).repeat(64)}`

/** The steps of every demo image; the layers share out the size of the image. */
const STEPS: { command: string; layer?: string; share?: number }[] = [
  { command: "# debian.sh --arch 'amd64' out/ 'bookworm'", layer: layer(1), share: 0.35 },
  { command: 'RUN /bin/sh -c apt-get update && apt-get install -y --no-install-recommends ca-certificates libwebp7 # buildkit', layer: layer(2), share: 0.25 },
  { command: 'COPY /out/app /usr/local/bin/app # buildkit', layer: layer(3), share: 0.4 },
  { command: 'USER 65532' },
  { command: 'ENTRYPOINT ["/usr/local/bin/app"]' },
]

const PACKAGES: Ok<GetApiV1RepositoriesByNameImagesByDigestPackagesResponses>['packages'] = [
  ['golang.org/x/crypto', '0.17.0', 'BSD-3-Clause', 3],
  ['golang.org/x/net', '0.16.0', 'BSD-3-Clause', 3],
  ['libc6', '2.36-9+deb12u4', 'LGPL-2.1-or-later', 1],
  ['libncursesw6', '6.4-4', 'MIT-open-group', 1],
  ['libssl3', '3.0.13-1~deb12u1', 'Apache-2.0', 1],
  ['libtinfo6', '6.4-4', 'MIT-open-group', 1],
  ['libwebp7', '1.2.4-0.2', 'BSD-3-Clause', 2],
].map(([name, version, license, n]) => ({ name: String(name), version: String(version), purl: '', licenses: [String(license)], layer: layer(Number(n)) }))

function findImage({ state, params }: DemoRequest, repo: DemoRepository): DemoFile | undefined {
  return repoFiles(state, repo).find((f) => f.format === 'docker' && params.digest === `sha256:${f.sha256}`)
}

function getImage(req: DemoRequest, repo: DemoRepository): Ok<GetApiV1RepositoriesByNameImagesByDigestResponses> | Response {
  const file = findImage(req, repo)
  if (!file) return failure(404, 'the repository has no image with this digest', 'not_found')
  const steps = STEPS.map(
    (s): ImageStep => ({
      digest: s.layer ?? '',
      media_type: s.layer ? 'application/vnd.oci.image.layer.v1.tar+gzip' : '',
      size: Math.round(file.size * (s.share ?? 0)),
      created_by: s.command,
      created_at: file.created_at,
    }),
  )
  const digest = `sha256:${file.sha256}`
  const attached = { subject: digest, platform: '', signed: false, verified: false, created_at: null }
  return {
    digest, platforms: [], platform: 'linux/amd64', created_at: file.created_at, size: file.size, steps, history: true,
    attachments: [
      { ...attached, digest: layer(8), kind: 'sbom', predicate_type: 'https://spdx.dev/Document', provenance: null },
      {
        ...attached, digest: layer(9), kind: 'provenance', predicate_type: 'https://slsa.dev/provenance/v1',
        provenance: {
          builder: 'https://ci.example.com/builder', build_type: 'https://github.com/moby/buildkit/blob/master/docs/attestations/slsa-definitions.md',
          source: 'https://git.example.com/acme/app', revision: '9f1c2d3', started_at: file.created_at, finished_at: file.created_at,
        },
      },
    ],
  }
}

function imagePackages(req: DemoRequest, repo: DemoRepository): Ok<GetApiV1RepositoriesByNameImagesByDigestPackagesResponses> | Response {
  return findImage(req, repo) ? { sbom: true, packages: PACKAGES } : failure(404, 'the repository has no image with this digest', 'not_found')
}

export const imageRoutes: DemoRoute[] = [
  ['GET', '/api/v1/repositories/:name/images/:digest', withRepo(getImage)],
  ['GET', '/api/v1/repositories/:name/images/:digest/packages', withRepo(imagePackages)],
]
