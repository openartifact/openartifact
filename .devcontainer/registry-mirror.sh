#!/usr/bin/env bash
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

# Pulls the images of the dev container's Docker through a registry proxy when
# .devcontainer/.env sets OA_REGISTRY_MIRROR (see .env.example). Each registry
# is expected under a path named after its host, dots as dashes:
#
#   docker.io/library/postgres:18  ->  <mirror>/docker-io/library/postgres:18
#   ghcr.io/dexidp/dex:v2          ->  <mirror>/ghcr-io/dexidp/dex:v2
#
# - Builds (docker build, make docker-build, compose --build) run on the
#   BuildKit builder `oa-mirror`, which tries the mirror of every registry in
#   OA_REGISTRY_MIRRORED first and the registry itself after.
# - Pulls of the daemon (docker run, compose, testcontainers) go through
#   oa-registry-proxy for docker.io; the daemon cannot mirror other registries,
#   so those images are pulled from the registry itself.
#
# Runs on every start of the dev container (postStartCommand); idempotent.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)

# Read the OA_REGISTRY_* lines of .env without executing it.
if [ -f "$here/.env" ]; then
	while IFS='=' read -r key value; do
		case "$key" in
		OA_REGISTRY_*) export "$key=${value%$'\r'}" ;;
		esac
	done <"$here/.env"
fi

mirror=${OA_REGISTRY_MIRROR:-}
if [ -z "$mirror" ]; then
	echo "registry mirror: none set in .devcontainer/.env; images are pulled from their registries"
	exit 0
fi

for _ in $(seq 1 60); do docker info >/dev/null 2>&1 && break; sleep 1; done

if [ -n "${OA_REGISTRY_TOKEN:-}" ]; then
	printf '%s' "$OA_REGISTRY_TOKEN" | docker login "$mirror" -u "${OA_REGISTRY_USER:-token}" --password-stdin >/dev/null
	echo "registry mirror: logged in to $mirror"
else
	echo "registry mirror: no OA_REGISTRY_TOKEN; pulling from $mirror anonymously"
fi

# docker.io for the daemon: registry-mirrors in /etc/docker/daemon.json points at this.
state=${XDG_STATE_HOME:-$HOME/.local/state}/openartifact
mkdir -p "$state"
pkill -x oa-registry-proxy 2>/dev/null || true # it may run with old settings
OA_REGISTRY_MIRROR=$mirror nohup oa-registry-proxy >>"$state/registry-proxy.log" 2>&1 &
for _ in $(seq 1 20); do curl -fs http://127.0.0.1:5001/v2/ >/dev/null && break; sleep 0.5; done
curl -fs http://127.0.0.1:5001/v2/ >/dev/null || {
	echo "registry mirror: oa-registry-proxy did not start, see $state/registry-proxy.log" >&2
	exit 1
}

# Builds: a BuildKit builder with a mirror per registry.
config=$state/buildkitd.toml
{
	echo "# Written by .devcontainer/registry-mirror.sh"
	for registry in ${OA_REGISTRY_MIRRORED:-docker.io quay.io ghcr.io gcr.io dhi.io mcr.microsoft.com registry.k8s.io public.ecr.aws}; do
		printf '[registry."%s"]\n  mirrors = ["%s/%s"]\n\n' "$registry" "$mirror" "${registry//./-}"
	done
} >"$config.new"

if docker buildx inspect oa-mirror >/dev/null 2>&1 && cmp -s "$config" "$config.new"; then
	rm "$config.new"
else
	mv "$config.new" "$config"
	docker buildx rm -f oa-mirror >/dev/null 2>&1 || true
	# default-load: results land in the daemon's images, as with the default builder.
	docker buildx create --name oa-mirror --driver docker-container --driver-opt default-load=true \
		--buildkitd-config "$config" >/dev/null
fi
docker buildx use --default oa-mirror
docker buildx inspect --bootstrap oa-mirror >/dev/null

echo "registry mirror: builds and docker.io pulls go through $mirror"
