# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

# Development image: the toolchain CI uses (.github/workflows/ci.yml env), so
# `make test`, `make lint`, `make generate`, the web checks and the integration
# tests run here as they do in CI. Docker itself (image builds, compose stacks,
# testcontainers) comes from the docker-in-docker feature in devcontainer.json.
# Bump the versions together with ci.yml.

# Where docker.io images come from: compose.yaml sets it to the docker.io
# mirror of OA_REGISTRY_MIRROR (.env) when one is set.
ARG DOCKER_IO=docker.io
FROM ${DOCKER_IO}/library/golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c

ARG BUN_VERSION=1.4.4
ARG GOLANGCI_LINT_VERSION=2.15.0
ARG TRIVY_VERSION=0.76.1
ARG TARGETARCH

# make/git/jq for the scripts, psql for poking at the test database, openssl for
# the Garage RPC secret, pipx for reuse (the `reuse` CI job).
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      bash-completion ca-certificates curl git jq less libmagic1 make openssl pipx postgresql-client procps sudo unzip xz-utils \
 && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) bun=x64;     trivy=64bit ;; \
      arm64) bun=aarch64; trivy=ARM64 ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSLo /tmp/bun.zip "https://github.com/oven-sh/bun/releases/download/bun-v${BUN_VERSION}/bun-linux-${bun}.zip"; \
    unzip -q /tmp/bun.zip -d /tmp; \
    install -m 0755 "/tmp/bun-linux-${bun}/bun" /usr/local/bin/bun; \
    ln -s bun /usr/local/bin/bunx; \
    curl -fsSL "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${TARGETARCH}.tar.gz" \
      | tar -xz -C /tmp; \
    install -m 0755 "/tmp/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${TARGETARCH}/golangci-lint" /usr/local/bin/; \
    curl -fsSL "https://github.com/aquasecurity/trivy/releases/download/v${TRIVY_VERSION}/trivy_${TRIVY_VERSION}_Linux-${trivy}.tar.gz" \
      | tar -xz -C /usr/local/bin trivy; \
    rm -rf /tmp/*; \
    bun --version; golangci-lint version; trivy --version

# reuse reads the file encodings with libmagic, as the CI action does (charset
# detection misreads the Chinese docs).
RUN PIPX_HOME=/opt/pipx PIPX_BIN_DIR=/usr/local/bin pipx install reuse \
 && PIPX_HOME=/opt/pipx pipx inject reuse python-magic

# The docker.io mirror of the inner Docker daemon (registry-mirror.sh starts the
# proxy when OA_REGISTRY_MIRROR is set; without it the daemon falls back to docker.io).
COPY registry-proxy.go /tmp/registry-proxy/main.go
RUN cd /tmp/registry-proxy && go mod init oa-registry-proxy >/dev/null 2>&1 \
 && CGO_ENABLED=0 go build -trimpath -o /usr/local/bin/oa-registry-proxy . && rm -rf /tmp/registry-proxy /root/.cache
# The daemon's configuration is on a tmpfs (compose.yaml): the mirror in it must not
# outlive the proxy into the next start of the container.
RUN mkdir -p /etc/docker && ln -s /run/oa-docker/daemon.json /etc/docker/daemon.json

# The non-root user; the common-utils feature in devcontainer.json gives it sudo
# and a shell. GOPATH (module and build caches) lives in a volume it owns.
RUN useradd -m -s /bin/bash -u 1000 dev \
 && mkdir -p /go/pkg /home/dev/.cache /home/dev/.bun /home/dev/.docker \
 && chown -R dev:dev /go /home/dev
ENV GOTOOLCHAIN=local \
    GOFLAGS=-buildvcs=auto
