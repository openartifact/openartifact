-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- npm proxy repositories can opt in to forwarding "npm audit" to their upstream
-- registry while the server has no advisory data of its own. Off by default:
-- the request names the packages of the caller's project.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN npm_audit_upstream boolean DEFAULT false NOT NULL,
    ADD CONSTRAINT repositories_npm_audit_upstream_check
        CHECK (NOT npm_audit_upstream OR (repo_type = 'proxy' AND format = 'npm'));

COMMENT ON COLUMN public.repositories.npm_audit_upstream IS 'npm proxy repositories only: npm audit is forwarded to the upstream registry while the OSV mirror has no npm data. Names of packages hosted on this server are not sent.';
