<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Dependency-Track

Use this page to send your artifacts' SBOMs and VEX decisions to [OWASP Dependency-Track](https://dependencytrack.org) (DT) automatically. The integration is off until you configure it, and only admins can manage it. It is tested against DT 4.14 (`dependencytrack/bundled`).

How it works:

1. OpenArtifact pushes the artifact's CycloneDX **BOM** when the artifact is uploaded and again after each vulnerability scan.
2. DT analyses it with its own analyzers (internal, NVD, GitHub advisories, OSV, ...).
3. When DT is done, OpenArtifact pushes the **VEX decisions** an admin recorded ([VEX](sbom.md#vex)). DT applies them to its findings (`NOT_AFFECTED`, `RESOLVED`, ...).

To set it up, go to [Configuration](#configuration).

## The flow

For one artifact (`name@version`), a push does, in order:

1. Builds the CycloneDX 1.5 SBOM exactly like [`format=cyclonedx`](sbom.md#sbom) but **without the `vulnerabilities` section**: DT does not import it, and its own analysis is what the VEX is matched against.
2. `POST /api/v1/bom` with `autoCreate=true`, the project name and version (below), and waits for DT to finish the returned *processing token* (`GET /api/v1/event/token/{token}`, polled until `processing` is `false`, at most five minutes). The processing chain includes DT's vulnerability analysis.
3. Looks up the project (`/api/v1/project/lookup`) and reads its findings.
4. Builds a CycloneDX VEX of the **admin-recorded decisions only** (statuses OpenArtifact derives from a scan, such as `fixed_in`, are not sent: DT decides those itself) for the vulnerabilities DT found, and uploads it with `POST /api/v1/vex`. It waits for that token too.
5. Reads the findings again and counts how many carry an analysis: that is the `vex_applied` figure shown in the UI and the API.

Pushes are queued in the background, de-duplicated per artifact (several uploads or scans in a row collapse into one push; a request that arrives while a push runs triggers one more afterwards) and never delay an upload. The outcome of the last push of every artifact (`queued`, `running`, `done`, `skipped`, `failed`, with a sanitized reason, the DT project and the counts) is kept and shown in the Dependency-Track settings and by `GET /api/v1/repositories/{name}/dependency-track/pushes` or `oa dtrack pushes REPO`.

### Container images

A docker image is pushed with the packages of its own SBOM, the one [ingested](sbom.md#container-image-sboms) for its manifest digest (SPDX or CycloneDX). Without one, the packages come from the image's `dependencies` property, if it is set.

- **One project per tag.** An SBOM and a scan belong to a manifest digest, so they push every tag that points to it. A digest without a tag gets a project of its own, unless a [filter](#choose-what-is-pushed) is set.
- **No packages, no project.** Without an SBOM and without a `dependencies` property, the push is `skipped` with the reason `the image has no SBOM`. When the SBOM arrives later, the image is pushed again. A project that already exists is left as it is.
- **Not pushed on upload**: cosign tags (`sha256-<hex>.sig`, `.att`, `.sbom`) and manifests uploaded by digest, such as attestations and the platforms of a multi-platform image.

For a multi-platform image, attach the SBOM to the index the tag points at. An SBOM attached to one platform is pushed to the project of that platform's digest.

### How the VEX is matched

DT applies a VEX statement only when the statement's vulnerability source and id match its own record. A CVE can be known to DT as `NVD`, `GITHUB` (a `GHSA-...` id with the CVE as alias) or `INTERNAL`.

So OpenArtifact does not send the id it has:

- It looks the decided id up among the ids and aliases of DT's findings.
- It sends DT's own id and source for it.
- Decisions for vulnerabilities DT did not report on the project are left out. The push detail then reads *no VEX decision matches a vulnerability Dependency-Track reports*.
- Each statement affects the project's own component, and DT applies it to every vulnerable component of the project that matches.

The API key and the documents go only to the configured URL. A redirect to another origin (host, port or scheme) is refused and the push fails.

If DT's analyzers find something later, the next push applies the decisions to it. The next push is the next scan, or `POST …/push`.

## Configuration

Admin UI: **Settings > Dependency-Track** (`/settings/dependency-track`). The same through the API:

```sh
curl -sS -X PUT HOST/api/v1/admin/dependency-track -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{
    "enabled": true,
    "base_url": "https://dtrack.example.com",
    "api_key": "odt_xxxxxxxx",
    "project_name": "{repo}/{name}",
    "project_version": "{version}",
    "auto_push": true,
    "push_vex": true
  }'
curl -sS -X POST HOST/api/v1/admin/dependency-track/test -H 'Authorization: Bearer <TOKEN>'
```

| Field | |
|---|---|
| `enabled` | master switch; needs `base_url` and `api_key` |
| `base_url` | DT's base URL (the API is `…/api/v1`, so the API server, not the frontend). A DT on a private or loopback address needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`. Cloud-metadata addresses are always refused |
| `api_key` | a DT team API key. **Write-only**: stored encrypted (`OPENARTIFACT_SECRET_KEY`, see [configuration](../getting-started/configuration.md)), never returned (`api_key_set` tells whether one exists); omit it on update to keep it, send `""` to remove it |
| `project_name`, `project_version` | templates, below |
| `auto_push` | push on upload and after each scan; off still allows manual pushes |
| `push_vex` | also push the VEX decisions after the BOM |
| `releases_only`, `name_pattern`, `version_pattern` | limit automatic pushes, see [Choose what is pushed](#choose-what-is-pushed) |

**Test connection** calls `/api/version` and `/api/v1/team/self` and lists the key's permissions and the ones missing for the enabled features. The key's team needs:

| Permission | For |
|---|---|
| `BOM_UPLOAD`, `PROJECT_CREATION_UPLOAD`, `VIEW_PORTFOLIO` | pushing BOMs and creating projects |
| `VIEW_VULNERABILITY`, `VULNERABILITY_ANALYSIS` | `push_vex`: reading findings and applying the VEX |

`PORTFOLIO_MANAGEMENT` covers all of them.

### Choose what is pushed

By default `auto_push` sends every artifact. Three filters narrow that down. An artifact must pass all that are set.

| Field | Pushes only |
|---|---|
| `releases_only` | releases, by the same rule per format as [immutable releases](../operations/trash.md#immutable-releases): for example no Maven `-SNAPSHOT` and no npm or Helm pre-release |
| `name_pattern` | artifacts whose name matches. Empty matches all |
| `version_pattern` | artifacts whose version matches. Empty matches all |

- Patterns work as in [curation rules](../repositories/hosted-proxy-group.md#package-curation): `*` is any text, `?` is one character, and the whole value must match. Names are compared the way curation compares them (for example npm ignores case). Versions are case-sensitive.
- The name is the artifact's name: `group:artifact` for Maven, `@scope/name` for npm, the image (without the repository) for docker. The default image of a docker repository has an empty name, which only `*` matches.
- **Docker: every tag counts as a release**, so `releases_only` keeps `1.1-rc1` too. Use `version_pattern` in docker repositories.
- Docker scans and SBOMs belong to a digest. The filters are applied to each tag of that digest. With any filter set, a digest without a tag is not pushed; it is pushed once it gets a tag that passes.
- A manual push ignores the filters.
- Filtering does not remove projects that already exist in Dependency-Track.

```sh
curl -sS -X PUT HOST/api/v1/repositories/REPO/dependency-track -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{"enabled": true, "releases_only": true, "version_pattern": "2.*"}'
```

### Project naming

The DT project is `project_name` + `project_version`, rendered per artifact from the placeholders `{repo}` (repository name), `{name}` and `{version}` (the artifact id is split at its last `@`), `{artifact_id}` and `{format}`. A scan started in the web UI names the package file by an internal id; the push uses the `name@version` of that package instead, here and for the filters. Defaults: `{repo}/{name}` and `{version}`, so `libs/left-pad` `1.3.0`. Unknown placeholders are rejected when saving; a version of `unknown` renders as an empty version; a name that renders empty skips the push. The same name and version always address the same DT project, so a repeated push updates it.

### Per repository

A repository can override any of it (UI: *Per-repository override* in the Dependency-Track settings; API: `PUT /api/v1/repositories/{name}/dependency-track`; `DELETE` removes the override): its own URL and key (a repository can feed another DT), name and version templates, name and version patterns, and `auto_push` / `push_vex` / `releases_only` as *inherit*, on or off. An empty pattern inherits the global one; use `*` to match everything in one repository. An override applies explicitly, and its `enabled` flag wins, so a repository can opt in when the global integration is off, or opt out when it is on. Empty strings and unset booleans inherit the global value. `GET` returns the override and the **effective** configuration (never a key).

`POST /api/v1/repositories/{name}/dependency-track/push` with `{"artifact_id":"my-lib@1.2.3"}` (`oa dtrack push REPO --artifact-id my-lib@1.2.3`) pushes one artifact now.

## Release bundles

A [release bundle](../repositories/release-bundles.md) can be pushed as **one** project: its name is the bundle's name and its version the bundle's version. This is separate from the push of artifacts, so it works with `auto_push` off and uses the global configuration only (per-repository overrides do not apply). All settings are off by default:

| Field | |
|---|---|
| `bundle_push` | push a bundle when it is sealed. Without it, `POST …/dependency-track/push` still works |
| `bundle_latest` | mark the project of the most recently **sealed** version of a bundle as latest. A later re-push of an older version does not take the mark |
| `bundle_parent_name`, `bundle_parent_version` | create bundle projects under this project, which must exist |
| `bundle_tags` | tags of bundle projects (at most 20) |

Dependency-Track applies the parent and the latest mark only when the push **creates** the project; a re-push of an existing version does not move it. `bundle_latest` and `bundle_tags` need Dependency-Track 4.12 or later (older servers ignore them), and changing the tags of an existing project needs `PORTFOLIO_MANAGEMENT`.

**What is sent.** The CycloneDX document [attached to the bundle](../repositories/release-bundles.md#attached-sbom), unchanged. Without one, the SBOMs of all items are merged: one component per purl, with the dependencies of every item. An image needs an attached SBOM (or a `dependencies` property) and a package needs a file whose format declares its dependencies (or that property). If any item has neither, nothing is sent and the push fails naming the item. A multi-platform image uses the SBOM attached to its index; without one, the SBOMs of all its platform images are merged, leaving out attestation manifests and unknown platforms. If only some platforms have an SBOM, the push fails naming the image and the missing platforms.

Pushes run in the background: sealing succeeds even when Dependency-Track is down, and the push is recorded as `failed`. It is not retried by itself; push again with `POST /api/v1/bundles/{name}/{version}/dependency-track/push` or `oa bundle dtrack push NAME VERSION`. `GET /api/v1/bundles/{name}/{version}/dependency-track`, `oa bundle dtrack status NAME VERSION` and the bundle's **SBOM** tab show the last push.

A bundle's project is named after the bundle alone, so anyone who may create and seal a bundle can, with `bundle_push` on, create or add a version to the Dependency-Track project of that name.

## Failures

A failed push is recorded with a sanitized reason and does not affect the upload or scan that caused it: `rejected the API key or it lacks permissions (HTTP 401/403)`, `timed out waiting for dependency-track`, `dependency-track project not found after upload`, or a generic message with the details in the server log. DT's response bodies, the URL and the key are never copied into the push state or the API.

## Pushing by hand

A script can push the same documents the API serves. Generate and download the SBOM, then upload it to DT:

```sh
oa sbom generate REPO --artifact-id my-lib@1.2.3
oa sbom download REPO <ID> bom.json
curl -sS -X POST https://dtrack.example.com/api/v1/bom -H "X-Api-Key: $DT_KEY" \
  -F projectName=my-lib -F projectVersion=1.2.3 -F autoCreate=true -F bom=@bom.json
```

DT does not import the `vulnerabilities` section of a BOM. See [SBOM and VEX](sbom.md#dependency-track).

To push one artifact through OpenArtifact instead, use `oa dtrack push REPO --artifact-id my-lib@1.2.3`.
