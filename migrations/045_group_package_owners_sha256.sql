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

COMMENT ON COLUMN public.group_package_owners.sha256 IS 'SHA-256 the published group index lists for the file; NULL when written before the column existed';
