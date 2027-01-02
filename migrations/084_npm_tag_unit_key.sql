-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A promotion that gave an npm package its first "latest" tag wrote the tag
-- without the unit_key federation replicates a dist-tag under, so the members
-- pulling the repository never got it. Such tags get their key here.
SET LOCAL lock_timeout = '5s';

-- A tag that had no unit_key was never in the change log: when it gets one it
-- is logged like a new tag, not as a move away from a unit without a name.
CREATE OR REPLACE FUNCTION public.federation_trg_package_tags() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    o jsonb;
    n jsonb;
    v_repo uuid;
BEGIN
    SELECT repository_id INTO v_repo
      FROM packages WHERE id = CASE WHEN TG_OP = 'DELETE' THEN OLD.package_id ELSE NEW.package_id END;

    IF v_repo IS NULL OR NOT federation_active(v_repo)
       OR (CASE WHEN TG_OP = 'DELETE' THEN OLD.unit_key ELSE NEW.unit_key END) IS NULL THEN
        RETURN NULL;
    END IF;

    IF TG_OP <> 'INSERT' AND OLD.unit_key IS NOT NULL THEN o := to_jsonb(OLD); END IF;
    IF TG_OP <> 'DELETE' THEN n := to_jsonb(NEW); END IF;

    PERFORM federation_capture(v_repo, TG_OP, 'ref',
        CASE WHEN o IS NULL THEN NULL ELSE OLD.unit_key END,
        CASE WHEN n IS NULL THEN NULL ELSE NEW.unit_key END,
        o, n,
        o->>'version', n->>'version',
        '{updated_at}'::text[]);

    RETURN NULL;
END
$$;

UPDATE public.package_tags t
   SET unit_key = p.name || '#' || t.tag
  FROM public.packages p
 WHERE p.id = t.package_id AND p.format = 'npm' AND t.unit_key IS NULL;
