-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Group repositories only: answer an anonymous 404 with a 401 challenge when a
-- member was left out because anonymous callers may not read it. Off for every
-- existing group.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repositories
    ADD COLUMN login_challenge boolean NOT NULL DEFAULT false;

COMMENT ON COLUMN public.repositories.login_challenge IS 'Groups only: answer an anonymous 404 with 401 when a member is not readable anonymously.';
