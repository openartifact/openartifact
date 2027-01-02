#!/bin/bash -eu
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

# Test of the flags `make docker-build` passes to docker, with `make -n` and a
# stub `docker`, so no Docker daemon is needed.
# Run from anywhere: scripts/docker-build-flags_test.sh (CI job `go`).

cd "$(dirname "$0")/.."
unset DOCKER_BUILD_FLAGS MAKEFLAGS MAKEOVERRIDES MFLAGS
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# The stub answers the two detection calls from $DRIVER_STATUS and $BUILDX.
cat > "$tmp/docker" << 'STUB'
#!/bin/bash -eu
case "$1" in
info) [ -n "$DRIVER_STATUS" ] && echo "$DRIVER_STATUS" ;;
buildx) [ "$BUILDX" = yes ] ;;
*)
  echo "stub docker: unexpected call: $*" >&2
  exit 1
  ;;
esac
STUB
chmod +x "$tmp/docker"

containerd='[[driver-type io.containerd.snapshotter.v1]]'
classic='[[Backing Filesystem extfs] [Supports d_type true]]'
attest='--load --sbom=true --provenance=mode=max'

fail=0
check() { # <name> <driver status> <buildx: yes|no> <want> [make argument...]
  local name=$1 status=$2 buildx=$3 want=$4 got
  shift 4
  # The flags are what stands between `docker build` and the first build argument.
  got=$(PATH=$tmp:$PATH DRIVER_STATUS=$status BUILDX=$buildx make -n docker-build "$@" |
    sed -n 's/^docker build \(.*\)--build-arg RUNTIME=.*/\1/p' | sed 's/ *$//; s/^/[/; s/$/]/')
  if [ "$got" = "[$want]" ]; then
    echo "ok   $name"
  else
    echo "FAIL $name"
    echo "  want: [$want]"
    echo "  got:  $got"
    fail=1
  fi
}

check "containerd image store: attestations" "$containerd" yes "$attest"
check "classic image store: no flags" "$classic" yes ""
check "no buildx: no flags" "$containerd" no ""
check "no daemon: no flags" "" yes ""
check "custom flags replace the default" "$containerd" yes "--no-cache --pull" DOCKER_BUILD_FLAGS="--no-cache --pull"
check "empty value passes no flags" "$containerd" yes "" DOCKER_BUILD_FLAGS=
DOCKER_BUILD_FLAGS='' check "empty environment value passes no flags" "$containerd" yes ""

# A value with a quote must not break the help text.
if make help DOCKER_BUILD_FLAGS='--label a="b c"' > /dev/null; then
  echo "ok   help with a quote in the flags"
else
  echo "FAIL help with a quote in the flags"
  fail=1
fi

exit $fail
