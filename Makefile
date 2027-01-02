# SPDX-FileCopyrightText: The OpenArtifact Authors
#
# SPDX-License-Identifier: AGPL-3.0-or-later

.PHONY: help build build-slim vet-tags run test test-integration test-coverage test-race clean lint fmt vet sec check deps \
        docker-build docker-run docker-stop docker-up migrate web-build web-dev web-demo build-cli completions generate docs-gen docs-check docs-sources deadcode dup dup-baseline bench bench-load

# Variables
BINARY_NAME=openartifact
MAIN_PATH=./cmd/server
GO=go
DOCKER_IMAGE=openartifact:latest
# Optional additional image reference for docker-build (for example, registry.example.com/openartifact:tag).
DOCKER_EXTRA_TAG?=
# docker-build runtime base: dhi (needs `docker login dhi.io`) or distroless
# (anonymous). docker-up reads OPENARTIFACT_RUNTIME from the environment or docker/.env.
RUNTIME?=dhi
# docker-build vulnerability scanners to bundle: none, trivy, grype or all.
SCANNERS?=none
# Additional docker-build parameters. By default the image gets an SBOM and a
# provenance attestation when Docker can store them (containerd image store and
# buildx); otherwise this is empty. mode=max records the base image and its layers too.
# An empty value does not turn attestations off (Docker adds a minimal provenance);
# DOCKER_BUILD_FLAGS="--sbom=false --provenance=false" does. See "Image build flags"
# in docs/development/README.md.
DOCKER_BUILD_FLAGS?=$(shell docker info --format '{{.DriverStatus}}' 2>/dev/null | grep -q io.containerd.snapshotter \
	&& docker buildx version >/dev/null 2>&1 && echo "--load --sbom=true --provenance=mode=max")
DOCKER_CONTAINER=openartifact

# Build version metadata injected via -ldflags at link time.
# The release version comes from the top-level VERSION file; override with
# CI_VERSION / CI_COMMIT for custom builds. Formats are the same in every
# build path (Makefile, docker/Dockerfile, .goreleaser.yml): COMMIT is the
# 7-character short SHA, BUILD_TIME is RFC 3339 in UTC with second precision.
# Example: make build CI_VERSION=1.2.3 CI_COMMIT=abc1234
VERSION   ?= $(if $(CI_VERSION),$(CI_VERSION),$(shell cat VERSION 2>/dev/null || echo dev))
COMMIT    ?= $(if $(CI_COMMIT),$(CI_COMMIT),$(shell git rev-parse --short=7 HEAD 2>/dev/null || echo unknown))
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# Release-shaped binaries in every build path (Makefile, docker/Dockerfile,
# .goreleaser.yml): static (CGO off), -trimpath, symbol and DWARF tables
# stripped (-s -w), and the server built with the grpcnotrace tag, which drops
# gRPC's net/trace debug pages (EnableTracing, off and unused here) and with
# them html/template and the linker's keep-every-method fallback.
BUILD_ENV   = CGO_ENABLED=0
BUILD_FLAGS = -trimpath
SERVER_TAGS = grpcnotrace
# Optional features that -tags remove from the server (docs/development/README.md#build-tags):
# noai = AI analysis, nomcp = the MCP server. build-slim leaves both out.
SLIM_TAGS   = $(SERVER_TAGS),noai,nomcp
LDFLAGS   = -ldflags "-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildTime=$(BUILD_TIME)"

help:
	@echo "Available targets:"
	@echo "  build           - Build the application (includes web)"
	@echo "  build-slim      - Build the server without AI analysis and the MCP server (tags noai,nomcp) as bin/openartifact-slim"
	@echo "  build-cli       - Build the CLI tool (bin/oa)"
	@echo "  completions     - Write the oa shell completion scripts to completions/ (shipped in the release archives)"
	@echo "  run             - Build and run the application"
	@echo "  test            - Run unit tests with race detector"
	@echo "  test-integration- Run integration tests"
	@echo "  test-coverage   - Run tests with a filtered HTML coverage report (same as CI)"
	@echo "  test-race       - Run tests with race detector only"
	@echo "  bench           - Run Go micro-benchmarks (-benchmem)"
	@echo "  bench-load      - Seed a running instance and run the HTTP load scenarios (bench/run.sh)"
	@echo "  clean           - Remove build artifacts"
	@echo "  lint            - Run golangci-lint (also fails on unformatted code)"
	@echo "  fmt             - Format code (golangci-lint fmt: gofmt, goimports, golines at 140 columns)"
	@echo "  vet             - Run go vet"
	@echo "  vet-tags        - Run go vet with -tags noai,nomcp, noai and nomcp (the slim builds must compile)"
	@echo "  sec             - Run gosec security scanner"
	@echo "  check           - Run fmt + vet + vet-tags + lint (pre-commit gate)"
	@echo "  generate        - Run sqlc generate (DB codegen) and regenerate the web/src/lib/*.generated.ts files"
	@echo "  docs-gen        - Regenerate docs/reference (config, metrics, CLI, REST API)"
	@echo "  docs-check      - Fail when docs/reference is out of date or a docs link, anchor or index entry is broken"
	@echo "  docs-sources    - Record the English source hash on every translated page (run after syncing it)"
	@echo "  dup             - Fail when Go duplication (dupl -t 75) grows past .github/dup-baseline.json"
	@echo "  dup-baseline    - Rewrite .github/dup-baseline.json from the current tree"
	@echo "  deadcode        - Fail on Go code that no main package reaches (deadcode)"
	@echo "  deps            - Download and tidy dependencies"
	@echo "  docker-build    - Build Docker image (DOCKER_EXTRA_TAG adds another registry/tag, DOCKER_BUILD_FLAGS replaces the detected build flags)"
	@echo "  docker-run      - Run Docker container"
	@echo "  docker-stop     - Stop Docker container"
	@echo "  docker-up       - Build and start the compose stack with version/commit/build time stamped"
	@echo "  migrate         - Run migrations (go run ./cmd/server -migrate)"
	@echo "  web-demo        - Build the static web UI demo (in-memory backend) to web/dist-demo (OA_DEMO_BASE sets the base path)"
	@echo "  help            - Show this help message"

web-build:
	@echo "Building web UI..."
	cd web && bun install && bun run build && bun scripts/check-bundle-size.js

web-dev:
	@echo "Starting web dev server..."
	cd web && bun run dev

web-demo:
	cd web && bun install && bun run build:demo

build: web-build
	@echo "Building $(BINARY_NAME)..."
	$(BUILD_ENV) $(GO) build $(BUILD_FLAGS) -tags $(SERVER_TAGS) $(LDFLAGS) -o bin/$(BINARY_NAME) $(MAIN_PATH)
	@echo "Build complete: bin/$(BINARY_NAME)"

build-slim: web-build
	@echo "Building $(BINARY_NAME)-slim (no AI analysis, no MCP server)..."
	$(BUILD_ENV) $(GO) build $(BUILD_FLAGS) -tags $(SLIM_TAGS) $(LDFLAGS) -o bin/$(BINARY_NAME)-slim $(MAIN_PATH)
	@echo "Build complete: bin/$(BINARY_NAME)-slim"

build-cli:
	@echo "Building CLI tool..."
	$(BUILD_ENV) $(GO) build $(BUILD_FLAGS) -ldflags "-s -w -X main.version=$(VERSION)" -o bin/oa ./cmd/oa
	@echo "Build complete: bin/oa"

completions:
	scripts/completions.sh

run: build
	@echo "Running $(BINARY_NAME)..."
	./bin/$(BINARY_NAME)

test:
	@echo "Running tests..."
	$(GO) test -short -race -timeout 5m ./...

test-race:
	@echo "Running tests with race detector..."
	$(GO) test -race -timeout 120s ./...

test-integration:
	@echo "Running integration tests..."
	$(GO) test -tags=integration -race -count=1 -timeout 30m $$(scripts/integration-packages.sh all)

test-coverage:
	@echo "Running tests with coverage..."
	$(GO) test -race -covermode=atomic -coverpkg=./... -coverprofile=coverage.out -timeout 10m ./...
	scripts/coverage/merge-go.sh coverage.filtered.out coverage.out
	$(GO) tool cover -html=coverage.filtered.out -o coverage.html
	$(GO) tool cover -func=coverage.filtered.out | tail -n 1
	@echo "Coverage report: coverage.html"

clean:
	@echo "Cleaning build artifacts..."
	rm -rf bin/
	rm -f coverage.out coverage.filtered.out coverage.html
	$(GO) clean

lint:
	@echo "Running golangci-lint..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not found. Install: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0" && exit 1)
	golangci-lint run ./...

fmt:
	@echo "Formatting code..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not found. Install: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0" && exit 1)
	golangci-lint fmt
	@echo "Code formatted"

vet:
	@echo "Running go vet..."
	$(GO) vet ./...

vet-tags:
	@echo "Running go vet for the slim builds..."
	$(GO) vet -tags noai,nomcp ./...
	$(GO) vet -tags noai ./...
	$(GO) vet -tags nomcp ./...

sec:
	@echo "Running gosec security scanner..."
	@which gosec > /dev/null || (echo "gosec not found. Install: go install github.com/securego/gosec/v2/cmd/gosec@latest" && exit 1)
	gosec -quiet ./...

check: fmt vet vet-tags lint
	@echo "All checks passed"

generate:
	@echo "Running sqlc generate..."
	$(GO) tool -modfile=tools/go.mod sqlc generate
	@echo "Generating web format constants and client setup templates..."
	$(GO) generate ./internal/repotype

docs-gen:
	$(GO) run ./cmd/docgen

docs-check:
	$(GO) run ./cmd/docgen -check

# Refresh the recorded English source hash on the translated pages after syncing
# them; never run this without a sync, it would silence real drift.
docs-sources:
	$(GO) run ./cmd/docgen -record-sources

deadcode:
	scripts/deadcode-check.sh

dup:
	scripts/dup-check.sh

dup-baseline:
	scripts/dup-check.sh --update

# The benchmark binaries are linked under GOTMPDIR, which defaults to /tmp. On a
# small or quota-limited tmpfs /tmp the link fails with "link: cannot write
# /tmp/go-link-...: disk quota exceeded", so unless GOTMPDIR is already set the
# target points it at a directory under $XDG_CACHE_HOME (or ~/.cache).
bench:
	@echo "Running benchmarks..."
	@dir="$${GOTMPDIR:-$${XDG_CACHE_HOME:-$$HOME/.cache}/openartifact-bench}"; \
		mkdir -p "$$dir" && GOTMPDIR="$$dir" $(GO) test -bench=. -benchmem -run=^$$ ./...

bench-load:
	@echo "Running HTTP load scenarios (see docs/operations/performance.md)..."
	bench/run.sh

deps:
	@echo "Downloading dependencies..."
	$(GO) mod download
	$(GO) mod tidy
	@echo "Dependencies downloaded"

docker-build:
	@echo "Building Docker image: $(DOCKER_IMAGE) $(DOCKER_EXTRA_TAG)"
	docker build $(DOCKER_BUILD_FLAGS) --build-arg RUNTIME=$(RUNTIME) --build-arg SCANNERS=$(SCANNERS) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_TIME=$(BUILD_TIME) -t $(DOCKER_IMAGE) $(if $(DOCKER_EXTRA_TAG),-t $(DOCKER_EXTRA_TAG)) -f docker/Dockerfile .
	@echo "Docker image built: $(DOCKER_IMAGE) $(DOCKER_EXTRA_TAG)"

docker-run: docker-build
	@echo "Running Docker container: $(DOCKER_CONTAINER)"
	@test -f docker/.env || (echo "docker/.env not found — copy docker/.env.example to docker/.env and set real credentials first" && exit 1)
	docker run -d \
		--name $(DOCKER_CONTAINER) \
		-p 8080:8080 \
		--add-host=host.docker.internal:host-gateway \
		-v openartifact_data:/var/lib/artifacts \
		-v openartifact_backups:/var/lib/openartifact/backups \
		--env-file docker/.env \
		-e SERVER_HOST=0.0.0.0 \
		-e SERVER_PORT=8080 \
		-e STORAGE_BACKEND=filesystem \
		-e STORAGE_PATH=/var/lib/artifacts \
		-e LOG_LEVEL=info \
		$(DOCKER_IMAGE)
	@echo "Container running: $(DOCKER_CONTAINER)"

# docker compose cannot read the VERSION file or run git, so the build metadata
# is handed over through the OPENARTIFACT_* variables docker-compose.yml expects.
docker-up:
	@test -f docker/.env || (echo "docker/.env not found — copy docker/.env.example to docker/.env and set real credentials first" && exit 1)
	OPENARTIFACT_VERSION=$(VERSION) OPENARTIFACT_COMMIT=$(COMMIT) OPENARTIFACT_BUILD_TIME=$(BUILD_TIME) \
		docker compose -f docker/docker-compose.yml --env-file docker/.env up -d --build

docker-stop:
	@echo "Stopping Docker container: $(DOCKER_CONTAINER)"
	docker stop $(DOCKER_CONTAINER) || true
	docker rm $(DOCKER_CONTAINER) || true
	@echo "Container stopped"

migrate:
	@echo "Running database migrations via 'go run $(MAIN_PATH) -migrate'..."
	@echo "(the server also auto-migrates on normal startup unless MIGRATE_ON_START=false)"
	$(GO) run $(MAIN_PATH) -migrate

.DEFAULT_GOAL := help
