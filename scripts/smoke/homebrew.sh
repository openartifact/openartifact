#!/usr/bin/env bash
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# homebrew: a proxy repository of Homebrew's package index and bottles (no hosted
# or group repositories exist for this format). `brew install` of a small formula
# takes its bottle from the proxy only, and the index is fetched through the proxy
# by hand as well, because brew falls back to formulae.brew.sh on its own.
# The publish phase is the first install (it fills the proxy cache), the install
# phase a second one in a fresh Homebrew cache.
# The repository is public: brew sends no credentials for the index.
# Image: HOMEBREW_IMAGE (default ghcr.io/homebrew/brew:latest).
# Needs Internet access for the server (formulae.brew.sh, ghcr.io).
# Usage: OA_TOKEN=... scripts/smoke/homebrew.sh [URL]
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
SMOKE_REPO_BODY='{"repo_type":"proxy","public":true}'
SMOKE_SHELL=bash
smoke_init homebrew ghcr.io/homebrew/brew:latest "$@"

smoke_run "$(cat <<'SCRIPT'
set -eu
export HOMEBREW_NO_ANALYTICS=1 HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ENV_HINTS=1
export HOMEBREW_API_DOMAIN="$OA_URL/repos/$REPO/api"
export HOMEBREW_ARTIFACT_DOMAIN="$OA_URL/repos/$REPO" HOMEBREW_ARTIFACT_DOMAIN_NO_FALLBACK=1
export HOMEBREW_DOCKER_REGISTRY_TOKEN="$OA_TOKEN"
brew --version
tag=x86_64_linux
[ "$(uname -m)" != aarch64 ] || tag=arm64_linux
curl -fsS -o /tmp/index.json "$HOMEBREW_API_DOMAIN/internal/packages.$tag.jws.json"
grep -q '"signatures"' /tmp/index.json
install_hello() { # install_hello CACHE: install from an empty Homebrew cache
  HOMEBREW_CACHE="$1" brew install hello
  "$(brew --prefix)/bin/hello" | grep -q 'Hello, world'
  brew uninstall hello
}
[ "$SMOKE_MODE" = install ] || install_hello /tmp/cache1
[ "$SMOKE_MODE" = publish ] || install_hello /tmp/cache2
SCRIPT
)"
