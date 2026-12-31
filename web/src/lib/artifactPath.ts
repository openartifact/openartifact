// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { FORMAT_IDS } from './formats.generated'

const FORMATS: ReadonlySet<string> = new Set(FORMAT_IDS)

/** Percent-encodes the first letter of an encoded segment; the router decodes it back. */
function escapeFirst(segment: string): string {
  return `%${segment.charCodeAt(0).toString(16)}${segment.slice(1)}`
}

/** Encodes each `/`-separated segment: package names keep their raw slashes in the URL. */
function encodeSegments(value: string): string {
  // `@` is legal in a path and keeps npm scopes readable.
  return value.split('/').map((s) => encodeURIComponent(s).replaceAll('%40', '@')).join('/')
}

/**
 * Path of an artifact page: `/repos/:repo/packages/:pkg` or, with a version,
 * `/repos/:repo/packages/:pkg/versions/:v`. The package name (npm scope, docker
 * image path, go module) and the version keep raw slashes, which the
 * `:pkg(.+)` / `:v(.+)` route params match. Always build artifact links with
 * this, never through `{ name, params }` (the router would encode `/` as `%2F`).
 */
export function artifactPath(repo: string, pkg: string, version?: string): string {
  // A `versions` segment inside the name, in any case (routes match case-insensitively), would
  // match the `/versions/` delimiter of the version route; its first letter is percent-encoded.
  const segments = encodeSegments(pkg)
    .split('/')
    .map((s) => (s.toLowerCase() === 'versions' ? escapeFirst(s) : s))
  // A name of two segments that starts with a format id (`docker/dockerfile`, `composer/semver`)
  // reads as an old `/packages/:format/:pkg` link, which the router redirects to `:pkg`.
  if (segments.length === 2 && FORMATS.has(segments[0])) segments[0] = escapeFirst(segments[0])
  const name = segments.join('/')
  const base = `/repos/${encodeURIComponent(repo)}/packages/${name}`
  return version ? `${base}/versions/${encodeSegments(version)}` : base
}
