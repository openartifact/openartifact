-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- recovery_mark (migration 012) looked for the queue row of the current
-- transaction with a SELECT before the upsert. The triggers pass TG_TABLE_NAME,
-- whose type name has the collation "C", and a function call takes over the
-- collation of its arguments: the comparison could not use the primary key,
-- which has the default collation, and every mark read the whole queue. A
-- transaction that changes many rows (deleting, purging or restoring a
-- repository) fills the queue itself, so its cost grew with the square of the
-- number of rows.
--
-- The upsert finds the row through the primary key whatever the collation, so
-- the test moves into it. As before, only the first mark of a row per
-- transaction writes: a queue row this transaction wrote keeps its tuple and seq.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION public.recovery_mark(p_table text, p_key text) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    INSERT INTO recovery_dirty AS q (table_name, row_key) VALUES (p_table, p_key)
    ON CONFLICT (table_name, row_key)
    DO UPDATE SET seq = nextval('recovery_dirty_seq'), marked_at = now(), retry_at = NULL
    WHERE q.xmin IS DISTINCT FROM pg_current_xact_id()::xid;
END
$$;
