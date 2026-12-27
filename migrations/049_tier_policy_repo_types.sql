-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Storage tier policies can select repositories by type and exclude some by
-- name. The defaults leave existing policies unchanged.
ALTER TABLE public.storage_policies
    ADD COLUMN repo_types text[] DEFAULT '{}'::text[] NOT NULL,
    ADD COLUMN exclude_repo_glob text,
    ADD CONSTRAINT chk_storage_policy_repo_types CHECK (repo_types <@ ARRAY['hosted'::text, 'proxy'::text]);
