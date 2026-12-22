-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- group_package_owners.sha256: the checksum the group's published index lists
-- for the file. A generation that adds one Debian distribution to a group
-- keeps the owners of the distributions already published, and needs the
-- checksum to tell whether another member offers the same file. NULL: written
-- before this column existed; the next full generation of the group fills it.
--
-- A nullable column without a default is a catalog-only change: the table is
-- not rewritten.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.group_package_owners ADD COLUMN sha256 text;

-- A worker of the previous release moves a path to another member without
-- knowing the column: the checksum then describes the old member's file, so a
-- member change clears it unless the writer stores checksums. A writer that
-- does sets openartifact.owner_sha256 = 'on' in its transaction, so a
-- checksum it writes unchanged with a new member (A/X to B/X) is kept.
CREATE FUNCTION public.group_package_owners_clear_sha256() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.member_repo_id IS DISTINCT FROM OLD.member_repo_id
       AND NEW.sha256 IS NOT DISTINCT FROM OLD.sha256
       AND current_setting('openartifact.owner_sha256', true) IS DISTINCT FROM 'on' THEN
        NEW.sha256 := NULL;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER group_package_owners_clear_sha256
    BEFORE UPDATE OF member_repo_id ON public.group_package_owners
    FOR EACH ROW EXECUTE FUNCTION public.group_package_owners_clear_sha256();

COMMENT ON COLUMN public.group_package_owners.sha256 IS 'SHA-256 the published group index lists for the file; NULL when written before the column existed';
