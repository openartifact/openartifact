<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Use GitHub Actions Cache for CI blobs

Use `github-actions` for a short-lived OpenArtifact server that keeps writable
job-local storage and shares public dependency blobs through Actions Cache v2.
The server speaks the cache protocol directly; no Node cache reader or
S3-compatible storage adapter is needed.

PostgreSQL still stores repositories, package paths, tags, and other metadata.
Provision repositories and restore their metadata separately. This backend does
not publish or restore the database, and it cannot discover package names from
content digests alone.

## Configure a reader job

```yaml
storage:
  type: github-actions
  path: /tmp/openartifact-local
  options:
    publish: "false"
    prefix: openartifact-blob-v1
    maxBlobBytes: "1073741824"
    maxLocalBytes: "4294967296"
    concurrentJobs: "30"
    concurrentPublishers: "1"
```

The same settings can be supplied with `STORAGE_BACKEND`, `STORAGE_PATH`, and
comma-separated `STORAGE_OPTIONS`. The directory must be private to this job.
Upload and download spools share its filesystem so installation can link the
verified file into place. Remove the directory when the job ends.

Reads try the local store first. A remote hit is verified and saved locally;
concurrent requests for the same digest share the fill. Later reads and ranges
use the local copy. A remote miss, corrupt object, expired grant, or unavailable
service becomes a local miss so the normal repository proxy can refetch the
package. New downloads and metadata-worker output are writable locally even when
`publish` is false. Local health remains healthy during a cache outage. A separate startup diagnostic reports remote authorization failures.

`publish: "false"` controls remote writes, **not upstream network access**. For
strict offline CI, deny upstream egress separately. An internal Docker network
that previously reached GitHub through the S3 adapter must instead have an
allowlisted route to the Actions results host and its signed blob-storage hosts.
For example, a host-managed CONNECT proxy can permit those destinations while
denying package registries; set `HTTPS_PROXY` only in the trusted server. Do not
open unrestricted egress and assume the storage setting enforces offline mode.
Container clients also still need their normal registry endpoint configuration.

## Supply job credentials

Pass the job's `ACTIONS_RESULTS_URL` and runtime token to the trusted server.
These are runner-provided credentials, not `GITHUB_TOKEN`, a PAT, or an OIDC token.
JavaScript actions receive them; ordinary shell steps may not.

Prefer an owner-only file mounted into the server and set
`ACTIONS_RUNTIME_TOKEN_FILE` to its path. It takes precedence over
`ACTIONS_RUNTIME_TOKEN`; the file must be regular with no group/other access.
This avoids exposing the token through the container's environment configuration.
Anyone controlling the Docker daemon can still inspect container files, so never
share that control with untrusted package build processes. Do not log tokens,
embed them in images, or upload them as artifacts.
`publish: "false"` is client policy, not a reduction of the token's permissions;
the job and container boundary must protect the runtime grant.

Only operator configuration can enable this backend. Database/admin-API storage
backends cannot consume the server's runtime grant; explicit `storage.endpoint`
overrides are rejected. HTTPS is required for the results service and signed
object transfers. Redirects are refused and the runtime bearer is never sent to
an object-storage URL. The token expires with the job. GitHub Enterprise Server's
legacy cache protocol is not supported.

## Publish from a trusted job

Set `publish: "true"` only in an intended publisher. Each `Put` commits locally
and enqueues publication without waiting for GitHub or using the request's
cancellation context. Choose when queued blobs are uploaded:

- `publishMode: "on-close"` (default): keep writes local during the job, then
  upload pending blobs when the server shuts down gracefully. Embedders can
  explicitly call `Flush(ctx)` at the end of their work.
- `publishMode: "immediate"`: start uploading each verified blob in the
  background as soon as it is stored locally, making it available to other jobs
  before this job finishes. No additional GitHub Actions step is needed per blob.

Both modes require `publish: "true"`. Setting a publication mode alone does not
enable remote writes. For example, a trusted job can configure:

```yaml
storage:
  type: github-actions
  path: /tmp/openartifact-job-blobs
  options:
    publish: "true"
    publishMode: "immediate"
```

In immediate mode, one background worker uploads each new blob as soon as it is
stored locally and retries a failed blob every 30 seconds. Writes that arrive
while a blob is waiting for its retry do not trigger an earlier one. A blob gets
at most three failed attempts per job (the first upload plus two retries, so
about a minute of outage); after that it is not retried again, not even at
shutdown, and is reported as unpublished. An attempt cut short by shutdown or by
a cancelled `Flush` context is not counted. Digest mismatches and oversized
objects stop retrying immediately and remain reported as failures. The local bytes remain available after a cache
failure, reservation conflict, or client disconnect.

The server starts and stops the immediate worker automatically. Existing local blobs are
queued at startup, and new local writes join the same publication state. Shutdown
attempts the remaining eligible entries within a bounded flush window and logs
an explicit warning if any are still unpublished. Existing remote entries are
verified by digest before publication is reported as successful. Treat an
incomplete-publication warning as a failed warm-up when later offline jobs depend
on it. Give publisher jobs a directory containing only data that may be shared
through the repository's cache.

Go callers embedding the store must call `StartPublisher` to enable the selected
mode and `ClosePublisher(ctx)` at the end of the job. The start call is a no-op in
on-close mode; closing still flushes its queue. `Publish(ctx, digest)` confirms a single entry;
`Flush(ctx)` attempts pending eligible blobs and returns an error on incomplete
publication. A dedicated publisher can make that error fail its job. These
operations are independent of package client requests.

Publication reserves an immutable entry, uploads bounded Azure blocks, and
finalizes the entry. Transient service throttling and server errors are retried
with bounded waits. Reservations cannot be aborted by this runtime protocol;
if another upload is unfinished, retain the local data and retry publication
later. The backend provides no distributed lock around upstream downloads.

The default `concurrentJobs` is 1. Set it to the maximum number of simultaneous
jobs sharing this repository's cache, consistently across those jobs. Each
process reserves a share of 1,200 lookup RPCs per minute. `concurrentPublishers`
separately divides the 150 write RPCs per minute and defaults to `concurrentJobs`;
set it to 1 when one publisher serves many readers, or to the maximum simultaneous
writers when main jobs publish independently. Creation and finalization each
consume a write slot. Canceled waits release their rate reservations; lookup waits
are bounded to keep cache outages from blocking local refill. Other cache users
also consume repository limits. Warming common objects before a large matrix avoids
duplicate upstream downloads and publication contention.

Reader jobs should normally leave publication off: PR-scoped entries use the
same repository storage quota and can displace shared main-branch entries.
GitHub enforces ref visibility; knowing a PR's key does not allow main to restore
or promote it. Only publish data suitable for all eligible cache readers.

## Layout, limits, and deletion

Each remote key is `<prefix>-<sha256>`. A fixed backend-specific version identifies
raw bytes independently of OS, workspace paths, and compression tools. These are
not `actions/cache` tar archives. Existing adapter-produced archives must be
republished; this backend does not read the previous archive format.

The per-object remote limit defaults to 1 GiB (`maxBlobBytes`, up to 5 GiB).
`maxLocalBytes` defaults to 4 GiB and accounts for local blob payloads plus active
local writes in progress; metadata and resumable-upload scratch files are additional
overhead. A fill uses one payload reservation, and publication reads the existing
local file without allocating another copy. If the budget is exhausted,
the operation fails explicitly and incomplete spools are removed. Local files
are not silently evicted while PostgreSQL may still reference them.

Deletion removes the local blob and shadows its remote entry for the rest of the
job. A later local `Put` can restore it. It does not erase the GitHub cache entry.
GitHub retention and cache-management tools handle remote cleanup; a quarantine
or takedown that requires erasing published bytes needs those tools too. `List`
returns `ErrListNotSupported`, because the runtime API cannot enumerate the full
remote store. Presigned downloads are disabled so reads stay on the verified path.
Use a durable backend for hosted packages, backups, or mandatory physical deletion.

## Verify the real service

The native-cache workflow publishes in one job, then restores with a fresh token
and empty local storage in a second job. It uses a fixed fixture larger than one
upload block, so reruns do not accumulate random cache entries. The opt-in Go
integration test can also be run from a JavaScript action's environment:

```sh
OPENARTIFACT_TEST_GITHUB_CACHE=1 \
  go test -tags=integration ./internal/storage -run '^TestGitHubActionsLive$' -v
```

Set `OPENARTIFACT_TEST_GITHUB_CACHE_MODE=publish` or `read` for the separate jobs;
leave it unset for both phases in one job. No runtime API call deletes the fixture.
