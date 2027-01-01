#!/usr/bin/env bash
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# kairos: the two setups of docs/integrations/kairos.md with luet, the package manager of Kairos, whose
# repositories are container images. The publish phase installs a small Kairos package through a docker proxy
# of quay.io, then copies that package and the luet index from the proxy into a hosted docker repository with
# crane. The install phase installs the package from the hosted repository alone, as an air-gapped site does.
# Both repositories are private, so luet has to log in.
# Image: KAIROS_IMAGE (default alpine:3; crane comes from apk, the newest luet from quay.io/luet/base).
# Needs Internet access for the server and the container (quay.io).
# Usage: OA_TOKEN=... scripts/smoke/kairos.sh [URL]
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
SMOKE_REPO_BODY='{"format":"docker"}'
smoke_init kairos docker.io/library/alpine:3 "$@"

SMOKE_REPO_PROXY="$SMOKE_REPO-quay"
if [ "$SMOKE_MODE" != install ]; then
	smoke_create_repo "$SMOKE_REPO_PROXY" docker '{"repo_type":"proxy","upstream_url":"https://quay.io"}'
fi

smoke_run "$(cat <<'SCRIPT'
set -eu
apk add -q --no-cache crane
case "$(uname -m)" in
(x86_64) arch=amd64 packages=kairos/packages ;;
(aarch64 | arm64) arch=arm64 packages=kairos/packages-arm64 ;;
(*) echo "no Kairos packages for $(uname -m)" >&2; exit 1 ;;
esac
crane export --platform "linux/$arch" quay.io/luet/base:latest - | tar -xf - -C / usr/bin/luet
luet --version

host="${OA_URL#*://}"
proxy="$host/$REPO_PROXY/$packages"
mirror="$host/$REPO/$packages"
package=static/grub-config # two small text files, the same on every architecture
file=etc/cos/grub.cfg

# install_from IMAGE DIR: installs the package from one luet repository into an empty root, with no cache
install_from() {
  mkdir -p "$2/root"
  (umask 077 && cat > "$2/luet.yaml" <<YAML
system:
  rootfs: $2/root
  database_path: /var/luet/db
  database_engine: boltdb
  pkgs_cache_path: $2/cache
repositories:
  - name: kairos
    type: docker
    enable: true
    urls: ["$1"]
    auth:
      username: smoke
      password: "$OA_TOKEN"
YAML
  )
  luet --config "$2/luet.yaml" install -y "$package"
  grep -q menuentry "$2/root/$file"
}

[ "$SMOKE_MODE" = install ] || {
  install_from "$proxy" /tmp/proxy

  # What an air-gapped site needs: the image of the package, then the index. repository.yaml names the other
  # index files, so it goes last.
  echo "$OA_TOKEN" | crane auth login "$host" -u smoke --password-stdin
  version="$(luet --config /tmp/proxy/luet.yaml search --installed "$package" -o json | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')"
  [ -n "$version" ]
  for tag in "grub-config-static-$version" tree.tar.gz repository.meta.yaml.tar repository.yaml; do
    crane copy --insecure "$proxy:$tag" "$mirror:$tag"
  done
}
[ "$SMOKE_MODE" = publish ] || {
  install_from "$mirror" /tmp/mirror
  [ "$SMOKE_MODE" = install ] || cmp "/tmp/proxy/root/$file" "/tmp/mirror/root/$file"
}
SCRIPT
)" -e REPO_PROXY="$SMOKE_REPO_PROXY"
