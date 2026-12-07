# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

# ClusterFuzzLite build image. Pinned by digest; Dependabot (docker ecosystem,
# directory /.clusterfuzzlite) bumps it. It ships the Go toolchain the fuzz
# targets are built with (go.mod needs 1.27.x).
FROM gcr.io/oss-fuzz-base/base-builder-go:v1@sha256:a3acbf732e5ccabb15229fe9c4e855e92713a0a52346567a6fa10f38cf6e192e

# Modules in a layer of their own: it is rebuilt only when go.mod or go.sum
# change, not on every source change of a local `docker build`.
WORKDIR $SRC/openartifact
COPY go.mod go.sum ./
RUN go mod download

COPY . $SRC/openartifact
COPY .clusterfuzzlite/build.sh $SRC/
