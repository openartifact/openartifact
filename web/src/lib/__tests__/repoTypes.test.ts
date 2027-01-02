// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { ALL_FORMATS } from '../formats'
import {
  allowedFormats,
  coerceFormat,
  federationAvailable,
  isFormatAllowed,
  typeForFormat, upstreamUrlPlaceholder,
  upstreamUrlRequired,
} from '../repoTypes'

describe('allowedFormats', () => {
  it('offers nix for hosted, proxy and group repositories', () => {
    expect(allowedFormats('hosted')).toContain('nix')
    expect(allowedFormats('proxy')).toContain('nix')
    expect(allowedFormats('group')).toContain('nix')
  })
  it('offers pacman for hosted, proxy and group repositories', () => {
    expect(allowedFormats('hosted')).toContain('pacman')
    expect(allowedFormats('proxy')).toContain('pacman')
    expect(allowedFormats('group')).toContain('pacman')
  })
  it('offers every format but huggingface and p2 and cocoapods for hosted repositories', () => {
    expect(allowedFormats('hosted')).toEqual(ALL_FORMATS.filter((f) => f !== 'huggingface' && f !== 'p2' && f !== 'cocoapods'))
  })
  it('offers gitlfs for hosted repositories only', () => {
    expect(allowedFormats('hosted')).toContain('gitlfs')
    expect(allowedFormats('proxy')).not.toContain('gitlfs')
    expect(allowedFormats('group')).not.toContain('gitlfs')
    expect(isFormatAllowed('proxy', 'gitlfs')).toBe(false)
  })
  it('offers huggingface for proxy and group repositories only', () => {
    expect(allowedFormats('hosted')).not.toContain('huggingface')
    expect(allowedFormats('proxy')).toContain('huggingface')
    expect(allowedFormats('group')).toContain('huggingface')
    expect(isFormatAllowed('hosted', 'huggingface')).toBe(false)
  })
  it('offers cocoapods for proxy repositories only', () => {
    expect(allowedFormats('hosted')).not.toContain('cocoapods')
    expect(allowedFormats('proxy')).toContain('cocoapods')
    expect(allowedFormats('group')).not.toContain('cocoapods')
    expect(isFormatAllowed('group', 'cocoapods')).toBe(false)
    expect(coerceFormat('group', 'cocoapods')).toBe(allowedFormats('group')[0])
  })
  it('restricts proxy to ansible, apk, cargo, cocoapods, composer, conan, conda, cran, deb, docker, go, helm, huggingface, ivy, maven, nix, npm, nuget, p2, pacman, pub, pypi, raw, rpm, rubygems, sbt, swift, terraform and xbps in picker order', () => {
    expect(allowedFormats('proxy')).toEqual(['ansible', 'apk', 'cargo', 'cocoapods', 'composer', 'conan', 'conda', 'cran', 'deb', 'docker', 'go', 'helm', 'huggingface', 'ivy', 'maven', 'nix', 'npm', 'nuget', 'p2', 'pacman', 'pub', 'pypi', 'raw', 'rpm', 'rubygems', 'sbt', 'swift', 'terraform', 'xbps'])
  })
  it('offers p2 for proxy repositories only', () => {
    expect(allowedFormats('proxy')).toContain('p2')
    expect(allowedFormats('hosted')).not.toContain('p2')
    expect(allowedFormats('group')).not.toContain('p2')
    expect(coerceFormat('group', 'p2')).toBe(allowedFormats('group')[0])
    expect(upstreamUrlRequired('p2')).toBe(true)
    expect(upstreamUrlPlaceholder('p2')).toBe('https://download.eclipse.org/releases/2024-12')
  })
  it('restricts group to ansible, apk, cargo, composer, conan, conda, cran, deb, docker, go, helm, huggingface, ivy, maven, nix, npm, nuget, pacman, pub, pypi, raw, rpm, rubygems, sbt, swift and terraform', () => {
    expect(allowedFormats('group')).toEqual(['ansible', 'apk', 'cargo', 'composer', 'conan', 'conda', 'cran', 'deb', 'docker', 'go', 'helm', 'huggingface', 'ivy', 'maven', 'nix', 'npm', 'nuget', 'pacman', 'pub', 'pypi', 'raw', 'rpm', 'rubygems', 'sbt', 'swift', 'terraform'])
    expect(isFormatAllowed('group', 'deb')).toBe(true)
    expect(isFormatAllowed('group', 'rpm')).toBe(true)
    expect(isFormatAllowed('group', 'conda')).toBe(true)
    expect(isFormatAllowed('group', 'bogus')).toBe(false)
  })
  it('does not leak the shared format list through mutation', () => {
    allowedFormats('hosted').pop()
    expect(allowedFormats('hosted')).toEqual(ALL_FORMATS.filter((f) => f !== 'huggingface' && f !== 'p2' && f !== 'cocoapods'))
  })
})

describe('coerceFormat', () => {
  it('keeps a supported format', () => {
    expect(coerceFormat('proxy', 'rpm')).toBe('rpm')
    expect(coerceFormat('hosted', 'docker')).toBe('docker')
  })
  it('falls back to the first allowed format when unsupported', () => {
    expect(coerceFormat('proxy', 'bogus')).toBe(allowedFormats('proxy')[0])
    expect(coerceFormat('group', 'bogus')).toBe(allowedFormats('group')[0])
  })
  it('keeps docker for proxy and group', () => {
    expect(coerceFormat('proxy', 'docker')).toBe('docker')
    expect(coerceFormat('group', 'docker')).toBe('docker')
  })
  it('moves huggingface to the first hosted format when the type becomes hosted', () => {
    expect(coerceFormat('hosted', 'huggingface')).toBe(allowedFormats('hosted')[0])
    expect(coerceFormat('proxy', 'huggingface')).toBe('huggingface')
  })
})

describe('upstream URL', () => {
  it('is optional only for cargo, cocoapods, conan, docker, go, nuget, pypi, rubygems terraform and huggingface (well-known defaults)', () => {
    expect(upstreamUrlRequired('terraform')).toBe(false)
    expect(upstreamUrlPlaceholder('terraform')).toBe('https://registry.terraform.io')
    expect(upstreamUrlRequired('docker')).toBe(false)
    expect(upstreamUrlRequired('pypi')).toBe(false)
    expect(upstreamUrlRequired('cargo')).toBe(false)
    expect(upstreamUrlRequired('go')).toBe(false)
    expect(upstreamUrlRequired('nuget')).toBe(false)
    expect(upstreamUrlRequired('conan')).toBe(false)
    expect(upstreamUrlRequired('rubygems')).toBe(false)
    expect(upstreamUrlRequired('huggingface')).toBe(false)
    expect(upstreamUrlRequired('cocoapods')).toBe(false)
    expect(upstreamUrlPlaceholder('cocoapods')).toBe('https://cdn.cocoapods.org')
    expect(upstreamUrlPlaceholder('huggingface')).toBe('https://huggingface.co')
    expect(upstreamUrlRequired('maven')).toBe(true)
    expect(upstreamUrlPlaceholder('go')).toBe('https://proxy.golang.org')
    expect(upstreamUrlPlaceholder('docker')).toBe('https://registry-1.docker.io')
    expect(upstreamUrlPlaceholder('pypi')).toBe('https://pypi.org/simple')
    expect(upstreamUrlPlaceholder('cargo')).toBe('https://index.crates.io')
    expect(upstreamUrlPlaceholder('nuget')).toBe('https://api.nuget.org/v3/index.json')
    expect(upstreamUrlRequired('sbt')).toBe(true)
    expect(upstreamUrlRequired('ivy')).toBe(true)
    expect(upstreamUrlPlaceholder('conan')).toBe('https://center2.conan.io')
    expect(upstreamUrlPlaceholder('rubygems')).toBe('https://rubygems.org')
    expect(upstreamUrlRequired('nix')).toBe(false)
    expect(upstreamUrlPlaceholder('nix')).toBe('https://cache.nixos.org')
    expect(upstreamUrlRequired('pacman')).toBe(false)
    expect(upstreamUrlPlaceholder('pacman')).toBe('https://geo.mirror.pkgbuild.com')
    expect(upstreamUrlPlaceholder('apk')).toBe('https://dl-cdn.alpinelinux.org/alpine')
    expect(upstreamUrlPlaceholder('sbt')).toBe('https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases')
    expect(upstreamUrlRequired('conda')).toBe(true)
    expect(upstreamUrlPlaceholder('conda')).toBe('https://conda.anaconda.org/conda-forge')
  })
})

describe('federationAvailable', () => {
  it('is true for hosted repositories of the nine capable formats', () => {
    for (const f of ['cargo', 'docker', 'go', 'helm', 'maven', 'npm', 'nuget', 'pypi', 'raw']) {
      expect(federationAvailable('hosted', f)).toBe(true)
    }
  })
  it('treats a missing type as hosted', () => {
    expect(federationAvailable(undefined, 'npm')).toBe(true)
  })
  it('is false for proxy and group repositories', () => {
    expect(federationAvailable('proxy', 'npm')).toBe(false)
    expect(federationAvailable('group', 'maven')).toBe(false)
  })
  it('is false for formats without a federation codec', () => {
    for (const f of ['apk', 'conan', 'conda', 'cran', 'deb', 'ivy', 'rpm', 'rubygems', 'sbt']) {
      expect(federationAvailable('hosted', f)).toBe(false)
    }
    expect(federationAvailable('hosted', undefined)).toBe(false)
  })
})

describe('typeForFormat', () => {
  const all = ['hosted', 'proxy', 'group'] as const

  it('keeps the current type when it supports the format, else takes the first allowed one that does', () => {
    expect(typeForFormat('npm', 'group', all)).toBe('group')
    expect(typeForFormat('cocoapods', 'hosted', all)).toBe('proxy')
    expect(typeForFormat('gitlfs', 'proxy', all)).toBe('hosted')
  })

  it('never leaves the types the project policy allows', () => {
    expect(typeForFormat('cocoapods', 'hosted', ['hosted'])).toBeUndefined()
    expect(typeForFormat('npm', 'hosted', ['proxy'])).toBe('proxy')
  })
})
