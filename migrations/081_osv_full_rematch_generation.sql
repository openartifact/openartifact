-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Track explicit full re-match requests independently of import dirtiness.
SET LOCAL lock_timeout = '5s';
ALTER TABLE osv_mirror_state
    ADD COLUMN full_rematch_generation bigint NOT NULL DEFAULT 0,
    ADD COLUMN full_rematch_completed bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_osv_rematch_generation CHECK (
        full_rematch_completed >= 0 AND full_rematch_generation >= full_rematch_completed
    );
