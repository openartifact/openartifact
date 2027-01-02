#!/usr/bin/env bash
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# xbps: xbps-create builds a package, PUT stores it, xbps-install installs it
# from the generated and signed <arch>-repodata. The server needs
# OPENARTIFACT_SECRET_KEY: without it the index is unsigned and xbps refuses it.
# Image: XBPS_IMAGE (default ghcr.io/void-linux/void-glibc).
# Usage: OA_TOKEN=... scripts/smoke/xbps.sh [URL]
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
smoke_init xbps ghcr.io/void-linux/void-glibc "$@"

smoke_run "$(cat <<'SCRIPT'
set -eu
xbps-install --version
xbps-install -Syu xbps >/dev/null 2>&1 || true
xbps-install -Sy curl >/dev/null
arch=$(uname -m)
pkgver="$PKG-${VERSION}_1"
[ "$SMOKE_MODE" = install ] || {
  mkdir -p /tmp/root/usr/bin
  printf '#!/bin/sh\necho %s\n' "$PKG" > "/tmp/root/usr/bin/$PKG"
  chmod 755 "/tmp/root/usr/bin/$PKG"
  cd /tmp
  xbps-create -A "$arch" -n "$pkgver" -s 'smoke "test" package' -l MIT /tmp/root >/dev/null
  f="$pkgver.$arch.xbps"
  [ -f "$f" ] || { echo "xbps-create produced nothing"; ls; exit 1; }
  curl -fsS -T "$f" -H "Authorization: Bearer $OA_TOKEN" "$OA_URL/repos/xbps/$REPO/$f" >/dev/null
}
[ "$SMOKE_MODE" = publish ] || {
  cred="smoke:${OA_TOKEN}"
  echo "repository=${OA_URL%%://*}://$cred@${OA_URL#*://}/repos/xbps/$REPO" > /etc/xbps.d/10-openartifact.conf
  i=0
  # -y does not answer the key import question: it reads the terminal
  until { yes | xbps-install -S >/dev/null 2>&1; } && xbps-query -R "$PKG" >/dev/null 2>&1; do
    i=$((i+1)); [ $i -lt 30 ] || { echo "package never appeared in the xbps index"; yes | xbps-install -S; exit 1; }; sleep 1
  done
  xbps-install -y "$PKG" >/dev/null
  [ "$("$PKG")" = "$PKG" ]
  xbps-query "$PKG" | grep -q "pkgver: $pkgver"
}
SCRIPT
)"
