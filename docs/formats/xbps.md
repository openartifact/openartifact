<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Void Linux (xbps)

Use an xbps repository to host Void Linux packages, or to cache a Void mirror, and install them with `xbps-install`. The repository is flat, like Void's own mirrors: one `<arch>-repodata` index per architecture, the `.xbps` package files and their `.sig2` signatures. The server generates the index and signs the packages.

## Client setup

`xbps-install` refuses a remote repository whose index carries no key, so a hosted repository needs `OPENARTIFACT_SECRET_KEY` to be set: the server generates an RSA key per repository on first use, seals the private half with that secret and puts the public half in every index. Without the secret the index carries no key and clients reject it.

```sh
echo "repository=HOST/repos/xbps/REPO" > /etc/xbps.d/10-openartifact-REPO.conf
xbps-install -S            # shows the key fingerprint and asks once to trust it
xbps-install PACKAGE
```

The fingerprint is the one `xbps-install` stores under `/var/db/xbps/keys/`. `-y` does not answer that question; in a script, pipe the answer: `yes | xbps-install -S`. For a private repository put the credentials in the URL; the user name is not checked. Create the file so that only root can read it before you write the token:

```sh
install -m 600 /dev/null /etc/xbps.d/10-openartifact-REPO.conf
echo "repository=https://USER:TOKEN@HOST/repos/xbps/REPO" > /etc/xbps.d/10-openartifact-REPO.conf
```

## Reference

| Item | Value |
|---|---|
| Repo URL | `HOST/repos/xbps/REPO` (no trailing slash) |
| Index | `<arch>-repodata` |
| Packages | `<name>-<version>_<revision>.<arch>.xbps` and `.xbps.sig2` |
| Format id | `xbps` |
| Repository types | hosted, proxy (no group) |
| Default upstream (proxy) | `https://repo-default.voidlinux.org/current` |

`<arch>` is for example `x86_64`, `x86_64-musl`, `aarch64` or `armv7l`; a `noarch` package is listed in the index of every architecture that has a package of its own.

## Upload

Build the package with `xbps-src` or `xbps-create` and upload the `.xbps` file under its own name:

```sh
curl -H "Authorization: Bearer <TOKEN>" -T hello-1.0_1.x86_64.xbps HOST/repos/xbps/REPO/hello-1.0_1.x86_64.xbps
```

`PUT /repos/xbps/REPO/<pkgver>.<arch>.xbps` reads `props.plist` from the archive. The name, version and architecture must agree with the file name (`400` otherwise), a file that exists answers `409`, and the [storage quota](../repositories/cleanup-and-quotas.md#what-counts) and [license policies](../security/licenses.md) apply. Compression may be zstd, xz, gzip, bzip2 or lz4. The index (`<arch>-repodata`) and the `.sig2` files cannot be uploaded: both are generated, and a `.sig2` made by another key would not verify.

After an upload the index of the architecture is regenerated in the background, usually within a second or two; `xbps-install -S` then sees the package. The index lists the newest version of every package name. A repository that holds only `noarch` packages has no index yet: upload one package of a real architecture.

`DELETE /repos/xbps/REPO/<pkgver>.<arch>.xbps` moves the package to the [trash](../operations/trash.md) (kind `xbps_package`).

## Signing

- The index (`index-meta.plist`) carries the repository's public key, which `xbps-install` asks to trust and then checks every package signature with. The index itself is not signed (the format has no index signature), so serve the repository over HTTPS.
- Each package has a signature at `<package>.xbps.sig2`: RSA PKCS#1 v1.5 over the SHA-256 digest of the file, made with the repository key when the file is requested.
- The key is 4096 bits. Its fingerprint is the MD5 of the SSH wire encoding of the public key, as `xbps-install` shows it.
- Key rotation through the API is not available yet.
- The key is not part of [backups](../operations/backup.md) or a [rebuild from storage](../operations/rebuild-from-storage.md). The server then generates a new key on first use, and every client has to trust it again. A PostgreSQL dump keeps the key, if you also keep `OPENARTIFACT_SECRET_KEY`.

## Proxy repositories

A proxy mirrors an xbps repository (set `upstream_url`, or leave it empty for `https://repo-default.voidlinux.org/current`; Void's sub-repositories are separate upstreams such as `.../current/nonfree`, `.../current/musl` and `.../current/aarch64`). The files are served as the upstream published them, **with the upstream's signatures**: clients keep verifying with the Void keys that ship in the image, and no key comes from the proxy. A cached index expires after five minutes at most and is refreshed by the next request for it; while the upstream is unreachable the old copy is served, within the [stale limit](../repositories/hosted-proxy-group.md#upstream-failures-and-serve-stale) of the repository. Packages use the repository TTL. A proxy is read-only, and [curation](../repositories/hosted-proxy-group.md#package-curation) rules match `name` and `version_revision`.

## Not supported

- Group repositories: a merged index would have to be signed under a key of the group, and clients would need to trust a key that is not any member's. Use one repository per architecture set, or several `repository=` lines.
- Stage indexes (`<arch>-stagedata`) and client-side signing (`xbps-rindex --sign-pkg`): uploads are signed by the server.
- Vulnerability scanning and SBOMs of `.xbps` files.
