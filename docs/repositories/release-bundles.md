<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Release bundles and promotion pipelines

A release bundle is a named, versioned set of artifacts (referenced by SHA-256) that is assembled as a draft, sealed to freeze it, and archived when retired. Promotion pipelines define the ordered stages a bundle is meant to move through.

To copy single versions without a bundle, see [Copy and move](copy-and-move.md). Promoting a sealed bundle copies its artifacts into the repository of the next pipeline stage ([Promoting a bundle](#promoting-a-bundle)). Sealing can add a GPG signature (see [Signing](#signing-a-bundle)). Everything is also available in the [web UI](#web-ui).

All routes are under `/api/v1`. Administrators can do everything; other authenticated callers, including CI [deploy tokens](../security/authentication.md#api-tokens), are limited by [Permissions](#permissions). Listing bundles and the pipelines routes are administrator-only (`403 forbidden` otherwise). `oa` drives the whole flow for CI: see [CI integration](../integrations/ci.md). Names and versions are 1-255 bytes, valid UTF-8, without `/`, `\` or control characters.

## Web UI

Administrators find **Bundles** in the main navigation (`/bundles`); the pages need an administrator, whereas the API and `oa` also serve non-admin callers ([Permissions](#permissions)).

- **List**: search by name and filter by state (all, draft, sealed, archived); each row shows the state, whether the bundle is signed, its current stage and who created it. **New bundle** opens a drawer that creates a draft (name, version, description, optional pipeline); **Pipelines** lists the pipelines with their stages and defines new ones (ordered stages, each optionally bound to a repository).
- **Detail** (`/bundles/{name}/{version}`): a trail shows where the bundle is: created, sealed, signed, then each stage of its pipeline with when and by whom it was reached. A notice above it explains what blocks the next step (for example a draft without items). The page has one primary action at a time, further actions (downloads, *Archive*, *Delete draft*) are in the **More** menu. Tabs:
  - **Items**: path, source repository, format, SHA-256 and size.
  - **Promotions**: the promotion history with status, who, how many items and the notes.
  - **Security**: the vulnerability scan totals of the source repositories, linking to the filtered [security findings](../security/findings.md).
  - **SBOM**: the [attached SBOM](#attached-sbom) (attach, replace and remove on a draft, download) and the last [push to Dependency-Track](../security/dependency-track.md#release-bundles) with a *Push now* button.
  - **Verification**: the signing key, who sealed and archived the bundle and when, and the downloads of the manifest and, for a signed bundle, the signature.
- **Draft**: *Add items* searches the stored files you can read (by name, or `sha256:<digest>`) and adds the ticked ones; removing an item can be undone from the notification. The primary action is *Seal and sign*: it needs at least one item and offers the registered GPG keys (the globally active one is preselected; *Do not sign* seals without a signature, which cannot be added later). Sealing cannot be undone.
- **Sealed**: the primary action is *Promote to* the next stage. The drawer shows the open findings of the source repositories (they do not block the promotion), the target stage, the target repository (a stage bound to a repository fixes it), notes, and *Replace conflicting content (force)*, which sends `?force=true` (see [Promoting a bundle](#promoting-a-bundle)). Once there is no next stage, or the bundle has no pipeline, *Archive* takes its place; until then it is in the **More** menu.

## Lifecycle

```
draft --seal--> sealed --archive--> archived
```

| State | Allowed |
|---|---|
| `draft` | Add and remove items, delete the bundle, seal. |
| `sealed` | Frozen: no item changes, no delete. Archive, or promote through the pipeline stages. |
| `archived` | Read only. |

An operation in the wrong state is `409 conflict`. Sealing an empty bundle is `400 validation_failed`. A bundle is unique by `(name, version)` (`409` on duplicates).

## Bundles API

| Method and path | Purpose |
|---|---|
| `GET /api/v1/bundles?name=&state=&page=&limit=` | List (`limit` 1-100, default 25) as `{total, page, limit, bundles}`. |
| `POST /api/v1/bundles` | Create a draft: `{"name","version","description","pipeline_id"}` or, instead of `pipeline_id`, `"pipeline": "<name>"` (both optional, mutually exclusive; the pipeline must exist). The caller becomes the bundle's creator. `201`. |
| `GET /api/v1/bundles/{name}/{version}` | One bundle: `id, name, version, description, state, pipeline_id, current_stage, created_by, sealed_at, sealed_by, archived_at, archived_by, gpg_key_id, gpg_signature, created_at, updated_at`. |
| `DELETE /api/v1/bundles/{name}/{version}` | Delete; draft only. `204`. |
| `GET /api/v1/bundles/{name}/{version}/items` | `{"items": [...]}`. |
| `POST /api/v1/bundles/{name}/{version}/items` | Add 1-500 items atomically (draft only); `201` with the stored items. |
| `DELETE /api/v1/bundles/{name}/{version}/items/{sha256}` | Remove one item (draft only). `204`. |
| `POST /api/v1/bundles/{name}/{version}/seal` | Draft to sealed; records `sealed_at`/`sealed_by`. Optional body `{"gpg_key_id"}` signs the manifest. |
| `GET /api/v1/bundles/{name}/{version}/manifest` | The canonical JSON manifest a signature covers (visible to whoever can see the bundle). |
| `GET /api/v1/bundles/{name}/{version}/manifest.asc` | The armored detached signature (same visibility); `404` when the bundle was sealed without a key. |
| `POST /api/v1/bundles/{name}/{version}/archive` | Sealed to archived; records `archived_at`/`archived_by`. |
| `POST /api/v1/bundles/{name}/{version}/promote` | Copy the bundle into a stage's repository ([details](#promoting-a-bundle)). |
| `GET /api/v1/bundles/{name}/{version}/promotions` | `{"promotions": [...]}`: the promotion history, newest first. |
| `POST /api/v1/bundles/{name}/{version}/checks` | Report a check result ([details](#required-checks)). |
| `GET /api/v1/bundles/{name}/{version}/checks` | `{"checks": [...]}`: the reported checks, ordered by name. |

Each item:

| Field | Required | Notes |
|---|---|---|
| `source_repo_id` | yes | UUID of an existing repository (the `id` of `GET /api/v1/repository/{repo}`). |
| `sha256` | yes | 64 hex characters (case-insensitive, stored lowercase); unique within the bundle. |
| `artifact_path` | yes | Path of the artifact (at most 1024 bytes): its path or file name in the source repository (what the package listing and the search show), its repository URL path (`com/example/lib/1.0/lib-1.0.jar` for Ivy and sbt, whose group is stored with dots), either behind a leading `/` or a `repos/<repository>/` prefix, its file id, or for docker its digest, image, tag or distribution name. A path that starts with another repository's `repos/<name>/` never matches. |
| `format` | no | Defaults to the source repository's format; any other value is `400`. |
| `size_bytes` | no | Non-negative. |
| `component_id` | no | Optional id stored with the item. |

The server checks that the source repository exists and that it holds a live artifact stored as `sha256` and located by `artifact_path` (promotion locates the item with the same rule, so an accepted item always selects the artifact it was accepted for); otherwise the request is `400 validation_failed` and nothing is added. The signed manifest therefore only states what the repository backs.

```sh
curl -X POST HOST/api/v1/bundles -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"shop","version":"2.4.0","description":"Release 2.4.0"}'

curl -X POST HOST/api/v1/bundles/shop/2.4.0/items -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"items":[{"source_repo_id":"<REPO_UUID>","sha256":"<SHA256>",
                 "artifact_path":"com/acme/shop/2.4.0/shop-2.4.0.jar","size_bytes":1048576}]}'

curl -X POST HOST/api/v1/bundles/shop/2.4.0/seal -H "Authorization: Bearer <TOKEN>"
```

### Signing a bundle

`POST .../seal` with `{"gpg_key_id": "<key id | fingerprint | config>"}` (a stored key from [`GET /api/v1/admin/gpg/keys`](../security/signing.md#managing-keys)) signs the bundle manifest before sealing. Choosing a key needs the global `manage` permission or a `gpg.bundleSigners` grant for that user and key ([signing](../security/signing.md#signing-release-bundles)); anyone else gets `403`. The `gpg.keyPath` key (`config`) signs package metadata and is never used for bundles (`403`). The manifest is deterministic JSON (`schema: openartifact.release-bundle/v1`, name, version, description, items ordered by SHA-256), so it can be re-fetched and verified at any time:

```sh
curl -X POST HOST/api/v1/bundles/shop/2.4.0/seal -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"gpg_key_id":"<KEY_ID>"}'
curl -H "Authorization: Bearer <TOKEN>" -o manifest.json     HOST/api/v1/bundles/shop/2.4.0/manifest
curl -H "Authorization: Bearer <TOKEN>" -o manifest.json.asc HOST/api/v1/bundles/shop/2.4.0/manifest.asc
gpg --verify manifest.json.asc manifest.json
```

The bundle's `gpg_key_id` is the signer's fingerprint (it stays meaningful after the key is deleted) and `gpg_signature` the armored signature. `GET /api/v1/bundles/signing-keys` lists the keys the caller may use (the web seal dialog offers exactly these): every stored key for an administrator, only the keys granted through `gpg.bundleSigners` for anyone else, never the `gpg.keyPath` key. A key the caller may not use, the `gpg.keyPath` key and (for non-administrators) an unknown key all answer `403` with the error code `signer_forbidden`; an administrator naming an unknown key gets `400 validation_failed`. Either way the bundle stays a draft. The seal fails with `409` if an item changed while the manifest was being signed.

### Attached SBOM

A draft can carry one CycloneDX JSON document (spec version 1.2 to 1.6, at most 32 MiB) that describes the release as a whole. Only its structure is checked, not the schema.

```sh
oa bundle sbom attach shop 2.4.0 bom.cdx.json
curl -X PUT HOST/api/v1/bundles/shop/2.4.0/bom -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/vnd.cyclonedx+json' --data-binary @bom.cdx.json
```

| Method and path | Purpose |
|---|---|
| `GET /api/v1/bundles/{name}/{version}/bom` | The document, unchanged. Needs `read` on every source repository. |
| `PUT /api/v1/bundles/{name}/{version}/bom` | Attach or replace it (draft only; owner or administrator). |
| `DELETE /api/v1/bundles/{name}/{version}/bom` | Remove it (draft only; owner or administrator). |
| `GET /api/v1/bundles/{name}/{version}/dependency-track` | The last [push to Dependency-Track](../security/dependency-track.md#release-bundles). |
| `POST /api/v1/bundles/{name}/{version}/dependency-track/push` | Push a sealed bundle (owner or administrator, with `read` on every source repository). |

The document is frozen when the bundle is sealed. The bundle's `bom` field gives its `sha256`, and the manifest of the bundle carries it as `bom_sha256`, so a signature covers it. Attaching, removing and requesting a push are audit events (`bundle.bom_attached`, `bundle.bom_removed`, `bundle.dependency_track_push`). Backups and the recovery journal include the document. It does not count against a quota.

## Permissions

Bundles involve several repositories (the sources of the items and the target of a promotion), so the middleware lets any authenticated user or token through (project service accounts and anonymous callers are refused) and the handlers decide from the repositories involved. The repository checks use the caller's [permission targets](../security/rbac.md) at repository level (empty path).

| Operation | Needs |
|---|---|
| Create a draft | An administrator, or `read` on at least one repository. The caller becomes the bundle's owner. |
| See a bundle, its items, promotions and manifest | The owner or an administrator, or `read` on every source repository of the bundle (and at least one item). Everybody else gets `404`. |
| Add or remove items | The owner or an administrator, and `read` on each source repository added. |
| Seal, archive, delete | The owner or an administrator; sealing also needs `read` on every source repository. |
| Promote | `read` on every source repository and `write` on the target repository. No ownership is needed, so a release engineer can promote a bundle a build job created. `?force=true` stays administrator-only. |
| Report a check, read the checks | An administrator, or `write` on every source repository of the bundle (and at least one item). Reading is also open to anyone who can see the bundle. Ownership grants nothing here, so the owner cannot vouch for the gate their own bundle is subject to. A visible bundle you may not report on answers `403`; one you cannot see, `404`. |
| List all bundles (`GET /api/v1/bundles`), every `/api/v1/pipelines` route | Administrator. |

Pipelines are the operator's gate: a bundle can only be promoted when it has a pipeline and a stage defined by an administrator. A CI token attaches a pipeline by name (`pipeline` on create) without being allowed to list or edit pipelines. Signing at seal time (`gpg_key_id`) is limited to administrators and to users named for that key in `gpg.bundleSigners`; a CI job that should sign needs such a grant. Ownership is decided on the user id, not the username. Creating, sealing (with the signing fingerprint) and archiving a bundle are audit events (`bundle.created`, `bundle.sealed`, `bundle.archived`).

A deploy token with `read` and `write` on the build and release repositories is therefore enough for a CI job to upload, assemble, seal and promote; see [CI integration](../integrations/ci.md#least-privilege-ci-token).

## Pipelines API

A pipeline is a named, ordered list of stages; each stage has a `name`, an optional `repo_id` (UUID of an existing repository that the stage must promote into) and an optional `required_checks` list (names of [checks](#required-checks) that must pass before a promotion into the stage; at most 20, unique, up to 64 characters each). Responses always carry `required_checks`, `[]` when there are none.

| Method and path | Purpose |
|---|---|
| `GET /api/v1/pipelines` | `{"pipelines": [...]}`. |
| `POST /api/v1/pipelines` | `{"name","description","stages":[{"name":"qa","repo_id":"<UUID>"},{"name":"prod","required_checks":["conforma"]}]}`; at most 50 stages, unique stage names. `409` if the name exists. |
| `GET /api/v1/pipelines/{name}` | One pipeline. |
| `PATCH /api/v1/pipelines/{name}` | Update `description` and/or replace `stages`. |
| `DELETE /api/v1/pipelines/{name}` | Delete (bundles referencing it keep existing, with no pipeline). `204`. |

## Required checks

An external system (a Tekton or Konflux pipeline, a policy engine, a manual review tool) can vouch for a bundle by reporting a named check, and a pipeline stage can refuse promotion until it has. List the names in the stage's `required_checks`.

```bash
curl -X POST HOST/api/v1/bundles/shop/2.4.0/checks -H "Authorization: Bearer <TOKEN>" \
  -d '{"name":"conforma","status":"success","summary":"all rules passed","details_url":"https://ci.example.com/run/1","expires_at":"2026-12-31T00:00:00Z"}'
```

The body takes `name` (required, up to 64 characters), `status` (required: `pending`, `success`, `failure` or `error`), `summary` (up to 2000 characters), `details_url` (absolute http or https URL) and `expires_at` (RFC 3339, must be in the future). A bundle holds one result per name: reporting the same name again replaces the previous one. The answer is `200` with `name`, `status`, `summary`, `details_url`, `reported_by`, `updated_at` and `expires_at`. Errors: `400 validation_failed`, `403`/`404` as in [Permissions](#permissions), and `409` for an archived bundle.

A deploy token that has `write` on the build repositories is enough, including a token from the [OIDC exchange](../integrations/ci.md#tokenless-ci-oidc-token-exchange) of a pipeline run, so the pipeline that builds the artifacts can report on them without administrator rights. Reports are audit events (`bundle.check_reported`) and fire the [`bundle.check_updated` webhook event](../operations/webhooks.md).

A promotion into a stage with `required_checks` is refused with `422` and code `CHECKS_REQUIRED` unless every required check is `success` and has not expired. The message lists the names that are missing (never reported), failed (`failure` or `error`), pending or expired. Nothing is copied; report the check and retry. Checks that the stage does not require never block it, and a failing optional check is shown but ignored. The check is evaluated for each promotion, so a check that expires between two stages must be reported again before the next one. `force` does not override it.

A check counts only for the content it was reported on. When you add or remove an item of a draft, or attach, replace or remove its SBOM, the checks of the draft are deleted and have to be reported again. A check that was already running at that moment can still report its result afterwards. Seal the bundle first and check the sealed bundle: its content can no longer change.

## Promoting a bundle

`POST /api/v1/bundles/{name}/{version}/promote` with `{"to_stage","target_repo","notes"}` copies every item of a sealed bundle into `target_repo`.

Checks before anything is copied: the bundle is sealed and has a pipeline, the stage's [required checks](#required-checks) are satisfied (`422 CHECKS_REQUIRED`), `to_stage` is one of its stages and comes after the bundle's `current_stage`, `target_repo` (a repository name) exists and matches the stage's `repo_id` when one is set. `target_repo` may be omitted when the stage has a `repo_id`: that repository is the target. A stage without one needs `target_repo` (`400 validation_failed` otherwise). The target must be a hosted repository (not a proxy or group), not deleted, of the same format as every item's source repository, and different from it.

A promotion is one database transaction. Either every item is copied, the `bundle_promotions` record is written and `current_stage` moves to `to_stage`, or nothing changes at all: a failed promotion leaves no rows, no quota charge and no history entry, and can simply be retried. Concurrent promotions of the same bundle are serialised; the loser gets `409 conflict`.

### What a copy is

Artifact bytes are content-addressed and stored once. Promotion adds metadata rows in the target that reference the **same blob**; no bytes are read, written or duplicated, and the cost of a promotion does not depend on artifact size. Each item is located in its source repository by SHA-256 (`artifact_path` only narrows the match when several artifacts share the content) and the whole logical artifact is copied, so the target can serve it exactly like a direct upload:

| Format | What is copied for an item |
|---|---|
| apk | The package row; the target directory's `APKINDEX.tar.gz` is regenerated and signed with the target repository's key. |
| cargo, conda, helm, ivy, maven, nuget, pypi, raw, rubygems, sbt | The artifact row (file, coordinates, metadata). |
| conan | The whole recipe revision the file belongs to: recipe files and every binary package revision under it. The copy becomes the newest revision in the target. |
| deb | The package, plus the distribution, component and architecture rows it needs; the Packages/Release indexes are regenerated. |
| docker | The manifest, its config and layer references, the manifest's tags, for an image index every child manifest, and the signatures, attestations and referrers of the image (and of each child) with their cosign tags ([details](../formats/docker.md#signatures-attestations-and-referrers)). Blobs the target already holds are not charged again. |
| go | The module version: zip, `go.mod` and `.info`. The item may be the zip or the `go.mod` blob. |
| npm | The version (with its manifest) and the source dist-tags that point at it; the target package is created if missing, gets a `latest` tag when it has none, and its packument is regenerated. |
| rpm | The package; the repository's metadata is marked stale and regenerated. Signing keys of the source repository are never copied. |
| terraform | The module version, or one provider platform zip, as a row that references the same blob. Promote every platform of a provider version: the registry serves a version from the platforms it holds. |

Indexes that clients read from the database (cargo, conan, conda, docker, go, helm, maven, nuget, pypi, rubygems) need no regeneration; the formats with generated index files (deb, maven metadata, npm packuments, rpm) are refreshed by their background workers right after the promotion commits.

### Rules applied in the target

- **Conflicts.** Promotion never overwrites. An item already present with the same content is skipped, so re-promoting is safe (`existing` in the response). The same coordinates with different content answer `409 artifact_conflict`; when the target has [immutable releases](../operations/trash.md#immutable-releases) and the version is a release, `409 immutable_release`. An administrator can send `?force=true` to replace such content, including released versions of an immutable repository (the same override as for [deletes and overwrites](../operations/trash.md#immutable-releases)): the conflicting target rows are moved to the target's [trash](../operations/trash.md), restorable until retention expires, and the promoted ones take their place. They are listed in `replaced` in the response, and counted in the audit entry and the webhook.
- **Trash.** Items in the target's trash do not count: a live copy is created next to them.
- **Quota.** The new artifacts and bytes are charged to the target repository's [quota](cleanup-and-quotas.md); `507 quota_exceeded` if they do not fit. Existing items and blobs already referenced by the target are not charged.
- **License policy.** The target's [license policies](../security/scanning.md#blocking-licenses) are evaluated against the copied packages; a `block` policy gives `403 LICENSE_BLOCKED`.
- **Quarantine.** An item that is quarantined in its source repository is refused with `403 ARTIFACT_QUARANTINED`.
- A source artifact that no longer exists (deleted, trashed or purged since the bundle was built) is `409 artifact_missing`.

A docker image whose layer references are not indexed yet (registry GC records them), or whose tag changed during the promotion, is `409 conflict`: retry later. The error body names the offending item (`sha256` and path). Unsupported or mismatched formats are `400 validation_failed`.

### Dry run

Add `"dry_run": true` to the request (or run `oa promote --dry-run`) to find out what a promotion would do before you run it. The server goes through the whole promotion, then rolls it back: the stage order, the stage's [required checks](#required-checks), your permissions, conflicts and immutable releases in the target, quarantine, license policies and the quota. It fails with the error the real promotion would give (for instance `409 artifact_conflict`), and otherwise answers `200` with `"dry_run": true` and the counts and per-item lists of a promotion. Nothing is copied, recorded, charged to the quota, audited or sent to a webhook, and the bundle stays at its stage. `promotion` then names only what would be recorded (`bundle_id`, `from_stage`, `to_stage`, `target_repo_id`, `item_count`), without an id, status or times.

A dry run needs the same permissions as the promotion. The quota check is advisory: another upload can fill the repository before the real promotion, and `?force=true` is honoured so an administrator sees what a forced promotion would replace.

### Response and side effects

`200` with `{"promotion": {...}, "copied": N, "existing": N, "replaced": N, "items": [...]}`. `copied` and `existing` count artifacts (one item can be several, for instance an npm version or a docker image); each entry of `items` has `sha256`, `artifact_path`, `format` and the `copied`, `existing` and `replaced` artifact lists (`name`, `version`, `path`, `sha256`, `size`). The same record is listed by `GET .../promotions` (`status: success`, `completed_at`, `item_count`, `notes`).

Creating, sealing and archiving a bundle are written to the [audit log](../operations/monitoring.md#audit-log) as `bundle.created`, `bundle.sealed` (the details say `unsigned`, or name the fingerprint of the GPG key that signed the manifest) and `bundle.archived`. A successful promotion is written to the [audit log](../operations/monitoring.md) as `bundle.promoted` (repository: the target) and emits the [`bundle.promoted` webhook event](../operations/webhooks.md) to the target repository's and the global webhooks.

```sh
curl -X POST HOST/api/v1/bundles/shop/2.4.0/promote -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"to_stage":"prod","target_repo":"releases","notes":"Release 2.4.0"}'
```

Check it first with `"dry_run":true` added to the body.

## Effects on other features

- [Cleanup policies](cleanup-and-quotas.md) skip any package whose blob is referenced by a bundle item (by SHA-256), in any bundle state.
- A repository that is the source of a bundle item (or the target of a promotion record) cannot be deleted: `DELETE /api/v1/repository/{repo}` answers `409`. Delete the draft bundle or remove the item first; sealed and archived bundles cannot be deleted or edited, so such a repository stays undeletable.
