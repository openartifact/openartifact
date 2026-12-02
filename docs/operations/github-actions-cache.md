<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Use GitHub Actions Cache for CI blobs

Use `github-actions` when a short-lived OpenArtifact server in a GitHub Actions
job should read or publish public dependency blobs without an S3 adapter. The
server talks directly to Actions Cache v2. No Node cache process, S3-compatible
HTTP adapter, AWS credentials, or OIDC token is required for blob access.

PostgreSQL still holds repositories, paths, tags, and other metadata. This backend
does not publish or restore that database. Provision repositories and restore
their metadata separately before expecting a fresh server to resolve cached
packages. Container clients still need their usual registry endpoint configuration.

## Configure the server

```yaml
storage:
  type: github-actions
  spoolPath: /tmp/openartifact-spool
  options:
    prefix: openartifact-blob-v1
    readOnly: "true"
    maxBlobBytes: "1073741824"
```

Or use:

```sh
export STORAGE_BACKEND=github-actions
export STORAGE_SPOOL_PATH=/tmp/openartifact-spool
export STORAGE_OPTIONS=prefix=openartifact-blob-v1,readOnly=true,maxBlobBytes=1073741824
```

Pass the job's `ACTIONS_RESULTS_URL` and `ACTIONS_RUNTIME_TOKEN` to the server
process. They are runner-provided runtime credentials, not `GITHUB_TOKEN`, a PAT,
or a GitHub OIDC token. JavaScript actions receive them in their process
environment; do not assume they are exported to ordinary shell steps. When
starting a container from a JavaScript action, pass these environment variables
only to the trusted OpenArtifact container. Do not log them, embed them in an
image, write them to an artifact, or pass them to package build processes.

Only operator configuration can enable this backend. Database/admin-API storage
backends cannot consume the server's job credentials, and `storage.endpoint`
overrides are rejected. Both the cache API and signed object transfers require
HTTPS. Redirects are refused; the runtime bearer is sent only to the configured
cache API, never to the object download/upload URL.

GitHub Enterprise Server's legacy cache API is not supported. Runtime tokens
expire with the job; this backend is unsuitable for a long-running server.

## Publish each blob as it arrives

Set `readOnly: "false"` for a job allowed to publish. `Put`:

1. Spools the complete blob and verifies its SHA-256.
2. Reuses an existing entry only after verifying its contents.
3. Reserves an immutable cache entry, uploads bounded blocks, and finalizes it.
4. Returns success only after publication completes.

Other jobs in an allowed ref scope can restore the entry immediately after
finalization. No end-of-job cache-save step is necessary. Concurrent writers that
lose a reservation can reuse the winner only after its bytes are available and
verified; an unfinished reservation remains an error and can be retried by the caller.

The key is `<prefix>-<sha256>`. A fixed, backend-specific version identifies the
raw-byte format independently of OS, workspace path, compression programs, or
architecture. These are **not** `actions/cache` tar archives. Existing archives
created by a Node/S3 adapter must be republished; changing `prefix` starts an
independent namespace.

Reads restore only the requested blob, to a temporary file. The server verifies
the entire SHA-256 before serving bytes, including range requests. It removes the
file when the reader closes. `maxBlobBytes` bounds each spool and defaults to
1 GiB; configure 1 byte through 5 GiB. Allow enough disk for concurrent transfers.
Only content identity and size are returned as blob metadata; repository metadata
belongs in PostgreSQL.

## Scope, eviction, and failure behavior

- GitHub controls cache visibility by repository/ref. Main-branch entries can be
  read by eligible PR jobs; a PR-scoped entry cannot be promoted merely by knowing
  its key. A trusted job must republish it in its own scope.
- Store only data appropriate for everyone who can read the cache. A namespace
  prefix is not an authorization boundary.
- Independent runners can all miss and fetch the same upstream dependency.
  This backend does not provide a distributed download lock. Warm common objects
  before a large matrix to reduce duplicate downloads.
- GitHub can evict a blob while its database row still exists. Missing cache
  entries return `ErrBlobNotFound`; API authorization failures and corruption
  remain errors. Configure/test repository refill behavior separately, or
  repopulate the cache before strict offline runs.
- Cache quotas and rate limits apply across the repository. Bound job and client
  concurrency; failed uploads and API rate limits fail the operation rather than
  reporting a successful publication. Callers can retry.
- Listing and physical deletion are unsupported by the runtime API. `List`
  returns `ErrListNotSupported`; `Delete` returns `ErrGitHubCacheDelete`, so a
  deletion worker will not falsely acknowledge removal. Use GitHub's retention
  or cache-management tools for physical cleanup. Do not use this backend for
  durable hosted packages, backup, mandatory deletion, or storage tiering.
- Presigned downloads are disabled because they would bypass digest verification.

## Verify against the real service

The opt-in integration test uses only its current job's cache credentials. Run
it from a JavaScript action that passes its environment to the Go process:

```sh
OPENARTIFACT_TEST_GITHUB_CACHE=1 \
  go test -tags=integration ./internal/storage -run '^TestGitHubActionsLive$' -v
```

It publishes an isolated test blob, opens a new read-only backend, and verifies a
complete read and a range. It does not delete the test cache entry: the runtime
API cannot do so. GitHub will expire it normally.
