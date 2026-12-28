// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, test } from 'bun:test'
import { createMemoryHistory, createRouter } from 'vue-router'
import { packageRoutes } from '../../router/routes/packages'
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
    expect(dependentPath({ repository: 'libs', name: 'com.acme:app', version: '2.0' })).toBe('/repos/libs/packages/com.acme%3Aapp/versions/2.0')
  })

  test('addresses a proxy dependent by the path of its cached pom', () => {
    expect(dependentPath({ repository: 'central', name: 'com.acme:app', version: '2.0', path: 'com/acme/app/2.0/app-2.0.pom' })).toBe(
      '/repos/central/packages/com/acme/app/2.0/app-2.0.pom',
    )
  })
})

describe('dependentPath through the router', () => {
  const resolve = async (to: string) => {
    const router = createRouter({ history: createMemoryHistory(), routes: packageRoutes })
    await router.push(to)
    return router.currentRoute.value
  }

  test.each(['versions', 'Versions', 'VERSIONS'])('a cached pom of a group named %s stays one package', async (group) => {
    const path = `com/${group}/lib/1.0/lib-1.0.pom`
    const route = await resolve(dependentPath({ repository: 'central', name: `com.${group}:lib`, version: '1.0', path }))
    expect(route.name).toBe('artifact')
    expect(route.params.pkg).toBe(path)
    expect(route.params.v).toBeUndefined()
  })

  test('a hosted dependent still splits into name and version', async () => {
    const route = await resolve(dependentPath({ repository: 'libs', name: 'com.acme:app', version: '2.0' }))
    expect(route.name).toBe('artifact-version')
    expect(route.params).toMatchObject({ pkg: 'com.acme:app', v: '2.0' })
  })
})
