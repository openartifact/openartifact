// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

/** Artifact ids per request: a digest takes about 90 characters of the URL. */
const ARTIFACTS_PER_REQUEST = 50

/**
 * Reads a list the server filters by `artifact_id`, in as many requests as the
 * ids need; without ids the whole list, for an empty array nothing.
 */
export async function listByArtifact<T>(
  artifactIds: readonly string[] | undefined,
  list: (params: Array<[string, string]>) => Promise<T[]>,
): Promise<T[]> {
  if (!artifactIds) return list([])
  const chunks: string[][] = []
  for (let i = 0; i < artifactIds.length; i += ARTIFACTS_PER_REQUEST) chunks.push(artifactIds.slice(i, i + ARTIFACTS_PER_REQUEST))
  const lists = await Promise.all(chunks.map((ids) => list(ids.map((id) => ['artifact_id', id]))))
  return lists.flat()
}
