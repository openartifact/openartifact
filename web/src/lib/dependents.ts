// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { PackageDependent } from '../api/artifact'
import { artifactPath } from './artifactPath'

/**
 * The version of a file a Maven proxy repository lists by its upstream path
 * (`org/acme/lib/1.2.0/lib-1.2.0.pom`): the directory above the file. A proxy
 * row has no version of its own; '' for a path that is no Maven file path.
 */
export function proxyPathVersion(path: string): string {
  const segments = path.split('/')
  return segments.length >= 4 ? segments[segments.length - 2] : ''
}

/**
 * Where the page of a dependent is: a hosted package by its name and version, a
 * proxy package by the upstream path of its cached pom (`path`).
 */
export function dependentPath(repo: string, dependent: Pick<PackageDependent, 'name' | 'version' | 'path'>): string {
  return dependent.path ? artifactPath(repo, dependent.path) : artifactPath(repo, dependent.name, dependent.version)
}
