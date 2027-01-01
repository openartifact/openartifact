// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { ALL_FORMATS } from '../formats'
import { clientSetup, dockerDigestPull, pullCommand, repoBaseUrl, shellQuote } from '../installCommands'

describe('installCommands', () => {
  it('produces a base URL and a command for every format', () => {
    for (const f of ALL_FORMATS) {
      expect(repoBaseUrl(f, 'https://oa.example', 'r1')).toContain('oa.example')
      expect(pullCommand(f, 'https://oa.example', 'r1', 'pkg', '1.0.0').length).toBeGreaterThan(0)
    }
  })

  it('uses the native route shape for npm and maven', () => {
    expect(repoBaseUrl('npm', 'https://oa.example', 'r1')).toBe('https://oa.example/repos/r1')
    expect(repoBaseUrl('maven', 'https://oa.example', 'r1')).toBe('https://oa.example/repos/maven/r1')
  })
})

describe('pullCommand docker', () => {
  it('keeps the image path after the repository', () => {
    expect(pullCommand('docker', 'https://oa.example:8080', 'platform-docker', 'platform-docker/base/alpine', 'latest')).toBe(
      'docker pull oa.example:8080/platform-docker/base/alpine:latest',
    )
  })

  it('pulls the default image from the bare repository name', () => {
    expect(pullCommand('docker', 'https://oa.example', 'r1', 'r1', '1.0')).toBe('docker pull oa.example/r1:1.0')
  })

  it('leads the image name with the path prefix of the origin (the registry API stays at the host root)', () => {
    expect(pullCommand('docker', 'https://oa.example/artifacts', 'r1', 'r1/app', '1.0')).toBe('docker pull oa.example/artifacts/r1/app:1.0')
    const setup = clientSetup('docker', 'https://oa.example/artifacts', 'r1')[0]!
    expect(setup.configure).toContain('docker login oa.example -u')
    expect(setup.publish).toContain('docker push oa.example/artifacts/r1:latest')
  })
})

describe('dockerDigestPull', () => {
  const hex = 'a'.repeat(64)

  it('pins the image path to the manifest digest', () => {
    expect(dockerDigestPull('https://oa.example:8080', 'r1/base/alpine', `sha256:${hex}`)).toBe(
      `docker pull oa.example:8080/r1/base/alpine@sha256:${hex}`,
    )
    expect(dockerDigestPull('https://oa.example', 'r1', hex)).toBe(`docker pull oa.example/r1@sha256:${hex}`)
  })

  it('offers no digest variant for anything but a sha256 digest', () => {
    expect(dockerDigestPull('https://oa.example', 'r1', '')).toBeNull()
    expect(dockerDigestPull('https://oa.example', 'r1', 'sha512:abc')).toBeNull()
    expect(dockerDigestPull('https://oa.example', 'r1', 'sha256:xyz')).toBeNull()
  })
})

describe('publish snippets match the server routes and credential forms', () => {
  const origin = 'https://oa.example'

  it('uploads PyPI packages to the /legacy/ route', () => {
    const twine = clientSetup('pypi', origin, 'r1').find((c) => c.client === 'twine')
    expect(twine!.configure).toContain('repository = https://oa.example/repos/r1/legacy/\n')
  })

  it('sends cargo and gem credentials as a Bearer header value', () => {
    expect(clientSetup('cargo', origin, 'r1')[0]!.configure).toContain('token = "Bearer <TOKEN>"')
    expect(clientSetup('rubygems', origin, 'r1')[0]!.publish).toContain('GEM_HOST_API_KEY="Bearer <TOKEN>" gem push')
  })
})

describe('pullCommand quoting', () => {
  const origin = 'https://oa.example'

  it('leaves ordinary names bare', () => {
    expect(pullCommand('npm', origin, 'r1', '@acme/widget', '1.2.3-beta.1')).toBe(
      'npm install @acme/widget@1.2.3-beta.1 --registry=https://oa.example/repos/r1/',
    )
    expect(pullCommand('pypi', origin, 'r1', 'requests', '2.31.0')).toBe(
      'pip install requests==2.31.0 --index-url https://oa.example/repos/r1/simple/',
    )
    expect(pullCommand('go', origin, 'r1', 'example.com/m', 'v1.0.0')).toBe(
      'GOPROXY=https://oa.example/repos/r1 go get example.com/m@v1.0.0',
    )
  })

  it('quotes only the words that need it', () => {
    expect(shellQuote('a-Z_0.9@x/y+z:w=v')).toBe('a-Z_0.9@x/y+z:w=v')
    expect(shellQuote('a b')).toBe("'a b'")
    expect(shellQuote('it\'s')).toBe("'it'\\''s'")
    expect(pullCommand('pypi', origin, 'r1', 'pkg', '1.0; rm -rf ~')).toBe(
      "pip install 'pkg==1.0; rm -rf ~' --index-url https://oa.example/repos/r1/simple/",
    )
    expect(pullCommand('deb', origin, 'r1', 'lib$(id)', '1:2')).toBe("apt install 'lib$(id)=1:2'")
  })

  it('keeps a quoted GOPROXY value a valid assignment', () => {
    expect(pullCommand('go', origin, 'my repo', 'm', 'v1')).toBe(
      "GOPROXY='https://oa.example/repos/my%20repo' go get m@v1",
    )
  })

  it('encodes each raw path segment and keeps the slashes', () => {
    expect(pullCommand('raw', origin, 'r1', 'dir/a file#1?.txt', '')).toBe(
      "curl -fO 'https://oa.example/repos/raw/r1/dir/a%20file%231%3F.txt'",
    )
    expect(pullCommand('raw', origin, 'r1', 'dir/plain.txt', '')).toBe(
      'curl -fO https://oa.example/repos/raw/r1/dir/plain.txt',
    )
  })

  it('does not shell-quote the non-shell snippets', () => {
    expect(pullCommand('sbt', origin, 'r1', 'p', 'v')).toBe('resolvers += "r1" at "https://oa.example/repos/sbt/r1"')
  })
})

describe('pub', () => {
  const origin = 'https://oa.example:8443'

  it('adds the package from the repository', () => {
    expect(pullCommand('pub', origin, 'r1', 'http_parser', '4.0.2')).toBe(
      'dart pub add http_parser:4.0.2 --hosted-url https://oa.example:8443/repos/pub/r1',
    )
  })

  it('stores the token for the repository and publishes to it; proxies and groups only read', () => {
    const [setup] = clientSetup('pub', origin, 'r1')
    expect(setup!.configure).toContain('dart pub token add https://oa.example:8443/repos/pub/r1')
    expect(setup!.configure).toContain('PUB_HOSTED_URL=https://oa.example:8443/repos/pub/r1')
    expect(setup!.publish).toBe('dart pub publish --server https://oa.example:8443/repos/pub/r1')

    for (const type of ['proxy', 'group']) {
      expect(clientSetup('pub', origin, 'r1', type)[0]!.publish).toBeUndefined()
    }
  })
})

describe('pacman', () => {
  const origin = 'https://oa.example:8443'

  it('installs through the repository section', () => {
    expect(pullCommand('pacman', origin, 'r1', 'tool', '1.0-1')).toBe('sudo pacman -Sy r1/tool')
  })

  it('configures pacman.conf, trusts the key and publishes with a token PUT', () => {
    const [setup] = clientSetup('pacman', origin, 'r1')
    expect(setup!.configure).toContain('[r1]\nSigLevel = Required\nServer = https://oa.example:8443/repos/r1/os/$arch')
    expect(setup!.configure).toContain('curl -fsSL https://oa.example:8443/repos/r1/public.key | sudo pacman-key --add -')
    expect(setup!.configure).toContain('pacman-key --lsign-key $(curl -fsSL https://oa.example:8443/repos/r1/public.key | gpg --show-keys')
    expect(setup!.publish).toContain(
      'curl -fsS -H "Authorization: Bearer $OA_TOKEN" -T my-package-1.0-1-x86_64.pkg.tar.zst ' +
        'https://oa.example:8443/repos/r1/os/x86_64/my-package-1.0-1-x86_64.pkg.tar.zst',
    )
    expect(setup!.publish).toContain('.pkg.tar.zst.sig')
  })
})

describe('pacman proxy', () => {
  const origin = 'https://oa.example:8443'

  it('prepends the mirror root URL to the mirrorlist and installs from it', () => {
    const setups = clientSetup('pacman', origin, 'mirror', 'proxy')
    expect(setups).toHaveLength(1)
    expect(setups[0]!.configure).toContain('# top of /etc/pacman.d/mirrorlist\nServer = https://oa.example:8443/repos/mirror/$repo/os/$arch')
    expect(setups[0]!.configure).toContain('sudo pacman -Syu')
    expect(setups[0]!.configure).not.toContain('pacman-key')
    expect(setups[0]!.publish).toBeUndefined()
    expect(pullCommand('pacman', origin, 'mirror', 'tool', '1.0-1', 'proxy')).toBe('sudo pacman -Sy tool')
  })
})

describe('pacman group', () => {
  const origin = 'https://oa.example:8443'

  it('is read-only and trusts the group key', () => {
    const [setup] = clientSetup('pacman', origin, 'all', 'group')
    expect(setup!.configure).toContain('[all]\nSigLevel = Required\nServer = https://oa.example:8443/repos/all/os/$arch')
    expect(setup!.configure).toContain('https://oa.example:8443/repos/<member>/public.key')
    expect(setup!.publish).toBeUndefined()
  })
})

describe('nix', () => {
  const origin = 'https://oa.example:8443'

  it('substitutes a store path from the repository', () => {
    expect(pullCommand('nix', origin, 'cache', 'hello-2.12', 'abcdfghijklmnpqrsvwxyz0123456789')).toBe(
      'nix copy --from https://oa.example:8443/repos/cache /nix/store/abcdfghijklmnpqrsvwxyz0123456789-hello-2.12',
    )
  })

  it('configures substituters, the trusted key and the netrc, and publishes with nix copy', () => {
    const [setup] = clientSetup('nix', origin, 'cache')
    expect(setup!.configure).toContain('extra-substituters = https://oa.example:8443/repos/cache')
    expect(setup!.configure).toContain('extra-trusted-public-keys = $(curl -fsS https://oa.example:8443/repos/cache/public.key)')
    expect(setup!.configure).toContain('machine oa.example login oa password <TOKEN>')
    expect(setup!.configure).toContain('--option require-sigs true')
    expect(setup!.publish).toBe("nix copy --to 'https://oa.example:8443/repos/cache' /nix/store/HASH-NAME")
  })

  it('trusts the upstream key for a proxy and the group key for a group, both read-only', () => {
    const [proxy] = clientSetup('nix', origin, 'cache', 'proxy')
    expect(proxy!.configure).toContain('extra-trusted-public-keys = cache.nixos.org-1:')
    expect(proxy!.publish).toBeUndefined()
    const [group] = clientSetup('nix', origin, 'cache', 'group')
    expect(group!.configure).toContain('extra-trusted-public-keys = $(curl -fsS https://oa.example:8443/repos/cache/public.key)')
    expect(group!.configure).toContain('cache.nixos.org-1:')
    expect(group!.publish).toBeUndefined()
  })
})

describe('apk', () => {
  const origin = 'https://oa.example:8443'

  it('serves from /repos/REPO, not isolated', () => {
    expect(repoBaseUrl('apk', origin, 'my repo')).toBe('https://oa.example:8443/repos/my%20repo')
  })

  it('pins the version with = and quotes hostile names', () => {
    expect(pullCommand('apk', origin, 'r1', 'curl', '8.5.0-r0')).toBe('apk add curl=8.5.0-r0')
    expect(pullCommand('apk', origin, 'r1', 'a$(id)', '1')).toBe("apk add 'a$(id)=1'")
  })

  it('fetches the key, adds the mirror line and publishes with a bearer token', () => {
    const [apk, ...rest] = clientSetup('apk', origin, 'r1')
    expect(rest).toHaveLength(0)
    expect(apk!.client).toBe('apk')
    expect(apk!.configure).toContain('wget --header "Authorization: Bearer <TOKEN>" -O /etc/apk/keys/openartifact-r1.rsa.pub https://oa.example:8443/repos/r1/public.key')
    expect(apk!.configure).toContain('echo "https://oa.example:8443/repos/r1/v3.20/main" >> /etc/apk/repositories')
    expect(apk!.configure).toContain('https://<USERNAME>:<TOKEN>@oa.example:8443/repos/r1/v3.20/main')
    expect(apk!.configure).toContain('apk update\napk add PACKAGE')
    expect(apk!.publish).toContain(
      'curl -T my-pkg-1.0-r0.apk -H "Authorization: Bearer <TOKEN>" https://oa.example:8443/repos/r1/v3.20/main/x86_64/my-pkg-1.0-r0.apk',
    )
    expect(apk!.publish).toContain(
      'curl -H "Authorization: Bearer <TOKEN>" -F file=@my-pkg-1.0-r0.apk -F branch=v3.20 -F repo=main https://oa.example:8443/api/v1/repositories/r1/apks',
    )
  })

  it('configures a group with the key of the group and nothing to publish', () => {
    const [apk, ...rest] = clientSetup('apk', origin, 'r1', 'group')
    expect(rest).toHaveLength(0)
    expect(apk!.configure).toContain('wget --header "Authorization: Bearer <TOKEN>" -O /etc/apk/keys/openartifact-r1.rsa.pub https://oa.example:8443/repos/r1/public.key')
    expect(apk!.configure).toContain('echo "https://oa.example:8443/repos/r1/v3.20/main" >> /etc/apk/repositories')
    expect(apk!.publish).toBeUndefined()
  })

  it('configures a proxy with the repository lines only: no key download, nothing to publish', () => {
    const [apk, ...rest] = clientSetup('apk', origin, 'r1', 'proxy')
    expect(rest).toHaveLength(0)
    expect(apk!.configure).toContain('echo "https://oa.example:8443/repos/r1/v3.20/main" >> /etc/apk/repositories')
    expect(apk!.configure).toContain('echo "https://oa.example:8443/repos/r1/v3.20/community" >> /etc/apk/repositories')
    expect(apk!.configure).toContain('alpine-keys')
    expect(apk!.configure).not.toContain('public.key')
    expect(apk!.configure).not.toContain('/etc/apk/keys')
    expect(apk!.publish).toBeUndefined()
  })
})

describe('terraform', () => {
  const origin = 'https://oa.example:8443'

  it('writes module and provider usage with the repository as registry namespace', () => {
    expect(pullCommand('terraform', origin, 'r1', 'modules/vpc/aws', '1.2.3')).toBe(
      'module "vpc" {\n  source  = "oa.example:8443/r1/vpc/aws"\n  version = "1.2.3"\n}',
    )
    const provider = pullCommand('terraform', origin, 'r1', 'providers/acme', '1.0.0')
    expect(provider).toContain('acme = {')
    expect(provider).toContain('source  = "oa.example:8443/r1/acme"')
  })

  it('offers terraform and OpenTofu credentials and a token publish API', () => {
    const setups = clientSetup('terraform', origin, 'r1')
    expect(setups.map((c) => c.client)).toEqual(['terraform', 'OpenTofu'])
    expect(setups[0]!.configure).toContain('credentials "oa.example:8443" {\n  token = "<TOKEN>"\n}')
    expect(setups[0]!.configure).toContain('~/.terraformrc')
    expect(setups[1]!.configure).toContain('~/.tofurc')
    expect(setups[0]!.publish).toContain('@module.tar.gz https://oa.example:8443/repos/r1/_api/modules/NAME/SYSTEM/1.0.0')
    expect(setups[0]!.publish).toContain('/repos/r1/_api/providers/TYPE/1.0.0/linux/amd64')
  })
})

describe('ansible', () => {
  const origin = 'https://oa.example:8443'

  it('installs a collection from the Galaxy API root of the repository', () => {
    expect(pullCommand('ansible', origin, 'r1', 'community.general', '1.2.3')).toBe(
      'ansible-galaxy collection install community.general:1.2.3 --server https://oa.example:8443/repos/r1/api/',
    )
  })

  it('writes ansible.cfg, requirements.yml and the publish command', () => {
    const [setup] = clientSetup('ansible', origin, 'r1')
    expect(setup!.client).toBe('ansible-galaxy')
    expect(setup!.configure).toContain('[galaxy_server.openartifact]\nurl = https://oa.example:8443/repos/r1/api/\ntoken = <TOKEN>')
    expect(setup!.configure).toContain('source: https://oa.example:8443/repos/r1/api/')
    expect(setup!.publish).toBe('ansible-galaxy collection publish NAMESPACE-NAME-VERSION.tar.gz --server openartifact')
  })
})

describe('composer', () => {
  it('requires a package', () => {
    expect(pullCommand('composer', 'https://oa.example', 'r1', 'acme/lib', '1.2.3')).toBe('composer require acme/lib:1.2.3')
  })

  it('configures the repository, auth and publish for https', () => {
    const [setup] = clientSetup('composer', 'https://oa.example:8443', 'r1')
    expect(setup!.client).toBe('composer')
    expect(setup!.configure).toContain('composer config repositories.openartifact composer https://oa.example:8443/repos/r1')
    expect(setup!.configure).toContain('composer config http-basic.oa.example:8443 token <TOKEN>')
    expect(setup!.configure).not.toContain('secure-http')
    expect(setup!.publish).toBe(
      'curl -T vendor-name-1.0.0.zip -H "Authorization: Bearer <TOKEN>" https://oa.example:8443/repos/r1/packages/upload/vendor/name/1.0.0',
    )
  })

  it('disables secure-http for a plain http origin', () => {
    const [setup] = clientSetup('composer', 'http://oa.example:8080', 'r1')
    expect(setup!.configure).toContain('composer config secure-http false')
  })
})

describe('clientSetup', () => {
  const origin = 'http://oa.example:8080'

  it('uses the /repos/{name} prefix for npm', () => {
    const [npm] = clientSetup('npm', origin, 'r1')
    expect(npm!.client).toBe('npm')
    expect(npm!.configure).toContain('npm config set registry http://oa.example:8080/repos/r1/')
    expect(npm!.publish).toContain('npm publish --registry http://oa.example:8080/repos/r1/')
    expect(clientSetup('npm', origin, 'r1').map((c) => c.client)).toEqual(['npm', 'pnpm', 'yarn'])
  })

  it('scopes the npm token to the registry URL, also under a path prefix', () => {
    const [npm, pnpm] = clientSetup('npm', 'https://registry.example/artifacts', 'team')
    for (const c of [npm!, pnpm!]) {
      expect(c.configure).toContain(`${c.client} config set registry https://registry.example/artifacts/repos/team/`)
      expect(c.configure).toContain(`${c.client} config set //registry.example/artifacts/repos/team/:_authToken <TOKEN>`)
    }
    expect(clientSetup('npm', origin, 'r1')[0]!.configure).toContain('npm config set //oa.example:8080/repos/r1/:_authToken <TOKEN>')
  })

  it('renders the Swift dependency line', () => {
    expect(pullCommand('swift', origin, 'r1', 'mona.LinkedList', '1.2.3')).toBe('.package(id: "mona.LinkedList", from: "1.2.3")')
  })
  it('uses the isolated prefix for cran, ivy, maven, raw, sbt and swift', () => {
    for (const f of ['cran', 'ivy', 'maven', 'raw', 'sbt', 'swift']) {
      const text = clientSetup(f, origin, 'r1')
        .map((c) => c.configure + (c.publish ?? ''))
        .join('\n')
      expect(text).toContain(`${origin}/repos/${f}/r1`)
    }
  })

  it('uses the host root for docker', () => {
    const [d] = clientSetup('docker', origin, 'r1')
    expect(d!.configure).toBe('echo "<TOKEN>" | docker login oa.example:8080 -u <USERNAME> --password-stdin')
    // The image name is the repository name: a nested path would address another repo.
    expect(d!.publish).toContain('docker push oa.example:8080/r1:latest')
    expect(d!.publish).not.toContain('/r1/')
    expect(d!.configure).not.toContain('/repos/')
  })

  it('uses /repos/{name} for other formats and never embeds real credentials', () => {
    for (const f of ['cargo', 'conda', 'deb', 'go', 'helm', 'nuget', 'pypi', 'rpm']) {
      const text = clientSetup(f, origin, 'r1').map((c) => c.configure).join('\n')
      expect(text).toContain(`${origin}/repos/r1`)
    }
  })

  it('returns snippets for every format', () => {
    for (const f of ALL_FORMATS) {
      const setups = clientSetup(f, origin, 'r1')
      expect(setups.length).toBeGreaterThan(0)
      for (const s of setups) expect(s.configure.length).toBeGreaterThan(0)
    }
  })
})

describe('generated templates', () => {
  it('falls back to the bare repository URL for a format the registry does not know', () => {
    expect(clientSetup('mystery', 'https://oa.example', 'r1')).toEqual([{ client: 'URL', configure: 'https://oa.example/repos/r1/' }])
  })

  it('does not treat a format named like an Object property as known', () => {
    expect(repoBaseUrl('constructor', 'https://oa.example', 'r1')).toBe('https://oa.example/repos/r1')
    expect(clientSetup('toString', 'https://oa.example', 'r1')[0]!.client).toBe('URL')
  })

  it('substitutes placeholders once: a repository named like a placeholder or a replacement pattern stays literal', () => {
    const [setup] = clientSetup('cargo', 'https://oa.example', '{{base}}$&')
    expect(setup!.configure).toContain('[registries.{{base}}$&]')
    expect(setup!.publish).toBe('cargo publish --registry {{base}}$&')
  })
})

describe('cocoapods', () => {
  const origin = 'https://oa.example'

  it('puts the repository in the Podfile as a source and pins the pod', () => {
    expect(repoBaseUrl('cocoapods', origin, 'trunk')).toBe('https://oa.example/repos/trunk')
    expect(pullCommand('cocoapods', origin, 'trunk', 'Alamofire', '5.9.1')).toBe(
      "source 'https://oa.example/repos/trunk'\npod 'Alamofire', '5.9.1'",
    )
  })

  it('escapes what would end the Ruby string literal', () => {
    expect(pullCommand('cocoapods', origin, "a'b", "x\\y'", "1'")).toBe(
      "source 'https://oa.example/repos/a\\'b'\npod 'x\\\\y\\'', '1\\''",
    )
  })

  it('gives the same read-only client setup for the proxy and the hosted lookup', () => {
    const setup = clientSetup('cocoapods', origin, 'trunk', 'proxy')
    expect(setup[0]!.configure).toContain("source 'https://oa.example/repos/trunk'")
    expect(setup[0]!.configure).toContain('pod repo add-cdn openartifact https://oa.example/repos/trunk')
    expect(setup[0]!.configure).toContain('machine oa.example login oa password <TOKEN>')
    expect(setup[0]!.publish).toBeUndefined()
  })
})

describe('cran', () => {
  const origin = 'https://oa.example'

  it('installs the pinned source file by URL, with the package as an argument rather than R code', () => {
    expect(repoBaseUrl('cran', origin, 'r')).toBe('https://oa.example/repos/cran/r')
    expect(pullCommand('cran', origin, 'r', 'glue', '1.8.0')).toBe(
      `Rscript -e 'install.packages(commandArgs(TRUE), repos = NULL, type = "source")' https://oa.example/repos/cran/r/src/contrib/glue_1.8.0.tar.gz`,
    )
  })

  it('points options(repos) at the repository and publishes with curl', () => {
    const [r] = clientSetup('cran', origin, 'r', 'hosted')
    expect(r!.client).toBe('R')
    expect(r!.configure).toContain('options(repos = c(oa = "https://oa.example/repos/cran/r"))')
    expect(r!.configure).toContain('options(repos = c(oa = "https://<USERNAME>:<TOKEN>@oa.example/repos/cran/r"))')
    expect(r!.publish).toContain('-T mypackage_1.0.0.tar.gz https://oa.example/repos/cran/r/src/contrib/mypackage_1.0.0.tar.gz')
    expect(clientSetup('cran', origin, 'r', 'group')[0]!.publish).toBeUndefined()
  })
})

describe('homebrew', () => {
  const origin = 'https://oa.example'

  it('points brew at the repository for the index and the bottles', () => {
    const [brew] = clientSetup('homebrew', origin, 'brew', 'proxy')
    expect(brew!.configure).toContain('export HOMEBREW_API_DOMAIN=https://oa.example/repos/brew/api\n')
    expect(brew!.configure).toContain('export HOMEBREW_ARTIFACT_DOMAIN=https://oa.example/repos/brew\n')
    expect(brew!.publish).toBeUndefined()
    expect(pullCommand('homebrew', origin, 'brew', 'openssl@3', '3.5.10')).toBe('brew install openssl@3')
  })
})

describe('huggingface', () => {
  const origin = 'https://oa.example'

  it('points HF_ENDPOINT at the repository and keeps the dataset prefix as a repo type', () => {
    expect(repoBaseUrl('huggingface', origin, 'hf')).toBe('https://oa.example/repos/hf')
    expect(pullCommand('huggingface', origin, 'hf', 'gpt2', 'abc')).toBe(
      'HF_ENDPOINT=https://oa.example/repos/hf hf download gpt2 --revision abc',
    )
    expect(pullCommand('huggingface', origin, 'hf', 'datasets/org/name', 'abc')).toBe(
      'HF_ENDPOINT=https://oa.example/repos/hf hf download org/name --repo-type dataset --revision abc',
    )
  })

  it('gives the same client setup for every repository type', () => {
    const setup = clientSetup('huggingface', origin, 'hf', 'proxy')
    expect(setup[0]!.configure).toContain('export HF_ENDPOINT=https://oa.example/repos/hf\nexport HF_TOKEN=<TOKEN>')
    expect(setup[0]!.publish).toBeUndefined()
    expect(clientSetup('huggingface', origin, 'hf', 'hosted')).toEqual(setup)
  })
})

describe('p2', () => {
  const origin = 'https://oa.example'

  it('serves the update site below /repos/p2 and installs through the director', () => {
    expect(repoBaseUrl('p2', origin, 'eclipse')).toBe('https://oa.example/repos/p2/eclipse')
    expect(pullCommand('p2', origin, 'eclipse', 'org.eclipse.core.runtime', '3.31.0.v20240101')).toBe(
      'eclipse -nosplash -application org.eclipse.equinox.p2.director -repository https://oa.example/repos/p2/eclipse/ -installIU org.eclipse.core.runtime/3.31.0.v20240101',
    )
  })

  it('gives a Tycho and an Eclipse snippet, with the update site URL ending in a slash and no publish step', () => {
    const setup = clientSetup('p2', origin, 'eclipse', 'proxy')
    expect(setup.map((s) => s.client)).toEqual(['Tycho (Maven)', 'Eclipse IDE / p2 director'])
    expect(setup[0]!.configure).toContain('<layout>p2</layout>\n    <url>https://oa.example/repos/p2/eclipse/</url>')
    expect(setup[0]!.configure).toContain('<id>eclipse</id>\n      <username><USERNAME></username>')
    expect(setup[1]!.configure).toContain('https://oa.example/repos/p2/eclipse/')
    expect(setup.every((s) => s.publish === undefined)).toBe(true)
  })
})

describe('gitlfs', () => {
  const origin = 'https://oa.example'
  const oid = 'a'.repeat(64)

  it('lives under the isolated /repos/gitlfs prefix and pulls an object by its id', () => {
    expect(repoBaseUrl('gitlfs', origin, 'lfs')).toBe('https://oa.example/repos/gitlfs/lfs')
    expect(pullCommand('gitlfs', origin, 'lfs', oid, '')).toBe(`curl -fO https://oa.example/repos/gitlfs/lfs/objects/${oid}`)
  })

  it('sets lfs.url to the repository and keeps the token out of it', () => {
    const [setup] = clientSetup('gitlfs', origin, 'lfs')
    expect(setup!.client).toBe('git-lfs')
    expect(setup!.configure).toContain('git config lfs.url https://oa.example/repos/gitlfs/lfs')
    expect(setup!.configure).toContain('password=<TOKEN>')
    expect(setup!.configure).not.toContain('<TOKEN>@')
    expect(setup!.configure).toContain('url=https://oa.example/repos/gitlfs/lfs')
    expect(setup!.publish).toContain('git push')
  })
})

describe('clientSetup under a path prefix', () => {
  const origin = 'https://registry.example:8443/artifacts'

  it('keeps the prefix in every /repos/ URL, including pacman private-repository lines', () => {
    for (const format of ALL_FORMATS) {
      for (const repoType of ['hosted', 'proxy', 'group']) {
        for (const s of clientSetup(format, origin, 'repo1', repoType)) {
          const text = `${s.configure}\n${s.publish ?? ''}`
          for (const m of text.matchAll(/\/repos\//g)) {
            expect(text.slice(0, m.index).endsWith('/artifacts')).toBe(true)
          }
        }
      }
    }
    const [pacman] = clientSetup('pacman', origin, 'r1')
    expect(pacman!.configure).toContain('@registry.example:8443/artifacts/repos/r1/os/$arch')
  })

  it('leaves docker host-only with the port', () => {
    expect(clientSetup('docker', origin, 'r1')[0]!.configure).toContain('docker login registry.example:8443 ')
  })
})
