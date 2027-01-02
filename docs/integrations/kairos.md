<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Kairos

Serve the images and packages of [Kairos](https://kairos.io) from OpenArtifact. Start with a proxy of `quay.io`, which needs no list of images. For an air-gapped site, copy the images you use into a hosted repository.

```sh
curl -fsS -X POST https://HOST/api/v1/repositories \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"quay","format":"docker","repo_type":"proxy","upstream_url":"https://quay.io"}'
```

An image then keeps its path below the repository name: `quay.io/kairos/kairos-init:v4.5.0` becomes `HOST/quay/kairos/kairos-init:v4.5.0`.

Kairos needs no package format of its own. Its packages are built with [luet](https://luet.io) and published as container images, so the [Docker format](../formats/docker.md) serves them.

## Choose the repositories

| Content | Upstream | Repository |
|---|---|---|
| `kairos-init`, `auroraboot`, `hadron`, bundles | `quay.io/kairos/...` | `docker` proxy |
| luet packages for amd64 | `quay.io/kairos/packages` | the same proxy |
| luet packages for arm64 | `quay.io/kairos/packages-arm64` | the same proxy |
| Your own OS images and bundles | your builds | `docker` hosted |
| ISOs and checksums | Kairos releases on GitHub | `raw` proxy or hosted |
| System extensions (`.sysext.raw`) | your builds | `raw` hosted |
| Packages of the base distribution | the distribution's mirror | `deb`, `rpm` or `apk` proxy |

`kairos-init` installs packages of the base distribution while it runs. A build without Internet access needs those repositories too, configured in the base image.

Serve OpenArtifact over HTTPS with a certificate that the build hosts and nodes trust.

## Build an image through the proxy

Log in first if the repository is private: `docker login HOST`, with an [access token](../security/authentication.md#api-tokens) as the password.

```dockerfile
FROM HOST/quay/kairos/kairos-init:v4.5.0 AS kairos-init

FROM ubuntu:24.04
ARG VERSION=1.0.0
RUN --mount=type=bind,from=kairos-init,src=/kairos-init,dst=/kairos-init \
    /kairos-init --version "${VERSION}"
```

Push the result to a hosted repository. It is the source that nodes install and upgrade from.

## Install luet packages

Point luet at the package image instead of `quay.io`. Use `packages-arm64` on arm64.

```yaml
# luet.yaml
repositories:
  - name: kairos
    type: docker
    enable: true
    urls: ["HOST/quay/kairos/packages"]
    auth:                 # leave out for a public repository
      username: luet      # any name
      password: <TOKEN>
```

```sh
luet --config luet.yaml install -y static/grub-config
```

luet does not verify image signatures, also when a repository sets `verify: true`.

## Install and upgrade nodes

Name the image in the cloud-config. Use a token that can only read.

```yaml
#cloud-config
install:
  source: "oci:HOST/os/kairos:1.0.0"
  registry-auth:
    username: kairos      # any name
    password: <TOKEN>

upgrade:
  system:
    source: "oci:HOST/os/kairos:1.1.0"
  registry-auth:
    username: kairos
    password: <TOKEN>
```

The cloud-config can end up on the installed system with the token in plain text. Kairos can read the credentials from a file instead; see its page on [private registries](https://kairos.io/docs/advanced/private_registry_auth/). Bundles do not use `registry-auth`. They need a public repository or a registry login file on the node.

## Move to an air-gapped site

A proxy is not an offline mirror. It holds only what was pulled through it, and it [evicts content nobody pulled for a while](../formats/docker.md#verification-and-caching). Copy the images into a hosted repository of the air-gapped server instead.

### 1. List the images

Pin every version. A luet package is the tag `NAME-CATEGORY-VERSION`, with `+` written as `-`. Add the packages it depends on as well.

```text
kairos/kairos-init:v4.5.0
kairos/packages:grub-config-static-0.11
kairos/packages:tree.tar.gz
kairos/packages:repository.meta.yaml.tar
kairos/packages:repository.yaml
```

The last three tags are the luet index. Keep them together and keep `repository.yaml` last, because it names the other two.

### 2. Save the images on the connected side

This uses [crane](https://github.com/google/go-containerregistry/tree/main/cmd/crane). If a repository is private, log in first with `crane auth login HOST -u NAME --password-stdin` and give it an access token that can read.

```sh
rm -rf bundle
while read -r image; do
  crane pull --format=oci "HOST/quay/$image" "bundle/$image"
done < images.txt
```

Kairos publishes a new luet index most days. Save the index and the packages in one run, so that they match. Start with an empty `bundle` directory each time: `crane pull` adds to an image that is already there, and `crane push` then refuses it.

The nodes need your own OS images too. Choose one way, and add its command after the loop:

- **Copy the images you built.** Repeat this for every version the nodes install or upgrade to:

  ```sh
  crane pull --format=oci HOST/os/kairos:1.0.0 bundle/os/kairos:1.0.0
  ```

- **Build on the air-gapped side.** Save the base image of your Dockerfile:

  ```sh
  crane pull --format=oci ubuntu:24.04 bundle/ubuntu:24.04
  ```

### 3. Load them on the air-gapped side

Carry `images.txt` and the `bundle` directory across. Create two hosted `docker` repositories, here `mirror` and `os`. Log in with a token of the air-gapped server that can write to both, and push:

```sh
printf '%s' '<AIRGAP_TOKEN>' | crane auth login AIRGAP_HOST -u mirror --password-stdin
while read -r image; do
  crane push "bundle/$image" "AIRGAP_HOST/mirror/$image"
done < images.txt
```

The digests stay the same, so references pinned by digest keep working. Do not add `--index` to `crane push`: it wraps the image in a new index with another digest.

Then push what you saved for the OS images:

- **Copied images:** `crane push bundle/os/kairos:1.0.0 AIRGAP_HOST/os/kairos:1.0.0`, for every version.
- **Base image:** `crane push bundle/ubuntu:24.04 AIRGAP_HOST/mirror/ubuntu:24.04`. Build the OS image after step 4 and push it to `AIRGAP_HOST/os/kairos`.

### 4. Use the mirror

Replace `HOST/quay` with `AIRGAP_HOST/mirror` in the Dockerfile and in `luet.yaml`. luet lists every package of the index, but installs only the ones you copied.

If you build on the air-gapped side, also change `FROM ubuntu:24.04` to `FROM AIRGAP_HOST/mirror/ubuntu:24.04`. The build still needs the [packages of the base distribution](#choose-the-repositories).

In the cloud-config, point `install.source` and `upgrade.system.source` at the air-gapped server, for example `oci:AIRGAP_HOST/os/kairos:1.0.0`, with a read token of that server.

Do not turn on [immutable releases](../operations/trash.md#immutable-releases) for the mirror. The next copy has to move the index tags.

## Serve ISOs and extensions

A raw proxy of GitHub serves the release files of Kairos:

```sh
curl -fsS -X POST https://HOST/api/v1/repositories \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"github","format":"raw","repo_type":"proxy","upstream_url":"https://github.com"}'
curl -fO -H "Authorization: Bearer <TOKEN>" \
  https://HOST/repos/raw/github/kairos-io/kairos/releases/download/v4.7.4/kairos-hadron-v0.6.3-core-amd64-generic-v4.7.4.iso
```

For an air-gapped site, upload the ISO and your `.sysext.raw` files to a hosted [raw repository](../formats/raw.md#publish).

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| luet: `no image available from repositories` | the package is in the index but was not copied | add its tag to `images.txt` and copy again |
| luet or crane: `UNAUTHORIZED` | no token, or one that cannot read the repository | set `auth` in `luet.yaml`, or log in |
| `409` on `repository.yaml` | immutable releases are on for the mirror | turn them off |
| `502` from the proxy | `quay.io` is not reachable from the server | check the server's Internet access, or use the mirror |
