-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The xbps format (Void Linux) joins the repositories.format list (added NOT
-- VALID; validated in 046_xbps_validate.no_tx.sql). Its packages live in the
-- generic package tables; the only table it adds holds the RSA key that signs
-- the packages of a hosted repository.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.repositories DROP CONSTRAINT chk_repo_format;
ALTER TABLE public.repositories ADD CONSTRAINT chk_repo_format CHECK (format IN ('rpm', 'deb', 'maven', 'npm', 'docker', 'helm', 'pypi', 'nuget', 'go', 'cargo', 'composer', 'rubygems', 'raw', 'conda', 'conan', 'ivy', 'sbt', 'terraform', 'apk', 'pacman', 'nix', 'ansible', 'huggingface', 'cocoapods', 'cran', 'gitlfs', 'p2', 'pub', 'swift', 'xbps')) NOT VALID;

COMMENT ON COLUMN public.repositories.format IS 'Package format: rpm, deb, maven, npm, docker, helm, pypi, nuget, go, cargo, composer, rubygems, raw, conda, conan, ivy, sbt, terraform, apk, pacman, nix, ansible, huggingface, cocoapods, cran, gitlfs, p2, pub, swift, xbps. Constrained by chk_repo_format.';

CREATE TABLE public.xbps_signing_keys (
    repository_id uuid NOT NULL,
    fingerprint text NOT NULL,
    public_key text NOT NULL,
    private_key bytea NOT NULL,
    created_by text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT xbps_signing_keys_pkey PRIMARY KEY (repository_id),
    CONSTRAINT xbps_signing_keys_repo_id_fkey FOREIGN KEY (repository_id) REFERENCES public.repositories(id) ON DELETE CASCADE
);

COMMENT ON TABLE public.xbps_signing_keys IS 'XBPS repository package signing keys; private_key is sealed with internal/crypto.';

CREATE TRIGGER update_xbps_signing_keys_updated_at BEFORE UPDATE ON public.xbps_signing_keys FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();
