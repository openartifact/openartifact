<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Homebrew

Use a Homebrew repository to install Homebrew packages on macOS and Linux through your own server. `brew` reads the package index and downloads the prebuilt packages (bottles) from OpenArtifact, which fetches each one once and caches it. Curation rules decide which bottles may be served.

| Item | Value |
|---|---|
| Client setup | `HOMEBREW_API_DOMAIN=https://HOST/repos/REPO/api` and `HOMEBREW_ARTIFACT_DOMAIN=https://HOST/repos/REPO` |
| Format id | `homebrew` |
| Repository types | [proxy](#create-a-proxy-repository) only |
| Default upstream (proxy) | `https://formulae.brew.sh` for the index, `https://ghcr.io` for the bottles |

There are no hosted or group repositories of this format: creating one is refused. Homebrew signs its package index, so a server cannot add packages to it or merge two of them. Cached files are shown in the repository's cache listing and are evicted with the usual [proxy cache controls](../repositories/hosted-proxy-group.md#cache-ttls). Cleanup policies, federation and promotion do not apply.

## Create a proxy repository

Create the proxy as an administrator. The default upstream is Homebrew itself, so no other field is needed. Make the repository public if you can: `brew` sends no credentials when it reads the package index (see [private repositories](#private-repositories)).

Web UI: choose **New repository**, type **Proxy**, format **Homebrew**.

API:

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"brew","format":"homebrew","repo_type":"proxy","public":true}'
```

Declarative config, applied with `oa apply -f brew.yaml` ([declarative config](../integrations/declarative.md)):

```yaml
apiVersion: openartifact.io/v1
kind: Repository
metadata:
  name: brew
spec:
  format: homebrew
  repo_type: proxy
  public: true
```

The repository fields are described in [creating repositories](../repositories/hosted-proxy-group.md#creating-repositories).

To use another mirror, set `upstream_url` to a URL that serves both `/api/...` and `/v2/homebrew/...` below it, such as a Homebrew repository on another OpenArtifact server. `upstream_username` and `upstream_password` are sent to such a mirror only. The public sources are always read without credentials.

## Client setup

Set these variables in the shell profile (`~/.zprofile` or `~/.bash_profile`) of every machine. The web UI connect panel shows them with your own URL.

```sh
export HOMEBREW_API_DOMAIN=https://HOST/repos/REPO/api
export HOMEBREW_ARTIFACT_DOMAIN=https://HOST/repos/REPO
export HOMEBREW_ARTIFACT_DOMAIN_NO_FALLBACK=1
```

Then run `brew update` and `brew install NAME` as usual.

Without `HOMEBREW_ARTIFACT_DOMAIN_NO_FALLBACK`, `brew` downloads a bottle from `ghcr.io` when OpenArtifact does not serve it. That includes a bottle a curation rule blocks, so set the variable where the rules must hold.

Do not use `HOMEBREW_BOTTLE_DOMAIN`. It asks for bottles by a file name this repository does not serve, and sends no token for them.

### Private repositories

Create an API token as described in [authentication](../security/authentication.md); read access is enough. Give it to `brew` for the bottles:

```sh
export HOMEBREW_DOCKER_REGISTRY_TOKEN=<TOKEN>
```

`brew` has no setting for a login to the package index. With a private repository it gets a `401`, prints a warning and reads the index from `formulae.brew.sh`. Bottles still come from OpenArtifact.

## What is cached

All paths are relative to `HOST/repos/REPO`.

| Request | Behaviour |
|---|---|
| `api/....json` | The package index and the other documents of `formulae.brew.sh`. Cached for the repository's cache TTL and served unchanged. |
| `v2/homebrew/TAP/NAME/manifests/sha256:...` | The description of a bottle. Checked against its digest and cached for good. |
| `v2/homebrew/TAP/NAME/manifests/VERSION` | The same by version. Cached for the cache TTL. |
| `v2/homebrew/TAP/NAME/blobs/sha256:...` | A bottle. Checked against its digest and cached for good. |

Any other path answers `404`, including images on `ghcr.io` that do not belong to Homebrew. Every document is checked before it is cached, so a login page from a captive portal is not stored. `brew` checks the signature of the index and the checksum of every bottle itself.

## Minimum age and curation

Rules follow [Package curation](../repositories/hosted-proxy-group.md#package-curation). The format-specific parts:

- **Names.** A rule names a formula as `brew` does: `jq`, `openssl@3`, `gtk+3`.
- **Versions.** The version is the one `brew list --versions` shows, with its revision: `3.24.52_1`. Use `*` to match any.
- **A blocked version** stays in the index, because the index is signed. Its bottle answers `403`. The server reads the version from the bottle, so it downloads a bottle before it can refuse it.
- **A file that states no version** is refused while curation is on.
- **Minimum age.** `min_age_hours` holds nothing back for this format. Use curation rules to block versions.

## Limits and behaviour

- **Bottles only.** Casks, source archives and formula files are downloaded from their own sites, not through OpenArtifact. A formula without a bottle for your system is built from source and needs Internet access.
- **Homebrew itself** is updated with Git from GitHub. Set `HOMEBREW_BREW_GIT_REMOTE` to use a Git mirror.
- **Third-party taps.** With `HOMEBREW_ARTIFACT_DOMAIN_NO_FALLBACK` set, bottles that another tap keeps on `ghcr.io` cannot be installed.
- **No vulnerability scans.** The advisory sources have no Homebrew packages.
- **Read only.** Everything that is not a `GET` or `HEAD` answers `405`.
- **Quota and cache.** Proxy caches are not metered by [storage quotas](../repositories/cleanup-and-quotas.md#what-counts).

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `401` on `packages....jws.json`, then the install goes on | The repository is private. | Make it public, or accept that the index comes from Homebrew. |
| `401` on a manifest or blob | The token is missing or wrong. | Set `HOMEBREW_DOCKER_REGISTRY_TOKEN`. |
| `403` on a blob | Curation holds the version back. | Choose another package or change the rules. |
| `404` on every path | The upstream URL ends in `/api`, or `HOMEBREW_API_DOMAIN` does not. | Use `https://formulae.brew.sh` as the upstream and `.../repos/REPO/api` in the client. |
| `502` on a file | The upstream is unreachable, or sent something that is not the file asked for. Nothing is cached. | Check that the server reaches `formulae.brew.sh` and `ghcr.io` (which sends bottles on to `pkg-containers.githubusercontent.com`). |
| Creating a hosted or group repository is refused | The format is proxy only. | Create a proxy repository. |
