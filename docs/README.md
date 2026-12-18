<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# OpenArtifact documentation

Self-hosted artifact repository for many package formats. The [project README](../README.md) is the short overview; the details are here.

These pages are also published, one version per release, at <https://openartifact.github.io/> with search and a version switcher; the markdown stays readable on GitHub. `latest` is the newest release; `dev` follows `main` and may describe unreleased features.

## Getting started

| Page | Contents |
|---|---|
| [Installation](getting-started/installation.md) | Docker Compose, Helm, AWS with Terraform, release binaries and source builds; first login and password reset; installing the web UI as an app (PWA) |
| [Your first repository](getting-started/first-repository.md) | Create a hosted repository, make an access token, publish and install one package |
| [Web UI](getting-started/web-ui.md) | The seven areas, the Ctrl/Cmd+K command palette, the settings hub, the artifact page and where the old URLs went |
| [Configuration](getting-started/configuration.md) | How settings load, the common settings with env var, YAML key and default; the complete list is the generated [configuration reference](reference/config.md) |
| [Language](getting-started/language.md) | Choosing the UI language: browser default, the picker in the user menu and on the sign-in page, where the choice is stored, what follows it |
| [Upgrading](getting-started/upgrading.md) | Forward-only migrations, image tags, per-method upgrade steps, secrets to keep, rollback |

## Package formats

| Page | Contents |
|---|---|
| [Format matrix](formats/README.md) | Client URLs, hosted/proxy/group support, upload methods, authentication |
| [Client setup](formats/client-setup.md) | Configure and publish commands for every client, generated from the same source as the web UI |
| [Ansible](formats/ansible.md) · [Alpine (apk)](formats/apk.md) · [Cargo](formats/cargo.md) · [Composer](formats/composer.md) · [Conan](formats/conan.md) · [Conda](formats/conda.md) · [CRAN (R)](formats/cran.md) · [Debian](formats/debian.md) | Client setup and publishing |
| [CocoaPods](formats/cocoapods.md) · [Docker/OCI](formats/docker.md) · [Git LFS](formats/gitlfs.md) · [Go](formats/go.md) · [Helm](formats/helm.md) · [Hugging Face](formats/huggingface.md) · [Ivy and sbt](formats/ivy-sbt.md) · [Maven](formats/maven.md) · [Nix](formats/nix.md) · [Eclipse p2](formats/p2.md) · [Pub](formats/pub.md) | Client setup and publishing |
| [npm](formats/npm.md) · [NuGet](formats/nuget.md) · [Arch Linux](formats/pacman.md) · [PyPI](formats/pypi.md) · [Raw](formats/raw.md) · [RPM](formats/rpm.md) | Client setup and publishing |
| [RubyGems](formats/rubygems.md) · [Swift](formats/swift.md) · [Terraform/OpenTofu](formats/terraform.md) | Client setup and publishing |

## Repositories

| Page | Contents |
|---|---|
| [Hosted, proxy and group](repositories/hosted-proxy-group.md) | Repository types, proxy cache and serve-stale, groups, the public flag |
| [Cleanup and quotas](repositories/cleanup-and-quotas.md) | Cleanup policies, per-repository and per-project storage quotas, project default cleanup policies |
| [Properties](repositories/properties.md) | Artifact key/value properties: API, limits, search |
| [Release bundles](repositories/release-bundles.md) | Release bundles and promotion pipelines |
| [Copy and move](repositories/copy-and-move.md) | Copy or move package versions between hosted repositories: CLI, web UI, API, permissions |

## Migration

| Page | Contents |
|---|---|
| [Migrating from Nexus / Artifactory](migration/nexus-artifactory.md) | `oa import`: flags, retries, what is preserved |
| [Migrating container images from Harbor](migration/harbor.md) | `oa import harbor`: projects as Docker repositories, digests and referrers |
| [Upgrading from OpenArtifact 0.14](migration/openartifact.md) | `oa import openartifact` and `oa import config`: the 0.14 to 0.15 runbook, only if you still run 0.14 |

## Security

| Page | Contents |
|---|---|
| [Authentication](security/authentication.md) | Local login, sessions, CSRF, API tokens, service accounts and OIDC token exchange, legacy key, anonymous access, IP and rate limits |
| [Single sign-on](security/sso.md) | OIDC and SAML providers, provisioning, group mapping |
| [RBAC](security/rbac.md) | Users, groups, permission targets, request-to-action mapping, projects (repository ownership, member and group access) |
| [Projects](security/projects.md) | Project roles, member and group self-service, who may create projects, audit events, API |
| [Scanning](security/scanning.md) | Vulnerability, secret and license scans, quarantine |
| [Scanner setup](security/scanner-setup.md) | Install Trivy and Grype: the image build argument, runtime install, egress, offline mode, mirrors |
| [OSV mirror](security/osv-mirror.md) | Run the OSV vulnerability database from a local mirror, for air-gapped or restricted networks |
| [Exploitation signals](security/exploit-signals.md) | CISA KEV and FIRST EPSS on vulnerability findings: priority, filters, CI gate, feed status, metrics, air-gapped mirrors, data terms |
| [Security findings](security/findings.md) | The findings of all repositories in one list (vulnerabilities, licenses, secrets, AI), summary, export, scanner health and the per-repository counts |
| [SBOM and VEX](security/sbom.md) | CycloneDX / SPDX 2.3 and 3.0 SBOMs, OpenVEX / CycloneDX VEX, signed attestations (cosign), Trivy, Grype |
| [Image attestations](security/attestations.md) | Signatures, SLSA provenance and SBOMs pushed by cosign and Tekton Chains: per-repository trust (keys, Fulcio identities), verification, the attestation API and the `require_verified_provenance` promotion gate |
| [Vendor VEX feeds](security/vex-feeds.md) | Import vendor CSAF VEX statements: adding a feed, signature checks, product matching, sources, API |
| [Dependency-Track](security/dependency-track.md) | Pushing the BOM on upload and scan and the VEX after analysis; project naming, permissions, per-repository overrides |
| [License metadata](security/licenses.md) | How licenses are read from package files: precedence per format, unresolved licenses, limits and limitations |
| [Threat model](security/threat-model.md) | What OpenArtifact protects, who it assumes to be hostile and the controls in place |
| [Signing](security/signing.md) | GPG key management and signing of APT/RPM metadata and release bundles; verifying release archives and images |

## Operations

| Page | Contents |
|---|---|
| [Storage](operations/storage.md) | Blob backends and their settings, content addressing, deduplication |
| [GitHub Actions cache](operations/github-actions-cache.md) | The `github-actions` storage backend for short-lived CI servers: reader and publisher jobs, `publishMode`, cache limits, the native-cache workflow |
| [Storage tiers](operations/storage-tiering.md) | Named tiers on several backends, lifecycle policies, the crash-safe mover, promote-on-read, dry run |
| [Trash](operations/trash.md) | Soft delete: retention, restore, purge, immutable releases, repository delete confirmation |
| [Blob replication](operations/replication.md) | Async second copy of every blob on another backend, read fallback, verify and repair, loss of the primary store |
| [Backup](operations/backup.md) | Backup and restore of records and blobs |
| [Federation](operations/federation.md) | Peer-to-peer replication of hosted repositories between instances: setup, conflicts, resync, monitoring |
| [Disaster recovery](operations/disaster-recovery.md) | Runbook: database lost, storage lost, one repository deleted; RPO and RTO per option, verification commands |
| [PostgreSQL point-in-time recovery](operations/postgres-pitr.md) | WAL archiving, base backups and restore to a chosen time with CloudNativePG and the Helm chart |
| [Rebuild from storage](operations/rebuild-from-storage.md) | Row journal sidecars in the blob store and `openartifact rebuild`: re-index an empty database from storage |
| [Scaling and roles](operations/scaling.md) | Split into `web` and `worker` processes with `server.role`: what each runs, how work is handed over through PostgreSQL, deployment shapes |
| [Monitoring](operations/monitoring.md) | Health, Prometheus metrics, audit log, logging |
| [Audit log retention](operations/audit-retention.md) | Delete audit entries older than N days in paced batches, one replica at a time; export first |
| [White-label branding](operations/branding.md) | Product name, logos, favicon, accent colour, login message and support link: configuration, admin UI, API, SVG sanitising, the source-code attribution that stays |
| [Webhooks](operations/webhooks.md) | Events, HMAC signatures, retries, delivery log |
| [Performance](operations/performance.md) | Benchmarks, load tests, pprof, auth cache and other tuning |

## Integrations

| Page | Contents |
|---|---|
| [CLI](integrations/cli.md) | `oa` commands (including `trash` and repository delete confirmation), login and configuration |
| [CI integration](integrations/ci.md) | Upload, bundle and promote from Jenkins, Drone, Woodpecker or any shell with `oa`; least-privilege CI tokens, tokenless login with GitHub Actions or GitLab OIDC |
| [Konflux](integrations/konflux.md) | Registry, hermetic-build package proxy, Conforma, rebuild webhooks and release for Konflux CI |
| [Tekton catalog](integrations/tekton.md) | StepActions, tasks and pipelines that publish, gate and promote with `oa`; signed Tekton bundles |
| [Declarative configuration](integrations/declarative.md) | `oa apply`, `oa diff` and `oa export`: manage users, repositories, permissions and more from YAML manifests, GitOps usage |
| [MCP server](integrations/mcp.md) | Tools, permissions, client configuration (Claude, Cursor, VS Code, Codex, omp) and the agent plugin for Claude Code and Cursor |
| [REST API](integrations/api.md) | OpenAPI spec, interactive API reference, authentication, conventions |
| [AI analysis](integrations/ai-analysis.md) | Optional LLM analysis of package manifests |
| [yap](integrations/yap.md) | Build deb/rpm packages with yap, publish them and install from clients |
| [Konflux image-controller](integrations/konflux-image-controller.md) | Let the unmodified Konflux image-controller create repositories, robot accounts and permissions through a Quay-compatible API |
| [Issue trackers](integrations/issue-trackers.md) | Open Jira and GitHub issues for vulnerability findings and close them when resolved: connectors, severity threshold, deduplication, retries, limits |

## Reference

Generated from the code (`make docs-gen`), never hand-edited.

| Page | Contents |
|---|---|
| [Overview](reference/README.md) | What is generated and how |
| [Configuration keys](reference/config.md) | Every YAML key with env var, type, default and description |
| [Metrics](reference/metrics.md) | Every Prometheus metric with type, labels and help |
| [CLI commands](reference/cli.md) | `oa` command and flag reference |
| [REST API](reference/api/README.md) | Endpoints per tag with parameters, bodies and responses, rendered from `openapi.json` |

## Development

| Page | Contents |
|---|---|
| [Development guide](development/README.md) | Toolchain, build, test, lint and generate commands, conventions |
| [Dev container](development/devcontainer.md) | Development image with the CI toolchain, an inner Docker daemon, registry mirror setup and integration-test services |
| [Adding a package format](development/adding-a-format.md) | The steps and a worked example for a new format plugin |
| [Testing](development/testing.md) | Test suites, e2e, visual and monkey tests, how to run them |
| [Fuzzing](development/fuzzing.md) | Fuzz targets, seeds and corpus, running them locally |
| [CI and releases](development/ci-and-releases.md) | CI jobs, the client matrix and the release pipeline |
| [Documentation style](development/docs-style.md) | Writing rules every docs change follows |
| [Translating the web UI](development/translations.md) | Catalog layout, adding UI text, the `i18n:check` rules, adding a language, correcting a translation by pull request |
| [Architecture](development/architecture.md) | Code layout, request flow, routing invariant, storage and database split |
| [Design: format plugins](design/format-plugins.md) | The format plugin registry and what a format declares |
| [Design: federated repositories](design/federation.md) | Multi-site replication: unit log, pull protocol, conflict rules, tombstones, peer authentication, supported formats |

Contributor rules: [CONTRIBUTING.md](../CONTRIBUTING.md) and [AGENTS.md](../AGENTS.md). Security reports: [SECURITY.md](../SECURITY.md).
