<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<p align="center">
  <img src="docs/assets/logo.png" alt="OpenArtifact logo" width="120">
</p>

<h1 align="center">OpenArtifact</h1>

<p align="center">
  <b>Self-hosted artifact repository for many package formats.</b><br>
  One Go binary, embedded web UI, PostgreSQL. Hosted, proxy and group repositories with RBAC, SSO and security scanning.
</p>

<p align="center">
  <a href="https://github.com/openartifact/openartifact/actions/workflows/ci.yml"><img src="https://github.com/openartifact/openartifact/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--or--later-blue" alt="License: AGPL-3.0-or-later"></a>
  <img src="https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27">
  <a href="https://api.reuse.software/info/github.com/openartifact/openartifact"><img src="https://api.reuse.software/badge/github.com/openartifact/openartifact" alt="REUSE"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/openartifact/openartifact"><img src="https://api.securityscorecards.dev/projects/github.com/openartifact/openartifact/badge" alt="OpenSSF Scorecard"></a>
</p>

<p align="center">
  <a href="#quickstart">Quickstart</a> ·
  <a href="docs/formats/README.md">Formats</a> ·
  <a href="docs/getting-started/configuration.md">Configuration</a> ·
  <a href="https://openartifact.github.io/">Website</a> ·
  <a href="https://openartifact.github.io/latest/">Documentation</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

OpenArtifact stores and serves Alpine (apk), Ansible collections, Arch Linux (pacman),
Cargo, CocoaPods (proxy), Composer (PHP), Conan, Conda, CRAN (R), Debian, Docker/OCI, Git LFS (hosted), Go, Helm, Homebrew (proxy), Hugging Face (proxy),
Ivy, Maven, Nix, npm, NuGet, PyPI, raw files, RPM, RubyGems, sbt, Swift, Terraform/OpenTofu and Void Linux (xbps)
behind one URL scheme and one permission model, on your own infrastructure. Free software under
the AGPL.

<p align="center">
  <img src="docs/assets/screenshots/dashboard.png" alt="Dashboard: repository counts, repositories by format, recent activity" width="900">
</p>

<table>
  <tr>
    <td><img src="docs/assets/screenshots/repositories.png" alt="Repository list filtered by format"></td>
    <td><img src="docs/assets/screenshots/repository.png" alt="npm repository with published package versions"></td>
  </tr>
</table>

## Formats

Hosted, proxy (read-only mirror of an upstream) and group (ordered members, first hit wins) repositories are available for 25 of the 31 formats; Hugging Face has no hosted repositories, Git LFS has no proxy or group, xbps has no group, and CocoaPods, Eclipse p2 and Homebrew are proxy-only mirrors. Docker/OCI proxies and groups are served under `/v2/`. Federation between instances covers cargo, docker, go, helm, maven, npm, nuget, pypi and raw ([federation](docs/operations/federation.md)).

Client URLs and setup per format: [docs/formats](docs/formats/README.md).

## Features

- Native client protocols for Maven, npm, PyPI, Docker/OCI, Helm and more (see the [format matrix](docs/formats/README.md)); hosted, proxy (serve-stale, minimum age, curation) and group repositories
- RBAC with users, groups, permission targets and API tokens; SSO via OIDC and SAML; projects; service accounts and tokenless CI login through OIDC token exchange
- SBOM (CycloneDX/SPDX), vulnerability scanning (OSV, Trivy, Grype), license compliance, secret detection
- Cleanup policies, storage quotas, artifact properties, release bundles with promotion pipelines
- Blob storage on filesystem, S3, GCS, Azure, Garage, SeaweedFS or an OCI registry; backups
- GPG-signed APT and RPM metadata; signed, attested release images
- Webhooks, audit log, repository activity, Prometheus metrics, REST API with OpenAPI spec and a self-hosted interactive API reference
- `oa` CLI with Nexus/Artifactory import and declarative `oa apply`; optional MCP server and AI analysis (both off by default)

## Quickstart

You need Docker with Compose, `make` and `openssl`.

```sh
cp docker/.env.example docker/.env
for k in POSTGRES_PASSWORD OPENARTIFACT_SECRET_KEY AUTH_HMAC_KEY; do
  sed -i "s|^$k=.*|$k=$(openssl rand -hex 32)|" docker/.env
done
docker login dhi.io      # a free Docker ID is enough
make docker-up
```

Without a Docker ID, skip the login and run `OPENARTIFACT_RUNTIME=distroless make docker-up` instead. On macOS use `sed -i ''`.

The UI and API are on <http://localhost:8080>. The first start creates the user `admin` with a random password, printed once to the server log:

```sh
docker compose -f docker/docker-compose.yml logs openartifact | grep -A6 'OPENARTIFACT BOOTSTRAP'
```

Next: [create your first repository](docs/getting-started/first-repository.md).

On Kubernetes, install the chart with a database configured; see [Helm](docs/getting-started/installation.md#helm):

```sh
helm install openartifact oci://ghcr.io/openartifact/charts/openartifact \
  --namespace openartifact --create-namespace -f my-values.yaml
```

More: [installation](docs/getting-started/installation.md), [configuration](docs/getting-started/configuration.md).

## Documentation

The full page index is [docs/README.md](docs/README.md). Start here:

| Section | Contents |
|---|---|
| [Getting started](docs/getting-started/installation.md) | [Installation](docs/getting-started/installation.md), [first repository](docs/getting-started/first-repository.md), [configuration](docs/getting-started/configuration.md), [web UI](docs/getting-started/web-ui.md), [upgrading](docs/getting-started/upgrading.md) |
| [Formats](docs/formats/README.md) | Client URLs and setup for all 31 formats, and the [client setup](docs/formats/client-setup.md) commands |
| [Repositories](docs/repositories/hosted-proxy-group.md) | [Hosted, proxy and group](docs/repositories/hosted-proxy-group.md), [cleanup and quotas](docs/repositories/cleanup-and-quotas.md), [properties](docs/repositories/properties.md), [release bundles](docs/repositories/release-bundles.md) |
| [Security](docs/security/authentication.md) | [Authentication](docs/security/authentication.md), [SSO](docs/security/sso.md), [RBAC](docs/security/rbac.md), [projects](docs/security/projects.md), [scanning](docs/security/scanning.md), [findings](docs/security/findings.md), [SBOM](docs/security/sbom.md), [signing](docs/security/signing.md) |
| [Operations](docs/operations/storage.md) | [Storage](docs/operations/storage.md), [backup](docs/operations/backup.md), [monitoring](docs/operations/monitoring.md), [scaling](docs/operations/scaling.md), [webhooks](docs/operations/webhooks.md) |
| [Migration](docs/migration/nexus-artifactory.md) | Import from [Nexus or Artifactory](docs/migration/nexus-artifactory.md) or [OpenArtifact 0.14](docs/migration/openartifact.md) |
| [Integrations](docs/integrations/cli.md) | [`oa` CLI](docs/integrations/cli.md), [CI](docs/integrations/ci.md), [declarative configuration](docs/integrations/declarative.md), [MCP server](docs/integrations/mcp.md), [REST API](docs/integrations/api.md) |
| [Development](docs/development/README.md) | [Build, test, CI](docs/development/README.md), [architecture](docs/development/architecture.md), [testing](docs/development/testing.md), [documentation style](docs/development/docs-style.md) |

The documentation is published, per release, at <https://openartifact.github.io/> (search, version switcher, generated configuration, metrics, CLI and REST API reference). The same pages are readable here: the full page index is [docs/README.md](docs/README.md).

## Contributing, security, license

- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md); conventions for humans and coding agents: [AGENTS.md](AGENTS.md)
- Security: report issues privately as described in [SECURITY.md](SECURITY.md)
- License: AGPL-3.0-or-later, see [LICENSE](LICENSE)
- Name and logo: see the [trademark policy](TRADEMARKS.md); to run under your own name use [white-label branding](docs/operations/branding.md)
