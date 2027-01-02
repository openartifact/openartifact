<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Hosted, proxy and group repositories

Every repository has a format and a type (`repo_type`). Use this page to create repositories and to understand how they behave.

- `hosted` (default) stores packages that you publish.
- `proxy` mirrors an upstream registry and caches what clients fetch.
- `group` combines hosted and proxy repositories of one format behind a single URL.

Proxy and group repositories use the same client URLs as hosted ones.

## Which section do I need?

- Create a repository: [Creating repositories](#creating-repositories).
- Mirror a public registry: [Proxy repositories](#proxy-repositories).
- Hide freshly published versions: [Minimum age](#minimum-age).
- Block or allow packages: [Package curation](#package-curation).
- Combine repositories behind one URL: [Group repositories](#group-repositories).
- Make a repository readable without a token: [Public repositories and RBAC](#public-repositories-and-rbac).
- Format-specific behaviour (URLs, upload, proxy and group details): the page of your format in the [format matrix](../formats/README.md#format-matrix).

## Type and format support

Every format except gitlfs can be a proxy, every format except cocoapods, gitlfs and p2 can be a group, and every format except cocoapods, huggingface and p2 can be hosted (a hosted cocoapods, huggingface or p2 repository, a group cocoapods or p2 repository and a proxy or group gitlfs repository are refused with `400 validation_failed`). Proxy repositories are read-only: uploads and deletes answer `405`. So are groups, unless a [deploy target](#publishing-through-a-group-deploy-target) is set: then a publish sent to the group is stored in that hosted member (deletes still answer `405`).

A proxy needs an `upstream_url`; a raw proxy can take [several](#several-upstreams-in-one-raw-proxy) instead. These formats have a default, so you may leave it out:

| Format | Default upstream |
|---|---|
| ansible | `https://galaxy.ansible.com` |
| cargo | `https://index.crates.io` |
| cocoapods | `https://cdn.cocoapods.org` |
| composer | `https://repo.packagist.org` |
| conan | `https://center2.conan.io` |
| cran | `https://cloud.r-project.org` |
| docker | `https://registry-1.docker.io` |
| go | `https://proxy.golang.org` |
| huggingface | `https://huggingface.co` |
| nix | `https://cache.nixos.org` |
| pub | `https://pub.dev` |
| nuget | `https://api.nuget.org/v3/index.json` |
| pacman | `https://geo.mirror.pkgbuild.com` |
| pypi | `https://pypi.org/simple` |
| rubygems | `https://rubygems.org` |
| terraform | `https://registry.terraform.io` |

All other formats need an explicit `upstream_url` (raw: or `upstream_urls`). A conda proxy takes a channel URL such as `https://conda.anaconda.org/conda-forge`.

## Creating repositories

Creating, updating and deleting repositories needs an admin principal (`403 forbidden` otherwise).

Names match `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$` (the first character is a letter or digit, so dots are allowed only after it; a repository may be named after the registry it proxies, such as `ghcr.io`; existing repositories keep their names) and must not be one of `new`, `settings`, `trash`, `ivy`, `maven`, `raw`, `sbt` (case-insensitive; `400 validation_failed`).

- `new`, `settings` and `trash` collide with web UI pages under `/repos/`.
- `ivy`, `maven`, `raw` and `sbt` collide with the `/repos/<format>/{name}/...` URL prefixes.
- A repository created earlier under one of these names keeps working through the API and CLI, but some web pages and native URLs may not load. To fix it, create a repository with another name and copy the content (`oa import` or the native client).

```sh
# Hosted (repo_type defaults to "hosted")
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"releases","format":"maven","description":"Release builds","public":false}'

# Proxy
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-central","format":"maven","repo_type":"proxy",
       "upstream_url":"https://repo.maven.apache.org/maven2",
       "upstream_username":"","upstream_password":"",
       "cache_ttl_seconds":3600,"negative_cache_ttl_seconds":60,"max_stale_seconds":604800}'

# Group: ordered members, first has priority
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-all","format":"maven","repo_type":"group",
       "member_repos":["releases","maven-central"]}'
```

| Field | Applies to | Meaning |
|---|---|---|
| `name`, `format`, `description`, `public` | all | `public` grants anonymous read ([see below](#public-repositories-and-rbac)). |
| `repo_type` | all | `hosted` (default), `proxy`, `group`. Any other value: `400`. |
| `upstream_url` | proxy | Plain `http(s)` base URL. Required unless the format has a [default upstream](#type-and-format-support) or `upstream_urls` is set. |
| `upstream_urls` | raw proxy | Several upstreams instead of one `upstream_url` ([Several upstreams](#several-upstreams-in-one-raw-proxy)). `400` for any other repository. |
| `upstream_username`, `upstream_password` | proxy | HTTP Basic credentials sent upstream (for docker: sent to the registry's token service). Stored encrypted, never returned. |
| `cache_ttl_seconds` | proxy | Default 3600 (1 h), max 2592000 (30 d). |
| `negative_cache_ttl_seconds` | proxy | Default 60, max 86400 (1 d). |
| `max_stale_seconds` | proxy | Default 604800 (7 d), max 31536000 (365 d), `0` disables serve-stale. |
| `min_age_hours` | proxy | Default `0` (off), max 87600 (10 y). See [Minimum age](#minimum-age). |
| `curation_mode` | proxy | `off` (default), `denylist` or `allowlist`; the [curation rules](#package-curation) take effect only in the last two. Any other value: `400`. |
| `retain_cached_files` | raw proxy | Default `false`. When `true`, every file the proxy has cached is kept for good ([Retained files](#retained-files)). `400` for any other repository. |
| `cache_max_age_days`, `cache_max_idle_days` | proxy | Default `null` (off), 1 to 36500. Delete cached files ([Cache retention](#cache-retention)). `400` for any other repository or together with `retain_cached_files`. |
| `skip_metadata_only_findings` | proxy | Default `false`. When `true`, no vulnerability finding is recorded for a version the proxy cached only as metadata files ([Metadata-only versions](../security/findings.md#metadata-only-versions-and-cache-origin)). `400` for a hosted or group repository. |
| `member_repos` | group | Member repository names in priority order, at most 200. |
| `deploy_target` | group | Name of a hosted member (so of the group's format, and one of `member_repos`) that serves the publishes sent to the group. Absent or `""`: none, and the group is read-only. On update, `""` clears it and absent leaves it. `400 validation_failed` for a proxy, a non-member, a group, a non-supporting format or a non-group repository. See [Publishing through a group](#publishing-through-a-group-deploy-target). |
| `trash_retention_days` | all | Days deleted items stay in the [trash](../operations/trash.md). Integer `>= 0`, or `null`/omitted for the server default (`OPENARTIFACT_TRASH_RETENTION`, 7); `0` deletes permanently and immediately. Negative is `400`. |
| `immutable_releases` | all | Default `false`. When `true`, deleting or overwriting a released version is `409` unless an admin passes `?force=true` ([per format](../operations/trash.md#immutable-releases)). |
| `merge_proxy_versions` | group | Default `false`: for a package name held by a readable hosted member, the group hides what proxy members offer under that name (hosted members win, see [hosted wins](#hosted-members-win-a-package-name)). `true` merges proxy versions with the hosted ones. Global admins only: a delegated project maintainer sending it gets `403`. Ignored/refused on other repository types. |
| `login_challenge` | group | Default `false`. When `true`, an anonymous request can be answered `401` instead of `404` ([Login challenge](#login-challenge)). `400` for a hosted or proxy repository. |
| `sign_packages` | hosted rpm | Default `false`. When `true`, new RPM uploads are signed with the active GPG key; existing packages are not re-signed. `400` for any other repository. |
| `honour_quay_expiry` | hosted docker | Default `false`. When `true`, images carrying `quay.expires-after` are deleted after that time ([Quay image expiry](../formats/docker.md#quay-image-expiry)). `400` for any other repository or together with `immutable_releases`. |
| `allow_full_unpublish` | hosted npm | Default `false`. When `true`, [versions of any age can be unpublished](../formats/npm.md#unpublish-and-deprecate); `immutable_releases` still wins. `400` for any other repository. |
| `npm_audit_upstream` | npm proxy | Default `false`. When `true`, `npm audit` is forwarded to the upstream while the server has no npm advisory data ([npm audit](../formats/npm.md#forwarding-to-the-upstream)). `400` for any other repository. |
| `federated` | hosted | Default `false`. When `true`, the repository replicates with peer instances ([federation](../operations/federation.md)). Needs `federation.enabled` on the server, a federation-capable format and global admin rights; `400` otherwise. Can also be switched on later from the Federation section of the repository's Settings tab or `PUT /api/v1/repositories/{name}/federation`. |

- For `cache_ttl_seconds` and `negative_cache_ttl_seconds`, `0` or an omitted field selects the default (it does not disable caching); negative values are `400`; values above the max are clamped. For `max_stale_seconds` only an omitted field selects the default: an explicit `0` means "never serve stale"; negative is `400`.
- `upstream_*`, TTL fields, `min_age_hours`, `curation_mode` and `member_repos` on a repository of another type are `400 validation_failed`; so is `retain_cached_files: true` on anything but a raw proxy. A name that already exists is `409 conflict`, including the name of a repository that is still in the [trash](../operations/trash.md#repositories) (names stay reserved until the repository is purged or restored).
- The response shows `upstream_url`, `upstream_username`, the three TTL fields, `min_age_hours` and `curation_mode` for proxies only (`retain_cached_files` is always present); the password is never included. `upstream_password_set` is `true` when a password is stored, so a client can show that without ever seeing the secret.

Update with `PATCH /api/v1/repository/{repo}` (note the singular `repository`; admin only). Accepted fields: `description`, `public`, `blocked`, `trash_retention_days`, `immutable_releases`, `allow_full_unpublish` for hosted npm, the proxy fields above (`upstream_url` may not be emptied; changing `upstream_url`, `upstream_urls`, `upstream_username` or `upstream_password` drops the repository's cached upstream responses, 404s included, so nothing of the old upstream is served; a raw proxy with `retain_cached_files` keeps its cached files and drops only the 404s), `merge_proxy_versions` for groups (global admins only), `login_challenge` for groups, and `member_repos` for groups (replaces the list; `[]` clears it, an absent field leaves it unchanged). Name, format and type cannot change. A blocked repository answers `403` on proxy requests and is skipped as a group member. `GET /api/v1/repository/{repo}` returns one repository; `GET /api/v1/repositories` lists the ones the caller may read.

Every repository type also accepts `presign_downloads` on create and `PATCH`: `true` redirects blob downloads to presigned object-store URLs, `false` always streams, `null` inherits the global `storage.presignDownloads` (in a `PATCH`, omit it to leave it unchanged). It only has an effect on S3 and GCS storage; see [Presigned URLs](../operations/storage.md#presigned-urls).

Group membership can also be managed on its own:

```sh
curl HOST/api/v1/repositories/maven-all/members -H "Authorization: Bearer <TOKEN>"
curl -X PUT HOST/api/v1/repositories/maven-all/members -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"member_repos":["releases","maven-central"]}'
```

Each entry has `id`, `name`, `format`, `repo_type`, `priority`. `DELETE /api/v1/repository/{repo}` needs the repository name as confirmation (`?confirm=<name>` or a JSON body `{"confirm":"<name>"}`; `400 confirmation_required` without it) and returns `409` while a release bundle or promotion still references the repository (see [release bundles](release-bundles.md)). Otherwise the repository moves to the [trash](../operations/trash.md) and is hidden everywhere; when its retention expires (or immediately, with `trash_retention_days` 0) the purge removes the packages and reclaims orphaned blobs.

## Proxy repositories

A proxy repository mirrors an upstream registry. A file is fetched on the first request, stored once, listed under the repository (it appears in the package list and can be downloaded there) and served from the cache afterwards.

- Most formats mirror the upstream path by path.
- Cargo, Composer, Conan, Helm, npm, NuGet, PyPI and others rewrite the metadata so that clients download through OpenArtifact. The format pages describe this.
- Paths with empty segments, `.`, `..`, backslashes, control characters or a trailing `/` answer `404`.
- Requests to the upstream ask for `Accept-Encoding: identity`, so bytes are mirrored unchanged.

Format-specific proxy behaviour is on the format pages: [Ansible](../formats/ansible.md#proxy), [apk](../formats/apk.md#proxy), [Cargo](../formats/cargo.md#proxy), [CocoaPods](../formats/cocoapods.md#what-is-cached), [Composer](../formats/composer.md#proxy), [Conan](../formats/conan.md#proxy), [Conda](../formats/conda.md#proxy), [CRAN](../formats/cran.md#proxy), [Debian](../formats/debian.md#proxy), [Docker](../formats/docker.md#proxy), [Go](../formats/go.md#proxy), [Helm](../formats/helm.md#proxy), [Hugging Face](../formats/huggingface.md#caching-and-revision-pinning), [Ivy and sbt](../formats/ivy-sbt.md#proxy), [Maven](../formats/maven.md#proxy), [Nix](../formats/nix.md#proxy), [npm](../formats/npm.md#proxy), [NuGet](../formats/nuget.md#proxy), [Eclipse p2](../formats/p2.md#what-the-proxy-rewrites), [pacman](../formats/pacman.md#proxy), [Pub](../formats/pub.md#proxy), [PyPI](../formats/pypi.md#proxy), [raw](../formats/raw.md#proxy), [RPM](../formats/rpm.md#proxy), [RubyGems](../formats/rubygems.md#proxy) and [Terraform](../formats/terraform.md#proxy-repositories).

### Editing proxy settings in the web UI

The repository page of a proxy shows its upstream, cache TTLs, serve-stale window, minimum age and blocked state, and **Edit proxy settings** opens them as a form for a global administrator or a maintainer of the repository's project. The form sends one `PATCH` with only the fields you changed:

- An empty TTL sends the server default (`cache_ttl_seconds` 3600, `negative_cache_ttl_seconds` 60); an empty serve-stale window sends the default of 7 days, while an explicit `0` never serves a stale copy. Durations are shown next to the inputs in readable units.
- The upstream password is write-only and never shown. **Keep** leaves the stored one, **Replace** sets a new one, **Remove** clears it. Changing the upstream host, port, scheme or username removes the stored password on the server, so the form says so and offers **Replace**.
- Only a global administrator can change `blocked`; a maintainer sees the switch disabled.
- Values are checked in the browser against the server ranges, and a validation error the server reports for a field is shown under that field.

A proxy with nothing cached yet shows, instead of an empty list, the client command for the repository and says that the first request fetches from its upstream and caches the result.

#### Blocking a repository

`blocked: true` refuses every read and write of the repository's content, through the package protocols, the web UI's upload and download, federation, and promotion, with `403`. It applies to hosted, proxy and group repositories. Settings, package listings and deletion stay available.

## Cache TTLs

A cached file is either immutable or mutable.

- An **immutable** file is fetched once and never revalidated. It is served even when the upstream is down.
- A **mutable** file is served for `cache_ttl_seconds`, then fetched again.
- A cached file whose blob is missing from the storage is fetched again. If the storage cannot answer (a timeout or an outage), the request fails with `503` and `Retry-After`; the cached file is kept and served again once the storage is back.
- An upstream `404` or `410` is cached for `negative_cache_ttl_seconds` and drops any cached copy of the file. It is never served stale. A raw proxy with [`retain_cached_files`](#retained-files) is the exception: it keeps its cached files.

Which files are immutable depends on the format:

| Format | Mutable (cached for `cache_ttl_seconds`) | Immutable once cached |
|---|---|---|
| apk | `APKINDEX.tar.gz` | `.apk` files that match the upstream index |
| cargo | index files | crate files |
| conan | `latest`, revision lists, unpinned file lists | files of a published revision |
| deb | `dists/` metadata; `.deb` and `.udeb` outside `pool/` | `.deb` and `.udeb` below `pool/` |
| go | `@v/list`, `@latest`, branch-query `.info` | `.info`, `.mod`, `.zip` of a canonical version |
| helm | `index.yaml`, `.prov` | chart archives |
| ivy, sbt | `-SNAPSHOT` files and metadata | release files that pass their published checksum |
| maven | `maven-metadata.xml`, `archetype-catalog.xml`, `-SNAPSHOT` files | released artifacts and their checksum and signature files |
| npm | packuments | tarballs |
| nuget | metadata | `.nupkg` and `.nuspec` |
| pypi | simple index and project pages | distribution files and their `.metadata` |
| rpm | `repodata/`; `.rpm` outside `Packages/` | `.rpm` below `Packages/` |
| terraform | discovery, version lists, provider documents, `SHA256SUMS`, module archives | provider zips, checked against the upstream checksums |
| raw | everything, unless [`retain_cached_files`](#retained-files) is on | none by name; with `retain_cached_files`, every cached file |

Details and exceptions are on the format pages. Three rules apply to every format:

- A file whose upstream publishes no digest is cached for `cache_ttl_seconds` instead of being immutable. It is fetched and checked again once it expires. Examples: a PyPI file with no sha256 in the index, an npm tarball with neither `dist.integrity` nor `dist.shasum`, a Helm chart without `digest`, a NuGet `.nupkg` without `packageHash`, and a Go file the checksum database does not record.
- Debian, Maven and RPM files are not checked against a digest. They are immutable only where the layout guarantees that a file name is never reused.
- A `200` answer with an HTML `Content-Type` for a binary path (a captive portal or firewall page) is refused with `502` and not cached. This covers Maven `.jar`, `.pom`, `.zip`, `.war`, `.ear`, `.aar`, `.module` and `.gz` files, `.deb`/`.udeb` files and `.rpm` files.

### Upstream failures and serve-stale

Any upstream failure other than 404/410 answers `502` with a generic message and caches nothing, except as described here: 401/403, a timeout, a redirect to a disallowed address, a file over 4 GiB, 429 (rate limited) or 5xx.

When an expired entry cannot be revalidated because the upstream is unreachable (including a host name that does not resolve), times out (30 s for response headers), answers 5xx or 429 (rate limited, as Maven Central does to busy CI addresses) or breaks the transfer, the cached copy is served with `200` and `Warning: 110 - "Response is Stale"`, and a warning is logged. The same happens when no download slot becomes free within 2 seconds. This holds for up to `max_stale_seconds` past the entry's expiry; with `0` the client gets `502`. A successful refetch replaces the entry. 401/403 from the upstream are not treated as an outage and stay `502`. A request the proxy refuses to send, because it would carry credentials over plain `http`, counts as an outage (see [Upstream URL and credentials](#upstream-url-and-credentials)).

The proxy cache worker runs every 5 minutes and deletes entries expired by more than one hour. Cached files are additionally kept for the repository's `max_stale_seconds`, so a larger value trades disk for availability. Blobs no other cache entry references are then deleted. The same worker applies [cache retention](#cache-retention) once an hour. Files of a raw proxy with [`retain_cached_files`](#retained-files) are never deleted.

### Retained files

A raw proxy treats every file as mutable by default: it is fetched again after `cache_ttl_seconds`, dropped when the upstream answers `404` or `410`, and deleted by the cache worker once `max_stale_seconds` has passed. That is wrong for an upstream that retires old files while clients still need them, such as a distribution server that removes old releases.

Set `retain_cached_files` to `true` on a raw proxy to make every cached file permanent:

- A file already in the cache is served without contacting the upstream, whatever its expiry. The `cache_ttl_seconds` and `max_stale_seconds` settings no longer apply to it.
- An upstream `404` or `410` cannot remove it, because the upstream is not asked.
- The proxy cache worker never deletes it, and neither does a change of `upstream_url` or the upstream credentials.
- A file the proxy has not cached yet is fetched as usual, and an unknown path is still negatively cached for `negative_cache_ttl_seconds`.
- A response without `Content-Length` and not chunked is refused with `502` and not cached, because a body cut off by a closed connection cannot be told from a complete one and would stay for good.

The setting acts on files already cached when you turn it on. Turning it off hands every file back to the normal TTL, serve-stale and eviction rules; nothing is deleted at that moment. Retained files take space until the repository is deleted or the setting is turned off, so size the storage for them. An administrator can still [remove single cached files](#removing-cached-files).

### Cache retention

Expiry only decides when a mutable file is fetched again; a cached release file otherwise stays for as long as the proxy exists. Two settings of a proxy, both off by default, delete it:

- `cache_max_age_days`: delete a file this many days after it was first cached. A file cached before that time was recorded counts from when its cache entry was created.
- `cache_max_idle_days`: delete a file that has not been downloaded for this many days. A file with no recorded download counts from when it was cached. Downloads are recorded at most once an hour, so a file in use is never deleted.

Either rule is enough to delete a file. The proxy cache worker applies them once an hour. A deleted file is fetched from the upstream again on the next request, so it is unavailable while the upstream is down or after the upstream has removed it. Set both with `POST` or `PATCH` (`null` switches one off), in the repository's settings (under retention), declaratively, or with `oa`:

```sh
oa repo update npm-proxy --cache-max-idle-days 90
oa repo cache preview npm-proxy --max-idle-days 90
```

The preview (`POST /api/v1/repositories/{name}/proxy-cache/retention/dry-run`) counts the files and bytes that would be deleted now and changes nothing. Without days in the request it uses the stored settings. Bytes are the sizes of the cache entries: a blob that something else references is kept, so the storage actually freed can be smaller.

As a starting point, not a measured value: 90 days idle for package proxies (npm, Maven, PyPI and the like), and a longer period or no retention for Docker images and large raw files, which are expensive to fetch again.

What retention does not delete:

- A file with a [quarantine](../security/scanning.md) recorded on the cache entry itself, because fetching it again would lift the quarantine. Where the cached bytes have to go (the upstream settings change, or the stored blob is lost), the entry stays and the file fetched again is still quarantined.
- The Nix sidecar records a proxy needs to verify an archive it fetches again.
- Cached indexes and metadata that are not stored as files of the repository. They can still list a removed version.

A raw proxy with [`retain_cached_files`](#retained-files) accepts neither setting.

### Removing cached files

An administrator of the repository can remove one cached file, or every cached file of one package version, on the package page of the web UI, with the API or with `oa`:

```sh
oa repo cache rm npm-proxy <file-id>
oa repo cache rm npm-proxy --package left-pad --version 1.3.0
```

The API calls are `DELETE /api/v1/repositories/{name}/proxy-cache/{id}` (`id` as in the package list) and `DELETE /api/v1/repositories/{name}/proxy-cache?package=<name>&version=<version>`. Both are written to the audit log. The next request fetches the file from the upstream again.

- A file quarantined on its cache entry answers `409`. Release the quarantine first.
- Removal by version works where the file path names the version. For Docker, Hugging Face, Nix and raw proxies remove single files.

### Several upstreams in one raw proxy

A raw proxy can stand in front of several servers. Give it `upstream_urls` instead of `upstream_url`; the first path segment of a request is then the host of the upstream:

```json
{
  "name": "sources",
  "format": "raw",
  "repo_type": "proxy",
  "retain_cached_files": true,
  "upstream_urls": ["https://nginx.org", "https://github.com"]
}
```

`https://nginx.org/download/nginx-1.28.0.tar.gz` is served at `/repos/raw/sources/nginx.org/download/nginx-1.28.0.tar.gz`.

- Each entry is a scheme and host, with a port if it is not the default one. A path, query or credentials is `400`, and so is the same host twice. Write a host name with non-ASCII letters in its `xn--` form. At most 256 entries.
- A host that is not in the list is `404`, and no request leaves the server. The exception is a file already kept by [`retain_cached_files`](#retained-files): it is still served.
- `upstream_username` and `upstream_password` cannot be set, because they would go to every upstream.
- Setting `upstream_urls` replaces `upstream_url`, and the other way round.
- The order of the list has no meaning; it is stored sorted. Changing the list, also to add a host, clears the cache like any [upstream change](#creating-repositories). Files kept by [`retain_cached_files`](#retained-files) stay, including those of a host you remove.

### Minimum age

`min_age_hours` hides versions the upstream published recently, so a freshly published (possibly malicious) release is not picked up straight away. A version the upstream published less than `min_age_hours` ago has both effects:

- it is dropped from the metadata the proxy renders, and "latest" style pointers move to the newest remaining version; a package whose versions are all too new behaves like a package with no versions;
- its files are refused on download with `403` and the reason in the body (see [blocked downloads](#blocked-downloads)).

A version whose publish time the upstream does not state is not hidden. Files already in the cache stay served. A version becomes visible by itself once it is old enough (rendered documents are revalidated at most every few minutes). Groups containing the proxy inherit the filter.

The gate applies to the formats whose upstream metadata dates each version: npm, pypi, composer, helm, nuget, rubygems, go, cargo, conda, ansible, pub, huggingface (by commit date; a branch or tag moves to the newest old-enough commit, see [Hugging Face](../formats/huggingface.md#minimum-age-and-curation)). A conda proxy rebuilds `repodata.json` and `.zst` when the gate is on (`.bz2` answers `404`). Other proxy formats (for example deb, rpm, apk, pacman, maven, docker, nix, terraform, raw, cocoapods) ignore the setting because their upstream metadata dates no version.

### Package curation

Package curation lets an administrator decide which upstream packages and versions a proxy may serve, instead of mirroring everything the upstream publishes. A proxy repository has a `curation_mode` and a list of rules:

| `curation_mode` | Effect |
|---|---|
| `off` (default) | The rules are kept but ignored; the proxy serves everything. |
| `denylist` | A version that matches a `block` rule is unavailable; everything else is served. `allow` rules only matter for the [minimum age](#minimum-age). |
| `allowlist` | Only a version that matches an `allow` rule is available. A package no rule allows is unavailable. |

A rule has an `action` (`block` or `allow`), a `package_pattern`, an optional `version_pattern` (empty matches every version) and an optional `reason` (at most 500 characters), which clients that are refused the version see. Patterns are globs over a name without spaces: `*` matches any run of characters (including none, `/` and `:`), `?` exactly one character, anything else itself; matching is case-sensitive and a hostile pattern cannot make it slow. A package pattern is at most 255 and a version pattern at most 128 characters; a repository holds at most 1000 rules.

Rules are matched against the package name in the form below and against the version exactly as the format shows it to clients:

| Format | Package name | Version |
|---|---|---|
| npm | lower case with its scope: `@scope/name` | as in the packument |
| pypi | PEP 503 normalized: lower case, runs of `-`, `_`, `.` as one `-` | any PEP 440 spelling of the release (see below) |
| composer | `vendor/name`, lower case | any spelling Composer reads as the version (see below) |
| helm | chart name (the key under `entries`) | as in the index |
| nuget | package id, lower case | normalized (`1.0` is `1.0.0`) |
| rubygems | gem name | without the platform |
| go | module path as `go.mod` shows it (decoded) | with its `v`: `v1.2.3` |
| cargo | lower case, `_` as `-` | as the index shows it |
| conda | `name` of the repodata entry, lower case | `version` of the entry |
| ansible | `namespace.name`, lower case | as Galaxy shows it |
| huggingface | repository id as on the Hub, lower case: `org/model`, `datasets/org/name`, `spaces/org/name` | the full commit hash |
| cocoapods | pod name as published, with its case: `Alamofire` | the pod version: `5.9.1` |
| maven, ivy, sbt | `group:artifact` | as the version directory shows it |
| docker | image name as written below the repository (`library/alpine`) | tag or digest as requested |
| conan | recipe name, lower case | as the reference shows it |
| cran | package name as written (`data.table`) | as the index shows it (`1.2-3`) |
| deb, rpm, apk, pacman | package name from the file name | `version` as the file name shows it (`<version>-<release>` for rpm, apk and pacman) |

PyPI versions have many spellings: pip reads `2.0`, `2.0.0`, `2.0.0.0`, `02.0.0` and `v2.0.0` as one version, a file name may use any of them, and `==2.0.0` also selects a local build such as `2.0.0+cpu`. A PyPI rule therefore matches a version in its PEP 440 canonical form as well as in its spelling, ignoring case:

- A plain version pattern (no `*` or `?`) matches every spelling of that release and its local builds: `2.0.0` holds `requests-2.0-py3-none-any.whl` and `requests-2.0.0+cpu-cp312-…whl` too. `2.0.0+cpu` holds that local build only. Write a rule for one release this way.
- A glob is matched against the version as spelled and against its canonical form, which drops trailing zeros (`2.0.0` is `2`). So `2.0.*` matches `2.0.0`, `2.0.5` and `2.0.0.post1`, but not a release whose files spell it `2.0` (canonical `2`): to cover the `2.0` release with a glob as well, add the plain rule `2.0`.

Composer versions have many spellings too: Composer reads `1.1.0`, `v1.1.0`, `V1.1.0`, `1.1`, `1.1.0.0` and `1.1.0+build1` as one version (normalized `1.1.0.0`), `1.1.0-rc1` as `1.1.0-RC1`, and `master` as `dev-master`. A Composer rule therefore matches a version in its normalized form as well as in its spelling, ignoring case:

- A plain version pattern (no `*` or `?`) matches every spelling of that version: `1.1.0` holds `v1.1.0`, `1.1` and `1.1.0+build1` too, and `v1.1` means the same rule. Write a rule for one version this way.
- A glob is matched against the version as spelled and against its normalized form, so `1.1.*` matches `1.1.0`, `v1.1.5` and `1.1` (normalized `1.1.0.0`), but not `1.10.0`.

How a rule is applied:

- A `block` rule beats an `allow` rule: a version matching both is unavailable.
- A matching `allow` rule (in `denylist` or `allowlist` mode) also exempts the version from the [minimum age](#minimum-age), so a version an administrator vetted is served at once.
- A terraform or nix proxy cannot enable curation: `curation_mode` other than `off` on such a repository is `400 validation_failed`, because nothing would enforce the rules.
- With `curation_mode` `off` no rule has any effect, so a rule list can be prepared and switched on later.
- A version that is unavailable is dropped from the metadata the proxy renders (the other versions stay, and "latest" style pointers move to the newest one left; a package left without versions behaves like one with no versions, `404`) and its files are refused with `403` and the reason in the body. The refusal also holds for files already in the cache, so a rule added after a file was cached applies at once. Rendered documents change their `ETag` when the mode or the rules change.
- An npm or Helm proxy also judges a cached file that the upstream no longer lists, by the release it was cached as. A file cached by a version of OpenArtifact that did not record the release is refused when a rule could hide any version of its package.
- Curation never needs publish dates: nothing is fetched from the upstream just to apply a rule.
- Groups containing the proxy inherit the rules through that member: a group serves what its proxy members serve.
- The rules of a repository are cached for `DB_AUTH_CACHE_TTL_MS` (default 2000 ms): a change made through the same server instance applies at once, one made through another replica within that time. If the rules cannot be read the request fails with `500`; it is never served ungated.
- The rules table is part of the [recovery journal](../operations/disaster-recovery.md), so a rebuilt instance does not serve again what had been blocked.

Coverage differs by format:

| Formats | Metadata | Download |
|---|---|---|
| npm, pypi, composer, helm, nuget, rubygems, go, cargo, conda, ansible, pub, maven | Blocked versions are left out of what the proxy renders | `403`, also for cached files |
| ivy, sbt, deb, rpm, apk, pacman, conan | Served as the upstream has them: a client may still list a blocked package | `403`, also for cached files |
| docker | Tag lists pass through | Manifests: `403 DENIED`; blobs addressed by digest are not gated |
| huggingface | A blocked revision answers `403` | `403` |
| cocoapods | Blocked versions are left out of the shards; the podspec answers `403` | `403`, also for cached files |
| terraform, raw, nix | Not covered: rules have no effect | Not covered |

Each format page says what is gated and how its names are spelled, for example [npm](../formats/npm.md#minimum-age-and-curation) and [PyPI](../formats/pypi.md#minimum-age-and-curation).

Manage curation with the REST API. Setting the mode needs the same rights as any repository update (`PATCH /api/v1/repository/{repo}` is admin only); the rule endpoints need global admin or the maintainer or owner role in the repository's project, and answer `400` for a repository that is not a proxy:

```sh
# mode: off, denylist or allowlist
curl -X PATCH HOST/api/v1/repository/npm-proxy -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"curation_mode":"denylist"}'

# add a rule; 201 with the rule, including its id
curl -X POST HOST/api/v1/repositories/npm-proxy/curation-rules -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"action":"block","package_pattern":"left-pad","version_pattern":"1.*","reason":"malware"}'

curl HOST/api/v1/repositories/npm-proxy/curation-rules -H "Authorization: Bearer <TOKEN>"
curl -X PATCH HOST/api/v1/repositories/npm-proxy/curation-rules/<ID> -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"reason":"confirmed malware"}'
curl -X DELETE HOST/api/v1/repositories/npm-proxy/curation-rules/<ID> -H "Authorization: Bearer <TOKEN>"
```

The list answers `{"rules":[...]}` in creation order; each rule has `id`, `action`, `package_pattern`, `version_pattern`, `reason`, `created_by` and `created_at`. `PATCH` changes any of `action`, `package_pattern`, `version_pattern` and `reason` and leaves absent fields as they were. A rule id that belongs to another repository, or is not a UUID, is `404`; an invalid action or pattern is `400 validation_failed`; the 1001st rule is `409 conflict`. Every change is written to the [audit log](../operations/monitoring.md#audit-log) as `curation.rule_created`, `curation.rule_updated` or `curation.rule_deleted` (a change of the mode is a `repository.updated` event naming the old and new mode). Both settings can also be kept in a [declarative](../integrations/declarative.md) `Repository` manifest as `curation_mode` and `curation_rules`.

To see why a version is or is not served, ask the repository:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/availability?package=left-pad&version=1.3.0' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "available": false,
  "reasons": [{"source": "curation", "detail": "blocked by repository curation: malware", "rule_id": "..."}],
  "min_age": "off"
}
```

It needs read access to the repository. Each reason has a `source` (`curation`, `min_age`, `quarantine`, `license_policy` or `repository_blocked`) and a `detail`; a `min_age` reason carries `until`, a `curation` reason the `rule_id` that blocks the version (none when an allowlist simply does not list it). For a proxy the answer covers the blocked flag, the rules and the minimum age. The publish time is read from the metadata already cached, never fetched, and reported as `published_at`; `min_age` is `off` (no minimum age), `checked` or `unknown` (the repository has a minimum age but the cached metadata does not date the version, so it could not be checked). For a hosted repository it covers the blocked flag and the quarantine and license-policy holds of the stored version, for the formats stored in the generic package tables (scan results are matched through the version's files). A group has no verdict of its own and answers `400`: ask one of its members, or use the batch form below.

### Check many versions at once

To check a whole lockfile, or the dependencies you are about to add, `POST` up to 1000 package versions. This also works on a group: point it at the URL your package manager uses.

```sh
curl -X POST HOST/api/v1/repositories/php/availability -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"packages":[{"package":"guzzlehttp/guzzle","version":"7.8.1"},{"package":"guzzlehttp/guzzle","version":"6.5.8"}]}'
```

```json
{
  "repository": "php",
  "results": [
    {"package": "guzzlehttp/guzzle", "version": "7.8.1", "status": "available", "repository": "php-proxy",
     "available": true, "reasons": [], "min_age": "off", "published_at": "2023-12-03T20:35:24Z"},
    {"package": "guzzlehttp/guzzle", "version": "6.5.8", "status": "held", "repository": "php-proxy",
     "available": false, "reasons": [{"source": "curation", "detail": "blocked by repository curation: EOL, use 7.x", "rule_id": "..."}],
     "min_age": "off", "published_at": "2022-06-20T22:16:07Z"}
  ]
}
```

There is one result per entry, in request order, with the fields of the single answer plus:

- `status`: `available`; `held` (see `reasons`); `not_found` (a hosted repository stores no such version, the cached metadata of a proxy does not list it, or the upstream of a proxy answered `404` or `410` for the package and the proxy still remembers that); or `unknown` (the proxy has not cached the package's metadata and holds no such answer, or its format lists no versions, so whether it has the version cannot be told; installing or fetching the package once fills the cache).
- `repository`: the repository that decided. For a group this is the member that decides, or the group itself when no member has the version.

A group is answered the way it serves:

1. A blocked group refuses everything.
2. Nested groups, members of another format, blocked members and members you cannot read are skipped. A blocked hosted member still keeps its names from the proxy members.
3. Unless `merge_proxy_versions` is set, a package that a remaining hosted member holds is decided by the hosted members only (see [group repositories](#group-repositories)).
4. Otherwise the first member in order that has the version decides, also when it holds the version back: that member's refusal reaches the client, and later members are not tried.
5. A proxy member whose upstream answered `404` or `410` for the package has none of its versions and is passed over.
6. Otherwise a proxy member that cannot tell makes the answer `unknown`.

The check never asks an upstream. A proxy knows that its upstream lacks a package only from the answer it got when a client, or `oa check --fetch`, requested the package's metadata through it: the proxy keeps a `404` or `410` for `negative_cache_ttl_seconds` (see [cache TTLs](#cache-ttls)), and for that time the package is `not_found`. After it, or for a format with no metadata of its own per package (Debian and the like), the package is `unknown` again. An upstream that cannot be reached is never remembered, so it never makes a package `not_found`.

For Maven, name the package `group:artifact`, for example `org.apache.commons:commons-lang3`. The proxy reads the versions from the cached `group/path/artifact/maven-metadata.xml`, so request that file through the repository first (`oa check` reads no Maven lockfile). A version whose `.pom` is cached counts as existing, even when that file does not list it, is not cached or was answered with `404`. The file has no publish times, so the minimum age does not apply to Maven.

#### Vulnerabilities

Add `"vulnerabilities": true` to the body to also match every package version against the server's [local OSV mirror](../security/osv-mirror.md). The server never asks api.osv.dev for this. Each result then lists the advisories that affect its version:

```json
{"package": "lodash", "version": "4.17.20", "status": "available", "repository": "npm-proxy", "...": "...",
 "vulnerabilities": [{"id": "GHSA-29mw-wpgm-hmr9", "aliases": ["CVE-2020-28500"], "severity": "MEDIUM",
                      "summary": "Regular Expression Denial of Service (ReDoS) in lodash", "fixed_in": "4.17.21"}]}
```

The answer's `vulnerabilities` says whether the match happened:

- `checked`: every version was matched. A result without `vulnerabilities` has no known advisory.
- `unavailable`: the mirror is off, has not finished its first import of the ecosystem, or does not cover the format. It covers cargo, Go, Maven, npm, NuGet, PyPI and RubyGems. The results say nothing about vulnerabilities: they were not checked.

A version is matched as you spell it, whatever member decides its availability. An advisory never changes `status`: a version is held for a vulnerability only when a scan quarantined it (`quarantine`). VEX decisions are not applied, because they are recorded on stored artifacts and most versions you check are not stored.

A curation rule can decide without the cache. A proxy of a format that refuses a curated version from the request path alone (apk, Composer, Conan, Debian, Ivy, Maven, pacman, PyPI, RPM, sbt) answers `403` whether or not its upstream has the version, so such a version is `held` at that proxy even when the package was never fetched, and in a group even when a later member has it. The other formats (npm, Helm and the rest) apply their rules once the version is found in the cached metadata; for a package they have not fetched the answer stays `unknown`.

A `version_pattern` is matched against the version as you send it, while these proxies match it against the version spelled in the file name. Send the version in that form when a rule has a version pattern: Debian and RPM file names leave out the epoch (`2.0-1`, not `1:2.0-1`), RPM and pacman versions include the release (`2.0-1`). PyPI and Composer are the exceptions: they match any spelling of the version (PEP 440 for PyPI, Composer's normalized form for Composer; see the curation rules above), and the single and batch checks judge the version as the cached project page or p2 document spells it.

Like the single check, it reads the cached metadata only and never asks the upstream. It needs read access to the repository. The body is at most 1 MiB (`413` above); more than 1000 entries or a missing `package` or `version` is `400 validation_failed`, and so is a docker repository, which the batch does not support. Coding agents can use the same check through the MCP tool `check_dependencies` ([MCP server](../integrations/mcp.md)).


To tell a version the repository holds back from one that does not exist, list the held-back versions of a package:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/held-back-versions?package=left-pad' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "supported": true,
  "versions": [
    {"version": "1.3.1", "published_at": "2026-10-31T08:00:00Z",
     "reasons": [{"source": "min_age", "detail": "version is younger than the repository's minimum age", "until": "2026-11-01T08:00:00Z"}]},
    {"version": "1.2.0",
     "reasons": [{"source": "curation", "detail": "blocked by repository curation: malware", "rule_id": "..."}]}
  ]
}
```

The list is newest first and is computed with the same gate as downloads, from the upstream metadata already cached (the upstream is never asked), so it is empty with `"supported": false` when nothing of the package is cached yet or the format cannot list versions. A Maven proxy lists them from the cached `maven-metadata.xml`, with no times, so only curation holds them back; a version known only from its cached `.pom` is not in the list. Every format the gate filters can list too: npm, cargo, composer, helm, rubygems, ansible and conda from their cached metadata; a PyPI proxy only when its cached project page is JSON (an HTML page states no upload times); a NuGet proxy for the pages inline in the cached registration index; a Go proxy from the cached `@v/list`, where a version whose `.info` was never fetched has no time (the minimum age cannot hold it back, curation still can); a conda version is dated by its earliest build. It needs read access to the repository; a repository that is not a proxy is `400`. The package page of the web UI shows these versions greyed out in the Versions tab, with "available in X" or the reason for the block.

To list every version of a package the repository knows of, not only the held ones, with which are already cached:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/proxy-versions?package=left-pad' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "supported": true,
  "cache_known": true,
  "versions": [
    {"version": "1.3.1", "status": "held", "published_at": "2026-10-31T08:00:00Z", "cached": false,
     "reasons": [{"source": "min_age", "detail": "version is younger than the repository's minimum age", "until": "2026-11-01T08:00:00Z"}]},
    {"version": "1.3.0", "status": "available", "published_at": "2026-09-02T10:00:00Z", "cached": true, "reasons": []},
    {"version": "1.2.0", "status": "available", "published_at": "2026-05-12T09:30:00Z", "cached": false, "reasons": []}
  ]
}
```

Like the held-back list it reads the cache only (the upstream is never asked), is newest first and has the same `supported` rule and format coverage. `status` is `available` (clients can install it) or `held` (the gate keeps it from them; `reasons` says why, empty for an available version). `cached` is `true` when a file of the version is already stored in the proxy cache (for Maven this can be the `.pom` alone, so installing it may still download the `.jar`); it is read from the cache keys, which name the version for npm, PyPI, cargo, Go, Helm, Maven, NuGet and RubyGems. For the other formats `cache_known` is `false` and `cached` is `false` for every version. The package page of a proxy shows this list with Available, Cached and Held badges and an install command for each version that can be installed.

### Packages in the cache

The **Packages** tab of a proxy repository lists the packages it has cached, next to **Cached items**, which lists the raw files. Each row is one version for one architecture and distribution, with its size, scan result, and when it was cached and last downloaded. You can search by name or version and filter by architecture, distribution and findings.

```sh
curl 'HOST/api/v1/repositories/debian/proxy-packages?q=curl&arch=amd64&distro=debian-12' \
  -H "Authorization: Bearer <TOKEN>"
```

It needs read access to the repository. Names and versions come from the paths of the cached files, so:

- Indexes, signatures and checksums are not listed.
- `docker`, `raw` and other formats whose paths name no package answer `"supported": false`. Use **Cached items** for them.
- **Clean** means a scan finished and found nothing. A package nobody scanned says **Not scanned**.
- The distribution of an `rpm` comes from its release tag (`.el9`, `.fc42`), and that of an `apk` from its branch (`v3.20`, `edge`). That of a `deb` comes from the first of these that names it: its version (`+deb12u5`), its path (`dists/bookworm/pool/…`, as in Docker's repository), or the upstream URL (`…/debian/12/prod`, `…/xUbuntu_24.04/`). The main Debian and Ubuntu archives keep the packages of all releases together, so most of their URLs name none: a package then gets the release whose index is cached, if the proxy has cached the indexes of one release only. Otherwise the distribution stays empty.
- At most 100,000 cached files are read. `truncated` is `true` when there are more.

### Blocked downloads

Every refusal of a proxy download by a repository policy has the same shape, whatever the format, so a build tool or CI task can tell "blocked on purpose" from a transport failure. The status is `403`, the `X-OA-Block-Reason` header names the policy, and the body is JSON:

```json
{
  "error": "version is younger than the repository's minimum age",
  "code": "BLOCKED_BY_POLICY",
  "policy": "min_age",
  "package": "lodash",
  "version": "4.17.22"
}
```

| `policy` | Refused by |
|---|---|
| `quarantine` | a [vulnerability or secret scan](../security/scanning.md#quarantine) that quarantined the artifact |
| `curation` | a [package curation](#package-curation) block rule, or an allowlist that does not list the version |
| `min_age` | the [minimum age](#minimum-age) |
| `license` | a license policy with the `block` action that holds the artifact |

- `package` and `version` are the coordinates the format uses (for docker the image and the tag or digest). They are empty strings when the refused file does not name them, for example some terraform files.
- The header is also set on `HEAD`, and a group passes the refusal of a member on unchanged: it does not try the next member.
- **Docker** keeps the registry error body, because docker clients only parse that: `{"errors":[{"code":"DENIED","message":"…","detail":{"code":"BLOCKED_BY_POLICY","policy":"curation","package":"library/alpine","version":"3.19"}}]}`, with the same `X-OA-Block-Reason` header.
- A version the gate hides from rendered metadata (npm packuments, PyPI pages, ...) is simply absent there; the refusal is what a client that still asks for its file gets. The availability endpoint of a proxy package explains each hold (see [package curation](#package-curation)).
- Hosted repositories keep `ARTIFACT_QUARANTINED` for quarantined artifacts.

### Behavior notes

- Concurrent requests for the same uncached path share one upstream fetch. Clients receive the first byte once the whole file is cached.
- Cache hits do not update `hit_count` or `last_hit_at`: that would add a database write to every download.
- Quarantined files answer `403` with the [block-reason contract](#blocked-downloads).

### Upstream URL and credentials

`upstream_url` is a plain `http(s)` base URL without credentials, query or fragment. Put credentials in `upstream_username` and `upstream_password`. A PyPI proxy's upstream is the simple index: `https://pypi.org` (a bare public-index origin) is stored as `https://pypi.org/simple`; any other URL is kept as given, so a private mirror must include its index path.

- OpenArtifact refuses upstreams on loopback, private, link-local and reserved addresses. This is checked when you save the repository and on every fetch and redirect.
- Set `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` only for upstreams on your internal network. The cloud metadata range (169.254.x) stays blocked.
- Credentials need an `https` upstream unless the upstream is a loopback address. Creating a proxy with `upstream_username` or `upstream_password` and a non-loopback `http://` `upstream_url` is refused with `400`.
- An update is refused only when it sends `upstream_url`, `upstream_username` or `upstream_password` and leaves that combination. Other edits of an existing proxy are accepted.
- A loopback upstream such as `http://127.0.0.1` or `http://localhost` may keep its credentials, because they never leave the machine. Like any loopback upstream, it needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`.
- A proxy that already has credentials and a non-loopback `http://` URL never sends them: a request that would carry them is refused, and the server log names the reason.
- Most formats send the credentials with every upstream request, so they fetch nothing. A docker proxy still pulls what the registry serves without a login.
- For a refused request the proxy serves a fresh cached file, an expired one only as described in [Upstream failures and serve-stale](#upstream-failures-and-serve-stale), and otherwise answers `502`.
- Switch the URL to `https` or remove the credentials; either change clears the cache like any [upstream change](#creating-repositories).
- A docker proxy has a further rule for registries that ask for a token: see [Upstream authentication](../formats/docker.md#upstream-authentication).
- The `Authorization` header is dropped on any redirect to another scheme, host or port, so credentials never follow a redirect. Credentials and tokens never go out over plain `http` to an address that is not loopback.
- Changing the scheme, host, port or `upstream_username` in a `PATCH` clears the stored `upstream_password`, unless the same request sends a new one. A maintainer therefore cannot send a stored credential to a host they control.
- The number of parallel upstream downloads is bounded: 32 files by default (`OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES`), of which one repository can use half. Metadata, such as package indexes and docker manifests, has as many slots of its own. Further requests wait for a free slot. A request whose expired copy may be [served stale](#upstream-failures-and-serve-stale) waits 2 seconds and then gets that copy.

See [`../../.env.example`](../../.env.example) for the settings.

### Upstreams behind a forward proxy

When the only way out of your network is an HTTP forward proxy, set `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true` (`workers.proxyUpstreamEnvProxy`) and give the server the usual proxy variables:

```sh
OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true
HTTPS_PROXY=http://proxy.corp.example:3128
HTTP_PROXY=http://proxy.corp.example:3128
NO_PROXY=localhost,.corp.example
```

Every upstream fetch of a proxy repository then uses `HTTP_PROXY` for `http` upstreams and `HTTPS_PROXY` for `https` ones, except for hosts that `NO_PROXY` lists, which are dialled directly. This includes registry token requests, redirects to a CDN and the Go checksum database relay. The variables are read once, at server start; restart the server after changing them. The setting is off by default, and nothing else that the server fetches (webhooks, SSO, federation, AI) changes.

- The proxy's own address is not checked against the private-address rules, since you chose it and it usually has a private address.
- An upstream URL or redirect that names a loopback, private or metadata IP address is refused before the proxy sees it, as without the setting. Unless `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS` is set, a host sent direct through `NO_PROXY` is checked when the connection is made.
- Saving a proxy repository no longer resolves the upstream host name, because this server may not be able to resolve public names.

Security note: a host name that goes through the proxy is resolved and connected to by the forward proxy, not by OpenArtifact. OpenArtifact cannot tell whether the name points at a private or metadata address, so with this setting on, **the forward proxy's egress policy is the SSRF boundary** for those upstreams. Project maintainers, not only operators, can set upstream URLs, so the proxy must itself refuse destinations that users of OpenArtifact must not reach (internal networks and cloud metadata). Leave the setting off if the proxy does not enforce such a policy and direct egress works.

#### Sending only some upstreams through the proxy

By default every upstream goes through the forward proxy. When the proxy should carry only some of them (typically an internal mirror that is reachable only through it) and the rest should be dialled directly, list the hosts that use the proxy in `OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS` (`workers.proxyUpstreamProxyHosts`, comma-separated):

```sh
OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true
OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS=repo.corp.example,*.pkgs.corp.example
HTTPS_PROXY=http://proxy.corp.example:3128
HTTP_PROXY=http://proxy.corp.example:3128
NO_PROXY=localhost
```

- An entry is a host name or IP literal (that host only), or `*.domain` or `.domain` (every subdomain of `domain` at any depth, but not `domain` itself; list it too to include it). Matching ignores case and the port, compares IP literals by address (`2001:4860:4860::8888` and `[2001:4860:4860:0:0:0:0:8888]` are the same entry) and internationalized host names by their ASCII (punycode) form. An entry with a scheme, path, port or any other wildcard is a configuration error.
- Only a listed host uses the proxy, and `NO_PROXY` still sends a listed host direct: the list chooses which hosts are *eligible* for the proxy, and `NO_PROXY` then applies to those as before. A listed host must therefore not also match `NO_PROXY`. With `NO_PROXY=localhost,.corp.example`, as in the example above, the listed `repo.corp.example` and `*.pkgs.corp.example` would be fetched directly, so the example keeps only `localhost`.
- Every other host is fetched directly, with the checks of a server without a proxy: its name is resolved here, saving the repository refuses an unresolvable or private one, and the address is checked again when the connection is made.
- The rule applies to each request by its own host, redirects included: a listed host that redirects to an unlisted one continues directly, and the reverse. This covers registry token requests and the Go checksum database relay too.
- The list needs `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true` and is ignored without it. Empty (the default) keeps the all-upstreams behavior. It is read when the server starts.
- The security note above applies to the listed hosts only: for them the proxy's egress policy is the SSRF boundary.

#### Choosing the forward proxy per repository

A global administrator can set the forward proxy of one proxy repository, instead of the server-wide setting, with `upstream_proxy_mode`:

```sh
curl -X PATCH -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"upstream_proxy_mode":"custom","upstream_proxy_url":"http://proxy.corp.example:3128"}' \
  https://artifacts.example.com/api/v1/repository/npm-proxy
```

| Mode | Meaning |
|---|---|
| `inherit` | The server-wide behavior above. The default for every repository. |
| `direct` | Never a forward proxy, whatever the server-wide setting. |
| `proxy` | `HTTP_PROXY` and `HTTPS_PROXY` for every host of this repository. Needs `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true`. |
| `custom` | The repository's own proxy, `upstream_proxy_url`, with optional `upstream_proxy_username` and `upstream_proxy_password`. |

- A `custom` proxy URL must be listed in `OPENARTIFACT_PROXY_UPSTREAM_CUSTOM_PROXIES` (`workers.proxyUpstreamCustomProxies`, comma-separated). An entry is `http://host[:port]` or `https://host[:port]`, without credentials, path, query or fragment. Scheme and host match ignoring case, and the port defaults to 80 or 443. Empty, the default, turns `custom` off. The list is read when the server starts and checked again at every request, not only when you save.
- Only global administrators can send these fields. A project maintainer gets `403 forbidden`, and sees the mode read-only in the web UI. They apply to proxy repositories only.
- The password is write-only. Changing the URL or username without sending the password removes the stored one. Any mode other than `custom` clears the URL, username and password.
- A username or password needs an `https` proxy URL, or a loopback one: the credentials go to the proxy before the TLS session with the upstream starts, so a plain `http` proxy would receive them in the clear. A plain `http` proxy without credentials is fine.
- The mode applies to every request for the repository: upstream fetches, each redirect hop, registry token requests and downloads from other hosts. In `proxy` mode, `NO_PROXY` still sends the hosts it lists direct, and those are checked like a direct fetch.
- There is no fallback. If a `proxy` repository is served while `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY` is off, or the URL of a `custom` repository is no longer in the list, or its password cannot be decrypted, the fetch is refused and the server never connects directly.
- As with the server-wide proxy, a `proxy` or `custom` proxy resolves the upstream host, so the proxy's egress policy is the SSRF boundary. An address literal that names a loopback, private or metadata address is still refused before the proxy is asked.
- The server's own Go checksum-database verifier is not tied to a repository and follows the server-wide setting. The checksum-database relay of a Go proxy repository follows that repository's mode.

## Group repositories

A group is an ordered list of hosted and proxy members of the same format. Groups cannot be nested, cannot contain themselves or duplicates, and hold at most 200 members; violations are `400 validation_failed`.

- The first member that has the requested file answers. A member answering 404 is passed over, as is one failing with 5xx; when no member has the file the group answers `404`, or `502` if a member failed (so a client does not cache "does not exist" for a file a broken member might have).
- Each member is authorized for the caller as if requested directly (action `read`). A member the caller cannot read behaves like one without the file, so a public group never exposes a private member's files.
- Deb, RPM and pacman groups generate their own, merged metadata (see [Deb, RPM and pacman groups](#deb-rpm-and-pacman-groups)), and Alpine groups a merged, re-signed `APKINDEX.tar.gz` per directory (see [Alpine groups](#alpine-apk-groups)); package files are served by the member the merged index lists them for.
- Every merged answer (cargo index files, Composer p2 documents, Conan revision lists and searches, go `@v/list`, Helm `index.yaml`, npm packuments, NuGet version lists and registrations, pypi pages, RubyGems info and versions files) that left out a failed member is incomplete: it is served with `Cache-Control: no-store` and without an `ETag`, so clients and caches do not keep it. A complete merge carries an `ETag` and revalidates.
### Hosted members win a package name

<a id="hosted-members-win-a-package-name"></a>

This setting (`merge_proxy_versions`, default `false`) protects against dependency confusion.

- If a readable hosted member holds a package name, a public package of the same name on a proxy member adds no versions, metadata entries or files under that name.
- Proxy members still serve names that no hosted member holds.
- The rule applies per package name, not per version. Once a hosted member holds any version of `acme-lib`, no proxy version of `acme-lib` is visible, even a higher one.
- A hosted member the caller cannot read counts as absent.
- A name stays with its hosted member while no version of it can be served: the member is blocked, or every version is quarantined or yanked. The group then refuses the request or answers `404`; it does not fall back to a proxy member.
- Set `merge_proxy_versions` to `true` to merge the versions of all members again. This brings back the dependency-confusion risk.

Each format page says what "package name" means for it. Formats whose group answers first-hit, such as raw, do not merge versions and ignore this setting.

### Login challenge

<a id="login-challenge"></a>

Turn on `login_challenge` when clients of a public group send credentials only after a `401`, or when a missing token should not look like a missing package:

```bash
curl -X PATCH HOST/api/v1/repository/maven-all -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"login_challenge":true}'
# oa repo update maven-all --login-challenge
```

The group then answers `401`, with the same login challenge as a private repository, instead of `404` when all of these are true:

- The request is anonymous. This includes a token that is wrong or expired.
- Anonymous clients cannot read all of at least one member.

The answer does not depend on the requested name, so it does not reveal which packages a private member holds. Signed-in users still get `404`, and files that a readable member has are served as before.

It is off by default because a `404` lets a client try its next repository, and a `401` can stop it: Maven fails the build, and the Go command does not move on to the next `GOPROXY` entry. Turn it on only for groups whose anonymous users have nowhere else to go.

### Group URLs

A group uses the same client URL as a hosted repository of its format. Replace the repository name with the group name; see the [format matrix](../formats/README.md#format-matrix).

### Publishing through a group (deploy target)

<a id="publishing-through-a-group-deploy-target"></a>

A group can name one of its hosted members as its `deploy_target`. Clients then publish to the group's URL, the same one they install from, and the upload is stored in that member. Without a target a group is read-only: writes answer `405`, as before.

```bash
curl -X PATCH HOST/api/v1/repository/maven-all -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"deploy_target":"releases"}'
# oa repo update maven-all --deploy-target releases     (--deploy-target= clears it)
```

- **Formats.** ansible, cargo, composer, conan, conda, go, helm, ivy, maven, nix, npm, nuget, pypi, raw, rubygems, sbt and terraform. Docker/OCI, deb, rpm, apk and pacman groups, presigned uploads and writes to proxies are not covered: they answer `405` as before. Setting a target on a group of another format is `400 validation_failed`.
- **Authorization is the target's.** A write through the group is allowed exactly when the caller may `write` the target at that path, evaluated like a direct upload (permission targets, project roles of the target's project). A permission on the group neither grants nor is needed. A caller without write on the target gets `403`.
- **The target does the work.** Quota, curation and license policies, scanning, immutable releases, federation, webhooks and metadata regeneration are the target's, because the target's own handler serves the request. The answer is the one the target's handler gives, so it names the target. The `artifact.uploaded` webhook names the target, and its audit entry is recorded against the target with `via_group` set to the group's name.
- **Reads.** The group serves the new version like any member's content, through its usual merge and metadata regeneration.
- **Deletes stay refused.** `DELETE`, `npm unpublish` and Cargo `yank`/Conan removals through a group answer `405`; delete in the target.
- **Changes.** Removing the target from the group's members, deleting it, or moving it to the trash leaves the group without a target. A new target is chosen by setting `deploy_target` again. [Rebuild from storage](../operations/rebuild-from-storage.md) does not restore it; backups do.
- **Web UI.** The group's create and settings forms have a *Publish through the group to* select that lists its hosted members.

### Alpine (apk) groups

An apk group publishes an `APKINDEX.tar.gz` per `<branch>/<repo>/<arch>` directory, merged from its members and signed with the group's own key (`HOST/repos/GROUP/public.key`, to be installed into `/etc/apk/keys`). A hosted member's packages win a name over a proxy member's unless `merge_proxy_versions` is `true`; downloads come from the member whose entry the index lists. The rules, the regeneration and what is not served: [Alpine group repositories](../formats/apk.md#group).

### Deb, RPM and pacman groups

Debian, RPM and pacman clients read an index, so a group cannot forward the request to one member: it publishes an index of its own, generated from the members and stored like any other generated metadata.

- **Merging.** The group's `Release`/`InRelease`/`Release.gpg` and `Packages.gz` (Debian), or `repomd.xml`/`repomd.xml.asc` with `primary`, `filelists`, `other` and `modules` (RPM), list every package of every member. Hosted members contribute what is in their database, proxy members what their upstream publishes (read through the proxy cache). Member order decides: a package version (Debian: name, version and architecture; RPM: name, epoch, version, release and architecture) offered by several members is listed once, from the earliest member. The same hosted-wins rule as the other formats applies unless `merge_proxy_versions` is `true`: a package name held by a hosted member is not offered from proxy members.
- **Downloads** come from the member the index lists the file for, so the file a client downloads is always the one whose checksum the index carries. A request for a file the index does not list is `404`, even if some member has it.
- **Proxies over a tree of repositories (RPM).** An RPM proxy may mirror a directory that holds several repositories, each in a sub-directory with its own `repodata/` (`9/BaseOS/x86_64/os/`, `9/AppStream/x86_64/os/`, …) and none at the top. Such a proxy has nothing at its root for the group to merge, so the group serves every path the merged index does not list from the first readable proxy member of that kind that has it, as the proxy itself would: `baseurl=HOST/repos/GROUP/9/BaseOS/x86_64/os/` works, and the `repodata/` and packages under it are the proxy's, unmerged and unsigned by the group (upstream signatures pass through). Proxies that do have a root `repodata/repomd.xml` are covered by the merged index, so their unlisted files stay `404`. A group whose proxy members all lack a root `repodata/repomd.xml` and that has no other package to list has no merged index: `GET /repos/GROUP/repodata/repomd.xml` answers `404` with a body naming the members and pointing at the sub-path form, instead of publishing an empty index. It is generated as soon as a hosted member has a package. Access control is unchanged: sub-paths are only served from members the caller can read.
- **Signing.** The group's metadata is signed with the same server-wide key as hosted repositories ([signing](../security/signing.md)); `HOST/repos/GROUP/public.key` serves its public key. Upstream signatures are not passed through, because the merged index is a new document. Without a key the group is unsigned, exactly like a hosted repository.
- **Access control.** A caller is served an index that lists only the members they can read, and downloads are authorized against the owning member. Callers who can read every member share one index, generated in the background as above. A caller who can read only some members gets an index (with its own signature) generated for exactly that set of members on their first request, which waits for the generation like the first request of a group does; these per-set indexes are kept until the group is regenerated, which drops them, so the next such request generates it again. A member the caller cannot read behaves as if it were not in the group, including for the hosted-wins rule. A caller who can read no member gets `404`. The signing key and `public.key` are the same for all callers.
- **Regeneration.** The index is regenerated in the background when a hosted member changes (upload, delete, trash, restore, cleanup), when the group's members or settings change, when a member is deleted or blocked, and at startup for groups that have no index yet. Proxy members have no change signal, so a request that finds the index older than the shortest `cache_ttl_seconds` among them (at least one minute) serves it and refreshes it in the background. A proxy member that cannot be reached is left out of that run, the run is marked partial and retried after a minute; an upstream that simply does not have a distribution is a complete answer. The first request for a group that has no index yet waits for the generation (at most `workers.groupMetadataWaitTimeout`, two minutes by default, then `503` with `Retry-After`; the generation keeps running in the background, shared by every request that needs it, for at most `workers.groupMetadataGenerationTimeout`, 15 minutes by default, and the next request is served from its result without waiting), which for a group of wide upstreams (a full distribution mirror) downloads their indexes once; later runs reuse the proxy cache. A regeneration does only the work the change needs: the owner table (which member serves which file) is updated row by row, a Debian group reuses the rendered entries of the hosted members' unchanged files and keeps the stored compressed form of an index whose content did not change, so one upload to a large member no longer rewrites everything. While it runs, clients keep getting the previous index and `Release`, which stay consistent with each other.
- **Debian distributions.** A group publishes the distributions that were requested and exist in at least one member (the hosted members' distributions and the proxies' upstream releases); asking for one that no member has is `404`. The component/architecture indexes follow the union of what the members declare. A distribution requested for the first time is added on its own: the request waits only for that distribution's indexes, and the distributions already published keep their files until the next background regeneration (so `apt update` over `jammy`, `jammy-updates` and `jammy-backports` no longer regenerates `jammy` to add `jammy-updates`). Each regeneration takes the group's lock, so a request for a new distribution that arrives while a background regeneration of the whole group runs still waits for that run first.
- **pacman groups** have the layout of a hosted repository: `Server = HOST/repos/GROUP/os/$arch`, with the group's name as the database name (`GROUP.db`, `GROUP.files`), and `HOST/repos/GROUP/public.key` for the key. For every architecture directory the group serves, it publishes the `.db` and `.files` databases (and their `.sig`) merged from its members' databases for that architecture. Hosted members contribute their packages (an `any` package is listed in every architecture); a proxy member's upstream must be a **section** URL such as `https://geo.mirror.pkgbuild.com/extra`, whose `os/<arch>/extra.db` is read through the proxy cache (a proxy whose URL has no path cannot supply a database and is skipped, with a log line; a proxy of a whole mirror root still works as a standalone proxy). A pacman database lists one version of a package name, so the group lists each name once: the first member in order that has it, except that a name held by a hosted member is never taken from a proxy member, whatever their order, unless `merge_proxy_versions` is `true`, in which case the newest version (by pacman's version comparison; a tie goes to the earlier member) wins. Package files and their `.sig` come from the member that owns the listed file name, like deb and RPM downloads. Architectures are generated on the first request for them (`os/<arch>/GROUP.db`) when some member has packages for them (`404` otherwise) and then kept up to date with the group. The `.files` database lists files for hosted members; for proxy members it is read best-effort from the upstream's `<section>.files` (capped in size) and packages without a list are listed without files. Package signatures are not re-made: each database entry carries its package's own signature (the server's for a hosted member, the upstream's for a proxy member), so with `SigLevel = Required` the client must trust the key of every member it takes packages from: hosted repositories sign with the server-wide key unless they have their own, which is also the group's key by default; upstream-signed packages additionally need the upstream's keyring (`archlinux-keyring` for Arch mirrors). See [pacman](../formats/pacman.md#group).
- **Not merged or served by a group:** Debian `by-hash` (the plain `Packages` file is served too, decompressed from the stored `Packages.gz`, because `Release` lists it as apt requires), `Contents`, `Sources` and translations; RPM `comps.xml`, `updateinfo` and the sqlite databases, and `xml:base` redirects of upstream packages (dropped, so clients cannot be sent to another host). Modules of RPM members are merged (the first member wins a module/stream/version/context, and so do module defaults per module).

## Public repositories and RBAC

`public: true` grants anonymous `read` (never write) on that repository, independent of the global `allowAnonymousRead` setting. Everything else is decided by RBAC: `/repos/{repo}/...` maps to read/write by HTTP method and `/api/v1/*` to `manage`, against the caller's permission targets. Group members are checked individually, as above. Details: [RBAC](../security/rbac.md). Package clients authenticate with an API token (Bearer, or Basic with the token as password); account passwords only work for the web UI login.
