// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { vulnFindings, type VulnFinding, type VulnScan } from '../api/security'
import { compareVulns } from './exploitPriority'

/** One vulnerability of a package, or of a dependency bundled inside it. */
export interface PackageFinding extends VulnFinding {
  key: string
  /** Directories or jars inside the package that hold the dependency; empty for the package itself. */
  paths: string[]
}

/** Whether a file is one of `paths` or below one. */
export function isInside(file: string, paths: readonly string[]): boolean {
  return paths.some((p) => file === p || file.startsWith(`${p}/`))
}

/** The findings of a package's scans, most urgent first, each vulnerability of a dependency once. */
export function packageFindings(scans: readonly VulnScan[]): PackageFinding[] {
  const found = new Map<string, PackageFinding>()
  const add = (f: VulnFinding, paths: string[]): void => {
    const key = `${f.id} ${f.package}`
    if (!found.has(key)) found.set(key, { ...f, key, paths })
  }
  for (const scan of scans) {
    for (const f of vulnFindings(scan)) add(f, [])
    const bundled = scan.bundled?.vulnerabilities ?? []
    vulnFindings({ ...scan, vulnerabilities: bundled }).forEach((f, i) => add(f, bundled[i]?.paths ?? []))
  }
  return [...found.values()].sort(compareVulns)
}
