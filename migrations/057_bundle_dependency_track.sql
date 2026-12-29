-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Release bundles in Dependency-Track: the CycloneDX document attached to a
-- draft bundle, and the record of the last push of a bundle. Both go with their
-- bundle. The audit action list is widened in the same file (validated in
-- 057_bundle_dependency_track_validate.no_tx.sql).
SET LOCAL lock_timeout = '5s';

CREATE TABLE release_bundle_boms (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    bundle_id    uuid        NOT NULL UNIQUE REFERENCES release_bundles(id) ON DELETE CASCADE,
    blob_id      uuid        NOT NULL REFERENCES blobs(id) ON DELETE RESTRICT,
    spec_version text        NOT NULL,
    components   integer     NOT NULL DEFAULT 0,
    uploaded_by  text        NOT NULL DEFAULT '',
    uploaded_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_release_bundle_boms_blob ON release_bundle_boms (blob_id);

CREATE TRIGGER recovery_journal AFTER INSERT OR DELETE OR UPDATE ON public.release_bundle_boms
    FOR EACH ROW EXECUTE FUNCTION public.recovery_trg_id();

CREATE TABLE release_bundle_dependency_track_pushes (
    bundle_id       uuid        PRIMARY KEY REFERENCES release_bundles(id) ON DELETE CASCADE,
    state           text        NOT NULL,
    detail          text        NOT NULL DEFAULT '',
    project_uuid    text        NOT NULL DEFAULT '',
    project_name    text        NOT NULL DEFAULT '',
    project_version text        NOT NULL DEFAULT '',
    components      integer     NOT NULL DEFAULT 0,
    latest          boolean     NOT NULL DEFAULT false,
    bom_pushed_at   timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE audit_logs DROP CONSTRAINT chk_audit_action;
ALTER TABLE audit_logs ADD CONSTRAINT chk_audit_action CHECK (action IN (
    -- Artifact lifecycle
    'artifact.uploaded', 'artifact.downloaded', 'artifact.deleted', 'artifact.moved', 'artifact.copied',
    'artifact.promoted', 'artifact.quarantined', 'artifact.released',
    'artifact.restored', 'artifact.purged',
    -- Repository management
    'repository.created', 'repository.updated', 'repository.deleted',
    'repository.blocked', 'repository.unblocked',
    'repository.restored', 'repository.purged',
    -- Auth events
    'auth.login', 'auth.logout', 'auth.login_failed', 'auth.token_created',
    'auth.token_revoked', 'auth.password_changed', 'auth.sso_login',
    'auth.token_validate',
    -- Permission management
    'permission.target_created', 'permission.target_updated', 'permission.target_deleted',
    'permission.assigned', 'permission.revoked',
    -- Organization management (legacy, never emitted)
    'org.created', 'org.updated', 'org.deleted',
    'org.member_added', 'org.member_removed', 'org.member_role_changed',
    -- Project management
    'project.created', 'project.updated', 'project.deleted',
    'project.policy_changed', 'project.quota_changed',
    'project.member_added', 'project.member_removed', 'project.member_role_changed',
    'project.group_added', 'project.group_removed', 'project.group_role_changed',
    'project.token_created', 'project.token_revoked',
    'project.repository_created', 'project.repository_deleted', 'project.repository_transferred',
    'project.cleanup_policy_changed',
    -- System configuration
    'system.setting_changed', 'system.storage_backend_changed',
    -- Security scanning
    'scan.vuln_detected', 'scan.vuln_resolved', 'scan.secret_detected', 'scan.quarantine_applied',
    -- Bundle/promotion
    'bundle.created', 'bundle.sealed', 'bundle.archived', 'bundle.promoted',
    -- HTTP audit
    'http.request',
    -- Admin-plane mutations
    'user.created', 'user.updated', 'user.disabled', 'user.deleted',
    'group.created', 'group.updated', 'group.deleted',
    'group.member_added', 'group.member_removed', 'group.members_set',
    'permission_target.created', 'permission_target.updated', 'permission_target.deleted',
    'permission_target.assigned', 'permission_target.unassigned',
    'sso_provider.created', 'sso_provider.updated', 'sso_provider.deleted',
    'token.created_for_user',
    -- GPG key management
    'gpg_key.created', 'gpg_key.deleted', 'gpg_key.activated', 'gpg_key.deactivated', 'gpg_key.exported',
    -- Backup and restore
    'backup.restore_started',
    -- Repository cleanup policies
    'cleanup.policy_changed', 'cleanup.run_started', 'cleanup.run_completed',
    -- Federation
    'federation.enabled_changed', 'federation.peer_created', 'federation.peer_updated',
    'federation.peer_deleted', 'federation.peer_resynced',
    'federation.token_created', 'federation.token_revoked',
    -- Integrations and policies
    'dependency_track.config_changed', 'license.policy_changed',
    -- Proxy curation rules (005_curation.sql; this list is cumulative, a
    -- rewrite of the constraint must keep every earlier migration's actions)
    'curation.rule_created', 'curation.rule_updated', 'curation.rule_deleted',
    -- Service accounts and CI OIDC trust policies (007_service_accounts_oidc.sql)
    'service_account.created', 'service_account.updated', 'service_account.deleted',
    'oidc_policy.created', 'oidc_policy.updated', 'oidc_policy.deleted',
    'auth.oidc_exchange', 'auth.oidc_exchange_failed',
    -- Required external checks of a release bundle (024_bundle_checks.sql)
    'bundle.check_reported',
    -- CSAF VEX feeds and federated VEX suggestions (027_vex_import.sql)
    'vex.feed_created', 'vex.feed_updated', 'vex.feed_deleted', 'vex.feed_synced',
    'vex.suggestion_accepted', 'vex.suggestion_dismissed',
    -- Release bundle BOMs and Dependency-Track pushes (057_bundle_dependency_track.sql)
    'bundle.bom_attached', 'bundle.bom_removed', 'bundle.dependency_track_push'
)) NOT VALID;
