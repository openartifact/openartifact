<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Migrating container images from Harbor

`oa import harbor` copies the projects of a Harbor instance into OpenArtifact as Docker repositories. Manifests and blobs are transferred byte for byte through the registry API, so every image keeps its digest and anything verifying it (a cosign signature, an SBOM attached as a referrer) keeps working after the move.

Shared flags, behavior and checksum rules are those of the [Nexus and Artifactory importer](nexus-artifactory.md); this page covers what is particular to Harbor.

## Quick start

1. Make sure you have an OpenArtifact **admin** access token ([requirements](nexus-artifactory.md#requirements)).
2. Plan first. This lists what would be transferred and writes nothing:

   ```sh
   oa import harbor --source-url https://harbor.example.com \
     --source-user admin --source-token-file ~/.harbor-token \
     --repo myproject:myproject --dry-run
   ```

3. Import:

   ```sh
   oa import harbor --source-url https://harbor.example.com \
     --source-user admin --source-token-file ~/.harbor-token \
     --repo myproject:myproject --create-repos --state-file harbor-import.state
   ```

4. Re-run the same command to retry only what is missing.

Import every project at once under its own name:

```sh
oa import harbor --source-url https://harbor.example.com \
  --source-user admin --source-token-file ~/.harbor-token --all --state-file harbor.state
```

Syntax: `oa [global flags] import harbor --source-url URL (--repo SRC[:DST]... | --all) [flags]`.

## What a `--repo` is

A Harbor source imports **projects**, not individual repositories. `--repo myproject` copies the whole project `myproject`; there is no way to name one image below it, because Harbor exposes no per-image object to import.

Harbor names a repository by its full name, `<project>/<image>` — for a proxy project that is the upstream's name, for example `docker.io/library/busybox` in project `docker.io`. OpenArtifact keeps the same namespace shape, so:

- the **project** becomes the destination Docker repository, and
- the **image** below it is preserved exactly.

| Harbor project | Harbor repository | Imported as |
|---|---|---|
| `docker.io` | `docker.io/library/busybox` | repository `docker.io`, image `library/busybox` |
| `myproject` | `myproject/team/app` | repository `myproject`, image `team/app` |

The destination repository must be **hosted** (`repo_type: hosted`). A proxy or group repository of the same name is refused; rename the destination with `--repo SRC:DST` or create the hosted repository first, for instance with `--create-repos`.

## What is copied

For each project the importer reads the Harbor management API (`/api/v2.0`) to list its repositories and artifacts, and the registry API (`/v2`) to fetch manifests and blobs:

- **Every tag** of every image. The manifest tree of an index is copied child-first, then the index, then the tag; the digests are preserved.
- **Manifests no tag leads to**, the ones a moved tag left behind. Harbor lists them through its management API, which the registry API alone cannot do.
- **Referrers** — signature, SBOM and attestation manifests attached through the OCI 1.1 `subject` field. They are listed through the registry's referrers endpoint, and the referrers of a referrer are followed. A registry that answers 404, 405 or 400 (Harbor does not serve the endpoint, or cannot forward it for a proxy project) is not an error and the rest of the project still imports; any other failure — an authentication error, a server error, retries exhausted — is reported, so a signature or SBOM is never dropped silently.
- **Blobs** are shared: a layer used by several images is transferred once per run.

Read [signing and attestations](../security/attestations.md) for how the destination verifies what it received.

### What is not copied

- **Project configuration**: members and roles, robot accounts, retention and tag-immutability policies, CVE allowlists, labels, webhooks. Recreate them in OpenArtifact (see [RBAC](../security/rbac.md), [cleanup policies](../repositories/cleanup-and-quotas.md), [webhooks](../operations/webhooks.md)).
- **Scan reports** and other Harbor-side history.
- **Foreign layers** (Windows base images): their bytes live on Microsoft's servers and no registry stores them, so the destination does not hold them either.

## Authentication

- **Destination**: an OpenArtifact admin access token (`--token`, `OA_TOKEN` or `oa auth login`). The importer sends `X-OA-Import-Created-At`, which the server honors only for a principal with the `manage` action.
- **Source**: `--source-user` and `--source-token-file` (or `$OA_IMPORT_SOURCE_USER` / `$OA_IMPORT_SOURCE_TOKEN`). Use a Harbor account or robot account that can read every project you copy. The registry API uses the Docker token flow, which the source answers itself; a Harbor with `auth_mode: db_auth` also accepts the credentials as HTTP Basic directly.

Plain HTTP to the source is refused except for loopback hosts.

## Creation times

Harbor's artifact listing carries the push time, and the importer passes it on with `X-OA-Import-Created-At`, so an imported image keeps its age and an age-based [cleanup policy](../repositories/cleanup-and-quotas.md) sees the original date rather than the import date. Only a `manage` principal may set it.

## Client setup after the move

An OpenArtifact Docker repository serves the OCI Distribution API at the host root. A client that used `harbor.example.com/<project>/<image>:<tag>` uses `OA_HOST/<project>/<image>:<tag>` — the path below the host is unchanged, so pointing DNS or the ingress at OpenArtifact needs no change to image references, only to the credentials: log in with an [access or deploy token](../formats/docker.md#authentication) instead of the Harbor account.

```sh
echo "$TOKEN" | docker login OA_HOST -u <anyname> --password-stdin
docker pull OA_HOST/docker.io/library/busybox:1.36.1
```
