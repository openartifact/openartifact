// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { BASE_PATH, normalizeBasePath, withBase, withoutBase } from '../basePath'

describe('normalizeBasePath', () => {
  it.each([
    [undefined, ''],
    ['', ''],
    ['/', ''],
    ['/artifacts', '/artifacts'],
    ['/artifacts/', '/artifacts'],
    ['artifacts', '/artifacts'],
    ['/a/b', '/a/b'],
    ['//evil.example', ''],
    ['https://evil.example/x', ''],
    ['/a?b', ''],
    ['/a#b', ''],
    ['/a b', ''],
  ])('%p → %p', (raw, want) => {
    expect(normalizeBasePath(raw)).toBe(want)
  })
})

describe('withBase / withoutBase', () => {
  it('leaves everything alone at the host root', () => {
    expect(BASE_PATH).toBe('')
    expect(withBase('/api/v1/x')).toBe('/api/v1/x')
    expect(withoutBase('/repos')).toBe('/repos')
  })

  it('puts root-relative paths below the base path', () => {
    expect(withBase('/api/v1/repositories?x=1', '/artifacts')).toBe('/artifacts/api/v1/repositories?x=1')
    expect(withBase('/', '/artifacts')).toBe('/artifacts/')
  })

  it('never touches absolute, scheme-relative or relative URLs', () => {
    expect(withBase('https://x.example/a', '/artifacts')).toBe('https://x.example/a')
    expect(withBase('//x.example/a', '/artifacts')).toBe('//x.example/a')
    expect(withBase('assets/a.js', '/artifacts')).toBe('assets/a.js')
  })

  it('removes the base path from a browser path', () => {
    expect(withoutBase('/artifacts/login', '/artifacts')).toBe('/login')
    expect(withoutBase('/artifacts', '/artifacts')).toBe('/')
    expect(withoutBase('/artifactsx/login', '/artifacts')).toBe('/artifactsx/login')
  })
})
