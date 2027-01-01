-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The homebrew format (proxy repositories of Homebrew's index and bottles) joins
-- the repositories.format list (added NOT VALID; validated in
-- 080_homebrew_validate.no_tx.sql). It keeps everything in the proxy cache.
SET LOCAL lock_timeout = '10s';

ALTER TABLE public.repositories DROP CONSTRAINT chk_repo_format;
ALTER TABLE public.repositories ADD CONSTRAINT chk_repo_format CHECK (format IN ('rpm', 'deb', 'maven', 'npm', 'docker', 'helm', 'pypi', 'nuget', 'go', 'cargo', 'composer', 'rubygems', 'raw', 'conda', 'conan', 'ivy', 'sbt', 'terraform', 'apk', 'pacman', 'nix', 'ansible', 'huggingface', 'cocoapods', 'cran', 'gitlfs', 'p2', 'pub', 'swift', 'xbps', 'homebrew')) NOT VALID;

COMMENT ON COLUMN public.repositories.format IS 'Package format: rpm, deb, maven, npm, docker, helm, pypi, nuget, go, cargo, composer, rubygems, raw, conda, conan, ivy, sbt, terraform, apk, pacman, nix, ansible, huggingface, cocoapods, cran, gitlfs, p2, pub, swift, xbps, homebrew. Constrained by chk_repo_format.';
