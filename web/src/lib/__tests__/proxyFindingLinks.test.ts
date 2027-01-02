// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { createMemoryHistory, createRouter } from 'vue-router'
import { packageRoutes } from '../../router/routes/packages'
import { findingLink } from '../securityFindings'

/** A cached package file per proxy format, as the proxy lists it, with characters that need escaping where the format has them. */
const PATHS: Record<string, string> = {
  ansible: 'api/v3/artifacts/collections/ns-name-1.0.0.tar.gz',
  apk: 'v3.20/main/x86_64/libstdc++-13.2.1_git20240309-r0.apk',
  cargo: 'api/v1/crates/serde/1.0.0+build.1/download',
  cocoapods: 'dl/Alamofire/5.9.1/Alamofire-5.9.1.zip',
  composer: 'dists/acme/lib/1.0.0/ref.zip',
  conan: 'v2/conans/zlib/1.3.1/_/_/revisions/r/files/conan_package.tgz',
  conda: 'linux-64/zlib-1.3-h0.conda',
  cran: 'src/contrib/pkg_1.0.tar.gz',
  deb: 'pool/main/v/vim/vim_2%3a9.0.1378-2~deb12u1_amd64.deb',
  docker: 'library/nginx/manifests/latest',
  go: 'github.com/!azure/sdk/@v/v1.0.0+incompatible.zip',
  helm: 'charts/app-1.0.0.tgz',
  huggingface: 'files/datasets/squad/0123abc/a b/c#1.bin',
  ivy: 'org/mod/1.0/jars/mod.jar',
  maven: 'org/acme/versions/1.0/versions-1.0.jar',
  nix: 'nar/abc.nar.xz',
  npm: '@acme/ui-kit/-/ui-kit-1.1.0.tgz',
  nuget: 'v3/package/a/1.0.0/a.1.0.0.nupkg',
  p2: 'plugins/a_1.0.0.jar',
  pacman: 'core/os/x86_64/a-1:1.0-1-x86_64.pkg.tar.zst',
  pub: 'api/archives/http-1.0.0.tar.gz',
  pypi: 'files/p/p-1.0-py3-none-any.whl',
  raw: 'a/what?.bin',
  rpm: 'Packages/a-1.0^git1-1.x86_64.rpm',
  rubygems: 'gems/a-1.0.0.gem',
  sbt: 'org/mod/1.0/jars/mod.jar',
  swift: 'apple/nio/1.0.0.zip',
  terraform: 'providers/random/versions/3.5.1/p.zip',
  xbps: 'a-1.0_1.x86_64.xbps',
}

describe('finding links of cached proxy files', () => {
  const router = createRouter({ history: createMemoryHistory(), routes: packageRoutes })

  for (const [format, path] of Object.entries(PATHS)) {
    it(`opens the page of the cached ${format} file`, () => {
      const to = router.resolve(findingLink({ repository: 'px', package_name: 'pkg', package_version: '1.0', artifact_id: 'f3b1', path }))
      const pkg = Array.isArray(to.params.pkg) ? to.params.pkg.join('/') : to.params.pkg
      expect(to.name).toBe('artifact')
      expect(pkg).toBe(path)
      expect(to.query).toEqual({ tab: 'security' })
    })
  }
})
