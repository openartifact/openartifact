// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, JSON_HEADERS } from './client'
import type { DockerGcReport } from './generated'

export type { DockerGcReport }

/**
 * Runs (or, with `dryRun`, previews) registry garbage collection with the configured grace period.
 * The server answers when the run is over.
 */
export function runDockerGc(repo: string, dryRun: boolean): Promise<DockerGcReport> {
  return request<DockerGcReport>(`/api/v1/repositories/${encodeURIComponent(repo)}/registry-gc`, {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ dry_run: dryRun }),
  })
}
