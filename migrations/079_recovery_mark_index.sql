-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- recovery_mark (migration 012) looks for the queue row of the current
-- transaction before it writes one. The triggers pass TG_TABLE_NAME, whose type
-- name has the collation "C", and a function call takes over the collation of
-- its arguments: the comparison could not use the primary key, which has the
-- default collation, and every mark read the whole queue. A transaction that
-- changes many rows (deleting, purging or restoring a repository) fills the
-- queue itself, so its cost grew with the square of the number of rows.
--
-- The explicit collation makes the primary key usable. The planner setting is
-- needed too: the queue is empty most of the time, a plan made then prefers the
-- scan, and the session keeps that plan while the queue grows.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION public.recovery_mark(p_table text, p_key text) RETURNS void
    LANGUAGE plpgsql
    SET enable_seqscan TO off
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM recovery_dirty
        WHERE table_name = p_table COLLATE "default" AND row_key = p_key COLLATE "default"
          AND xmin = pg_current_xact_id()::xid
    ) THEN
        RETURN;
    END IF;

    INSERT INTO recovery_dirty (table_name, row_key) VALUES (p_table, p_key)
    ON CONFLICT (table_name, row_key)
    DO UPDATE SET seq = nextval('recovery_dirty_seq'), marked_at = now(), retry_at = NULL;
END
$$;
