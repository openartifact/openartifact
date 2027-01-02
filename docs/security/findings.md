<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Security findings

Use this page to see what your [scans](scanning.md) found in one list, across all repositories and all four finding types: vulnerabilities, licenses, secrets and AI analysis. It also covers a health summary for admins and a counts-only summary per repository. These routes read stored scan results and never start a scan.

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' \
  'HOST/api/v1/security/findings?type=vuln&severity=critical&limit=20'
```

| Route | Who | Returns |
|---|---|---|
| `GET /api/v1/security/findings` | global admins, project maintainers and owners, holders of `security_read` | the [findings list](#the-findings-list) |
| `GET /api/v1/security/findings/summary` | the same | counts per type for the same scope |
| `GET /api/v1/security/findings/export` | the same | [CSV, JSON or VEX](#exporting) |
| `GET /api/v1/security/health` | global admins | [scanner and integration health](#health) |
| `GET /api/v1/repositories/{name}/security/summary` | anyone who can read the repository | [counts only](#the-repository-summary) |

## Who sees what

- **Global admins** see the findings of every repository.
- **Project maintainers and owners** see the findings of the repositories of the projects where they hold one of those roles, nothing else. The role is the effective one: recorded ownership, membership and group grants.
- **Holders of the [`security_read`](rbac.md#reading-security-results) permission action** see the findings of the repositories their targets match, in addition to any they maintain. A token scoped to such a target works too.
- **Developers, viewers, users without a project role, anonymous callers, deploy tokens and project-token service accounts** without `security_read`, and scoped tokens whose scopes lack it, get `403 forbidden` on the findings routes. They can read the counts of a repository they may read through the [repository summary](#the-repository-summary).
- `/security/health` needs the global `manage` permission; a maintainer gets `403`.

The scope is applied inside the query. The `repo` and `project` filters narrow it and never widen it: asking for a repository outside the scope returns an empty list, not an error.

## What a finding is

A finding is **one row per stored scan result**, that is per package version and type, not per CVE. Open the row's scan (`GET …/vuln/scans/{id}` and the equivalents) for the individual vulnerabilities. A result that reports nothing is not a finding and is not listed or counted, unless its artifact is quarantined.

A finding of an artifact that clients can no longer fetch is not listed or counted either: a package file in the trash, one that was purged, a Docker image whose digest has no live tag or manifest left (retired tag, garbage-collected manifest). The stored scan results stay for audit, and restoring an artifact from the trash brings its findings back. A finding whose artifact is a `name@version` coordinate that cannot be checked against a stored file stays listed.

| Type | It is a finding when | Counts |
|---|---|---|
| `vuln` | the scan found at least one vulnerability, or any vulnerability scan of the artifact is quarantined | the stored critical, high, medium and low counts. Only the newest scan of an artifact counts: an artifact scanned by several scanner sets is one finding |
| `license` | a blocking [license policy](scanning.md#blocking-licenses) quarantined it, an admin approved it after such a quarantine, or its licenses are not SPDX expressions | a blocking quarantine is one high; each unresolved license is one low |
| `secret` | the scan found at least one secret, or it is quarantined | one count per secret at its severity; an unknown severity counts as low |
| `ai` | the analysis recommended quarantine, or requires a license review | a quarantine recommendation is one high, a license review one medium |

The row's `severity` is its worst non-zero count (`critical`, `high`, `medium`, `low`) or `none` when every count is zero. `counts` carries all four numbers.

`status` is one of:

- `quarantined`: the result's quarantine flag is set. For a vulnerability finding, that of any scan of the artifact, since each of them blocks the download, also when a newer scan by other scanners is clean. AI findings are never `quarantined`: an AI recommendation does not quarantine anything.
- `suppressed`: a vulnerability result whose every vulnerability has a [VEX](sbom.md) decision `not_affected` or `fixed`, or a license result an admin approved.
- `open`: everything else.

A statement imported from a [vendor VEX feed](vex-feeds.md) or taken over from a [federated peer](../operations/federation.md#sharing-vex-decisions) counts like an admin decision. A vendor's `not_affected` therefore suppresses the finding too. The statement's [source](sbom.md#where-a-decision-comes-from) tells which it is.

`vex_status` appears on vulnerability findings that have VEX decisions. It is the least resolved one: `affected`, `under_investigation`, `fixed` or `not_affected`.

## The findings list

`GET /api/v1/security/findings` returns `{findings, has_more, next_cursor}`.

A finding has these fields:

- `id`, `type`, `repository`, `format`, `artifact_id`
- `package_name` and `package_version`
- `path`: for a file cached by a proxy repository, the path it is listed under
- `severity` and `counts` (`critical`, `high`, `medium`, `low`)
- `title`, `scanner`, `status`, `quarantined`, `scanned_at`
- `vex_status`, when set
- `metadata_only`: `true` for a finding of a proxy version cached as metadata files only ([below](#metadata-only-versions-and-cache-origin)); always `false` for the other types
- `untagged`: `true` for a finding of a Docker image no tag points to ([below](#untagged-images)); always `false` for the other formats

Notes on the fields:

- A finding of a Docker image is shown with a tag that points to the scanned digest: `repository/image` and the tag. When no tag points to it any more (for example `latest` was pushed again), `package_version` is the digest, and `package_name` is the image the manifest was pushed to. The inbox shortens the digest and links to the image.
- A scan started from a package page records the package row id as `artifact_id`. The list resolves it to the package's name and version. If the package no longer exists, both are empty. An id is never returned as a name.
- A proxy repository lists a cached file by its path (`pool/main/c/curl/curl_7.88.1-10_amd64.deb`) and without a version. `path` names the file, and the inbox links to its page. `package_name` and `package_version` stay what the scan recorded. If the scan recorded only the id of the cached file, `package_name` is the path and `package_version` is empty.
- `title` names what was found: the id of the worst vulnerability, the unresolved licenses (else the licenses), the description of the worst secret, or the first line of the AI notes (at most 160 characters).

| Query | Meaning |
|---|---|
| `type` | comma-separated list of `vuln`, `license`, `secret`, `ai`; default all four |
| `repo` | only this repository (by name) |
| `project` | only the repositories of this project (by name) |
| `severity` | `critical`, `high`, `medium` or `low`: findings whose **worst** severity is exactly that, so the numbers match the [summary](#the-summary) |
| `status` | `open`, `quarantined` or `suppressed` |
| `q` | text matched against `name@version` and the repository name (at most 255 characters) |
| `sort` | `severity` (default) or `priority`: [exploitation priority](exploit-signals.md#priority) first, then the usual order |
| `kev` | `true`: vulnerability findings with a KEV vulnerability; `false`: none |
| `epss_min` | 0 to 1: findings whose highest EPSS score is at least that |
| `priority` | `kev`, `epss`, `critical`, `high`, `medium` or `low`: findings whose priority is exactly that |
| `limit` | page size, default 50, at most 200 |
| `cursor` | the `next_cursor` of the previous page; send the same filters with it |

Findings also carry `kev_count`, `max_epss` and `priority` ([Exploitation signals](exploit-signals.md#fields)); they are `0`, `null` and the severity for findings that are not vulnerabilities. `GET /api/v1/security/exploit-feeds` reports the [feed status](exploit-signals.md#feed-status).

The default order is worst severity first, then newest scan, then id. Pass `next_cursor` as `cursor` with the same filters to get the next page. An unknown type, severity or status, an over-long value or a malformed cursor is `400 validation_failed`.

The `severity` filter is an exact match, unlike the `severity` filter of the [vulnerability overview](scanning.md#the-overview-across-repositories), which means "at least".

Add `metadata_only=true` to list only the findings of metadata-only versions, or `metadata_only=false` to leave them out. The same parameter works on the export and on `GET /api/v1/vuln/scans`. The inbox has a matching "Cache content" filter and shows a "Metadata only" badge.

## Dependencies of hosted packages

For Maven, the inbox can tell the findings your own packages depend on from the rest of what the proxies cached. A version is **pulled in** when a chain of declared dependencies leads to it from a package in a hosted repository. Add `pulled_in=true` to list only those findings, or `pulled_in=false` for all the others (every non-Maven finding is among these), and `pulled_in_by=group:artifact` to list what one hosted package pulls in. Both work on the list and the export. The inbox has matching filters.

A listed finding can carry `pulled_in_by` (`repository`, `name`, `version`, `scope`, `optional`, `resolved`): one hosted package that pulls the version in. `pulled_in_truncated: true` on the list means the dependencies of the package named by `pulled_in_by` were too many to follow completely.

This is what the poms declare, not a resolved build tree: version mediation, exclusions and ranges are not applied. See [Dependents](../formats/maven.md#dependents) for how versions are resolved. Chains through repositories you cannot read are not followed, so a finding can be pulled in by a package you do not see. The `pulled_in` filter reads a precomputed table: new uploads appear within about a minute, and deletions can take up to an hour.

## Untagged images

An image is untagged when no tag points to it: its last tag was pushed again or deleted, or it was pushed by digest only. It stays in the repository until [cleanup](../repositories/cleanup-and-quotas.md) removes it, and clients can still pull it by digest. Its findings stay listed and carry `untagged: true`. An image that still has another tag is not untagged, and the platform images of a multi-platform image count as tagged while a tag points to that multi-platform image.

Add `untagged=false` to leave these findings out, or `untagged=true` to list only them. The parameter works on the list, the summary and the export. Without it the API returns both.

The inbox leaves untagged images out of the list, the severity cards and the export by default, and so do the dashboard numbers. A line under the cards says how many findings are hidden. If you deploy images by digest, choose "Tagged and untagged images" in the "Image tags" filter: an image in use may have no tag. The inbox marks these findings with an "Untagged" badge.

## Metadata-only versions and cache origin

The OSV re-match of a proxy repository works from the files the proxy has cached. A Maven proxy can hold a version as its `.pom` alone, for example when a build only resolves a parent POM or a BOM, or when the dependency resolver reads the descriptor and never fetches the jar. A finding of such a version comes from the descriptor: the vulnerable code may never have been downloaded. These findings carry `metadata_only: true` (a version with a jar, or any file besides the `.pom`, is `false`). The flag follows the cache: when the jar arrives, the next re-match clears it. Only Maven versions can be metadata-only today; a parent or BOM POM that has no jar at all is flagged too.

Set `skip_metadata_only_findings` on the proxy repository (the "Skip metadata-only findings" setting) to record no finding for such versions at all. Turning it on closes the existing findings of metadata-only versions without an audit entry or a webhook, turning it off brings them back; either change schedules a full re-match of the repository's ecosystem. Versions that have their jar keep their findings.

A proxy also records who populated its cache, to trace a finding back to the build that pulled the package in. The origin is that of the first fill of the cache entry: the time (`filled_at`), the actor (`actor_type` is `user`, `token`, `anonymous` or `system` for a fill with no request, with `username` and, for a token, `token_id`), the `client_ip` and the `user_agent` (cut to 512 characters). `X-Forwarded-For` counts only when the request came through a trusted proxy. Later hits and refetches after the entry expires do not change it. A file cached before the origin was recorded has `filled_at` and `actor_type` `null`. `last_downloaded_at` is the last time the file was served, refreshed at most once an hour.

The origin is returned as `cache_origin` by `GET /api/v1/repositories/{name}/packages/{id}` (for the administrators of the repository only) and by `GET /api/v1/repositories/{name}/vuln/scans/{id}` (administrators). It holds user names and addresses, so the lists and the exports never carry it. The web UI shows it in the package sidebar and in the finding drawer.

## The summary

`GET /api/v1/security/findings/summary` (optional `repo`, `project` and `untagged`) returns:

```json
{
  "by_type": {
    "vuln":    {"total": 9, "critical": 1, "high": 2, "medium": 3, "low": 3, "quarantined": 4, "untagged": 2},
    "license": {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0},
    "secret":  {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0},
    "ai":      {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0}
  },
  "scanned_repositories": 5,
  "total_repositories": 7,
  "last_scan_at": "2026-05-06T07:08:09Z"
}
```

Per type, `critical`, `high`, `medium` and `low` count findings by their worst severity, so they add up to `total` minus the findings of severity `none`, such as a quarantined artifact whose newest scan is clean. `quarantined` counts the findings with the quarantine flag. `untagged` counts the findings of [untagged images](#untagged-images), also when the `untagged` filter leaves them out of the other numbers. Every type is present, also with zeros.

`total_repositories` counts the repositories in the scope that hold artifacts; group repositories and empty ones are left out. A repository is **scanned** when at least one vulnerability, license, secret or AI scan of one of its artifacts completed (also partially); the others are **unscanned**. `last_scan_at` is when the last such scan finished, or `null`.

## Exporting

`GET /api/v1/security/findings/export?format=csv|json|vex` takes the list's filters (`type`, `repo`, `project`, `severity`, `status`, `q`, `metadata_only`, `untagged`, …; `limit` and `cursor` are ignored) and the same scope. Responses are attachments. The default format is `json`; any other value is `400 validation_failed`.

- **csv** has one row per finding with the columns `type, repository, format, package_name, package_version, artifact_id, severity, critical, high, medium, low, title, scanner, status, quarantined, vex_status, scanned_at, id`, then `kev_count, max_epss, priority, metadata_only, untagged`. A cell that starts with `=`, `+`, `-`, `@`, a tab or a carriage return is prefixed with `'`, so a spreadsheet does not evaluate it.
- **json** is `{"findings": [...], "truncated": false}` with the list's finding objects.
- **vex** is a CycloneDX VEX document of the **vulnerability** findings: the vulnerabilities of each selected artifact with their VEX decisions. The `type` filter is forced to `vuln`. The filters pick the artifacts, and each artifact's document holds all of its vulnerabilities. A package that appears in several repositories (the same package URL) is listed once.

At most 10000 findings are read for csv and json and at most 500 artifacts for vex. A larger selection is cut, `X-Export-Truncated: true` is set and, for json, `truncated` is `true`. Narrow the filters to export the rest.

## Health

`GET /api/v1/security/health` (global admins) returns:

```json
{
  "scanners": [
    {"name": "osv", "ready": true},
    {"name": "trivy", "ready": false, "message": "what to do to make it ready", "docs_url": "https://…"}
  ],
  "last_scan_at": "2026-05-06T07:08:09Z",
  "scans_pending": 3,
  "scans_failed_24h": 2,
  "dependency_track": {"enabled": true, "last_push_ok": false, "last_push_at": "2026-05-06T07:08:09Z"},
  "ai": {"enabled": true},
  "unscanned_repositories": 4
}
```

- `scanners` has one entry per vulnerability scanner (`osv`, `trivy`, `grype`; see [checking scanner readiness](scanner-setup.md#checking-scanner-readiness)); `message` and `docs_url` are present when it is not ready.
- `scans_pending` counts vulnerability, license, secret and AI scans that are pending or running; `scans_failed_24h` those that failed in the last 24 hours.
- `last_scan_at` is when the last scan finished (`null` before the first), `unscanned_repositories` how many repositories have no completed scan, as [defined above](#the-summary).
- `dependency_track.enabled` is the global [Dependency-Track](dependency-track.md) switch. `last_push_ok` and `last_push_at` describe the latest push that finished (`done` or `failed`) and are absent until there is one.
- `ai.enabled` is whether [AI analysis](../integrations/ai-analysis.md) is on, stored setting over environment.

## The repository summary

`GET /api/v1/repositories/{name}/security/summary` needs read permission on the repository, which includes every project role. Optionally `package_name` narrows it to one package and `version` (only valid with `package_name`) to one version. `package_name` is at most 1024 bytes and `version` at most 255. For a cached file of a proxy repository, pass its path as `package_name` and leave out `version`. An unknown repository is `404`.

```json
{
  "scanned_at": "2026-05-06T07:08:09Z",
  "vuln": {"critical": 1, "high": 2, "medium": 3, "low": 4},
  "license": {"violations": 5},
  "secret": {"count": 6},
  "ai": {"quarantine_recommended": 7, "review_required": 8},
  "quarantined": true
}
```

It carries **numbers, a time and one flag only**: no package names, no vulnerability ids, no titles, so a viewer can see how a repository stands without the findings. `vuln` sums the counts of the repository's results; `license.violations` counts license findings, `secret.count` secret findings, `ai` the two AI outcomes. `quarantined` is `true` when at least one result in the selection is quarantined. `scanned_at` is the latest scan that finished in the selection, `null` when nothing was scanned.

Anonymous callers can read it for a public repository, the same rule as for the repository itself.
