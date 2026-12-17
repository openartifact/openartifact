#!/usr/bin/env bash
# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

# The integration-test backends of CI (.github/workflows/ci.yml, job
# `integration`), started in the dev container's own Docker: Postgres on
# localhost:5432 and Garage (S3) on localhost:3900, with the TEST_* variables
# devcontainer.json sets. Idempotent: `up` starts what is missing and keeps the
# data of what exists.
#
#   .devcontainer/services.sh up      start (the dev container runs this on start)
#   .devcontainer/services.sh status  what runs
#   .devcontainer/services.sh down    stop and remove, data included
set -euo pipefail

# Same images as ci.yml; bump them together.
PG_IMAGE=docker.io/postgres:18-alpine@sha256:898c60cb390d1085bc97bdd6a1ae968757421df394b071848b52b1c09c89d6a5
GARAGE_IMAGE=docker.io/dxflrs/garage:v2.4.1@sha256:9c96caa2612d3411acc5b0e6701fb238dbfba33e533a6d7d3d811a4b12d0d020
PG=oa-test-postgres
GARAGE=oa-test-garage
GARAGE_CONF=${XDG_STATE_HOME:-$HOME/.local/state}/openartifact/garage.toml

: "${TEST_S3_BUCKET:=openartifact-test}"
: "${TEST_S3_ACCESS_KEY:=GK0123456789abcdef01234567}"
: "${TEST_S3_SECRET_KEY:=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef}"

exists() { docker container inspect "$1" >/dev/null 2>&1; }

# lock makes up and down wait for each other until this script exits: an up in the
# middle of a down would start Garage with the configuration down then deletes.
lock() {
	local state
	state=$(dirname "$GARAGE_CONF")
	mkdir -p "$state"
	exec 9>"$state/services.lock"
	flock -n 9 || {
		echo "services: waiting for another up or down to finish" >&2
		flock 9
	}
}

wait_docker() {
	for _ in $(seq 1 60); do docker info >/dev/null 2>&1 && return; sleep 1; done
	echo "services: Docker is not running in the dev container" >&2
	exit 1
}

up_postgres() {
	if exists "$PG"; then
		docker start "$PG" >/dev/null
	else
		# Integration packages run in parallel with their own pools: CI raises
		# max_connections to 500 for the same reason.
		docker run -d --name "$PG" --restart unless-stopped -p 127.0.0.1:5432:5432 \
			-e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=openartifact_test \
			-v oa-test-postgres:/var/lib/postgresql \
			"$PG_IMAGE" -c max_connections=500 >/dev/null
	fi
	for _ in $(seq 1 60); do docker exec "$PG" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 1; done
	docker exec "$PG" pg_isready -U postgres -h 127.0.0.1
}

up_garage() {
	if exists "$GARAGE"; then
		if [ ! -f "$GARAGE_CONF" ]; then
			echo "services: Garage exists but its persisted configuration is missing: $GARAGE_CONF" >&2
			exit 1
		fi
		docker start "$GARAGE" >/dev/null
	elif [ ! -f "$GARAGE_CONF" ]; then
		cat >"$GARAGE_CONF" <<EOF
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(openssl rand -hex 32)"
[s3_api]
s3_region = "garage"
api_bind_addr = "[::]:3900"
root_domain = ".s3.garage.localhost"
[admin]
api_bind_addr = "[::]:3903"
EOF
	fi

	if ! exists "$GARAGE"; then
		# The Docker daemon runs in this container, so the path is the same for it.
		docker run -d --name "$GARAGE" --restart unless-stopped -p 127.0.0.1:3900:3900 \
			-v "$GARAGE_CONF":/etc/garage.toml:ro -v oa-test-garage:/var/lib/garage \
			"$GARAGE_IMAGE" >/dev/null
	fi

	local g=(docker exec "$GARAGE" /garage)
	for _ in $(seq 1 30); do "${g[@]}" status >/dev/null 2>&1 && break; sleep 1; done
	local garage_status
	garage_status=$("${g[@]}" status)
	local node
	node=$("${g[@]}" node id -q | cut -d@ -f1)
	local node_row
	node_row=$(grep -F "${node:0:16}" <<<"$garage_status" || true)
	if [ -z "$node_row" ]; then
		echo "services: Garage node $node is missing from status" >&2
		exit 1
	fi
	if grep -Fq "NO ROLE ASSIGNED" <<<"$node_row"; then
		"${g[@]}" layout assign -z dc1 -c 1G "$node" >/dev/null
		"${g[@]}" layout apply --version 1 >/dev/null
	fi
	"${g[@]}" bucket info "$TEST_S3_BUCKET" >/dev/null 2>&1 || "${g[@]}" bucket create "$TEST_S3_BUCKET" >/dev/null
	"${g[@]}" key info dev >/dev/null 2>&1 || "${g[@]}" key import --yes -n dev "$TEST_S3_ACCESS_KEY" "$TEST_S3_SECRET_KEY" >/dev/null
	"${g[@]}" bucket allow --read --write --owner "$TEST_S3_BUCKET" --key dev >/dev/null
}

case "${1:-up}" in
up)
	lock
	wait_docker
	up_postgres
	up_garage
	echo "services: Postgres on localhost:5432, Garage S3 on localhost:3900 (bucket $TEST_S3_BUCKET)"
	;;
status)
	docker ps -a --filter "name=^($PG|$GARAGE)\$" --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
	;;
down)
	lock
	# Only missing resources are fine; any other failure stops here (set -e) and
	# keeps the configuration a remaining Garage needs.
	containers=$(docker ps -aq --filter "name=^($PG|$GARAGE)\$")
	# shellcheck disable=SC2086 # one ID per word
	[ -z "$containers" ] || docker rm -f $containers >/dev/null
	# --force ignores missing volumes, not volumes in use.
	docker volume rm --force oa-test-postgres oa-test-garage >/dev/null
	rm -f "$GARAGE_CONF"
	echo "services: removed"
	;;
*)
	echo "usage: $0 up|status|down" >&2
	exit 2
	;;
esac
