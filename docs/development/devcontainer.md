<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Dev container

`.devcontainer/` describes a development container with the toolchain CI uses (Go, bun, golangci-lint, Trivy, reuse, psql) and a Docker daemon of its own. In it you can run every check of the `go`, `lint`, `web`, `reuse` and `integration` CI jobs, build the images and run the compose stack, without installing anything on your machine.

## Open it

- **VS Code:** install the Dev Containers extension, open the repository and run **Dev Containers: Reopen in Container**.
- **GoLand / IntelliJ:** open `.devcontainer/devcontainer.json` and choose **Create Dev Container and Mount Sources**.
- **Command line:** `devcontainer up --workspace-folder .` with the [Dev Container CLI](https://github.com/devcontainers/cli), then `devcontainer exec --workspace-folder . bash`.

The first start builds the image and downloads the Go modules and web packages. The Go module cache, the build cache, the web `node_modules` and the images of the inner Docker are kept in volumes, so a rebuild of the container is quick.

The container runs privileged, because its Docker daemon needs it. On Docker Desktop give the VM at least 8 GB of memory for the integration tests and image builds.

## Pull through a registry mirror

This is optional, and each developer sets it up for their own container. Without `OA_REGISTRY_MIRROR` in `.devcontainer/.env`, images come from their own registries and no credentials are needed. Nothing in CI or the release uses the mirror, its scripts (`registry-mirror.sh`, `registry-proxy.go`) or your token.

To pull images through a registry proxy, for example the docker proxy repositories of an OpenArtifact instance, create `.devcontainer/.env` (git-ignored) from the example, readable only by you:

```sh
install -m 600 .devcontainer/.env.example .devcontainer/.env
```

Then set the mirror host and a read-only API token in it:

```sh
OA_REGISTRY_MIRROR=registry.example.com
OA_REGISTRY_USER=me
OA_REGISTRY_TOKEN=<api token>
```

Each registry is expected under a path named after its host, dots as dashes: `docker.io/library/postgres` as `registry.example.com/docker-io/library/postgres`, `ghcr.io/dexidp/dex` as `registry.example.com/ghcr-io/dexidp/dex`, and so on.

Anyone who can read `.env` can use the token on the mirror directly, with all the access it has. If you made the file with a plain `cp`, other users of your machine can usually read it: run `chmod 600 .devcontainer/.env`, and if someone else may have read the token, revoke it at the mirror and set a new one. The setup script also removes the access of other users when it finds a token in the file, and warns you, but only once the container starts.

- The dev container image is built by your own Docker from `<mirror>/docker-io`: run `docker login <mirror>` on your machine first.
- Image builds in the container (`docker build`, `make docker-build`, `docker compose ... --build`) run on the BuildKit builder `oa-mirror`, which tries the mirror of each registry in `OA_REGISTRY_MIRRORED` first and the registry itself after. `make docker-build` is a plain `docker build`: the setup script makes that command use `oa-mirror` in this container, and the built image is loaded into the container's Docker, so you need neither `docker buildx build` nor `--load`.
- Pulls of the container's Docker daemon (`docker run`, compose, testcontainers, the test backends) take docker.io images from the mirror through a small local proxy (`oa-registry-proxy`; its log is `~/.local/state/openartifact/registry-proxy.log`). If that proxy stops, the daemon pulls from docker.io again until you run the script. The daemon cannot mirror other registries, so it pulls images of `ghcr.io` (Dex) and the others from the registry itself.
- The local proxy asks for no login, because the Docker daemon cannot send one. Every process in the dev container, and every container you run there with `--network host`, can read the docker.io images your account can read on the mirror. Use a read-only token, and do not forward port 5001.

`.devcontainer/registry-mirror.sh` sets all of this up on every start; run it again after you change `.env`. If it fails after you changed the mirror, for example because the new login is refused, the old mirror is no longer used: builds and pulls go to the registries themselves until the script succeeds.

The script logs the container's Docker in to the mirror with `OA_REGISTRY_TOKEN`, and out again when you clear the token, change the mirror or turn it off. If you run `docker login <mirror>` in the container yourself, builds use your login and the script leaves it alone. To go back to the token, run `docker logout <mirror>` and then the script.

## Test and check

```sh
make test                    # unit tests (go job)
make vet vet-tags lint       # vet and golangci-lint (lint job)
make generate docs-gen       # then `git status`: CI fails on drift
make deadcode
reuse lint                   # reuse job
(cd web && bun run typecheck && bun test && bun run build)  # web job
make test-integration        # integration job
```

On every start the container runs `.devcontainer/services.sh up`, which starts the backends of the integration job in the inner Docker: Postgres 18 on `localhost:5432` and a single-node Garage (S3) on `localhost:3900`, with the same images and settings as CI. The `TEST_DATABASE_URL` and `TEST_S3_*` variables (see [running the tests](README.md#running-the-tests)) are set, so the integration tests run instead of skipping. Tests that start their own containers through testcontainers use the inner Docker too.

```sh
.devcontainer/services.sh status   # what runs
.devcontainer/services.sh down     # remove both, data included; `up` starts them fresh
```

## Build and run the images

```sh
make docker-build RUNTIME=distroless              # the server image (dhi needs `docker login dhi.io`)
make docker-build RUNTIME=distroless SCANNERS=all # with Trivy and Grype bundled
docker build -f docker/Dockerfile.oa-tekton -t oa-tekton .
trivy image openartifact:latest                   # the security job's image scan
```

For the full stack, copy `docker/.env.example` to `docker/.env` and start it under a project name of its own: `docker compose -p oa-dev -f docker/docker-compose.yml --env-file docker/.env up -d --build`. Port 8080 is forwarded to your machine, as for `make run`. The web dev server (`make web-dev`) listens on 5173.

Multi-platform builds (`docker buildx build --platform linux/amd64,linux/arm64`) need QEMU on the host: Docker Desktop has it; on Linux install `qemu-user-static` / binfmt first.

## Versions

The image pins the versions of [the toolchain table](README.md#toolchain): `.devcontainer/Dockerfile` (Go base image, `BUN_VERSION`, `GOLANGCI_LINT_VERSION`, `TRIVY_VERSION`) and `.devcontainer/services.sh` (Postgres and Garage images). Bump them together with `.github/workflows/ci.yml`.
