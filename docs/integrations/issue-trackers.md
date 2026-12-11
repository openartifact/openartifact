<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Issue trackers

Use this page to have OpenArtifact open an issue in your tracker for every vulnerability finding in a stored artifact, and close it when the finding is resolved. Supported trackers: [Jira](#jira) and [GitHub Issues](#github-issues).

A connector is configured by an admin through the API (there is no settings page yet). It is off until you create one.

## How it works

1. A [vulnerability scan](../security/scanning.md) of an artifact finishes and is stored, or the [OSV mirror](../security/osv-mirror.md) re-matches the artifact against newer advisories.
2. OpenArtifact compares the stored findings with the issues it already knows for that artifact, per connector. Only findings at or above the connector's `min_severity` count.
3. A new finding is queued as an issue. A finding that is no longer reported is queued for closing.
4. A background delivery loop works the queue: it opens or closes the issue in the tracker, and retries a failed request with backoff.

A scan never waits for a tracker. If the tracker is down, the issues are created when it is back.

Rules worth knowing:

- **One issue per finding per artifact.** The key is the advisory id (qualified by the package for a container image scan, which covers many packages). Rescanning an artifact that still has the finding does not open a second issue.
- **A resolved finding closes its issue.** The finding is gone from a completed scan (fixed, withdrawn, a VEX decision, a repository policy), or it is no longer at or above `min_severity`.
- **A finding that comes back gets a new issue.** A closed issue is never reopened, because many workflows forbid it. The old issue keeps its history.
- **A partial scan (a scanner failed) never closes issues.** It can only add findings, because what it did not list may be missing and not resolved.
- **Scans that failed or are still running change nothing.**
- **Only some process types deliver.** Issues are written by whichever process stores the scan; the delivery loop runs on every process that runs the workers (`server.role` `all` or `worker`, see [Scaling and roles](../operations/scaling.md)). Several replicas share the queue without sending an issue twice.

## What the issue contains

The title reads `[HIGH] CVE-2024-1234 in lib@1.2.3 (npm-hosted)`. The body is plain text that both Jira and GitHub render: advisory id, severity and CVSS score, artifact, repository and format, the affected package for image scans, the fixed version, the scanner, the summary, up to ten references and, when `baseUrl` is configured, a link to the package in OpenArtifact. The connector's `labels` are added to every issue.

When the finding is resolved OpenArtifact leaves a comment on the issue, then closes it.

## Connectors

A connector belongs to every repository, or to one repository when you give `repository` on creation. All endpoints are admin only.

| Field | Meaning |
|---|---|
| `name` | Unique name |
| `kind` | `jira` or `github`. Cannot be changed |
| `repository` | Create only. Name of the repository the connector is limited to; omit for every repository |
| `enabled` | Default `true`. A disabled connector sends and closes nothing until enabled |
| `base_url` | The tracker's URL (below) |
| `project` | Jira project key or GitHub `owner/repo`. Cannot be changed, because the issues it opened belong to it |
| `credentials` | The API token. Write-only: it is stored [encrypted](../getting-started/configuration.md) and never returned, the response only says `has_credentials` |
| `labels` | Up to 20 labels added to every issue |
| `min_severity` | `critical`, `high` (default), `medium` or `low` |
| `max_retries` | Delivery attempts before a link is marked `failed`, 0 to 20, default 5 |

The server refuses URLs that point to private, loopback or link-local addresses, the same as for [webhooks](../operations/webhooks.md). A Jira or GitHub Enterprise Server on a private network needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`.

Set `OPENARTIFACT_SECRET_KEY` so that credentials are encrypted at rest. Without it they are stored as plain text, like every other secret.

### Jira

Jira Cloud, Server and Data Center are supported through the REST API v2.

```sh
curl -sS -X POST HOST/api/v1/admin/issue-connectors -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{
    "name": "security-jira",
    "kind": "jira",
    "base_url": "https://example.atlassian.net",
    "project": "SEC",
    "issue_type": "Bug",
    "username": "bot@example.com",
    "credentials": "<JIRA_API_TOKEN>",
    "labels": ["openartifact", "security"],
    "min_severity": "high"
  }'
```

| Field | Jira meaning |
|---|---|
| `base_url` | Required. The site URL, for example `https://example.atlassian.net` or `https://jira.example.com` (with the context path, if any) |
| `project` | Required. The project key, uppercase letters, digits and underscores, for example `SEC` |
| `issue_type` | Issue type name, default `Bug` |
| `username` | Set it for Jira Cloud: the account e-mail, sent with the API token as basic authentication. Leave it empty for Jira Server or Data Center with a personal access token, which is sent as a bearer token |
| `close_transition` | Workflow transition (by name or id) that resolves an issue. By default OpenArtifact takes the first transition that leads to a status of the *done* category. Set it when your workflow needs a specific one (for example `Won't Fix`) |

The account needs permission to browse the project and to create issues, to add comments and to transition them. Spaces in labels are replaced by `-`, because Jira does not accept them. An issue that is already in a *done* status is left alone.

### GitHub Issues

```sh
curl -sS -X POST HOST/api/v1/admin/issue-connectors -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{
    "name": "security-issues",
    "kind": "github",
    "project": "example/security",
    "credentials": "<GITHUB_TOKEN>",
    "labels": ["security"]
  }'
```

| Field | GitHub meaning |
|---|---|
| `base_url` | Optional. Defaults to `https://api.github.com`. For GitHub Enterprise Server use `https://HOST/api/v3` |
| `project` | Required. The repository the issues are created in, `owner/repo` |
| `credentials` | A fine-grained token with *Issues: read and write* on that repository, or a classic token with `repo` (`public_repo` for a public one) |

Labels that do not exist yet are created by GitHub when the token may push to the repository. GitHub asks clients to wait between requests that create content, so OpenArtifact opens at most one issue per second per connector. An issue is closed in the repository where it was opened, with the reason `completed`.

## Checking a connector

`POST /api/v1/admin/issue-connectors/{id}/test` calls the tracker with the stored credentials and checks that the project is reachable. The answer is always HTTP 200: `{"ok": true}`, or `{"ok": false, "error": "..."}` with the tracker's status and the start of its answer, so you can fix the project key or the permission.

`GET /api/v1/admin/issue-connectors/{id}` returns the connector with `links`: how many issues are `pending`, `synced` and `failed`.

## Delivery status and retries

Every issue is a *link*. List them with `GET /api/v1/admin/issue-connectors/{id}/links?status=failed` (`status` is optional; `limit` defaults to 100, at most 500). A link shows the advisory, the artifact, `desired_state` (`open` or `closed`) and `synced_state` (what the tracker holds: `none`, `open` or `closed`), `status` (`pending`, `synced` or `failed`), the number of `attempts`, `last_error`, the tracker's `issue_key` and `issue_url`.

A failed request is retried with an exponential backoff: 30 seconds, then doubled for every attempt, at most one hour; a `Retry-After` header from the tracker is respected. After `max_retries` attempts the link is `failed` and stays so, even when the scan is repeated, until an admin runs `POST /api/v1/admin/issue-connectors/{id}/retry`, which makes every failed link of the connector due again with a fresh count.

## Changing and deleting a connector

`PATCH /api/v1/admin/issue-connectors/{id}` changes the fields you send. Raising `min_severity` closes the issues of the findings that fall under it at the next scan. `DELETE` removes the connector and its links; the issues stay in the tracker, and nothing closes them.

## Limits

- Deleting an artifact does not close its open issues.
- If the server stops after the tracker created an issue and before the answer was stored, the next attempt creates a second issue. This window is a few milliseconds long.
- There is no cap on the number of issues per artifact. Keep `min_severity` at `high` or above unless you want every low finding in your tracker.
- Only findings of the [vulnerability scan](../security/scanning.md) are sent, not license or secret findings.
- The OSV mirror's first import of an empty mirror raises no issues (it is a silent run, like its events); the artifacts are picked up the next time they are scanned or their findings change.
