<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Debian (APT)

Use a Debian repository to publish `.deb` packages for apt, mirror an upstream archive with a proxy, or combine repositories in a group. The server generates `dists/` indexes and `Release` files and can sign them with GPG.

| Item | Value |
|---|---|
| Repo URL | `HOST/repos/REPO` (suites at `dists/<distribution>/`, packages under `pool/`) |
| Format id | `deb` |
| Repository types | hosted, proxy, group |
| Default upstream (proxy) | none; `upstream_url` is required |

## Client setup

Fetch the repository key first, then add the source and update. The web UI connect panel shows the same commands with your own URL.

```sh
curl -fsSL HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
echo "deb [signed-by=/etc/apt/keyrings/REPO.gpg] HOST/repos/REPO stable main" | sudo tee /etc/apt/sources.list.d/REPO.list
sudo apt update
```

### Private repositories

A private repository answers `401` to every request without a login, the key download included. apt reads the login from `/etc/apt/auth.conf.d/`; give it to `curl` as well:

```sh
echo "machine HOST/repos/REPO/ login <USERNAME> password <TOKEN>" | sudo tee /etc/apt/auth.conf.d/REPO.conf >/dev/null
sudo chmod 600 /etc/apt/auth.conf.d/REPO.conf
curl -fsSL -u <USERNAME>:<TOKEN> HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
sudo apt update
```

- Keep `https://` (or `http://`) and the path with its final `/` in the `machine` line: apt then sends the login to this repository only, and it also works for a server on plain `http`.
- Use an API token. An account password works only for the web login.
- In a container build, pass the login as a build secret, so that the token does not end up in the image.
- To need no login, make the repository public. Anyone who can reach the server can then read it, and a proxy also fetches from its upstream for them.

### When there is no key

`public.key`, `InRelease` and `Release.gpg` exist only when a signing key applies to the repository. Without one they answer `404`. Mark the source `[trusted=yes]` only on networks you control. See [Signing](#signing).

## Publish

<a id="upload-api"></a>

Upload a `.deb` with `POST /api/v1/repositories/REPO/debs`. You need write permission on `REPO` ([RBAC](../security/rbac.md)).

```sh
curl -u <USERNAME>:<TOKEN> -F file=@my-package_1.0_amd64.deb -F distribution=stable -F component=main \
  HOST/api/v1/repositories/REPO/debs
```

`/packages` is accepted too and dispatches to the Debian handler for `deb` repositories.

| Form field | Default | Notes |
|---|---|---|
| `file` | required | the `.deb` |
| `distribution` | `stable` | `^[A-Za-z0-9][A-Za-z0-9._\-]*$` |
| `component` | `main` | same pattern |

- Success returns `{"success": true, "data": {id, name, version, architecture, sha256, blob_id, size, distribution, component}}`.
- Name, version and architecture come from the control file of the `.deb`. They must match `^[a-z0-9][a-z0-9+.\-]+$`, `^[A-Za-z0-9][A-Za-z0-9.+~:\-]*$` and `^[a-z0-9][a-z0-9\-]*$`.
- An unreadable `.deb` is `400 invalid deb package`.
- The limit is 500 MiB (`413 file exceeds maximum size limit`). The [quota](../repositories/cleanup-and-quotas.md) is enforced.
- The same SHA-256 in the repository, or an existing `name_version_arch.deb` (epoch ignored), is `409 CONFLICT` with `data.duplicate: true`. Packages are immutable.
- A non-`deb` repository is `400`. A proxy repository is `405`.
- `DELETE /api/v1/repositories/REPO/debs/<id>` deletes one package by id, only if it belongs to `REPO`.
- There is no `/repos/REPO/upload` route. `POST` or `PUT` there answers `404` with a message naming the correct endpoint.

## Install and consume

Clients read the generated layout, relative to `HOST/repos/REPO`:

| Path | Notes |
|---|---|
| `dists/<dist>/Release` | `Origin` and `Label` are `openartifact`; `Suite` and `Codename` are the distribution; MD5Sum, SHA1, SHA256 |
| `dists/<dist>/InRelease`, `Release.gpg` | only when signing is configured, otherwise `404` |
| `dists/<dist>/<comp>/binary-<arch>/Packages`, `.gz` | one per component and architecture; no `.xz` is built, apt uses the gzip index |
| `pool/<comp>/<prefix>/<package>/<file>.deb` | package download |

- A background worker regenerates the indexes 500 ms after an upload or delete. Until it has run, `Release` and `Packages*` are served straight from the database. `Release` of a distribution the repository does not have is `404`.
- Architecture `all` packages are listed in every real architecture index and in `binary-all`, which `Release` lists as the architecture `all`. A host whose architecture has no packages of its own reads them there.
- Package files are found by file name, honour quarantine and are served with `Content-Disposition`.

## Signing

Set `GPG_ENABLED=true`, `GPG_KEY_PATH` and `GPG_PASSPHRASE` to sign `InRelease` and `Release.gpg`; see [signing](../security/signing.md). A key managed per repository or globally works too, and the server writes `public.key` whenever a key applies. A key that is activated or removed after uploads re-signs the repository straight away.

- Without a key apt refuses the repository unless the source line is marked `[trusted=yes]`.
- `Release.gpg` is a standard ASCII-armored detached signature. Check it with `gpgv --keyring KEYRING Release.gpg Release`.
- Individual `.deb` files are not signed. apt verifies them through the checksums in the signed `Release`.

If an older `Release.gpg` fails to verify, see [upgrading](../getting-started/upgrading.md).

## Proxy

Create a proxy with `repo_type: "proxy"` and an `upstream_url`. It mirrors `dists/` and `pool/` from the upstream. Point the source line at `HOST/repos/REPO`.

- **Immutable files.** `.deb` and `.udeb` files below a `pool/` directory are cached as immutable. In a flat layout they are treated like indexes.
- **Other files.** Indexes and `Release` are served from cache until `cache_ttl_seconds` (default 1 hour), then revalidated.
- **Signatures.** The upstream's signed `InRelease` and `Release.gpg` pass through unchanged, so apt verifies them with the upstream's keys. See [the upstream's signing keys](#the-upstreams-signing-keys).
- **Failures.** Negative caching and serve-stale are described in [hosted, proxy, group](../repositories/hosted-proxy-group.md).

### The upstream's signing keys

Clients need the upstream's public keys, not a key of this server. List the addresses where the upstream publishes them in `upstream_key_urls`, and the proxy serves all of them together as `public.key`. Clients then need neither access to the upstream nor `[trusted=yes]`.

Many vendors use one key for everything:

```sh
curl -u <USERNAME>:<TOKEN> -X PATCH -H 'Content-Type: application/json' \
  -d '{"upstream_key_urls": ["https://download.docker.com/linux/debian/gpg"]}' \
  HOST/api/v1/repository/REPO
```

Then set up the client, with the suite and components of the upstream:

```sh
curl -fsSL HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
echo "deb [signed-by=/etc/apt/keyrings/REPO.gpg] HOST/repos/REPO bookworm stable" | sudo tee /etc/apt/sources.list.d/REPO.list
sudo apt update
```

#### Debian: keys per release

Debian signs each release with its own keys, and the security archive with others. List the keys of every release your clients use. They are on the [Debian archive signing keys](https://ftp-master.debian.org/keys.html) page:

| Release | Archive (`deb.debian.org/debian`) | Security (`deb.debian.org/debian-security`) |
|---|---|---|
| 11 bullseye | [`archive-key-11.asc`](https://ftp-master.debian.org/keys/archive-key-11.asc), [`release-11.asc`](https://ftp-master.debian.org/keys/release-11.asc) | [`archive-key-11-security.asc`](https://ftp-master.debian.org/keys/archive-key-11-security.asc) |
| 12 bookworm | [`archive-key-12.asc`](https://ftp-master.debian.org/keys/archive-key-12.asc), [`release-12.asc`](https://ftp-master.debian.org/keys/release-12.asc) | [`archive-key-12-security.asc`](https://ftp-master.debian.org/keys/archive-key-12-security.asc) |
| 13 trixie | [`archive-key-13.asc`](https://ftp-master.debian.org/keys/archive-key-13.asc), [`release-13.asc`](https://ftp-master.debian.org/keys/release-13.asc) | [`archive-key-13-security.asc`](https://ftp-master.debian.org/keys/archive-key-13-security.asc) |

For a proxy of `https://deb.debian.org/debian` with clients on Debian 12 and 13:

```sh
curl -u <USERNAME>:<TOKEN> -X PATCH -H 'Content-Type: application/json' \
  -d '{"upstream_key_urls": ["https://ftp-master.debian.org/keys/archive-key-12.asc",
        "https://ftp-master.debian.org/keys/archive-key-13.asc",
        "https://ftp-master.debian.org/keys/release-12.asc",
        "https://ftp-master.debian.org/keys/release-13.asc"]}' \
  HOST/api/v1/repository/REPO
```

- A release usually carries several signatures, and apt needs one that it can verify. Testing and unstable are signed with the archive keys only.
- The security archive is another upstream, so it needs a proxy repository of its own, with the security keys.
- Debian and Ubuntu systems already have the keys of their own distribution. There you can leave the setting empty and use `signed-by=/usr/share/keyrings/debian-archive-keyring.gpg` or `ubuntu-archive-keyring.gpg`.

#### Check the keys

The upstream panel of the repository shows the fingerprints, and for each cached release the keys that signed it. `GET /api/v1/repositories/REPO/upstream-key` returns the same.

| `status` | Shown as | Meaning |
|---|---|---|
| `valid` | normal | Every cached release is signed by a listed key. |
| `unchecked` | normal | No release is cached yet. Run `apt update` on a client first. |
| `incomplete` | normal | The listed keys signed every release that was checked, but more releases are cached. |
| `revoked` | error | The owner revoked a listed key. Remove it. |
| `mismatch` | warning | A cached release is signed by none of the listed keys. `missing_keys` names the keys it needs. |
| `expired` | warning | The listed keys have expired. |
| `unsupported`, `not_a_key`, `not_found`, `unreachable` | warning | One of the addresses does not give a usable public key. |

A `missing_keys` entry can be the fingerprint of a signing subkey. `gpg --show-keys --with-subkey-fingerprint FILE` lists the subkeys of a key file.

The check covers the first 10 cached releases by name; `bookworm` and `bookworm-updates` count as two. `incomplete` is `true` when there are more, also next to another `status`.

The check does not stop the proxy. apt itself refuses a release without a valid signature.

#### Details

- **Use `https` addresses.** Whoever can change a key on its way to the server can also sign packages your clients accept. Compare the fingerprints with the ones the upstream documents; for Debian they are on the [Debian archive signing keys](https://ftp-master.debian.org/keys.html) page.
- **Other hosts.** The keys may be on another host than `upstream_url`. The upstream credentials are sent only to the upstream's own host. A query is allowed, as in a keyserver address.
- **Format.** Armored and binary key files both work; the proxy always serves one armored file. A file that is not a public key, or that holds a private key, is refused with `502`.
- **All or nothing.** When one of the addresses fails, `public.key` fails too, so that no client installs an incomplete keyring. Remove an address the upstream has retired.
- **Key rotation.** The keys are fetched again after `cache_ttl_seconds`. Clients keep the file they downloaded, so download it again when the upstream changes its keys or you add a release.
- **Without the setting**, `public.key` is the upstream's own file of that name, which most upstreams do not have (`404`).

To have clients trust only this server's key, put the proxy in a [group](#group): the group signs its merged index with the server key. The group does not check the upstream's signature first, so clients then rely on this server and its connection to the upstream.

### Minimum age and curation

Curation applies to downloads. Minimum age has no effect, because Debian indexes carry no publish date; see [minimum age](../repositories/hosted-proxy-group.md#minimum-age) and [package curation](../repositories/hosted-proxy-group.md#package-curation).

- **Names.** Rules match the package name and version as shown in the file name `<name>_<version>_<arch>.deb`, without an epoch.
- **Blocked download.** A blocked `.deb` or `.udeb` answers `403` with the reason, even when cached.
- **Not gated.** `dists/` indexes are served as the upstream has them, so apt still lists a blocked package. Source files are not gated either.

## Group

A Debian group is read-only. It publishes merged `Release`, `InRelease`, `Release.gpg` and `Packages.gz` for each distribution at least one member has, signed with the server key. It serves `pool/` files from the member that owns them.

Use it like a hosted repository, with the key from the group's `public.key`:

```sh
curl -fsSL HOST/repos/GROUP/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/GROUP.gpg
echo "deb [signed-by=/etc/apt/keyrings/GROUP.gpg] HOST/repos/GROUP bookworm main" | sudo tee /etc/apt/sources.list.d/GROUP.list
```

- A package version offered by several members is listed once, from the earliest member.
- A package name held by a hosted member is not offered from proxy members, unless the group has `merge_proxy_versions`; see [hosted members win](../repositories/hosted-proxy-group.md#hosted-members-win-a-package-name).
- Asking for a distribution that no member has is `404`.
- Debian `by-hash`, `Contents`, `Sources` and translations are not merged or served.

Merging rules, regeneration and access control: [Deb, RPM and pacman groups](../repositories/hosted-proxy-group.md#deb-rpm-and-pacman-groups).

## Limits and behaviour

- **Upload size.** 500 MiB per `.deb`.
- **Index files.** Generated files with identical content share one stored blob. A replaced blob is deleted only once no repository or package references it.
- **Caching.** Cache-Control is `public, max-age=N` for anonymous reads of a public repository and `private, no-cache` otherwise.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `NO_PUBKEY` or "not signed" on `apt update` | The key file is missing or the repository has no signing key. Fetch `public.key` into the `signed-by` path, or configure signing. On a Debian proxy, a key of that release may be missing from [`upstream_key_urls`](#debian-keys-per-release): see the [Debian archive signing keys](https://ftp-master.debian.org/keys.html). |
| `404` on `public.key`, `InRelease` or `Release.gpg` | No signing key applies. Add one or use `[trusted=yes]` on a trusted network. On a proxy, set [`upstream_key_urls`](#the-upstreams-signing-keys). |
| `502` on `public.key` of a proxy | An entry of `upstream_key_urls` cannot be reached or is not an OpenPGP public key. The server log has the reason. |
| `401` on `public.key` or `apt update` | The repository is private. Log in with a token, see [private repositories](#private-repositories). |
| `gpg: no valid OpenPGP data found` | The download before it failed, so `gpg` got nothing to read. Look at the `curl` error: `401` is a missing login, `404` a missing key. |
| `400 invalid deb package` | The `.deb` control file is unreadable or has an invalid name, version or architecture. |
| `409 CONFLICT` on upload | The same SHA-256 or `name_version_arch` exists. Delete it first, or bump the version. |
| `405` on upload | The repository is a proxy or group. Upload to a hosted repository. |
| A new upload is not listed yet | Indexes regenerate about 500 ms after the change. Run `apt update` again. |
| A group does not offer a public package | A hosted member holds that name. Set `merge_proxy_versions` to `true` to merge. |
