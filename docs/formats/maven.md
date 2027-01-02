<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Maven

Use a Maven 2 layout repository to deploy and resolve artifacts with `mvn` and other Maven-protocol clients. It can be hosted, a proxy of an upstream repository, or a group of both. The server generates `maven-metadata.xml` and all checksums.

| Item | Value |
|---|---|
| Repo URL | `HOST/repos/maven/REPO` |
| Format id | `maven` |
| Repository types | hosted, proxy, group |
| Default upstream (proxy) | none: `upstream_url` is required |

## Client setup

The web UI connect panel shows the same commands with your own URL. Use a token as the password:

```xml
<!-- ~/.m2/settings.xml -->
<settings>
  <servers>
    <server>
      <id>REPO</id>
      <username><USERNAME></username>
      <password><TOKEN></password>
    </server>
  </servers>
</settings>
```

Deploy:

```sh
mvn deploy -DaltDeploymentRepository=REPO::default::HOST/repos/maven/REPO
```

To resolve dependencies, add the repository to `pom.xml`. The `id` must match the `<server>` id when credentials are needed:

```xml
<repositories>
  <repository>
    <id>REPO</id>
    <url>HOST/repos/maven/REPO</url>
  </repository>
</repositories>
```

## Publish

Publishing is the plain Maven wire protocol: one request per file. There is no separate REST upload endpoint.

```text
PUT /repos/maven/REPO/<group/path>/<artifactId>/<version>/<file>
```

| Request | Behaviour |
|---|---|
| `PUT <path>` | stores the file; `201` when new, `200` when replaced or identical |
| `PUT <file>.md5`, `.sha1`, `.sha256`, `.sha512` | answered `200` and discarded; the server computes the SHA-256 and SHA-1 while it receives the file and serves `.md5` and `.sha512` by hashing the stored file when they are requested |
| `PUT .../maven-metadata.xml` | answered `200` and discarded; metadata is always generated |
| `DELETE <path>` | removes one file, `204`; a path ending in `/` is `405` |
| `MKCOL` | answered `200` for WebDAV clients |

The response header `X-Oa-Artifact-Id` carries the package id used by the [properties API](../repositories/properties.md).

Rules checked on `PUT`:

- The path must parse as `group/artifactId/version/filename`, otherwise `400 invalid maven repository path`.
- The file name starts with `<artifactId>-<version>`, then an optional `-<classifier>` and the extension. Otherwise `400`.
- Timestamped snapshots use `<artifactId>-<base>-<yyyyMMdd.HHmmss>-<build>`.
- Extensions may contain dots (`tar.gz`, `jar.asc`). Signatures such as `.asc` are stored as ordinary files.
- `-SNAPSHOT` versions can be overwritten.
- Re-publishing identical release content is `200`.
- Overwriting a release with different content is `409` on every repository: `{"error": "release artifact already exists with different content"}`.

Limits:

| Limit | Value |
|---|---|
| File body | 1 GiB (`413` above it) |
| `.pom` file | 4 MiB (`413` above it) |
| Quota | enforced, see [quotas](../repositories/cleanup-and-quotas.md) |

Proxy and group repositories answer `PUT` and `DELETE` with `405` (`Allow: GET, HEAD`).

## Install and consume

Clients read files by path. `HEAD` answers like `GET` (same status, `ETag`, quarantine rules and real `Content-Length`) without a body.

- Hosted artifact files are sent with `Content-Length`, so a transfer that breaks off is an error on the client and never a shorter file. `Range` is answered `206`, and `If-Range` falls back to the whole file when it changed: a resumed download continues instead of starting over.
- Checksum requests (`<file>.md5`, `.sha1`, `.sha256`, `.sha512`) return `<hash>  <filename>` from values stored at upload.
- A request for `<artifact>-<version>-SNAPSHOT[-<classifier>].<ext>` (or its checksum) resolves to the newest timestamped build of that classifier and extension. An unknown classifier is `404`.

`maven-metadata.xml` is generated at two levels:

| Path | Content |
|---|---|
| `group/path/artifactId/maven-metadata.xml` | `versions` in Maven version order, `latest`, `release` (newest non-snapshot), `lastUpdated` |
| `group/path/artifactId/<version>-SNAPSHOT/maven-metadata.xml` | current `timestamp` and `buildNumber`, plus the newest `snapshotVersion` per extension and classifier |

A background worker regenerates metadata about 500 ms after each upload or delete, so it can lag a just-finished deploy by a moment. A `maven-metadata.xml` sent by a client is never stored.

## Proxy

Create a proxy with `repo_type: "proxy"` and the upstream repository as `upstream_url`:

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-central","format":"maven","repo_type":"proxy","upstream_url":"https://repo.maven.apache.org/maven2"}'
```

Requests are mirrored by path from `upstream_url`, cached and recorded under the repository.

- Released artifacts are immutable once cached. This covers their `.md5`, `.sha1`, `.sha256`, `.sha512` and `.asc` files.
- `maven-metadata.xml`, `archetype-catalog.xml` and `-SNAPSHOT` files (with their checksums) are refetched after `cache_ttl_seconds`.
- An HTML answer for a `.jar`, `.pom` or `.zip` path (a captive portal page) is refused with `502` and not cached.
- The [availability check](../repositories/hosted-proxy-group.md#check-many-versions-at-once) knows a package's versions once its `maven-metadata.xml` is cached.

Negative caching, stale serving and upstream credentials are described in [hosted, proxy, group](../repositories/hosted-proxy-group.md).

### Minimum age and curation

Minimum age has no effect on Maven proxies: the upstream metadata dates no version. `min_age_hours` is accepted but ignored. See [minimum age](../repositories/hosted-proxy-group.md#minimum-age).

[Package curation](../repositories/hosted-proxy-group.md#package-curation) works with these differences:

- Rules name the artifact as `group:artifact` and the version as the version directory shows it.
- The files of a blocked version answer `403` with the reason, even when cached. This covers every file in the version directory, whatever its name: `.jar`, `.pom`, `.module`, classifier files and archives.
- The `maven-metadata.xml` of an artifact leaves the blocked versions out, so version ranges, Gradle dynamic versions and update tools choose an allowed one. `latest` and `release` stay when they name an allowed version. Otherwise `latest` moves to the newest version left and `release` to the newest one that is not a snapshot. The `.md5`, `.sha1`, `.sha256` and `.sha512` files match the served document. When no version is left, the answer is `404`.
- The `maven-metadata.xml` of a `-SNAPSHOT` version is served as the upstream has it.
- Checksum and signature files of artifacts are not gated.

## Group

A group is an ordered list of hosted and proxy Maven members. The first member holding a file answers. Each member is authorized for the caller as if requested directly.

- `maven-metadata.xml` and its checksums are merged across readable members. Versions are united and ordered, and `latest`, `release` and `lastUpdated` are recomputed. A top-level `<version>` on old artifact-level metadata does not change that: the versions are still united. Only the metadata of a `-SNAPSHOT` version is taken whole from the member with the newest `lastUpdated`. A single contributing member's document is served unchanged. An erroring member is ignored while another contributes.
- Hosted members win a package name first: if a hosted member holds a `group/artifact` path, its metadata is built from hosted members only and its files come only from hosted members. See [hosted members win a package name](../repositories/hosted-proxy-group.md#hosted-members-win-a-package-name).

Clients use `HOST/repos/maven/GROUP` as the repository URL. Group repositories are read-only.

## Dependents

The artifact page of a Maven package has a **Dependents** tab: the packages whose poms declare a dependency on it, in every hosted and proxy Maven repository you can read. Above the list, the chains from your hosted packages are shown, for example `app@1.0 → bar@2.0 → commons-collections`, where `bar` can be a library a proxy repository cached. The finding drawer of the security inbox shows the same for the package version of a finding.

**This is what the poms declare, not the dependency tree a build resolves.** Maven's version mediation, `exclusions` and version ranges are not applied, and profiles are not read. A listed package is a place to look, not proof that the version ends up in its build; a build can also pull a version in that no chain shows.

- A pom is read when it is uploaded to a hosted repository or when a proxy repository caches it. Poms stored or cached before an upgrade are read again by a background worker in batches, so they show up some time after the upgrade.
- Versions are resolved from the poms stored in OpenArtifact only: properties, parent poms, `dependencyManagement` and imported BOMs. Nothing is fetched from upstream for this. A dependency whose version cannot be resolved that way (the parent or BOM is not stored, or the version is a range) is listed and marked **unresolved**. A parent or BOM that arrives later is picked up by the worker, and one that is deleted is taken out within about an hour.
- Each row carries the Maven scope (`compile`, `runtime`, `test`, `provided`, ...) and whether the dependency is optional. A chain follows only `compile` and `runtime` dependencies that are not optional; `test`, `provided` and `optional` count only as the declaration of the hosted package at the start of a chain.
- Chains are at most 10 packages long, at most 100 are returned (one per hosted package version) and very large graphs are cut; the answer then says so (`paths_truncated`).
- The filter next to the list ("Declaring" followed by the open version) keeps the dependents that declare that version, and those whose version is unresolved.
- A repository you cannot read never appears: not by name, not as a step of a chain and not in a count. A role limited to some paths of a repository counts as no access here.
- A pom that is malformed or too large to read completely is counted in `incomplete_sources`, and the tab says so instead of presenting the list as complete. Poms the worker has not read yet are not counted.
- Gradle, sbt and Ivy projects publish poms too, and those are read the same way; `ivy.xml` descriptors are not.
- Other formats record no dependency graph. Their pages have no Dependents tab and the API answers `400`.

The API serves the same list as `GET /api/v1/repositories/{name}/packages/{id}/dependents`, or by name as `GET /api/v1/repositories/{name}/packages/dependents?package=group:artifact&version=1.0`; add `paths=true` for the chains. See the [API reference](../reference/api/packages.md). The [findings list](../security/findings.md#dependencies-of-hosted-packages) can be filtered by what your hosted packages pull in.

## Limits and behaviour

- Files are served with `ETag: "<sha256>"`.
- `Cache-Control` is `public, max-age=300` for anonymous reads of a public repository and `private, no-cache` otherwise.
- Deleting a file moves it to the [trash](../operations/trash.md) by default.
- With `immutable_releases` on the repository, deleting a release file is `409` unless an admin passes `?force=true`. See [immutable releases](../operations/trash.md#immutable-releases).
- When the last file of an artifact is deleted, its generated `maven-metadata.xml` is removed too, after the short regeneration delay.
- Maven repositories have no repository-level signature and no `public.key`. GPG keys configured for the server sign only Debian and RPM metadata ([signing](../security/signing.md)).

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `400 invalid maven repository path` | the path is not `group/artifactId/version/filename` | fix the deploy URL or the coordinates |
| `400` on a file name | the name does not start with `<artifactId>-<version>` | check that the file name matches the path |
| `409 release artifact already exists with different content` | a release file with the same path exists with other bytes | publish a new version |
| `409` on delete | `immutable_releases` is on | ask an admin to delete with `?force=true` |
| `413` on a `.pom` | the file is larger than 4 MiB | shrink the POM |
| `405` on deploy | the repository is a proxy or a group | deploy to a hosted repository |
| `maven-metadata.xml` misses a version just deployed | metadata is regenerated shortly after the upload | wait a moment and retry |
| `502` for a `.jar` through a proxy | the upstream answered an HTML page | check `upstream_url` and the upstream's network access |
| `403` on a file of a blocked version | a curation rule blocks it | change the rule, see [package curation](../repositories/hosted-proxy-group.md#package-curation) |
