-- name: CreateIssueConnector :one
INSERT INTO issue_connectors (repository_id, name, kind, enabled, base_url, project, issue_type, close_transition,
                              username, credentials_enc, labels, min_severity, max_retries)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING id, created_at, updated_at;

-- name: GetIssueConnector :one
SELECT id, COALESCE(repository_id::text, '') AS repository_id, name, kind, enabled, base_url, project, issue_type,
       close_transition, username, credentials_enc, labels, min_severity, max_retries, created_at, updated_at
FROM issue_connectors WHERE id = $1;

-- name: ListIssueConnectors :many
SELECT id, COALESCE(repository_id::text, '') AS repository_id, name, kind, enabled, base_url, project, issue_type,
       close_transition, username, credentials_enc, labels, min_severity, max_retries, created_at, updated_at
FROM issue_connectors ORDER BY created_at DESC, id;

-- name: ListEnabledIssueConnectorsForRepo :many
SELECT id, COALESCE(repository_id::text, '') AS repository_id, name, kind, enabled, base_url, project, issue_type,
       close_transition, username, credentials_enc, labels, min_severity, max_retries, created_at, updated_at
FROM issue_connectors
WHERE enabled = true AND (repository_id = sqlc.arg(repository_id) OR repository_id IS NULL)
ORDER BY created_at, id;

-- name: PatchIssueConnector :one
-- Column-wise edit: a NULL argument leaves the stored value alone; the credential is only written when set_credentials is true.
UPDATE issue_connectors SET
       name = COALESCE(sqlc.narg(name), name),
       enabled = COALESCE(sqlc.narg(enabled), enabled),
       base_url = COALESCE(sqlc.narg(base_url), base_url),
       issue_type = COALESCE(sqlc.narg(issue_type), issue_type),
       close_transition = COALESCE(sqlc.narg(close_transition), close_transition),
       username = COALESCE(sqlc.narg(username), username),
       credentials_enc = CASE WHEN sqlc.arg(set_credentials)::bool THEN sqlc.arg(credentials_enc)::text ELSE credentials_enc END,
       labels = COALESCE(sqlc.narg(labels)::text[], labels),
       min_severity = COALESCE(sqlc.narg(min_severity), min_severity),
       max_retries = COALESCE(sqlc.narg(max_retries)::int, max_retries),
       updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING id, COALESCE(repository_id::text, '') AS repository_id, name, kind, enabled, base_url, project, issue_type,
          close_transition, username, credentials_enc, labels, min_severity, max_retries, created_at, updated_at;

-- name: DeleteIssueConnector :execrows
DELETE FROM issue_connectors WHERE id = $1;

-- name: UpsertOpenIssueLink :exec
-- Records that a finding is present. The snapshot is always refreshed. A link
-- that already wants its issue open is otherwise left alone (its retries, its
-- backoff and a claim in flight are not disturbed by a rescan); a link that
-- wanted it closed is open again: synced if the issue was never closed, else
-- queued for a new issue.
INSERT INTO issue_links (connector_id, repository_id, artifact_id, finding_key, finding)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (connector_id, repository_id, artifact_id, finding_key) DO UPDATE SET
    finding = EXCLUDED.finding,
    status = CASE WHEN issue_links.desired_state = 'open' THEN issue_links.status
                  WHEN issue_links.synced_state = 'open' THEN 'synced' ELSE 'pending' END,
    attempts = CASE WHEN issue_links.desired_state = 'open' THEN issue_links.attempts ELSE 0 END,
    next_attempt_at = CASE WHEN issue_links.desired_state = 'open' OR issue_links.synced_state = 'open'
                           THEN issue_links.next_attempt_at ELSE now() END,
    last_error = CASE WHEN issue_links.desired_state = 'open' THEN issue_links.last_error ELSE '' END,
    desired_state = 'open',
    updated_at = now();

-- name: CloseResolvedIssueLinks :execrows
-- Queues the closing of the issues of findings an artifact no longer has. A
-- link that never got an issue has nothing to close.
UPDATE issue_links SET
       desired_state = 'closed',
       status = CASE WHEN synced_state = 'open' THEN 'pending' ELSE 'synced' END,
       attempts = 0,
       next_attempt_at = now(),
       last_error = '',
       updated_at = now()
WHERE connector_id = sqlc.arg(connector_id)
  AND repository_id = sqlc.arg(repository_id)
  AND artifact_id = sqlc.arg(artifact_id)
  AND desired_state = 'open'
  AND NOT (finding_key = ANY(sqlc.arg(present_keys)::text[]));

-- name: ClaimDueIssueLinks :many
-- Claims due links of enabled connectors by pushing next_attempt_at to the end
-- of the lease; FOR UPDATE SKIP LOCKED lets several server instances poll the
-- same table without receiving the same row, and a claim that is never
-- completed becomes due again once the lease expires.
UPDATE issue_links
SET next_attempt_at = now() + make_interval(secs => sqlc.arg(lease_seconds)::float8), updated_at = now()
WHERE id IN (
    SELECT l.id FROM issue_links l
    JOIN issue_connectors c ON c.id = l.connector_id AND c.enabled
    WHERE l.status = 'pending' AND l.next_attempt_at <= now()
    ORDER BY l.next_attempt_at ASC
    LIMIT sqlc.arg(batch_size)::int
    FOR UPDATE OF l SKIP LOCKED
)
RETURNING id, connector_id, repository_id, artifact_id, finding_key, finding, desired_state, synced_state, status,
          attempts, next_attempt_at, last_error, external_key, external_url, last_synced_at, created_at, updated_at;

-- name: UpdateIssueLinkResult :exec
-- Records the outcome of an attempt. After a success the link is synced only if
-- the tracker now holds what is wanted: a finding that appeared or resolved
-- during the attempt leaves it pending and due at once. A failure keeps the
-- state the tracker was in and sets failure_status (pending to retry at
-- next_attempt_at, failed when the attempts ran out).
UPDATE issue_links SET
       synced_state = CASE WHEN sqlc.arg(ok)::bool THEN sqlc.arg(new_state)::text ELSE synced_state END,
       status = CASE WHEN NOT sqlc.arg(ok)::bool THEN sqlc.arg(failure_status)::text
                     WHEN desired_state = sqlc.arg(new_state)::text OR (desired_state = 'closed' AND sqlc.arg(new_state)::text = 'none') THEN 'synced'
                     ELSE 'pending' END,
       attempts = CASE WHEN sqlc.arg(ok)::bool THEN 0 ELSE sqlc.arg(attempts)::int END,
       next_attempt_at = CASE WHEN sqlc.arg(ok)::bool THEN now() ELSE sqlc.arg(next_attempt_at)::timestamptz END,
       last_error = sqlc.arg(last_error)::text,
       external_key = CASE WHEN sqlc.arg(ok)::bool THEN sqlc.arg(external_key)::text ELSE external_key END,
       external_url = CASE WHEN sqlc.arg(ok)::bool THEN sqlc.arg(external_url)::text ELSE external_url END,
       last_synced_at = CASE WHEN sqlc.arg(ok)::bool THEN now() ELSE last_synced_at END,
       updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ListIssueLinks :many
SELECT id, connector_id, repository_id, artifact_id, finding_key, finding, desired_state, synced_state, status,
       attempts, next_attempt_at, last_error, external_key, external_url, last_synced_at, created_at, updated_at
FROM issue_links
WHERE connector_id = sqlc.arg(connector_id) AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)::text)
ORDER BY updated_at DESC, id
LIMIT sqlc.arg(row_limit)::int;

-- name: CountIssueLinksByStatus :many
SELECT status, count(*)::bigint AS n FROM issue_links WHERE connector_id = $1 GROUP BY status;

-- name: RetryFailedIssueLinks :execrows
UPDATE issue_links SET status = 'pending', attempts = 0, next_attempt_at = now(), updated_at = now()
WHERE connector_id = $1 AND status = 'failed';
