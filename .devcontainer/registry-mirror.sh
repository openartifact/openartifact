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
# - Builds (docker buildx build, make docker-build, compose --build) run on the
#   BuildKit builder `oa-mirror`, which tries the mirror of every registry in
#   OA_REGISTRY_MIRRORED first and the registry itself after.
# - Pulls of the daemon (docker run, compose, testcontainers) go through
#   oa-registry-proxy for docker.io; the daemon cannot mirror other registries,
#   so those images are pulled from the registry itself.
#
# Runs on every start of the dev container (postStartCommand); idempotent.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
state=${XDG_STATE_HOME:-$HOME/.local/state}/openartifact
mkdir -p "$state"

# One run at a time, to its end: the login, the proxy, the daemon and the builder
# must all get the mirror of the same run. Taken before .env is read, so that a
# run that waited does not bring back the values from before. Only this script
# holds it, not the proxy it leaves running (9>&- below).
exec 9>"$state/registry-mirror.lock"
flock -n 9 || {
	echo "registry mirror: waiting for another run of this script to finish"
	flock 9
}

# dotenv_value prints the value $1 of a .env line as Compose reads it: quotes,
# their escapes and a trailing comment are removed. It is only ever text: nothing
# is executed, and $VAR is not expanded.
dotenv_value() {
	local value=$1
	local double='^"(([^"\]|\\.)*)"'
	local single="^'(([^'\\]|\\\\.)*)'"
	value=${value#"${value%%[![:space:]]*}"}
	if [[ "$value" =~ $double ]]; then
		sed 's/\\\(["\$]\)/\1/g' <<<"${BASH_REMATCH[1]}"
	elif [[ "$value" =~ $single ]]; then
		sed "s/\\\\'/'/g" <<<"${BASH_REMATCH[1]}"
	else
		value=${value%%[[:space:]]#*}
		printf '%s\n' "${value%"${value##*[![:space:]]}"}"
	fi
}

# protect_env lets only the owner of .env read it: it holds a token that works at
# the mirror directly, past the limits of oa-registry-proxy. A plain copy of
# .env.example is usually readable by every user of the machine. Looked at again
# after the chmod, which not every mounted file system applies.
protect_env() {
	local env_file=$here/.env
	[ -n "$(find -L "$env_file" -maxdepth 0 -perm /077)" ] || return 0
	chmod go-rwx "$env_file" 2>/dev/null || true
	if [ -n "$(find -L "$env_file" -maxdepth 0 -perm /077)" ]; then
		echo "registry mirror: WARNING: other users may be able to read OA_REGISTRY_TOKEN in .devcontainer/.env" \
			"and its permissions could not be changed; run on your machine: chmod 600 .devcontainer/.env" >&2
	else
		echo "registry mirror: WARNING: other users could read .devcontainer/.env; now only its owner can." \
			"If someone else may have read OA_REGISTRY_TOKEN, revoke it at the mirror and set a new one" >&2
	fi
}

# Read the OA_REGISTRY_* lines of .env without executing it.
if [ -f "$here/.env" ]; then
	while IFS= read -r line || [ -n "$line" ]; do
		case "$line" in
		OA_REGISTRY_*=*) export "${line%%=*}=$(dotenv_value "${line#*=}")" ;;
		esac
	done <"$here/.env"
	[ -z "${OA_REGISTRY_TOKEN:-}" ] || protect_env
fi

mirror=${OA_REGISTRY_MIRROR:-}
proxy_pidfile=$state/registry-proxy.pid

stop_proxy() {
	local pids=()
	local pid
	local proxy_bin
	local proc_exe

	proxy_bin=$(readlink -f "$(command -v oa-registry-proxy)")
	if [ -f "$proxy_pidfile" ]; then
		read -r pid <"$proxy_pidfile" || true
		if [[ "$pid" =~ ^[0-9]+$ ]] && [ "$(readlink -f "/proc/$pid/exe" 2>/dev/null || true)" = "$proxy_bin" ]; then
			pids+=("$pid")
		fi
		rm -f "$proxy_pidfile" # its guard_proxy has nothing to withdraw any more
	fi

	for proc_exe in /proc/[0-9]*/exe; do
		if [ "$(readlink -f "$proc_exe" 2>/dev/null || true)" = "$proxy_bin" ]; then
			pid=${proc_exe#/proc/}
			pid=${pid%/exe}
			pids+=("$pid")
		fi
	done

	if ((${#pids[@]})); then
		mapfile -t pids < <(printf '%s\n' "${pids[@]}" | sort -un)
		kill -TERM "${pids[@]}" 2>/dev/null || true
		for pid in "${pids[@]}"; do
			for _ in $(seq 1 20); do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.1
			done
			if kill -0 "$pid" 2>/dev/null; then
				echo "registry mirror: proxy process $pid did not exit" >&2
				return 1
			fi
		done
	fi
}

# proxy_is_listening tells whether process $1 itself holds 127.0.0.1:5001. An
# answer on the port is no proof: another process may have taken it first.
proxy_is_listening() {
	local inode
	inode=$(awk '$2 == "0100007F:1389" && $4 == "0A" { print $10 }' /proc/net/tcp)
	[ -n "$inode" ] && [ -n "$(find "/proc/$1/fd" -lname "socket:\\[$inode\\]" 2>/dev/null)" ]
}

# write_daemon_mirror makes $1 the only registry mirror in daemon.json (empty:
# none).
write_daemon_mirror() {
	local daemon_config=/etc/docker/daemon.json
	local current='{}'
	local desired

	[ ! -f "$daemon_config" ] || current=$(sudo cat "$daemon_config")
	# None is an empty list: on a reload dockerd keeps its mirrors if the key is missing.
	desired=$(jq --arg url "$1" '.["registry-mirrors"] = (if $url == "" then [] else [$url] end)' <<<"$current")
	[ "$desired" = "$current" ] || sudo tee "$daemon_config" >/dev/null <<<"$desired"
}

# set_daemon_mirror makes the running dockerd use $1 as its only registry mirror
# (empty: none) and waits until it does. Whether to reload it is read from the
# daemon, not the file: a start may have been interrupted between the two. A mirror
# does not stay in the file: after a restart dockerd would trust the port before
# the proxy has it.
set_daemon_mirror() {
	local mirror_url=$1
	local daemon_pid
	local active_mirrors

	write_daemon_mirror "$mirror_url"
	daemon_pid=$(pgrep -xo dockerd || true)
	if [ -z "$daemon_pid" ]; then
		[ -n "$mirror_url" ] || return 0
		write_daemon_mirror ""
		echo "registry mirror: dockerd is not running" >&2
		return 1
	fi

	for _ in $(seq 1 30); do
		# Not before the daemon answers: while it starts, SIGHUP would end it.
		if active_mirrors=$(docker info --format '{{range .RegistryConfig.Mirrors}}{{println .}}{{end}}' 2>/dev/null); then
			active_mirrors=$(sed -e '/^$/d' -e 's,/$,,' <<<"$active_mirrors")
			if [ "$active_mirrors" = "${mirror_url%/}" ]; then
				write_daemon_mirror ""
				return 0
			fi
			sudo kill -HUP "$daemon_pid"
		fi
		sleep 1
	done
	write_daemon_mirror ""
	echo "registry mirror: dockerd did not apply the registry mirror configuration" >&2
	return 1
}

# lock_route lets one process at a time change the proxy and the daemon's use of it,
# until it closes file descriptor 8 or ends. Apart from the lock of the whole run,
# because guard_proxy needs it: when the proxy ends while the builder is being
# created, the daemon must not go on using its port until that is done.
lock_route() {
	exec 8>"$state/registry-route.lock"
	flock 8
}

# guard_proxy runs the proxy and, when it ends, takes its port from the daemon:
# whoever binds it next must not serve docker.io images. Not if stop_proxy ended
# it: then a newer start of this script has the route.
guard_proxy() {
	local pid
	trap '' HUP
	oa-registry-proxy &
	pid=$!
	printf '%s\n' "$pid" >"$proxy_pidfile"
	wait "$pid" || true
	lock_route
	[ "$(cat "$proxy_pidfile" 2>/dev/null)" = "$pid" ] || return 0
	echo "oa-registry-proxy ended: docker.io images are pulled from docker.io until registry-mirror.sh runs again"
	rm -f "$proxy_pidfile"
	set_daemon_mirror ""
}

# The logins this script installed, one "<mirror> <login_id>" per line. Routing
# changes do not end a login: Docker keeps it in ~/.docker across restarts and
# would go on sending it from builds, so it is logged out when the token is
# cleared, the mirror changes or the mirror is turned off. Revoking the token
# itself is done at the mirror.
#
# The script owns the login, not the host name: a login that matches no record of
# its host was made by the developer (docker login) and is neither replaced nor
# logged out. A login is recorded before it is made, so an interrupted start
# leaves none behind unrecorded; until it succeeds a host can have two records.
login_record=$state/registry-login
# The mirrors logout_mirror could not log out of.
stale_logins=()

hash_login() { sha256sum <<<"$1" | cut -d' ' -f1; }

# login_id prints a hash of the login Docker holds for $1, nothing without one.
# It fails when the credential store cannot be read.
login_id() {
	local docker_config=${DOCKER_CONFIG:-$HOME/.docker}/config.json
	local helper
	local login
	[ -f "$docker_config" ] || return 0
	helper=$(jq -r --arg host "$1" '.credHelpers[$host] // .credsStore // ""' "$docker_config") || return 1
	if [ -n "$helper" ]; then
		if ! login=$(printf '%s' "$1" | "docker-credential-$helper" get 2>/dev/null); then
			[[ "$login" == *"credentials not found"* ]]
			return
		fi
		login=$(jq -r 'select((.Secret // "") != "") | "\(.Username):\(.Secret)"' <<<"$login") || return 1
	else
		login=$(jq -r --arg host "$1" '.auths[$host] // empty |
			if (.identitytoken // "") != "" then "<token>:" + .identitytoken else .auth // "" | @base64d end' \
			"$docker_config") || return 1
	fi
	[ -n "$login" ] || return 0
	hash_login "$login"
}

# owns_login tells whether this script installed the login with login_id $2 of $1.
owns_login() { [ -f "$login_record" ] && grep -Fxq "$1 $2" "$login_record"; }

# set_login_record replaces the records of $1 with login_id $2 (none: removes them).
set_login_record() {
	{
		[ ! -f "$login_record" ] || awk -v host="$1" '$1 != host' "$login_record"
		[ -z "${2:-}" ] || printf '%s %s\n' "$1" "$2"
	} >"$login_record.new"
	mv "$login_record.new" "$login_record"
}

# logout_mirror logs out of every recorded mirror but $1 (none: all). A mirror
# whose logout fails stays recorded, so the next start retries it. The login is
# looked up again: docker logout succeeds also when the store did not erase it.
logout_mirror() {
	local keep=${1:-}
	local hosts=()
	local host
	local current
	[ -f "$login_record" ] || return 0
	mapfile -t hosts < <(awk -v keep="$keep" 'NF && $1 != keep { print $1 }' "$login_record" | sort -u)
	for host in "${hosts[@]}"; do
		if ! current=$(login_id "$host"); then
			stale_logins+=("$host")
			continue
		elif [ -z "$current" ]; then
			: # already logged out
		elif ! owns_login "$host" "$current"; then
			echo "registry mirror: kept the login of $host, it is not the one this script installed"
		elif docker logout "$host" >/dev/null 2>&1 && current=$(login_id "$host") && [ -z "$current" ]; then
			echo "registry mirror: logged out of $host"
		else
			stale_logins+=("$host")
			continue
		fi
		set_login_record "$host"
	done
	warn_stale_logins
}

# warn_stale_logins names the logins that are still there although their mirror
# is no longer used. Also the last output, so that the routing message before it
# does not read as if they were gone.
warn_stale_logins() {
	local host
	for host in "${stale_logins[@]}"; do
		echo "registry mirror: WARNING: could not log out of $host, Docker may still hold its login;" \
			"the next start retries, or run: docker logout $host" >&2
	done
}

# login_mirror logs in to $1 as $2 with token $3.
login_mirror() {
	local id
	printf '%s %s\n' "$1" "$(hash_login "$2:$3")" >>"$login_record"
	printf '%s' "$3" | docker login "$1" -u "$2" --password-stdin >/dev/null
	# What Docker stored: a registry may have exchanged the token for another.
	id=$(login_id "$1")
	[ -z "$id" ] || set_login_record "$1" "$id"
}

config=$state/buildkitd.toml
builder_container=buildx_buildkit_oa-mirror0

# mirror_routes prints the "<registry> <mirror>" pairs of the buildkitd.toml on
# stdin, sorted: buildx rewrites the file, so only its content can be compared.
mirror_routes() {
	awk '/^[ \t]*\[registry\./ { sub(/^[ \t]*\[registry\./, ""); gsub(/["\047\] \t]/, ""); registry = $0 }
		/^[ \t]*mirrors[ \t]*=/ { sub(/^[^[]*\[/, ""); gsub(/["\047\] \t]/, ""); print registry, $0 }' | sort
}

# builder_is_current tells whether the BuildKit container of oa-mirror has the
# mirrors of $config. It reads the file in the container: $config is only what
# was wanted last, also when a start was interrupted.
builder_is_current() {
	local live
	docker buildx inspect oa-mirror >/dev/null 2>&1 || return 1
	live=$(docker cp "$builder_container:/etc/buildkit/buildkitd.toml" - 2>/dev/null | tar -xO 2>/dev/null) || return 1
	[ "$(mirror_routes <<<"$live")" = "$(mirror_routes <"$config")" ]
}

# withdraw_builder sends builds back to the default builder, and so to the
# registries themselves, and removes oa-mirror. BuildKit has its own routing:
# stopping the proxy or changing the daemon's mirror does not change where
# oa-mirror pulls from. Selecting comes first, so that builds have left it also
# when removing it fails.
withdraw_builder() {
	docker buildx inspect oa-mirror >/dev/null 2>&1 || return 0
	docker buildx use --default default || return 1
	docker buildx uninstall >/dev/null 2>&1 || true
	docker buildx rm -f oa-mirror >/dev/null
}

# The builder and the daemon are withdrawn independently: a failure of the first
# is kept here until the second is done too.
builder_withdrawn=true
require_builder_withdrawn() {
	"$builder_withdrawn" && return
	echo "registry mirror: could not remove the builder oa-mirror, it may still pull from the previous mirror" >&2
	return 1
}

if [ -z "$mirror" ]; then
	# First: the login goes also when changing the routing fails.
	logout_mirror
	lock_route
	withdraw_builder || builder_withdrawn=false
	set_daemon_mirror ""
	stop_proxy
	require_builder_withdrawn
	rm -f "$config"
	echo "registry mirror: none set in .devcontainer/.env; images are pulled from their registries"
	warn_stale_logins
	exit 0
fi

for _ in $(seq 1 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
# The daemon uses the proxy's port only once the proxy has it: not while it is
# replaced below, nor when this script stops on an error before that.
lock_route
# What the builder should have: a mirror per registry.
{
	echo "# Written by .devcontainer/registry-mirror.sh"
	for registry in ${OA_REGISTRY_MIRRORED:-docker.io quay.io ghcr.io gcr.io dhi.io mcr.microsoft.com registry.k8s.io public.ecr.aws}; do
		printf '[registry."%s"]\n  mirrors = ["%s/%s"]\n\n' "$registry" "$mirror" "${registry//./-}"
	done
} >"$config"
# All of the old routing goes before the login, which can fail. A builder with
# other mirrors would go on pulling from them; one that is current stays.
builder_is_current || withdraw_builder || builder_withdrawn=false
set_daemon_mirror ""
# The old proxy answers with the old token.
stop_proxy
require_builder_withdrawn

if [ -n "${OA_REGISTRY_TOKEN:-}" ]; then
	logout_mirror "$mirror"
	# Unknown is not absent: logging in could replace the developer's own login.
	current_login=$(login_id "$mirror") || {
		echo "registry mirror: cannot read Docker's login of $mirror; check the credential store in ~/.docker/config.json" >&2
		exit 1
	}
	if [ -n "$current_login" ] && ! owns_login "$mirror" "$current_login"; then
		echo "registry mirror: builds use your own login of $mirror; to use OA_REGISTRY_TOKEN, run: docker logout $mirror && $0"
	else
		login_mirror "$mirror" "${OA_REGISTRY_USER:-token}" "$OA_REGISTRY_TOKEN"
		echo "registry mirror: logged in to $mirror"
	fi
else
	logout_mirror
	echo "registry mirror: no OA_REGISTRY_TOKEN; pulling from $mirror anonymously"
fi

# docker.io for the daemon: its registry mirror is this proxy.
OA_REGISTRY_MIRROR=$mirror guard_proxy </dev/null >>"$state/registry-proxy.log" 2>&1 8>&- 9>&- &
proxy_pid=
for _ in $(seq 1 100); do
	[ -n "$proxy_pid" ] || proxy_pid=$(cat "$proxy_pidfile" 2>/dev/null || true)
	if [ -n "$proxy_pid" ]; then
		if proxy_is_listening "$proxy_pid" || ! kill -0 "$proxy_pid" 2>/dev/null; then break; fi
	fi
	sleep 0.1
done
if ! proxy_is_listening "$proxy_pid" || ! curl -fs http://127.0.0.1:5001/v2/ >/dev/null; then
	echo "registry mirror: oa-registry-proxy did not start (is port 5001 in use?), see $state/registry-proxy.log" >&2
	stop_proxy
	exit 1
fi
set_daemon_mirror http://127.0.0.1:5001
exec 8>&-

# Builds: a BuildKit builder with the mirrors of $config.
if ! builder_is_current; then
	withdraw_builder
	# A container left without its builder would be taken over as it is.
	if docker container inspect "$builder_container" >/dev/null 2>&1; then
		docker rm -f "$builder_container" >/dev/null
	fi
	# default-load: results land in the daemon's images, as with the default builder.
	docker buildx create --name oa-mirror --driver docker-container --driver-opt default-load=true \
		--buildkitd-config "$config" >/dev/null
fi
docker buildx use --default oa-mirror
# `docker build` (make docker-build) ignores the selected builder unless it is an
# alias of buildx. Set here, for this container's Docker only: elsewhere the
# Makefile must not send the checkout to whichever builder is selected.
# Whether that worked is checked below, on docker build itself.
docker buildx install >/dev/null 2>&1 || true
docker buildx inspect --bootstrap oa-mirror >/dev/null
builder_is_current || {
	echo "registry mirror: the builder oa-mirror does not have the mirrors of $config" >&2
	exit 1
}
# --check builds nothing; its log names the builder.
build_log=$(docker build --check --progress=plain - 2>&1 <<<'FROM scratch') || true
if ! grep -Fq 'building with "oa-mirror"' <<<"$build_log"; then
	echo "registry mirror: docker build does not use the builder oa-mirror, so it misses the mirror;" \
		"run it with BUILDX_BUILDER=oa-mirror" >&2
	exit 1
fi

echo "registry mirror: builds and docker.io pulls go through $mirror"
warn_stale_logins
