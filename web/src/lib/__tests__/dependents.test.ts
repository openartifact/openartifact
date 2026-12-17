// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, test } from 'bun:test'
import { dependentPath, proxyPathVersion } from '../dependents'

describe('proxyPathVersion', () => {
  test('is the directory above the file', () => {
    expect(proxyPathVersion('org/acme/lib/1.2.0/lib-1.2.0.pom')).toBe('1.2.0')
    expect(proxyPathVersion('org/acme/lib/1.0-SNAPSHOT/lib-1.0-20240101.120000-1.jar')).toBe('1.0-SNAPSHOT')
  })

  test('is empty for a path that is no file of a version', () => {
    expect(proxyPathVersion('org/acme/maven-metadata.xml')).toBe('')
    expect(proxyPathVersion('')).toBe('')
  })
})

describe('dependentPath', () => {
  test('addresses a hosted dependent by name and version', () => {
    expect(dependentPath('libs', { name: 'com.acme:app', version: '2.0' })).toBe('/repos/libs/packages/com.acme%3Aapp/versions/2.0')
  })

  test('addresses a proxy dependent by the path of its cached pom', () => {
    expect(dependentPath('central', { name: 'com.acme:app', version: '2.0', path: 'com/acme/app/2.0/app-2.0.pom' })).toBe(
      '/repos/central/packages/com/acme/app/2.0/app-2.0.pom',
    )
  })
})
