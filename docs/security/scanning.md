<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Scanning, licenses and quarantine

Use this page to scan packages for vulnerabilities, secrets and licenses, export the results, and block downloads of flagged artifacts. Scanners and the local OSV mirror have their own pages: [scanner setup](scanner-setup.md) and [OSV mirror](osv-mirror.md).

## Run your first scan

The `osv` scanner needs no setup, only outbound HTTPS to `api.osv.dev`. You need an admin token ([RBAC](rbac.md)).

1. Start a scan. The server answers at once with `scan_status: "scanning"`.

   ```sh
   curl -sS -X POST HOST/api/v1/repositories/REPO/vuln/scan \
     -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
     -d '{"artifact_id":"lodash@4.17.20","package_name":"lodash","package_version":"4.17.20","ecosystem":"npm","scanner":"osv"}'
   ```

2. Read the result with the `id` from the response. Repeat until `scan_status` is `completed`, `partial` or `failed`.

   ```sh
   curl -sS -H 'Authorization: Bearer <TOKEN>' HOST/api/v1/repositories/REPO/vuln/scans/ID
   ```

3. List the scans that found something.

   ```sh
   curl -sS -H 'Authorization: Bearer <TOKEN>' 'HOST/api/v1/repositories/REPO/vuln/scans?vulnerable=true'
   ```

Use the identifier the artifact is served under as `artifact_id` (at most 1024 characters, no control characters). Otherwise [quarantine](#quarantine) cannot match it.

## What can be scanned

Scans are started through the API and do not run on upload. The exception is a [container image SBOM](#container-images): a vulnerability scan of the image starts when it arrives. The one check at upload time is a [license policy with action `block`](#blocking-licenses), which rejects an upload whose package metadata declares a blocked license. All scan endpoints live under `/api/v1/repositories/{name}/…`, need an admin and store results in the database.

| Scan | Input | Source of data |
|---|---|---|
| [Vulnerabilities](#vulnerability-scans) | package name, version, ecosystem | OSV, or the `trivy` / `grype` programs ([setup](scanner-setup.md)) |
| [Secrets](#secret-scans) | text or metadata JSON you send | built-in rules |
| [Licenses](#license-scans-and-policies) | `artifact_id` | the stored package file ([how](licenses.md)) and the artifact's [properties](../repositories/properties.md) |
| [SBOM](sbom.md) | `artifact_id`, format | the stored package file and the `dependencies` property |
| [Container images](#container-images) | manifest digest | the SBOM pushed with the image |

Vulnerability scans look up the name and version you pass. Secret scans inspect only the content you pass.

## Vulnerability scans

| Endpoint | Purpose |
|---|---|
| `POST …/vuln/scan` | start a scan |
| `GET …/vuln/scanners` | show which scanners can run now and why not ([readiness](scanner-setup.md#checking-scanner-readiness)) |
| `GET …/vuln/scans` | [list the results](#list-the-results-of-a-repository) of one repository |
| `GET /api/v1/vuln/scans` | [overview](#the-overview-across-repositories) of all repositories, worst first |
| `GET /api/v1/vuln/scans/summary` | counts for the overview cards |
| `GET`, `DELETE …/vuln/scans/{id}` | read or delete one result |
| `GET …/vuln/scans/{id}/export` | one scan's findings as [SARIF, CSV or JSON](#exporting-findings-sarif-csv-json) |
| `GET /api/v1/vuln/scans/export` | findings of all scans the overview filters select |
| `POST …/vuln/scans/{id}/quarantine` | body `{"quarantined":true}` or `false` |

The request body of `POST …/vuln/scan` has these fields:

- `artifact_id`, `package_name`, `package_version` and `ecosystem` are required.
- `scanner` is `osv` (default), `trivy` or `grype`.
- `scanners` is a list of those names, to run several at once.
- An unknown scanner name is `400 validation_failed`.
- An `ecosystem` that none of the requested scanners [supports](#ecosystems-and-scanners) is `400 validation_failed`, and no scan is stored. When only some of them support it, the scan runs and lists the others in `failed_scanners`. It ends as `partial` when at least one scanner succeeds, and as `failed` when none does.

How a scan runs:

- The scan runs in the background with a 120 s limit.
- At most 4 scans run at a time per server. More requests get `429 too_many_scans` with `Retry-After: 10`.
- A result has `vulnerabilities` (id, summary, severity, CVSS, fixed-in version, references, published date), the counts `vuln_count`, `critical_count`, `high_count`, `medium_count` and `low_count`, the `scanner` that ran, and `failed_scanners`.
- A known-malicious package (an OSV `MAL-…` advisory, by id or alias) is `CRITICAL`: these advisories carry no severity of their own.
- After an upgrade, the first [OSV mirror](osv-mirror.md) pass rates the stored `osv` findings of your packages again.
- Other stored results (without the mirror, or from `trivy`, `grype` or an import) keep their severity until you scan or import them again.
- When several scanners ran, `scanner` lists them sorted and comma-joined, for example `osv,trivy`.

### List the results of a repository

`GET …/vuln/scans` returns one page of the results, newest first, with `page`, `per_page`, `total` and `has_more`. It takes these query parameters:

- `artifact_id` keeps the results of one artifact. Repeat it for several artifacts, at most 100.
- `vulnerable=true` keeps the results that found something.
- `page` and `per_page` select the page: 50 results by default, at most 100.
- `include_vulnerabilities=true` adds the `vulnerabilities` of every result. They are left out by default because they can be megabytes for one container image. `GET …/vuln/scans/{id}` always returns them.

### Ecosystems and scanners

`osv` accepts `apk` (Alpine), `cargo`, `composer`, `cran`, `deb`, `go`, `maven`, `npm`, `nuget`, `pub`, `pypi`, `rpm` and `rubygems`. `trivy` and `grype` support fewer:

| Scanner | Ecosystems |
|---|---|
| `trivy` | `cargo`, `composer`, `go`, `maven`, `npm`, `nuget`, `pub`, `pypi`, `rubygems`; `deb` and `rpm` for Debian, Ubuntu, RHEL and Amazon Linux releases; `apk` for Alpine releases; `helm` for the [settings of a chart](#helm-charts) |
| `grype` | `cargo`, `composer`, `go`, `maven`, `npm`, `nuget`, `pub`, `pypi`, `rubygems`; `deb` and `rpm` once the distribution release is known; `apk` for Alpine releases |

See [Debian and RPM packages](#debian-and-rpm-packages) for how the release is found. Both scanners check the one package you name, not its dependencies.

`osv` needs outbound HTTPS to `api.osv.dev` only, unless the [local OSV mirror](osv-mirror.md) is enabled and populated. The release image does not contain `trivy` or `grype`; see [scanner setup](scanner-setup.md). A scan that selects a scanner that is not installed, or has no database yet, is recorded as failed with a `scan_error` that tells you what to do.

### Alpine packages

Alpine publishes its advisories per release and per source package, so a scan of an `apk` package needs both, with every scanner:

- **Release**: `3.2` to `3.25`. In a container image it is the `distro` qualifier of the Package URL (`distro=3.20.3`, `distro=alpine-3.20.3`). In a hosted or proxied `apk` repository it is the branch of the path (`v3.20` in `v3.20/main/x86_64`).
- **Source package**: a subpackage such as `libssl3` has its advisories under `openssl`. It comes from the `upstream` or `origin` qualifier of an image (Trivy's source package statement is read too), from the package's metadata in a hosted repository, and from the cached `APKINDEX.tar.gz` of the directory in a proxy.

Versions are compared as `apk` compares them, `-rN` revisions included.

A package is not scanned, and never counted as clean, when its release is not known or not covered (`edge`, `latest-stable`, a newer release than the list above, a branch with another name), when a proxy's cached index no longer lists the file, or when it is not an Alpine package: Wolfi and Chainguard packages have their own advisories, which OpenArtifact does not read. In an image scan such packages are counted in `scan_error`; a scan of one such package fails with the reason. Packages are matched against the advisories of their own release only.

A manual scan of a stored `apk` file takes the listing's `artifact_id`, `package_name` and `package_version` (a cached file of a proxy lists no version; give the one in its file name).

### Helm charts

There are no advisories for Helm charts. A scan with ecosystem `helm` checks the chart itself for insecure settings, such as privileged containers or roles with too many permissions. Only `trivy` can do this; other scanners in the request are left out.

```bash
curl -X POST "$OA_URL/api/v1/repositories/charts/vuln/scan" \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"ecosystem":"helm","artifact_id":"<listing id>","package_name":"cert-manager","package_version":"v1.14.2","scanners":["trivy"]}'
```

- `artifact_id` is the chart's `id` in the package listing, in a hosted or proxy repository. An id that is not the chart you name is `400 validation_failed`. A cached chart of a proxy lists no version; give the chart's name and version, or its listed name without `package_version`.
- The chart is rendered with its default values. Settings that only other values produce are not checked.
- Each failed check is one finding: its id (`KSV-0017`), severity, how to fix it and the templates it failed in: the first three by name, the others as a count (`and 2 more`). It has no CVSS score and no fixed version.
- Findings count like vulnerabilities in the severity counts, the overview, exports and [gates](#gates-for-pipelines). Many charts fail a `HIGH` or `CRITICAL` check, so look at the results before you gate on them.
- The checks are those built into the installed `trivy`. The scan needs neither its vulnerability database nor the network.
- A chart that cannot be read, or renders nothing with its default values (a library chart, or one with required values), is a failed scan, never a clean one.
- The images a chart deploys are not part of this scan. Scan them as [container images](#container-images).

### Exploitation signals

Each vulnerability and each result row also carries CISA KEV and FIRST EPSS signals (`kev`, `epss`, `priority`, and `kev_count`, `max_epss` on rows), and the lists can be sorted and filtered by them. See [Exploitation signals](exploit-signals.md).

### Debian and RPM packages

A `deb` or `rpm` package belongs to one distribution release, and `grype` and `trivy` match it against that release's advisories. Without a release, `grype` reports no match at all, which would look like a clean package. For example, `openssl 3.0.11-1~deb12u2` gives 49 matches for `debian-12` and 0 without a release.

The server works the release out; the request needs no extra field. It uses these sources in order.

| Package | Release comes from |
|---|---|
| `deb` | the release tag in the version, then the name of the repository distribution |
| `rpm` | the distribution tag in the release, read from the stored package |

For a `deb`:

- Debian files its advisories under the source package, for example those of `libssl3` under `openssl`, so every scanner looks a package up by its source package and the version of that. They come from the `upstream` qualifier of an image (Trivy's source package statement is read too) and from the `Source` field of a package in a hosted repository. Without them, as for a cached file of a proxy, the name and version of the package itself are used, and advisories can be missed.
- A release tag in the version wins: `+deb12u1` or `~deb12u1` is Debian 12, `~bpo12+1` is Debian 12 backports, `ubuntu0.22.04.1` or `~22.04.1` is Ubuntu 22.04.
- Otherwise the distribution the package is stored in counts when it is a release codename such as `bookworm` or `jammy-security`. `artifact_id` must be the package's id.
- A name like `stable` (also the upload default) or one you chose says nothing about the release.
- Known Debian codenames: `stretch`, `buster`, `bullseye`, `bookworm`, `trixie`, `forky`. Known Ubuntu codenames: `trusty`, `xenial`, `bionic`, `focal`, `jammy`, `noble`, `plucky`, `questing`, `resolute`.

For an `rpm`:

- `.el9` or `.el9_2` is RHEL 9 (CentOS, Rocky and AlmaLinux packages carry it too), `.fc39` is Fedora 39, `.amzn2` and `.amzn2023` are Amazon Linux.
- The release and epoch come from the stored package when `artifact_id` is its id.
- Without a stored package, pass `package_version` as `[epoch:]version-release`.

Keep the epoch. For `openssl 3.0.7-24.el9`, `grype` finds 97 matches without `epoch=1` and 76 with it; the extra ones are already fixed. A `deb` carries its epoch inside the version (`2:9.0.1378-2`).

When the release is not known:

- `grype` and `trivy` are replaced by `osv`. The scan is neither refused nor reported clean.
- `osv` matches by name and version across the whole ecosystem, so it can report more than a scan with a release would.
- The `scanner` field names the scanners that really ran. Asking for `grype` gives `osv`; asking for `grype` and `trivy` gives `osv,trivy`.
- A scan that asked for `osv` alone is unchanged.

`trivy` does not support Fedora. A Fedora rpm is replaced by `osv` for `trivy`, while `grype` still scans it.

A stored scan does not keep the release it ran against. Reports and exports name a deb or rpm with a generic Package URL such as `pkg:generic/openssl@3.0.11-1?ecosystem=deb`.

### Container images

A docker repository is scanned from the SBOM its image was pushed with, not from a package name: see [container image SBOMs](sbom.md#container-image-sboms) for how an SBOM is ingested. When an SBOM arrives, OpenArtifact starts a scan of the image.

The automatic scan uses `osv` unless you choose other scanners for the whole server:

```sh
OPENARTIFACT_IMAGE_SCANNERS=trivy   # osv (default), trivy, grype, or a list such as osv,trivy
```

The YAML key is `scanners.image`. The server does not start with an unknown name or an empty list. `trivy` and `grype` need [scanner setup](scanner-setup.md). A scanner that is not ready is not replaced by `osv`: it is recorded as a [scanner failure](#scanner-failures) (`scanner_unavailable` or `scanner_db_unavailable`).

A `deb` or `rpm` whose release the SBOM does not show (or a Fedora rpm with `trivy`) is matched by `osv` instead, as in [Debian and RPM packages](#debian-and-rpm-packages). The `scanner` field of an image scan still shows the chosen scanners, and `scan_error` says how many packages `osv` scanned in place of each, also when the scan completed: `scanned with osv instead (distribution release unknown or not supported): 12 trivy`.

You can also start a scan yourself, with an admin:

```sh
curl -sS -X POST -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
  HOST/api/v1/repositories/REPO/vuln/scan \
  -d '{"ecosystem":"docker","artifact_id":"sha256:<manifest digest>","scanners":["osv"]}'
```

`artifact_id` is the manifest digest, which is also what [quarantine](#quarantine) blocks. `package_name` and `package_version` are not used. An image without an ingested SBOM answers `422 no_sbom`. The scan looks up every package of the SBOM once, like a scan of one package, and stores the findings with the affected `package` (`name@version`). It ends as any other scan does: the result is stored, webhook events fire (`scan.completed`, `vulnerability.found`) and the scan hook runs.

Each Package URL type of the SBOM is mapped to an ecosystem:

| Package URL type | Scanned as | Notes |
|---|---|---|
| `npm`, `pypi`, `maven`, `cargo`, `gem`, `nuget`, `golang` | npm, PyPI, Maven, crates.io, RubyGems, NuGet, Go | answered from the [OSV mirror](osv-mirror.md) when it is enabled, by `api.osv.dev` otherwise |
| `composer` | Packagist | OSV only |
| `deb` | Debian | the `distro` qualifier or the release tag of the version selects the release for `grype` and `trivy`; `upstream` names the source package; `osv` matches by source package and version |
| `rpm` | RPM | `distro` qualifier or the `.elN` / `.fcN` / `.amznN` tag of the release; `epoch` qualifier |
| `apk` | Alpine | the `distro` qualifier selects the release and `upstream` or `origin` names the source package; [Wolfi, Chainguard, `edge`](#alpine-packages) and unknown releases are not scanned |
| every other type | not scanned | import the result of a scanner that covers it (below) |

Components that are not scanned never count as clean: the scan names them in `scan_error` (`not scanned (no scanner covers them): 12 apk, 3 none`, here Wolfi packages, `none` is a component without a Package URL). When no package of the SBOM can be scanned the scan is `failed`. Scans of an image time out after 20 minutes.

### Importing a scan result

A scanner that ran elsewhere (Trivy or Grype in CI, Konflux's scan tasks) can report its result instead:

```sh
curl -sS -X POST -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
  HOST/api/v1/repositories/REPO/vuln/scans/import \
  -d '{"format":"sarif","digest":"sha256:<manifest digest>","scanner":"trivy","result":<the SARIF document>}'
```

The call needs **write** access to the repository, so a deploy token can make it. `format` is one of:

| Format | Input |
|---|---|
| `sarif` | SARIF 2.x. A result's severity comes from the `security-severity` score of the result or its rule, then a severity word in the rule's tags, then the SARIF `level`. A `Fixed Version: x` line in the rule help or message becomes `fixed_in`. |
| `osv-scanner` | the JSON output of `osv-scanner` |
| `oa` | `{"vulnerabilities":[{"id","severity","summary","cvss","fixed_in","package","references","aliases"}]}` |

The body is limited to 32 MiB and 50 000 findings. A result with more than 50 000 entries in one list (runs' rules or results, packages, vulnerabilities) or more than 4 000 000 JSON values is refused. The result is stored as a completed scan of the digest with the scanner `external:<scanner>` (`external:<format>` without `scanner`), so the gate, quarantine, exports and webhooks treat it like a scan of this server. A document that cannot be read answers `422 invalid_scan_result`, and so does one that does not hold the result of a finished scan: a document without the list of its format (`vulnerabilities`, `results`, or `runs` with `results` in every run), a SARIF run with `executionSuccessful: false`, or a finding without an id. A scan that found nothing has an empty list. The gate uses the newest scan of a digest that ran, with any scanner. A scan that has not run yet (a first scan still running, or one waiting for a free scan slot) counts only when the digest has no other.

### Gates for pipelines

Two read-only endpoints answer pass or fail for a pipeline. Both need only **read** access to the repository, so a read token or an anonymous call to a public repository works.

`GET /api/v1/repositories/{name}/vuln/scans/{id}/gate` checks one stored scan against the [exploitation criteria](exploit-signals.md) (`kev`, `epss_min`, `min_priority`; at least one is required) and answers `pass`, `failed` findings, `reason` and one entry in `checks`.

`GET /api/v1/repositories/{name}/gate?digest=sha256:<hex>` is the verdict for one image:

```json
{"pass":false,"reason":"quarantine: the image is quarantined","digest":"sha256:...","scan_status":"completed",
 "scan_id":"...","checks":[{"name":"vulnerabilities","pass":true,"detail":"..."},{"name":"quarantine","pass":false,"detail":"..."}]}
```

| Check | Passes when |
|---|---|
| `vulnerabilities` | the newest scan of the digest that ran is `completed` and no finding meets the criteria; without `kev`, `epss_min` or `min_priority` the criteria are `min_priority=high` |
| `license` | no package of the SBOM violates a blocking [license policy](#license-scans-and-policies); each package is checked with its own licenses, and one without a license violates nothing. `detail` names the packages (at most 5). With a blocking policy and no SBOM the check fails |
| `quarantine` | the image is not [quarantined](#quarantine) |
| `attestations` | the image has at least one signature or attestation and none failed verification; reported only when attestation indexing is available |

The `vulnerabilities` check fails while no scan of the digest has finished: `scan_status` is then `pending` (waiting for a free scan slot) or `scanning`. It also fails on a `partial` or `failed` scan. `scan_status` is `none` only when the image has no scan at all.

`pass` is true only when every check passes, and `reason` names the first that does not. A failing gate is still HTTP 200. The CLI wraps both calls: `oa gate REPO --digest sha256:<hex>` exits 1 when `pass` is false.

### The overview across repositories

`GET /api/v1/vuln/scans` (admin) lists the scans of every repository. The **Security** inbox filtered to vulnerabilities (`/security?type=vuln`) shows the same data.

Rows are summaries without the findings: repository name and format, package, counts, status, scanners and quarantine flag. Read the findings with `GET …/vuln/scans/{id}`. The order is fixed: most critical findings first, then high, medium and low, then newest.

| Query | Meaning |
|---|---|
| `repo` | only this repository (by name) |
| `severity` | `critical`, `high`, `medium` or `low`: scans with at least one finding of that severity **or worse** |
| `status` | `completed`, `partial`, `failed` or `scanning` (pending or running) |
| `scanner` | `osv`, `trivy` or `grype`; a scan run by several matches each |
| `quarantined` | `true` or `false` |
| `sort` | `severity` (default) or `priority` ([exploitation priority](exploit-signals.md#priority) first) |
| `kev` | `true`: scans with a KEV vulnerability; `false`: none |
| `epss_min` | 0 to 1: scans whose highest EPSS score is at least that |
| `priority` | `kev`, `epss`, `critical`, `high`, `medium` or `low`: scans whose priority is exactly that |
| `limit` | page size, default 25, at most 100 |
| `cursor` | the `next_cursor` of the previous page; send the same filters (and `sort`) with it |

Rows also carry `kev_count`, `max_epss` and `priority`; see [Exploitation signals](exploit-signals.md#fields).

The response is `{scans, has_more, next_cursor}`. Pass `next_cursor` as `cursor` with the same filters to get the next page. An unknown filter value or a malformed cursor is `400 validation_failed`.

`GET /api/v1/vuln/scans/summary[?repo=NAME]` returns `{total, completed, partial, failed, scanning, quarantined, severity_at_least: {critical, high, medium, low}}`. `severity_at_least.high` counts scans with a critical or a high finding, the same as the `severity` filter.

### Scanner failures

A scanner that cannot produce a result is never reported as "no vulnerabilities". Check `scan_status` first:

| `scan_status` | Meaning |
|---|---|
| `completed` | every requested scanner ran |
| `partial` | several scanners were requested and some failed |
| `failed` | no scanner produced a result |

- On `completed`, `vulnerabilities` holds the findings, deduplicated. Findings that share an id or an alias count as one: the OSV `GHSA-…` id and the `CVE-…` it lists as an alias are the same finding.
- A merged finding keeps the first scanner's id and the highest severity and CVSS score. The other ids go to `aliases`, and references and CWEs are combined.
- On `partial`, `vulnerabilities` holds the findings of the scanners that ran, and `failed_scanners` names the others.
- On `failed`, `vulnerabilities` is empty and the counts are 0. That means *not scanned*, not *clean*.

For `partial` and `failed` results, `scan_error` lists each failed scanner as `<scanner>: <reason>`, separated by `; `. For example: `trivy: scanner is not available on the server (scanner_unavailable), setup guide: <url>; osv: scan timed out`. The reason comes from a fixed set. The response never contains command lines, paths, stderr or upstream bodies; those go to the server log only.

| Cause | `scan_error` reason |
|---|---|
| `trivy`/`grype` not installed or not startable | `scanner is not available on the server (scanner_unavailable), setup guide: <url>` |
| `trivy`/`grype` installed but its vulnerability database is not downloaded yet, or the CLI reports a missing/corrupt database | `scanner vulnerability database is not ready (scanner_db_unavailable), setup guide: <url>` |
| 120 s limit reached | `scan timed out` |
| the scan was canceled | `scan was canceled` |
| the CLI exited with an error | `scanner exited with an error` |
| the CLI or OSV printed something that is not valid JSON | `scanner output could not be parsed` |
| the CLI printed more than 32 MiB | `scanner output exceeded the size limit` |
| ecosystem unknown to that scanner | `ecosystem is not supported by this scanner` |
| the Helm chart cannot be read, or renders nothing | `not scanned: the chart cannot be read, or renders nothing with its default values` |
| OSV unreachable or answering non-200 | `vulnerability database request failed` |
| anything else | `scan failed` |

The web UI shows failed scans as *Not scanned* and partial scans as *Partial*, never as clean.

The MCP tool `get_vulnerabilities` summarizes stored results and counts `failed` and `partial` scans in `failed_scans` ([MCP](../integrations/mcp.md)).

## Exporting findings (SARIF, CSV, JSON)

Vulnerability and secret scans can be downloaded for other tools. All export routes need an admin, take `?format=sarif|csv|json` (default `json`; anything else is `400 validation_failed`) and answer with `Content-Disposition: attachment`. The **Security** inbox has an **Export** menu (CSV, JSON, VEX) that exports the whole selection of its active filters (all pages, not just the loaded rows), see [Security findings](findings.md#exporting). The SARIF export is the per-scan API route below.

| Export | Route |
|---|---|
| One vulnerability scan | `GET /api/v1/repositories/{name}/vuln/scans/{id}/export` |
| Vulnerability scans across repositories | `GET /api/v1/vuln/scans/export`, with the [overview's](#the-overview-across-repositories) `repo`, `severity`, `status`, `scanner` and `quarantined` filters (`limit` and `cursor` are ignored; at most 2000 scans are read) |
| Secret scans of a repository | `GET /api/v1/repositories/{name}/secrets/scans/export[?flagged=true]` |
| One secret scan | `GET /api/v1/repositories/{name}/secrets/scans/{id}/export` |

**SARIF** is 2.1.0 (`application/sarif+json`), checked against the official `sarif-schema-2.1.0.json` by an integration-tagged test that fetches it from the OASIS repository:

- One **run** per scanner (`osv`, `trivy`, `grype`; the secret export has one run, `openartifact-secrets`). A scan that ran several scanners stores one merged finding list that does not say which scanner found what, so it gets its own run named after all of them (`osv+trivy`) instead of being duplicated across runs. A `partial` scan marks its run `executionSuccessful: false`; failed and pending scans have no findings and add none. With nothing to report the file holds one empty run.
- One **rule** per vulnerability id (the CVE/GHSA/OSV id; `helpUri` is `https://osv.dev/vulnerability/<id>`) or per secret type. The severity is the result `level` (critical and high are `error`, medium `warning`, low and unknown `note`) and the rule's `security-severity` property, which GitHub turns into its critical/high/medium/low label: the finding's CVSS score when the scanner gave one, otherwise 9.5, 8.0, 5.5, 3.0 (0.1 for unknown).
- One **result** per package and vulnerability (or secret finding), located by the relative artifact path `<repository>/<artifact_id>` (`artifactLocation.uri`, each segment percent-encoded, line 1) with the package URL as a logical location (`pkg:npm/lodash@4.17.20`; `pkg:generic/...?ecosystem=deb` for ecosystems without a Package URL type) and `partialFingerprints["openartifact/v1"]`, a hash of the repository, artifact, package and vulnerability id, so an upload of the same finding matches the earlier one.
- GitHub's limits are respected: rule ids are at most 255 characters (a longer id is cut and given a hash suffix), messages at most 1024, and at most 25000 results. If there are more, the **least severe are dropped**, the affected runs get `properties.truncated: true` and the response has `X-Export-Truncated: true` (also set when the cross-repository export hit its 2000-scan cap).
- Secret exports contain the secret type, description, severity and artifact only: no value, not even the redacted one, and no `line_hint`.

**CSV** has one row per finding: `repository, artifact_id, package_name, package_version, ecosystem, scanner, scan_id, scan_status, vulnerability_id, severity, cvss, fixed_in, summary, published_at, references` for vulnerabilities and `repository, artifact_id, scan_id, scan_status, type, description, severity` for secrets. Every cell that starts with `=`, `+`, `-`, `@`, a tab or a carriage return is prefixed with `'`, so a spreadsheet does not evaluate an advisory summary as a formula.

**JSON** is the scan as the read route returns it (`vulnerabilities` included); the cross-repository export is `{"scans": [...], "truncated": false}` with a `repository_name` on each scan, and the secret export drops `redacted_value` and `line_hint`.

### Uploading to GitHub code scanning

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' \
  'HOST/api/v1/vuln/scans/export?format=sarif&severity=high' -o openartifact.sarif

gh api repos/OWNER/REPO/code-scanning/sarifs \
  -f commit_sha="$(git rev-parse HEAD)" -f ref=refs/heads/main \
  -f sarif="$(gzip -c openartifact.sarif | base64 -w0)"
```

The API takes the gzipped, base64-encoded file (at most 10 MB compressed) and needs a token with `security_events` write access. In Actions use `github/codeql-action/upload-sarif` with `sarif_file: openartifact.sarif` instead. GitHub shows each run as its own tool; artifact paths are not files of the GitHub repository, so alerts appear in the Security tab without a source line.

### Importing into DefectDojo

Import the file as scan type **SARIF** (UI: *Import Scan Results*, or `POST /api/v2/import-scan/` with `scan_type=SARIF` and `file=@openartifact.sarif`). Each result's `level`, `ruleId` and artifact path become the finding's severity, title and file path; use *Reimport* so later uploads update the same findings.

## Secret scans

```sh
curl -sS -X POST HOST/api/v1/repositories/REPO/secrets/scan -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"artifact_id":"app-1.0.tgz","content":"<text to inspect>","metadata":{"name":"app"}}'
```

| Endpoint | |
|---|---|
| `POST …/secrets/scan` | `artifact_id` required; `content` (text) and/or `metadata` (object) are scanned |
| `GET …/secrets/scans[?flagged=true]` | list; `artifact_id` keeps the scans of one artifact, repeat it for several, at most 100 |
| `GET/DELETE …/secrets/scans/{id}` | read / delete |
| `GET …/secrets/scans/export[?flagged=true]`, `GET …/secrets/scans/{id}/export` | findings of all (or flagged) scans of the repository, or of one scan, as [SARIF, CSV or JSON](#exporting-findings-sarif-csv-json); never a secret value |
| `POST …/secrets/scans/{id}/quarantine` | `{"quarantined":true\|false}`; applies to the scan's `artifact_id` |

The result has `scan_status` `clean` or `flagged`, `finding_count` and `findings`. Findings never contain the secret: `type`, `description`, `severity`, `redacted_value` (always `****`: no part of the value and not its length) and `line_hint`, which only names the line the match starts on (`line 12`); no surrounding text is kept. Findings stored by earlier releases have an empty `line_hint`.

A text or a metadata object yields at most 1000 findings each: when it holds more matches, the findings of the rules the scanner tries first (`aws_access_key`, `aws_secret_key`, `github_token` and so on, in the built-in order; within a rule, the first matches in text order) are reported, the rest are dropped and the server logs `secret scan findings truncated`. Fix the secrets you are shown and scan again to see the others. The scan itself takes time linear in the size of the text.

| Rule (`type`) | Severity |
|---|---|
| `aws_access_key`, `aws_secret_key`, `stripe_key`, `private_key` | critical |
| `github_token`, `github_oauth`, `github_app_token`, `slack_token`, `google_api_key`, `npm_token`, `docker_hub_token` | high |
| `generic_api_key`, `generic_password`, `jwt_token` | medium |

The rule set is built in and not configurable.

## License scans and policies

A scan evaluates two sources and uses both:

1. **The stored package file**, when `artifact_id` is the id of a stored package of a format whose file declares licenses (Cargo, Ivy descriptors, Maven, npm, NuGet, PyPI, RubyGems): the licenses the package declares in its own metadata. See [License metadata](licenses.md) for what is read and in which order.
2. **The artifact's properties** (set them with the properties API, see [properties](../repositories/properties.md)): `license`, `License`, `spdx_id`, `spdxId`, or a comma-separated `licenses` / `Licenses`. This is how a license is recorded for Conan, Go, raw, Terraform and imported artifacts, and for ids that are not a stored package.

A property can add a license; it cannot hide or stand in for the one the package file declares: when the file declares a license, a property can violate `denied_licenses` but does not count towards `allowed_licenses`. This holds for license scans, property changes, promotion, copies and release bundles; promotion and copies match the properties of every file they copy against the deny lists of the target. Promotion judges every package file and version declaration on its own, so an allowed license of one does not cover another. Common names are normalized to SPDX ids (for example `MIT License` → `MIT`, `Apache 2.0` → `Apache-2.0`, `gpl-3.0` → `GPL-3.0-only`); anything else is kept as written. Entries that are not SPDX expressions after normalization (a raw `BSD`, the classifier `BSD License`, free text) are listed in `unresolved_licenses` and flagged in the web UI: they are kept as written because they do not name one license, so a policy can only match them by that exact text. Each result carries `license_source` (`artifact`, or `client_declared` when the licenses only come from properties). A package file whose metadata is oversized or ambiguous makes the scan answer `422 unsafe_artifact`; with a blocking policy, so does a package file that cannot be read (`422 unreadable_artifact`). A request containing `metadata` is rejected.

| Endpoint | |
|---|---|
| `POST …/license/scan` | body `{"artifact_id":"…"}`; returns the licenses, `policy_violations` (always an array), `quarantined` and `quarantine_approved` |
| `GET …/license/scans`, `GET …/license/scans/{id}` | results (with `quarantined` / `quarantine_approved`; `policy_violations` are only returned by `POST …/license/scan`); the list takes `artifact_id` as [above](#list-the-results-of-a-repository) |
| `POST …/license/scans/{id}/quarantine` | body `{"quarantined":true\|false}`; quarantine an artifact by hand or [approve](#quarantine-after-upload) it |
| `GET/POST …/license/policies`, `PUT/DELETE …/license/policies/{id}` | policies of this repository (the list also shows global ones) |
| `GET/POST /api/v1/admin/license/policies` | global policies (apply to every repository) |

Policy fields: `name` (required, max 255), `description`, `action` (`warn` default, `block`, `allow`), `allowed_licenses`, `denied_licenses`, `enabled`. **`enabled` defaults to `false` when omitted on create**, and disabled policies are ignored.

Evaluation: a license is a violation when any identifier in it is in `denied_licenses`; and if `allowed_licenses` is set, a violation is raised when none of the artifact's licenses is allowed. Matching is case-insensitive and treats the spellings of one license version as the same: `GPL-3.0`, `GPL-3.0-only`, `GPL-3.0+`, `GPL-3.0-or-later` and `GPLv3` all match one policy entry, so a policy entry written with any of them covers the others (`GPL-3.0` is a different entry from `GPL-2.0`). SPDX expressions are evaluated with SPDX precedence: `AND` binds tighter than `OR` and parentheses group, so `A AND B` needs every identifier allowed, `A OR B` needs one branch allowed, and `MIT AND (Apache-2.0 OR GPL-3.0-only)` is admitted by an allow list of `MIT` and `Apache-2.0`. A deprecated id with an exception, such as `GPL-2.0-with-classpath-exception`, matches the entry of its base license (`GPL-2.0`). Text that is not a valid expression (`MIT GPL-3.0-only`, an unclosed parenthesis) needs every identifier in it allowed. Package metadata that joins licenses with `/` (`MIT/Apache-2.0`, the old Cargo form), `;`, `|` or `,` is split at those characters too, and because such a string does not say which license applies it is treated like `AND`: every identifier must be allowed (`MIT/GPL-3.0` is refused by an allow list of `MIT`, admitted by one of `MIT` and `GPL-3.0`), and any denied identifier is a violation. Each violation is returned with `policy_id`, `policy_name`, `action` and `violation`. **An artifact that declares no license never violates a policy**, not even an allow list: policies match licenses, they do not require one. License fields given as objects (`{"type": "MIT"}`, the legacy npm and Maven shapes) are read like plain strings. A declared name that is not a known alias or SPDX identifier is compared as written: it cannot match a deny entry, but it is not in an allow list either.

What the `action` does:

| `action` | License scan, properties change | Upload |
|---|---|---|
| `allow` | violations are reported; nothing else happens | not evaluated |
| `warn` | violations are reported; nothing else happens | the violation is logged and the upload goes through |
| `block` | the artifact is [quarantined](#quarantine-after-upload) | rejected with `403 LICENSE_BLOCKED` |

Only enabled policies count, and a repository's own policies apply together with the global ones.

### Blocking licenses

When the repository has an enabled policy with `action: "block"`, an upload is rejected if a license declared in the package file itself is in `denied_licenses`, or if `allowed_licenses` is set and none of the declared licenses is allowed. The check runs after the metadata has been read and validated and before anything is stored, so a rejected upload leaves no package behind:

```http
HTTP/1.1 403 Forbidden
{"error":"upload rejected: the package license is blocked by a license policy (license GPL-3.0-only is denied)",
 "code":"LICENSE_BLOCKED","licenses":["GPL-3.0-only"],
 "policies":[{"policy_id":"…","policy_name":"no copyleft","action":"block","violation":"license GPL-3.0-only is denied"}]}
```

`licenses` lists the normalized licenses that were read from the package and `policies` the violated blocking policies. If the policies cannot be read the upload is refused rather than admitted unchecked: `500` with `code` `LICENSE_POLICY_UNAVAILABLE`.

The license is read from the uploaded package file itself, not from what the client says about it (details and precedence in [License metadata](licenses.md)); the client's own fields are only a fallback for a file that declares none. Per format:

| Format | Where the license is read |
|---|---|
| Cargo | `package.license` of the `Cargo.toml` inside the `.crate`; the publish metadata's `license` is only the fallback. The crate is read before the duplicate-version check |
| Conan, Go, raw, Terraform | the upload carries no license: not checked at upload. Set the license as a [property](../repositories/properties.md) and the [after-upload path](#quarantine-after-upload) applies |
| Conda | `license` in `info/index.json`, for both `.tar.bz2` and `.conda` |
| Debian | the `License:` field of the control file (few `.deb` files have one) |
| Docker / OCI | the `org.opencontainers.image.licenses` annotation of the manifest, or the same label in the image config when that blob is already stored in the repository. Checked when the manifest is pushed; layers pushed before it stay stored as unreferenced blobs |
| Helm | the `artifacthub.io/license` chart annotation |
| Ivy / sbt | `<license name>` of an uploaded `ivy.xml`, or `<licenses>` of a `.pom`; other files of the module are not checked |
| Maven | the `<licenses><license><name>` of an uploaded `.pom` (the `<url>` when a license has no name and the URL is a canonical one); licenses are not inherited from a parent pom. A rejected `.pom` also quarantines the sibling files of the same group, artifact and version that were already uploaded (best effort), because `mvn deploy` sends the jar first |
| npm | `license` (a string or `{"type": …}`), else the legacy `licenses` array, of the `package.json` inside the tarball of every version in the publish body; the manifest in the publish JSON is only the fallback. Unpublish (`-rev`) requests are not checked |
| NuGet | `<license type="expression">` in the root `.nuspec`, else a `licenseUrl` that names one license (`https://licenses.nuget.org/<expression>` or a canonical URL such as apache.org or opensource.org). Any other `licenseUrl` carries no identifier and is not checked |
| PyPI | the wheel's `METADATA` or the sdist's `PKG-INFO` (`.tar.gz`, `.zip`): `License-Expression`, else a short single-line `License:`, else the `License ::` classifiers. The form fields `license_expression`, `license` and `classifiers` are only the fallback for files that declare none or are not a wheel or sdist |
| RPM | the `License` tag of the package header |
| RubyGems | the gemspec `licenses` in the gem's `metadata.gz`. Checked before the duplicate-version check, so re-pushing a version under a block policy answers 403, not 409 |

A package whose own licenses cannot be read from its file while the repository has a blocking policy (a PyPI `.egg`, a damaged archive, an unparsable `.pom`) is refused with `422` and code `LICENSE_METADATA_UNREADABLE`, because the client's own fields must not decide a blocking policy; without one the fields are the fallback. A package whose own metadata cannot be read safely (a metadata file or decompressed stream over the size limits, or two candidate metadata files in one archive) is refused with `422` and code `LICENSE_METADATA_UNSAFE`. Names are matched after the normalization described above. Free text that is not a known name or SPDX identifier (a Maven `<name>` such as `Our Company License`) cannot match a deny list, so only an allow list rejects it. Proxy-cache fills and group repositories are not upload paths and are not checked on the way in; an artifact fetched through a proxy can still be quarantined by a license scan or a license property. Creating or changing a policy does not re-examine artifacts that are already stored: scan them again.

### Quarantine after upload

A license that is only known after the upload (a license scan, or a change of the artifact's license [properties](../repositories/properties.md) through `PUT`/`PATCH`, which also covers raw, Go, Conan, Terraform and imported artifacts) cannot reject anything any more. Instead, when a `block` policy is violated the artifact is **quarantined**: downloads answer `403 ARTIFACT_QUARANTINED` (see [Quarantine](#quarantine)) until an admin approves it.

- A quarantined artifact stays quarantined across re-scans and edits of its license properties; changing the license to something allowed is not a way around the block. Only `POST …/license/scans/{id}/quarantine` with `{"quarantined":false}` releases it (and `true` quarantines it again by hand). The web UI has the same Approve and Quarantine buttons on license findings in **Security** (`/security?type=license`).
- An approval is stored with the licenses it was granted for (`quarantine_approved: true`). Re-scanning the same licenses keeps it approved; if the licenses recorded later differ, including a different spelling of the version such as `GPL-3.0-or-later` after approving `GPL-3.0-only`, and a blocking policy is violated, the artifact is quarantined again.
- If a property change is saved but the policy cannot be evaluated, the request answers `500` ("properties saved, but the license policy could not be evaluated") and the artifact is not quarantined until the next scan.
- The quarantine matches on the scan's `artifact_id`, exactly like the other scan types, so scan under the identifier the artifact is served under.
- Licenses suggested by [AI analysis](../integrations/ai-analysis.md) are advisory and are not evaluated against policies.

## SBOM and VEX

SBOM generation, formats, downloads and VEX documents are described in [SBOM and VEX](sbom.md).

## Quarantine

Quarantining a vulnerability, secret or license scan result makes the server refuse downloads of that artifact. This applies in every repository format, on the hosted, proxy-cache and API download paths:

```http
HTTP/1.1 403 Forbidden
{"error":"artifact is quarantined","code":"ARTIFACT_QUARANTINED"}
```

A proxy or group repository answers with the [block-reason contract](../repositories/hosted-proxy-group.md#blocked-downloads) instead: `403`, the header `X-OA-Block-Reason: quarantine` (`license` when only a license result holds the artifact) and `"code":"BLOCKED_BY_POLICY"` in the body. Docker proxies keep the registry `DENIED` error.

To release an artifact, set `quarantined` back to `false`. An artifact has one vulnerability scan per set of scanners, and each quarantined one blocks it: release all of them (`GET …/vuln/scans?artifact_id=` lists them). **Release** in the web UI does. For a vulnerability or secret scan you can also delete the result. License results cannot be deleted; approve them with `POST …/license/scans/{id}/quarantine` (see [Quarantine after upload](#quarantine-after-upload)).

- A `block` license policy quarantines license results automatically. The other scan types are quarantined only when you set `quarantined`.
- If the quarantine state cannot be read, the request fails closed with `500`.
- To take a decision back without overriding someone else's, send the `updated_at` from its answer as `if_updated_at`. If the scan was decided on or scanned again since, nothing changes and the answer is `409 scan_changed`. **Undo** in the web UI works this way: it reverts only the scan results that action changed and leaves later decisions in place.
- AI analysis may recommend quarantine but never applies it. The recommendation is stored for review ([AI analysis](../integrations/ai-analysis.md)).
- The web UI has the same toggle on the findings of the **Security** inbox and on the **Security** tab of the artifact page.

### How an artifact is matched

An artifact matches when its scan's `artifact_id` equals an identifier the download handler knows it by. A leading slash is ignored. Every format knows a package under the ID the package listing returns, the one the web UI and the OSV worker scan under. A scan recorded under an ID the client never requests quarantines nothing.

| Format | What a quarantined ID blocks |
|---|---|
| Docker | the manifest the tag points at (by tag or digest) and the config and layer blobs it references |
| Terraform | the download; the check runs again when the 15-minute download ticket is redeemed |
| Conan | every file and binary package of the recipe revision |
| Go | the `.zip`, `.mod` and `.info` of the version |
| Maven, npm, raw | also the file path, for example `com/acme/lib/1.0/lib-1.0.jar`, `name@version` or `name/-/<tarball>`, or the raw file path |

For Docker, blob `GET` and `HEAD`, cross-repository mount and promotion are blocked. A layer shared with another image is blocked for both while the quarantined image holds it. Docker proxy repositories block pulls of the manifest and its blobs the same way, and the images listed by a quarantined image index too. To find them, the proxy fetches manifests it has not cached from the upstream; a manifest the upstream does not have or cannot deliver in time blocks nothing else until it can be read, and a warning is logged. A pull that would need more than 256 such fetches answers `500` until later requests have read them all.
