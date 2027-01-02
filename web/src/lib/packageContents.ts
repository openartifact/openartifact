// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { ContentFile } from '../api/contents'
import { vulnFindings, type VulnFinding, type VulnScan } from '../api/security'
import { compareVulns } from './exploitPriority'

/** One vulnerability of one dependency of a package. */
export interface PackageFinding extends VulnFinding {
  key: string
  /** Whether files of that dependency are inside the package, and not only declared by it. */
  bundled: boolean
}

/**
 * Tells the files of a dependency ("name@version") bundled in a package: an npm module, a jar inside a jar
 * or war, or a vendored Python distribution. Null when the name says too little to look for.
 */
export function bundledBy(dependency: string): ((path: string) => boolean) | null {
  const at = dependency.lastIndexOf('@')
  const name = at > 0 ? dependency.slice(0, at) : dependency
  const version = at > 0 ? dependency.slice(at + 1) : ''
  if (!name) return null
  const module = `/node_modules/${name}/`
  const jar = version ? `/${name.slice(name.lastIndexOf(':') + 1)}-${version}.jar` : ''
  const dist = version ? `/${name.replace(/[-.]+/g, '_')}-${version}.dist-info/`.toLowerCase() : ''
  return (path) => {
    const rooted = `/${path}`
    return rooted.includes(module) || (jar !== '' && rooted.endsWith(jar)) || (dist !== '' && rooted.toLowerCase().includes(dist))
  }
}

/** The findings of a package's scans, most urgent first, each vulnerability of a dependency once. */
export function packageFindings(scans: readonly VulnScan[], files: readonly ContentFile[]): PackageFinding[] {
  const found = new Map<string, PackageFinding>()
  const bundled = new Map<string, boolean>()
  for (const f of scans.flatMap((s) => vulnFindings(s))) {
    const key = `${f.id} ${f.package}`
    if (found.has(key)) continue
    if (!bundled.has(f.package)) {
      const match = bundledBy(f.package)
      bundled.set(f.package, match !== null && files.some((file) => match(file.path)))
    }
    found.set(key, { ...f, key, bundled: bundled.get(f.package) === true })
  }
  return [...found.values()].sort(compareVulns)
}
