// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * The path the server is published under ("/artifacts" for BASE_URL
 * https://host/artifacts, "" at the host root). The server writes it into the
 * app shell as `<meta name="oa-base-path">` (web/embed.go); without one the app
 * lives at the root.
 */
export const BASE_PATH: string = readBasePath()

function readBasePath(): string {
  if (typeof document === 'undefined') return ''
  return normalizeBasePath(document.querySelector<HTMLMetaElement>('meta[name="oa-base-path"]')?.content)
}

/** "/a/b" for "a/b/", "/a/b" or "/a/b/"; "" for nothing, "/" or a value that is not a plain path. */
export function normalizeBasePath(raw: string | null | undefined): string {
  const trimmed = (raw ?? '').trim().replace(/\/+$/, '')
  if (!trimmed) return ''
  const path = trimmed.startsWith('/') ? trimmed : `/${trimmed}`
  // Only a plain path: never a scheme, host, query or fragment.
  return /^(\/[A-Za-z0-9._~%!$&'()*+,;=:@-]+)+$/.test(path) ? path : ''
}

/**
 * A server path ("/api/v1/...", "/repos/...") as the browser must request it:
 * below the base path. Anything that is not root-relative (an absolute URL,
 * "//host", a relative path) is returned unchanged. Apply it once, where the
 * path becomes a request or a link: a path never carries the base path before.
 */
export function withBase(path: string, base: string = BASE_PATH): string {
  if (!base || !path.startsWith('/') || path.startsWith('//')) return path
  return base + path
}

/** The in-app path of a browser path: the base path removed ("/artifacts/repos" → "/repos"). */
export function withoutBase(path: string, base: string = BASE_PATH): string {
  if (!base) return path
  if (path === base) return '/'
  return path.startsWith(`${base}/`) ? path.slice(base.length) : path
}

/** The current location as an in-app path (pathname without the base path, plus the query). */
export function appLocation(): string {
  return withoutBase(window.location.pathname) + window.location.search
}

/** Origin and base path: what package clients and copied links address the server by. */
export function publicOrigin(): string {
  return window.location.origin + BASE_PATH
}
