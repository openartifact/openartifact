<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Upgrading

Use this page to move a running OpenArtifact to a newer version without losing data, and to undo an upgrade that went wrong. You replace the binary or image; the server migrates the database forward on its own when it starts.

Start with [Before you upgrade](#before-you-upgrade), follow the steps for [your install method](#upgrade-with-docker-compose), and read the [version notes](#version-notes) for every release between yours and the new one. [Rollback](#rollback) explains how to go back.

## Before you upgrade

1. Read the notes of every version you skip, starting with the **What you must do** list at the top of each. Releases and their generated notes are on the [GitHub releases page](https://github.com/openartifact/openartifact/releases).
2. Back up the database and the blob store ([backup](../operations/backup.md)). A rollback needs both. Take the blob store copy as a snapshot of the bucket or volume: an archive made by `oa backup create` does not contain the sidecars of the [recovery journal](../operations/rebuild-from-storage.md).
3. Store the [secrets to preserve](#secrets-to-preserve) safely and reuse them unchanged.
4. If you run several replicas, check the notes for a **Recreate upgrade** warning. Some versions (0.5.0 and 0.6.0) cannot run old and new replicas together.
5. Optional: run the migrations as a separate step first ([migrating separately](#migrating-separately-from-the-rollout)).

After the upgrade, call `GET /health`. The `version` field shows the running version and `status` should be `healthy`.

## Upgrade with Docker Compose

Run these commands in the checkout of the new version:

```sh
git fetch --tags && git checkout vX.Y.Z
diff docker/.env.example docker/.env   # look for new required variables
make docker-up                         # rebuilds the image and recreates the container
```

- Compare `docker/.env` with `docker/.env.example` after every upgrade. A new required variable stops `docker compose` with a message that names it.
- `make docker-up` runs `docker compose -f docker/docker-compose.yml --env-file docker/.env up -d --build` and stamps the version, commit and build time.
- The four named volumes survive the upgrade: `postgres_data`, `artifacts_data`, `backups_data` and `scanner_cache`. Never use `docker compose down -v` to upgrade, because it deletes them.
- Migrations run when the new container starts.
- To run a released image instead of building, set the service image to `ghcr.io/openartifact/openartifact:X.Y.Z`, then run `docker compose pull && docker compose up -d`.
- The compose file pins the PostgreSQL major version, and a new release can change it: 0.27.0 moved it from 18 to 19, which needs a dump and restore. See [Move a PostgreSQL 18 volume to PostgreSQL 19](#move-a-postgresql-18-volume-to-postgresql-19).

### Move a PostgreSQL 18 volume to PostgreSQL 19

Since 0.27.0 the compose file runs `postgres:19-alpine`. PostgreSQL 19 does not start on a data directory written by 18: the `postgres` container keeps restarting (`docker compose ps` shows `Restarting`) and OpenArtifact waits for it. Your data is intact in the `postgres_data` volume; it just needs a dump and restore into a 19 cluster.

Before you start:

- Save the script below as `pg18-to-19.sh` in the checkout and run it there with `sh pg18-to-19.sh`, with the same `docker/.env`. Don't paste it into an interactive shell: `set -e` would close the shell at the first error.
- The script keeps its files in `~/openartifact-pg18-backup`, outside the checkout, because `make docker-up` sends the checkout to the image build. That directory needs free space for about twice the size of the database: the dump and a copy of the old volume.
- The script finds the volume through the Compose project, so `COMPOSE_PROJECT_NAME` is honoured. If you use `-p` with `docker compose`, set `COMPOSE_PROJECT_NAME` to that name instead while you run the script, so that `make docker-up` at the end starts the same project.

```sh
set -euC  # stop at the first failing step; never overwrite a file
umask 077 # the files below hold all data and the password hashes
C() { docker compose -f docker/docker-compose.yml --env-file docker/.env "$@"; }
B=$HOME/openartifact-pg18-backup
mkdir -p "$B"
VOL=$(C config | sed -n 's/^name: //p')_postgres_data
# The database user as Compose resolves it (docker/.env is not shell code).
PGUSER=$(C run --rm --no-deps -T --entrypoint printenv postgres POSTGRES_USER)
# Waits up to two minutes for the server in a container, over TCP: the server
# the image runs while it initializes accepts only socket connections. Stops
# with the container log as soon as the container is no longer running.
ready() {
  i=0
  until docker exec "$1" pg_isready -q -h 127.0.0.1 -U "$PGUSER"; do
    s=$(docker inspect -f '{{.State.Status}} (exit code {{.State.ExitCode}})' "$1")
    case $s in running*) ;; *) docker logs "$1"; echo "PostgreSQL $s" >&2; return 1 ;; esac
    i=$((i + 1))
    if [ "$i" -ge 120 ]; then docker logs "$1"; echo "PostgreSQL not ready after 2 minutes: $s" >&2; return 1; fi
    sleep 1
  done
}
trap 'docker rm -f oa-pg18 >/dev/null 2>&1 || true' EXIT

if [ "${1-}" = --restore-again ]; then
  # A restore that stopped: start over on a new volume. The files in $B stay.
  C down
  docker volume rm "$VOL"
  rm -f "$B/pg18-restore.sql"
else
  docker volume inspect "$VOL" >/dev/null # stop here if the volume is not there

  # 1. Stop everything and keep the volumes (never `down -v`).
  C down

  # 2. Dump with a temporary PostgreSQL 18 container on the old volume, and
  #    check that the dump is complete.
  docker run -d --name oa-pg18 -v "$VOL":/var/lib/postgresql docker.io/postgres:18-alpine
  ready oa-pg18
  docker exec oa-pg18 pg_dumpall --clean --if-exists -U "$PGUSER" > "$B/pg18-dump.sql"
  docker rm -f oa-pg18
  tail -n 3 "$B/pg18-dump.sql" | grep -q 'PostgreSQL database cluster dump complete'

  # 3. Keep a checked copy of the old volume, then replace it with an empty one.
  docker run --rm -v "$VOL":/v:ro -v "$B":/b docker.io/alpine sh -c \
    "test ! -e /b/pg18-volume.tgz && umask 077 && tar czf /b/pg18-volume.tgz -C /v . \
     && tar tzf /b/pg18-volume.tgz >/dev/null && chown $(id -u):$(id -g) /b/pg18-volume.tgz"
  docker volume rm "$VOL"
fi

# 4. Start PostgreSQL 19 on a new volume.
C up -d postgres
ready "$(C ps -aq postgres)"

# 5. Restore, stopping at the first error. The new cluster already has your
#    user, which cannot drop or create itself: leave those two statements out.
#    pg_dumpall quotes the name only when it needs quoting.
grep -vxF -e "DROP ROLE IF EXISTS $PGUSER;" -e "DROP ROLE IF EXISTS \"$PGUSER\";" \
          -e "CREATE ROLE $PGUSER;" -e "CREATE ROLE \"$PGUSER\";" \
          "$B/pg18-dump.sql" > "$B/pg18-restore.sql"
C exec -T -e PGOPTIONS=-cclient_min_messages=warning postgres \
  psql -X -q -v ON_ERROR_STOP=1 -U "$PGUSER" -d postgres < "$B/pg18-restore.sql" > /dev/null

# 6. Start OpenArtifact (`C up -d` instead if you run a released image).
make docker-up
```

- Each step stops the script when it fails, and a server that stops or does not become ready within two minutes stops it with its log and state. Nothing is removed before the dump is complete and the copy of the volume can be read.
- The script stops rather than overwrite a `pg18-dump.sql`, `pg18-restore.sql` or `pg18-volume.tgz` left in `~/openartifact-pg18-backup` by an earlier run: move them away first.
- If the restore stops with an error, OpenArtifact is not started. Fix the cause (often a full disk), then run `sh pg18-to-19.sh --restore-again`. It removes the partly restored PostgreSQL 19 volume and restores the dump again on a new one; the three files stay.
- The three files are readable only by you. Check the data before you delete them: sign in and open a repository.
- The `artifacts_data` volume is not touched.

To stay on PostgreSQL 18 instead, before running the script, change the `postgres` service image in `docker/docker-compose.yml` to `docker.io/postgres:18-alpine` and run `make docker-up`. Your volume starts as before; no dump is needed. Pin it again in later upgrades, because the checkout of a new version carries `postgres:19-alpine`.

Once the script has removed the old volume, pinning 18 alone starts PostgreSQL on an empty database. To go back to 18 then, before OpenArtifact runs on it, rebuild the old volume from its copy, pin `postgres:18-alpine` as above, and run `make docker-up`. Use the `C`, `B` and `VOL` lines from the top of the script:

```sh
C down
docker volume rm "$VOL"
docker volume create --label com.docker.compose.project="${VOL%_postgres_data}" \
  --label com.docker.compose.volume=postgres_data "$VOL"
docker run --rm -v "$VOL":/v -v "$B":/b:ro docker.io/alpine tar xzf /b/pg18-volume.tgz -C /v
```

## Upgrade with Helm

The chart has its own version, separate from the application version. The image tag defaults to the chart's `appVersion`; override it with `image.tag`.

```sh
helm upgrade openartifact oci://ghcr.io/openartifact/charts/openartifact \
  --namespace openartifact -f my-values.yaml
# classic repository: helm repo update && helm upgrade openartifact openartifact/openartifact -n openartifact -f my-values.yaml
```

- Pods apply migrations at startup (`config.migrateOnStart`, default `true`). During a rolling update the old pods keep running against the migrated schema until they are replaced. An older version is not guaranteed to work with a newer schema.
- With a single `ReadWriteOnce` volume the Deployment uses `Recreate`, so an upgrade has a short downtime. Object storage or a `ReadWriteMany` volume allows rolling updates.
- The chart generates a Secret (`AUTH_HMAC_KEY`, `OPENARTIFACT_SECRET_KEY`) and reuses it on upgrade. This does not work with `helm template`, which Argo CD and similar tools use. Create the Secret yourself and set `secrets.existingSecret`.

Chart options are in the [chart README](https://github.com/openartifact/helm-charts/blob/main/charts/openartifact/README.md).

## Upgrade the binary

1. Stop the old process.
2. Replace the `openartifact` binary (and `resetpw`) with the new release.
3. Check the configuration: `./openartifact verify openartifact.yaml`.
4. Start it with the same configuration.

Compare your file with the new `openartifact.example.yaml` and the root [`.env.example`](../../.env.example) for added keys ([configuration](configuration.md)).

## Secrets to preserve

Keep these identical across upgrades, restores and replicas:

| Setting | What it protects |
|---|---|
| `OPENARTIFACT_SECRET_KEY` | Encrypted values: webhook secrets, upstream passwords, SSO client secrets, AI keys, storage credentials, signing keys |
| `AUTH_HMAC_KEY` | Login state of OIDC and SAML sign-in |
| `OPENARTIFACT_SAML_SP_CERT` and `OPENARTIFACT_SAML_SP_KEY` | The SAML service-provider certificate registered at your identity provider |
| `BASE_URL` | SAML callback addresses and links in webhooks and events |

If you lose or change one:

- **`OPENARTIFACT_SECRET_KEY`:** values stored encrypted (`enc:v1:...`) can no longer be decrypted. Removing the key makes reading them fail. Setting it for the first time leaves existing plaintext values readable.
- **`AUTH_HMAC_KEY`:** in-progress OIDC and SAML logins fail. Sessions and API tokens are not affected. If you do not set it, the server generates a random key once, stores it in the database and shares it between replicas. A configured value wins.
- **SAML key and certificate:** if you do not set them, the server generates a self-signed pair once and stores it in the database, encrypted when `OPENARTIFACT_SECRET_KEY` is set. If the database is lost, the new pair must be registered again at the identity provider.
- **`BASE_URL`:** the SAML entity ID and ACS URL derive from it, so changing it breaks existing identity-provider registrations. Without it, package-metadata links follow the request host.

Docker Compose requires `OPENARTIFACT_SECRET_KEY` and `AUTH_HMAC_KEY` and refuses to start while either is unset in `docker/.env`. It also passes `BASE_URL` and `OPENARTIFACT_TRUSTED_PROXIES` through. The SAML key and certificate need a compose override; see [installation](installation.md#docker-compose). Keep `docker/.env` and any compose override in your backup.

## Versions and image tags

- The `VERSION` file at the repository root is the release version. Releases are cut from tags `vX.Y.Z`, and the release workflow fails unless `VERSION` equals the tag without the `v`.
- A tag with a `-` (for example `v1.0.0-rc.1`) is a pre-release.
- Images are published to `ghcr.io/openartifact/openartifact` for `linux/amd64` and `linux/arm64`, with tags `X.Y.Z` (no `v`) and `X.Y`. The `latest` tag moves only for tags without a pre-release suffix. Pin an exact `X.Y.Z` in production.
- Release archives (`openartifact_<version>_<os>_<arch>.tar.gz`, `oa_...`) and `SHA256SUMS` are attached to the GitHub release. To verify them, see [installation](installation.md#release-archives) and [signing](../security/signing.md).
- A binary built without `-ldflags` reports version `dev`. The compose file builds from the checkout and takes the version, commit and build time from `OPENARTIFACT_VERSION`, `OPENARTIFACT_COMMIT` and `OPENARTIFACT_BUILD_TIME` (defaults `dev`, `unknown`, `unknown`). `make docker-up` fills them from the `VERSION` file and git.
- `openartifact -version` prints what a binary was stamped with.

## Database migrations

- Migrations are SQL files built into the binary and applied in file-name order. The server records each applied file in the `schema_migrations` table with its checksum.
- They run at every start unless `MIGRATE_ON_START=false`. Several replicas can start at once: only one applies each migration.
- Each file runs in its own transaction. Files named `*.no_tx.sql` run without one, because `CREATE INDEX CONCURRENTLY` cannot run in a transaction.
- **Forward-only.** There are no down migrations. If the checksum of an applied migration differs from the one in the binary, the server stops with a `checksum drift` error.
- A failed migration is rolled back, and the server logs `auto-migrate failed` and exits with status 1.
- Running a new binary against an old database applies the pending migrations. There is no dry-run mode.
- **Exception:** 0.15 ships one squashed baseline and refuses a 0.14 database. See [0.15.0](#0150). New migrations start at `002`.

### Migrating separately from the rollout

Set `MIGRATE_ON_START=false` (exactly this lowercase string) and run the migrations as a one-off step before starting the new version, with the same database settings:

```sh
./openartifact -migrate                     # binary: applies migrations and exits
docker compose -f docker/docker-compose.yml run --rm openartifact ./openartifact -migrate
```

With `MIGRATE_ON_START=false` the server logs `automatic migrations skipped` and does not check the schema version. A new binary against an unmigrated database can fail at query time. From a source checkout, `make migrate` does the same.

## Rollback

Migrations are forward-only, so going back means restoring the backup you took before the upgrade:

1. Stop the new version.
2. Restore the database backup taken before the upgrade.
3. Restore the blob store snapshot that matches that backup if artifacts were uploaded or deleted in between, or if the [recovery journal](../operations/rebuild-from-storage.md) ran: it writes sidecars to the blob store. The journal is on by default.
4. Start the older version.

An older binary does not refuse a database with newer migrations, because it only checks the migrations it knows. A newer schema is not guaranteed to work with it, so do not skip the restore. See also [disaster recovery](../operations/disaster-recovery.md).

## Version notes

Newest first. Each version starts with **What you must do**; the text below it lists the details. When you skip versions, read every section between yours and the target.

### 0.34.1

**What you must do**

Nothing. Upgrading is recommended for every 0.34.0 installation and for older ones. The [migration](#database-migrations) `079` only replaces a database function.

**What changes**

- **Uploads through presigned URLs.** The size and SHA-256 are checked on the bytes as they are stored, whatever `Content-Encoding` the client set. On Google Cloud Storage, `complete` refuses an object stored with `Content-Encoding: gzip`: upload it without that header.
- **NuGet minimum age.** The `.nupkg` and `.nuspec` of a version that the upstream has not registered yet answer `403`, as the version list already left it out. See [NuGet minimum age](../formats/nuget.md#minimum-age-and-curation).
- **Password change.** A user who must change the password has to choose a different one: `POST /api/v1/auth/change-password` answers `400` for the current one. Check scripts that set the first password.
- **Hugging Face proxies.** Slow clients no longer delay requests to other proxy repositories.
- **Large repositories.** Deleting, purging or restoring a repository with many files is faster.
- **Downloads.** A ranged download opens the blob at its offset. Presigned downloads stay on with cold storage tiers or a replica.
- **Terraform proxies.** Removing a cached version removes its files.
- **Maven groups.** Versions stay listed when an old `maven-metadata.xml` of a member names a release at the top.
- **npm.** Unpublishing a version keeps a dist-tag that was moved to another version at the same time. `npm deprecate` succeeds when nothing changes.
- **RubyGems.** `gem yank --platform ruby` yanks only the `ruby` build. Without `--platform` every build of the version is yanked, as before.
- **CRAN and Conda proxies.** An archived CRAN package no longer answers `404` while the archive is asked. A Conda package missing from the cached index makes the proxy refresh that index, at most once per minute.
- **Docker.** Pushes that share layers no longer block each other with a database deadlock.
- **Cleanup and quotas.** Deleted files are given back to the quota once, together with the deletion.
- **Users.** Editing a user no longer cancels a forced password change.
- **Error answers.** Failed reads of hosted repositories are sent with `Cache-Control: no-store`.
- **OSV webhooks.** The first import of an ecosystem stays silent until it has been matched completely, also after a restart.

### 0.34.0

**What you must do**

Check the points that apply to you. All are for after the upgrade, unless they say otherwise. The rows changed by the [migrations](#database-migrations) stay changed, so back up first.

- **Take a new backup.** Only archives made by this version include curation rules, license and storage policies, and quarantines.
- **Scan `deb` packages again.** Scan images and hosted repositories with `deb` packages: scans now look a package up by its Debian source package, so they can report advisories that were missed before (`libssl3` has its advisories under `openssl`).
- **Scan licenses again.** License allow lists are now judged per file or version, on the licenses a package declares. Run the license scans again to update stored results.
- **Image gate.** If a blocking license policy has `allowed_licenses`, expect `GET …/gate?digest=` and `oa gate` to fail for images they passed before: every package of the SBOM must have an allowed license. See [gates for pipelines](../security/scanning.md#gates-for-pipelines).
- **Scan lists.** Page through `GET /api/v1/repositories/{name}/vuln/scans` in scripts and API clients: it returns 50 scans per page by default (`page`, `per_page` up to 100, `total`, `has_more`).
- **Vulnerabilities in scan lists.** Pass `include_vulnerabilities=true` to that endpoint if you read each scan's `vulnerabilities`: they are left out by default. Stop expecting them from `oa vuln list --format json`.
- **Scan imports.** `POST …/vuln/scans/import` answers `422` to a document of another format than declared, a SARIF run that failed or has no `results`, and a finding without an id. Check your pipelines. See [scan imports](../security/scanning.md#container-images).
- **Proxy disk space and limits.** Check the free space for temporary files: the server downloads up to 32 files from upstreams at once, 16 per repository, and metadata has 32 places of its own.
- **The old download limit.** Set `OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES=16` to keep 16 places for files. Metadata then has 16 too, and one repository can use 8 of each.
- **Project tokens.** Reissue tokens that stop working: tokens whose role is above what their creator holds today are revoked.
- **Secret findings.** Findings stored before the upgrade have an empty `line_hint`. Scan again if you need it.
- **Rebuild from storage.** Before you rely on `openartifact rebuild --deep`, [sign the existing sidecars](../operations/rebuild-from-storage.md#signatures): it skips unsigned objects that lost their metadata.
- **Blocked repositories.** `blocked` now also refuses reads and writes of hosted and group repositories. If you set it on one that is still in use, set it to `false` first. See [blocking a repository](../repositories/hosted-proxy-group.md#blocking-a-repository).
- **Links to `.deb` files.** A hosted `.deb` is served only at the path in the package index. Update scripts that use another path.
- **Quay-compatible API.** A permission target covers one image, not the images nested under its name. The upgrade removes robot accounts, teams and targets that no longer belong to a repository.
- **OIDC trust policies.** On a shared issuer, a policy must name a complete owner when you create it or change its issuer or conditions. Existing policies keep working and log a warning. See [tokenless CI](../integrations/ci.md#tokenless-ci-oidc-token-exchange).
- **Tiering policies.** `path_glob` now matches the image name of Docker manifests and layers, not their digest. Check policies that select Docker content, with a dry run. See [policies](../operations/storage-tiering.md#policies).
- **`oa apply` manifests.** `True` and `TRUE` are read as `true`. Run `oa diff` if your manifests use these spellings, for example for `immutable_releases`.
- **Server URL of `oa`.** A command that changes something follows only a `307` or `308` to the same host. Give `--server` or `OA_SERVER` the URL the server is reached at.
- **Lockfile checks.** `oa check` reads more entries of npm, pnpm and Yarn lockfiles, so a job that passed before can fail.
- **Tekton.** Update the installed tasks and StepActions: a failed upload or an unreadable Snapshot now fails the task.
- **Alpine mirror.** If you set the OSV mirror `ecosystems` yourself, add `Alpine` to scan `apk` packages.
- **Trash API clients.** Terraform providers are listed under the kind `terraform_module`; `terraform_provider` is no longer a kind of the API or CLI.

**Changes.**

- **Migrations.** `053` to `078` add columns, tables, views, functions and indexes. `062` requests one full OSV re-match, `065` repairs blob keys, `071` clears `line_hint` of stored secret findings, `076` narrows Quay targets and `077` deletes orphaned Quay objects. Maven POMs stored before are read again in the background. See [database migrations](#database-migrations).
- **Long migrations and locks.** `059`, `060` and `073` build indexes without blocking writes, which takes a while on large tables. `057` also checks the whole audit log. Several wait at most 5 or 10 seconds for their lock; if that takes longer, startup stops with `migration failed`. Start the server again, at a quieter moment if it repeats. Others wait without a limit, so do not upgrade while a database backup is running.
- **Use the new settings only when every replica runs the new version.** Older versions ignore host name mappings, `security_read`, cache retention, `keep_downloaded_since_days` and `npm_audit_upstream`, and do not record downloads.
- **A Docker repository on its own host name.** `docker.hostnames` serves a repository at the root of a host name, so a proxy works as a registry mirror ([#726](https://github.com/openartifact/openartifact/pull/726)). See [A repository on its own host name](../formats/docker.md#a-repository-on-its-own-host-name).
- **Read-only security access.** The `security_read` permission action grants findings, scan results, SBOMs and VEX documents, and nothing else ([#727](https://github.com/openartifact/openartifact/pull/727)). See [Reading security results](../security/rbac.md#reading-security-results).
- **Alpine vulnerability scans.** `apk` packages of images and `apk` repositories are scanned with OSV, Trivy and Grype, for Alpine 3.2 to 3.25 ([#728](https://github.com/openartifact/openartifact/pull/728)). See [Alpine packages](../security/scanning.md#alpine-packages).
- **Cleanup keeps downloaded versions.** `keep_downloaded_since_days` keeps versions downloaded recently. Content already stored counts as used at the upgrade ([#729](https://github.com/openartifact/openartifact/pull/729)). See [Keeping downloaded versions](../repositories/cleanup-and-quotas.md#keeping-downloaded-versions).
- **Proxy cache retention.** Proxy repositories can delete old or unused cached files, and an admin can remove them by hand. Both retention settings are off by default ([#730](https://github.com/openartifact/openartifact/pull/730)). See [Cache retention](../repositories/hosted-proxy-group.md#cache-retention).
- **Release bundles in Dependency-Track.** A sealed bundle can be pushed as one project, with an attached CycloneDX document or the merged SBOMs of its items ([#731](https://github.com/openartifact/openartifact/pull/731)). See [Release bundles](../security/dependency-track.md#release-bundles).
- **`npm audit`.** npm repositories answer it from the local OSV mirror. A proxy can forward it with `npm_audit_upstream`, off by default ([#732](https://github.com/openartifact/openartifact/pull/732)). See [npm audit](../formats/npm.md#npm-audit).
- **Maven dependents.** A package version shows which stored POMs declare it, and findings can be filtered by the hosted packages that pull them in ([#733](https://github.com/openartifact/openartifact/pull/733)). See [Dependents](../formats/maven.md#dependents).
- **Blocked repositories.** `blocked` refuses all content reads and writes, also for hosted and group repositories, including web upload and download, federation and promotion ([#902](https://github.com/openartifact/openartifact/pull/902)). See [Blocking a repository](../repositories/hosted-proxy-group.md#blocking-a-repository).
- **Quarantine and curation.** Both also apply to web downloads and cached proxy files. A Docker proxy also holds the layers and child manifests of a quarantined image. Cleanup and garbage collection keep quarantined content ([#802](https://github.com/openartifact/openartifact/pull/802), [#902](https://github.com/openartifact/openartifact/pull/902), [#904](https://github.com/openartifact/openartifact/pull/904), [#910](https://github.com/openartifact/openartifact/pull/910)). See [Quarantine](../security/scanning.md#quarantine).
- **Quarantine shown from older scans.** An artifact held only by an older scan shows as quarantined and is listed as a finding. Release on the scan gate page covers every scan that blocks it ([#861](https://github.com/openartifact/openartifact/pull/861), [#910](https://github.com/openartifact/openartifact/pull/910)). See [Findings](../security/findings.md#the-findings-list).
- **Malicious packages.** `MAL-` advisories are rated critical, including in stored findings after the re-match ([#760](https://github.com/openartifact/openartifact/pull/760), [#792](https://github.com/openartifact/openartifact/pull/792)). See [Vulnerability scans](../security/scanning.md#vulnerability-scans).
- **Vulnerability and SBOM accuracy.** `deb` packages are matched by source package, and fixed versions follow the release line and the full RPM `epoch:version-release`. A SARIF finding without a fix shows none ([#855](https://github.com/openartifact/openartifact/pull/855), [#761](https://github.com/openartifact/openartifact/pull/761), [#803](https://github.com/openartifact/openartifact/pull/803), [#862](https://github.com/openartifact/openartifact/pull/862)). See [SBOM and VEX](../security/scanning.md#sbom-and-vex).
- **Security data imports.** A KEV or EPSS feed that is empty or much smaller than the loaded one is rejected, late OSV records are imported, and large or malformed scan results are refused ([#804](https://github.com/openartifact/openartifact/pull/804), [#857](https://github.com/openartifact/openartifact/pull/857), [#903](https://github.com/openartifact/openartifact/pull/903)). See [Exploitation signals](../security/exploit-signals.md#the-data-and-the-import).
- **Scans in the API, UI and Dependency-Track.** Scan lists are paged, the artifact page loads only the scans of the version, and a refused Dependency-Track push is recorded as failed ([#776](https://github.com/openartifact/openartifact/pull/776), [#894](https://github.com/openartifact/openartifact/pull/894), [#863](https://github.com/openartifact/openartifact/pull/863)). See [List the results of a repository](../security/scanning.md#list-the-results-of-a-repository).
- **License policies.** Each file, version and component is judged on its own, and allow lists use the declared licenses ([#858](https://github.com/openartifact/openartifact/pull/858), [#904](https://github.com/openartifact/openartifact/pull/904)). See [License scans and policies](../security/scanning.md#license-scans-and-policies).
- **Accounts and tokens.** The last admin cannot be removed through a group. Project tokens never exceed their creator's role. Shared OIDC issuers are handled more precisely, and a database error answers `503` instead of signing you out ([#860](https://github.com/openartifact/openartifact/pull/860), [#804](https://github.com/openartifact/openartifact/pull/804), [#904](https://github.com/openartifact/openartifact/pull/904), [#873](https://github.com/openartifact/openartifact/pull/873), [#766](https://github.com/openartifact/openartifact/pull/766), [#903](https://github.com/openartifact/openartifact/pull/903)). See [Project tokens](../security/projects.md#project-tokens).
- **Immutable releases.** They also hold for concurrent writes and for deletes through the Quay-compatible API, which answer `409` ([#804](https://github.com/openartifact/openartifact/pull/804)). See [Immutable releases](../operations/trash.md#immutable-releases).
- **npm.** Unpublishing from outdated package metadata answers `409`, and `npm deprecate` keeps dist-tags. Install scripts are reported in the short metadata, and a package with versions always has a `latest` tag. Clients download each cached package document once more ([#770](https://github.com/openartifact/openartifact/pull/770), [#868](https://github.com/openartifact/openartifact/pull/868), [#759](https://github.com/openartifact/openartifact/pull/759), [#881](https://github.com/openartifact/openartifact/pull/881), [#763](https://github.com/openartifact/openartifact/pull/763)). See [npm](../formats/npm.md#unpublish-and-deprecate).
- **`deb` and `rpm`.** A hosted `.deb` is served only at its pool path. Source RPMs are stored as `src` or `nosrc`. Replaced RPM repodata files stay for 15 minutes, and the `all` and `Release` indexes of `deb` are correct ([#903](https://github.com/openartifact/openartifact/pull/903), [#886](https://github.com/openartifact/openartifact/pull/886), [#891](https://github.com/openartifact/openartifact/pull/891), [#887](https://github.com/openartifact/openartifact/pull/887), [#869](https://github.com/openartifact/openartifact/pull/869)). See [Debian](../formats/debian.md) and [RPM](../formats/rpm.md).
- **Other formats.** Escaped file names are found, and POM and Ivy files in ISO-8859-1 are read. Snapshot metadata, Cargo's `rust_version`, NuGet autocomplete and wrapped Terraform modules are fixed. Downloads cut short now fail ([#856](https://github.com/openartifact/openartifact/pull/856), [#864](https://github.com/openartifact/openartifact/pull/864), [#874](https://github.com/openartifact/openartifact/pull/874), [#865](https://github.com/openartifact/openartifact/pull/865), [#866](https://github.com/openartifact/openartifact/pull/866), [#802](https://github.com/openartifact/openartifact/pull/802), [#762](https://github.com/openartifact/openartifact/pull/762), [#771](https://github.com/openartifact/openartifact/pull/771), [#910](https://github.com/openartifact/openartifact/pull/910)). See [package formats](../formats/README.md).
- **Proxies and groups.** Slow downloads of one repository no longer block others. A storage error keeps the cached file, and a stale copy is served when the checksum source is down. A group whose member permissions cannot be checked answers `503` ([#775](https://github.com/openartifact/openartifact/pull/775), [#758](https://github.com/openartifact/openartifact/pull/758), [#882](https://github.com/openartifact/openartifact/pull/882), [#883](https://github.com/openartifact/openartifact/pull/883), [#892](https://github.com/openartifact/openartifact/pull/892), [#893](https://github.com/openartifact/openartifact/pull/893), [#904](https://github.com/openartifact/openartifact/pull/904)). See [Proxy repositories](../repositories/hosted-proxy-group.md#proxy-repositories).
- **Docker cleanup and restore.** Garbage collection keeps what a kept manifest depends on, and a restored image gets its shared layers back ([#765](https://github.com/openartifact/openartifact/pull/765), [#790](https://github.com/openartifact/openartifact/pull/790), [#799](https://github.com/openartifact/openartifact/pull/799), [#910](https://github.com/openartifact/openartifact/pull/910)). See [Garbage collection](../formats/docker.md#garbage-collection).
- **Storage and tiering.** Blobs on other tiers stay readable while the primary store is down, and `/ready` then stays up, so alert on `/health`. Deletions, re-uploads and dropped S3 connections are handled correctly ([#779](https://github.com/openartifact/openartifact/pull/779), [#781](https://github.com/openartifact/openartifact/pull/781), [#800](https://github.com/openartifact/openartifact/pull/800), [#872](https://github.com/openartifact/openartifact/pull/872), [#885](https://github.com/openartifact/openartifact/pull/885), [#899](https://github.com/openartifact/openartifact/pull/899)). See [Storage tiering](../operations/storage-tiering.md#transparent-reads).
- **Backup, restore and recovery.** Restores keep policies, quarantines, stored keys and bundle signatures, and handle package tables over 2 GiB. Image signatures are judged one by one ([#803](https://github.com/openartifact/openartifact/pull/803), [#900](https://github.com/openartifact/openartifact/pull/900), [#859](https://github.com/openartifact/openartifact/pull/859), [#755](https://github.com/openartifact/openartifact/pull/755)). See [Backup](../operations/backup.md#what-a-restore-does).
- **Background work and data consistency.** Cleanup records failed deletions, a slow webhook endpoint no longer delays others, and interrupted index regenerations run again. Concurrent deletes, quota recounts and scans no longer conflict ([#757](https://github.com/openartifact/openartifact/pull/757), [#764](https://github.com/openartifact/openartifact/pull/764), [#772](https://github.com/openartifact/openartifact/pull/772), [#777](https://github.com/openartifact/openartifact/pull/777), [#801](https://github.com/openartifact/openartifact/pull/801), [#870](https://github.com/openartifact/openartifact/pull/870), [#888](https://github.com/openartifact/openartifact/pull/888), [#889](https://github.com/openartifact/openartifact/pull/889), [#890](https://github.com/openartifact/openartifact/pull/890), [#910](https://github.com/openartifact/openartifact/pull/910)). See [Cleanup policies](../repositories/cleanup-and-quotas.md#cleanup-policies).
- **Audit log.** Delete, create and revoke entries name the repository or token, project activity loads faster, and successful availability checks are not recorded ([#767](https://github.com/openartifact/openartifact/pull/767), [#769](https://github.com/openartifact/openartifact/pull/769), [#768](https://github.com/openartifact/openartifact/pull/768)). See [Audit log](../operations/monitoring.md#audit-log).
- **CLI, manifests and Tekton.** `oa` fails on redirects that would drop a change and checks more lockfile entries. `oa import` matches files by path, and `oa apply` sends missing upstream passwords ([#796](https://github.com/openartifact/openartifact/pull/796), [#853](https://github.com/openartifact/openartifact/pull/853), [#880](https://github.com/openartifact/openartifact/pull/880), [#852](https://github.com/openartifact/openartifact/pull/852), [#805](https://github.com/openartifact/openartifact/pull/805), [#854](https://github.com/openartifact/openartifact/pull/854)). See [CLI](../integrations/cli.md).
- **Web UI.** Load errors are shown instead of empty lists, paging and saving keep your place and edits, and Docker images can be added to release bundles. Quota editors keep the exact byte limit and accept fractional sizes. Files picked together keep the upload fields they were picked with. The Korean translation is corrected ([#756](https://github.com/openartifact/openartifact/pull/756), [#774](https://github.com/openartifact/openartifact/pull/774), [#805](https://github.com/openartifact/openartifact/pull/805), [#875](https://github.com/openartifact/openartifact/pull/875), [#876](https://github.com/openartifact/openartifact/pull/876), [#877](https://github.com/openartifact/openartifact/pull/877), [#878](https://github.com/openartifact/openartifact/pull/878), [#879](https://github.com/openartifact/openartifact/pull/879), [#884](https://github.com/openartifact/openartifact/pull/884), [#895](https://github.com/openartifact/openartifact/pull/895), [#896](https://github.com/openartifact/openartifact/pull/896), [#907](https://github.com/openartifact/openartifact/pull/907), [#909](https://github.com/openartifact/openartifact/pull/909), [#912](https://github.com/openartifact/openartifact/pull/912), [#914](https://github.com/openartifact/openartifact/pull/914), [#910](https://github.com/openartifact/openartifact/pull/910)). See [quotas](../repositories/cleanup-and-quotas.md#storage-quotas).
- **Dependencies.** Go, web and container base dependencies are updated, and images built with `SCANNERS=grype` or `all` contain Grype 0.124.0 ([#785](https://github.com/openartifact/openartifact/pull/785), [#788](https://github.com/openartifact/openartifact/pull/788), [#793](https://github.com/openartifact/openartifact/pull/793), [#795](https://github.com/openartifact/openartifact/pull/795)). See [Container images](../security/scanning.md#container-images).

### 0.33.0

**What you must do**

Nothing before the upgrade. Existing repositories, tier policies and Dependency-Track settings keep their behaviour. Afterwards, check these points if they apply to you:

- **API clients of vulnerability scans.** A scan of an ecosystem that none of the requested scanners supports, such as Helm or Swift, is now `400 validation_failed`. Before, it was stored as a failed scan, or for Swift as a clean one.
- **API clients of attestations.** An empty `image=` now means the default image only. Leave the parameter out to get every image.
- **Dependency-Track with container images.** Empty projects that older versions created stay in Dependency-Track; delete them there. An image that already has an SBOM is pushed with its components at its next scan if `auto_push` is on and the image passes the filters. Otherwise push it with `oa dtrack push`.
- **Images with `deb` packages.** Scan them again to clear findings that were reported only because the package epoch was missing.
- **Images deployed by digest.** The security inbox now hides the findings of images without a tag by default. Choose "Tagged and untagged images" in the "Image tags" filter to see them.

**Changes.**

- **Migrations.** `048` to `052` add columns with defaults and one SQL function, and rewrite no existing data. `048`, `050`, `051` and `052` wait at most 5 seconds for their lock; if that takes longer, the new version stops at startup with `migration failed`. Start it again, at a quieter moment if it happens again.
- **Use the new settings only when every replica runs the new version.** Older versions ignore `upstream_urls`, `login_challenge`, the new tier policy conditions and the Dependency-Track filters.
- **Several upstreams in one raw proxy.** `upstream_urls` lists the upstreams, and the first path segment of a request is the host. The API and `oa apply` can set it; the web UI only shows it ([#700](https://github.com/openartifact/openartifact/pull/700)). See [Several upstreams in one raw proxy](../repositories/hosted-proxy-group.md#several-upstreams-in-one-raw-proxy).
- **Blocked versions are left out of Maven metadata.** With curation on, the `maven-metadata.xml` of a Maven proxy no longer lists blocked versions, and its checksums match. When no version is left the answer is `404`; when the upstream document is not valid metadata it is `502`. Ivy and sbt proxies are unchanged ([#723](https://github.com/openartifact/openartifact/pull/723), [#684](https://github.com/openartifact/openartifact/issues/684)). See [Maven](../formats/maven.md).
- **Availability check for Maven proxies.** It answers from the cached `maven-metadata.xml` instead of `unknown` ([#719](https://github.com/openartifact/openartifact/pull/719), [#683](https://github.com/openartifact/openartifact/issues/683)). See [Check many versions at once](../repositories/hosted-proxy-group.md#check-many-versions-at-once).
- **Login challenge for groups.** `login_challenge`, off by default, answers an anonymous request `401` instead of `404` when a member is private ([#722](https://github.com/openartifact/openartifact/pull/722), [#687](https://github.com/openartifact/openartifact/issues/687)). See [Login challenge](../repositories/hosted-proxy-group.md#login-challenge).
- **Unpublish npm versions of any age.** `allow_full_unpublish`, off by default, lifts the 72-hour limit of a hosted npm repository ([#715](https://github.com/openartifact/openartifact/pull/715), [#682](https://github.com/openartifact/openartifact/issues/682)). See [Unpublish and deprecate](../formats/npm.md#unpublish-and-deprecate).
- **Docker garbage collection in the web UI and CLI.** A preview and a run are in the repository settings and in `oa repo gc` ([#714](https://github.com/openartifact/openartifact/pull/714), [#699](https://github.com/openartifact/openartifact/issues/699)). See [Garbage collection](../formats/docker.md#garbage-collection).
- **Tier policies by repository type.** `repo_types` selects hosted or proxy repositories, and `exclude_repo_glob` protects the blobs of matching repositories ([#720](https://github.com/openartifact/openartifact/pull/720), [#680](https://github.com/openartifact/openartifact/issues/680)). See [Storage tiering](../operations/storage-tiering.md).
- **Findings of untagged images.** Findings carry `untagged`, and `untagged=true` or `untagged=false` filters the list, the summary and the export. The dashboard leaves untagged images out too. The CSV export has a new last column, `untagged` ([#724](https://github.com/openartifact/openartifact/pull/724), [#692](https://github.com/openartifact/openartifact/issues/692)). Findings of an image whose tag moved keep their name ([#713](https://github.com/openartifact/openartifact/pull/713)). See [Untagged images](../security/findings.md#untagged-images).
- **Scanners of the automatic image scan.** `OPENARTIFACT_IMAGE_SCANNERS` (`scanners.image`, default `osv`) chooses from `osv`, `trivy` and `grype` ([#712](https://github.com/openartifact/openartifact/pull/712), [#676](https://github.com/openartifact/openartifact/issues/676)). See [Container images](../security/scanning.md#container-images).
- **Vulnerability scan fixes.** Image scans keep the epoch of `deb` packages ([#695](https://github.com/openartifact/openartifact/pull/695), [#677](https://github.com/openartifact/openartifact/issues/677)). Helm charts and Swift packages are no longer sent to OSV, which cannot match them ([#696](https://github.com/openartifact/openartifact/pull/696), [#693](https://github.com/openartifact/openartifact/issues/693), [#706](https://github.com/openartifact/openartifact/pull/706), [#694](https://github.com/openartifact/openartifact/issues/694)), and an unsupported ecosystem is refused ([#705](https://github.com/openartifact/openartifact/pull/705), [#704](https://github.com/openartifact/openartifact/issues/704)). Empty repositories no longer count as unscanned ([#709](https://github.com/openartifact/openartifact/pull/709), [#691](https://github.com/openartifact/openartifact/issues/691)).
- **Dependency-Track.** Container images are pushed with the components of their SBOM, one project per tag. Without an SBOM the components come from the `dependencies` property of the image; an image with no components at all is `skipped` ([#718](https://github.com/openartifact/openartifact/pull/718), [#702](https://github.com/openartifact/openartifact/issues/702)). `releases_only`, `name_pattern` and `version_pattern` limit automatic pushes ([#721](https://github.com/openartifact/openartifact/pull/721), [#686](https://github.com/openartifact/openartifact/issues/686)). See [Dependency-Track](../security/dependency-track.md#choose-what-is-pushed).
- **Attestations of Docker images.** The Attestations tab was always empty for Docker images and now lists them ([#707](https://github.com/openartifact/openartifact/pull/707), [#701](https://github.com/openartifact/openartifact/issues/701)), and the default image can be selected on its own ([#717](https://github.com/openartifact/openartifact/pull/717), [#710](https://github.com/openartifact/openartifact/issues/710)). See [Attestations](../security/attestations.md).
- **Bounded DNS lookups.** Saving a URL whose host does not resolve fails after 10 seconds ([#690](https://github.com/openartifact/openartifact/pull/690)).

### 0.32.0

**What you must do**

Nothing. Every existing SSO provider keeps `client_auth: client_secret` and keeps sending its client secret.

**Changes.**

- **SSO without a client secret.** An OIDC provider can set `oidc_config.client_auth` to `private_key_jwt` (OpenArtifact signs a client assertion with a key it generates once and keeps encrypted in the database, and publishes the certificate in the provider form and API) or `federated` (a token file such as a Kubernetes projected service account token, read on every login, or an AWS IAM outbound identity federation token). Neither needs `client_secret`. New fields: `client_auth`, `client_key`, `federated_source`, `federated_token_file`, `federated_audience`. No migration. `oa export` and backups never contain `client_key`, and a restore leaves these providers disabled ([#665](https://github.com/openartifact/openartifact/pull/665), [#656](https://github.com/openartifact/openartifact/issues/656)). See [Client authentication](../security/sso.md#client-authentication).
- **Switch a provider only when every replica runs the new version.** Older versions ignore `client_auth` and send no assertion, so sign-in through a switched provider fails on them. Before you go back to an older version, set the provider to `client_secret` again. An older version that saves the provider removes the new fields.
- **Concurrent edits of an SSO provider.** `PATCH /api/v1/admin/sso-providers/{slug}` with an `oidc_config` answers `409` when another request changed it at the same moment. Reload the provider and try again.
- **SSO group and permission mappings in the UI.** The provider form edits `group_mapping`, `permission_mapping`, the groups claim and the SAML groups attribute. The Groups page shows which provider feeds a group, and the user form shows the groups sent at the last SSO sign-in; that list stays empty until the user signs in again after the upgrade. Migration `047` adds one empty column to the users table and waits at most 5 seconds for its lock ([#669](https://github.com/openartifact/openartifact/pull/669), [#646](https://github.com/openartifact/openartifact/issues/646)). See [Map groups in the UI](../security/sso.md#map-groups-in-the-ui).
- **`oa apply` creates a disabled SSO provider disabled.** It no longer enables it first.
- **Void Linux (xbps) repositories.** Hosted and proxy repositories of the new format `xbps`; the server generates the index and signs the packages. A hosted repository needs `OPENARTIFACT_SECRET_KEY`. Its signing key is not part of backups or a rebuild from storage; a PostgreSQL dump keeps it. Migration `046` adds the format and a table for the signing keys, and waits at most 10 seconds for its lock ([#667](https://github.com/openartifact/openartifact/pull/667)). See [Void Linux (xbps)](../formats/xbps.md).
- **The recovery journal covers every Docker row.** It skipped the blobs of a repository's default image and the marker of an indexed manifest, and its consistency scan could stop with `sidecar key does not match its row`. The next complete scan (`recovery.journal.reconcileInterval`, 24 hours by default) queues the missing sidecars, which are then written in the background. Until `backlog` and `retrying_rows` in `GET /api/v1/admin/recovery/status` are 0 after that scan, a rebuild from storage can lack those rows ([#663](https://github.com/openartifact/openartifact/pull/663), [#657](https://github.com/openartifact/openartifact/issues/657)).
- **Tekton: a skipped test is an error.** The `oa-report-check` task reports a `SKIPPED` `TEST_OUTPUT` result as `error` instead of `success`, as documented. Set `STATUS` to report something else ([#662](https://github.com/openartifact/openartifact/pull/662), [#661](https://github.com/openartifact/openartifact/issues/661)).
- **`openartifact rebuild` must be at least as new as the server that wrote the sidecars.** An older binary does not restore the rows of sidecars it cannot read and lists them as invalid or unsupported, and it leaves out columns it does not know. The rebuild is merge-only: running it again with the current binary restores the skipped rows but does not fill in the missing columns, and sidecars written before 0.15 are [never restored](#0150). If an older binary already ran a rebuild, keep the server stopped and take a snapshot of the blob store first: once the server starts, the journal replaces the original sidecars, which still hold the missing values. To recover those values, rebuild from that snapshot into an empty database with the current binary ([#663](https://github.com/openartifact/openartifact/pull/663)).

### 0.31.0

**What you must do**

Nothing. Every proxy repository keeps the `inherit` mode, so its upstream requests behave as before.


**Changes.**

- **Composer curation rules match every spelling of a version.** A rule for `1.1.0` on a Composer proxy now also holds `v1.1.0`, `1.1`, `1.1.0.0` and `1.1.0+build1`, which Composer reads as the same version, and stability modifiers match in any case. Before, only the exact spelling was held, so a blocked version stayed installable under another spelling. An `allow` rule widens the same way ([#659](https://github.com/openartifact/openartifact/pull/659), GHSA-68j2-445p-g6j5). See [Package curation](../repositories/hosted-proxy-group.md#package-curation).
- Migration `045` adds the nullable `sha256` column to `group_package_owners`, which changes only the catalog (the table is not rewritten). It waits at most 5 seconds for its lock, like `042`. The first full regeneration of each apk, deb, pacman or RPM group after the upgrade writes the checksum into every owner row of the group once.
- **Debian groups add a new distribution on its own.** The first request for a distribution the group does not publish yet generates only that distribution; the published ones are left as they are until the next background regeneration ([#637](https://github.com/openartifact/openartifact/issues/637)). A background regeneration that finds the group's lock taken now waits for the running generation instead of giving up after about 20 seconds. See [Deb, RPM and pacman groups](../repositories/hosted-proxy-group.md#deb-rpm-and-pacman-groups).
- Migration `043` adds the `size_bytes` column (`NOT NULL DEFAULT 0`) to `blob_deletions`, the deferred deletion queue. It waits at most 5 seconds for its lock, like `042`. Entries already queued when it runs count 0 bytes, because their size is no longer known. The grace period is only a minimum wait, so such an entry can stay queued longer (a running backup holds it, a deletion fails and is retried, or the sweeper is off); no removal deadline is promised. New entries record their size.
- **Pending deletion on the storage page.** `GET /api/v1/admin/storage` and `/api/v1/admin/storage/primary` return `pending_deletion` (`blob_count`, `size_bytes`), Settings > Storage backends shows it next to the usage, and the new metric `openartifact_blob_deletions_pending_bytes` exports the bytes ([#651](https://github.com/openartifact/openartifact/pull/651), [#654](https://github.com/openartifact/openartifact/pull/654), [#645](https://github.com/openartifact/openartifact/issues/645)). See [Deferred blob deletion](../operations/storage.md#deferred-blob-deletion).
- Migration `042` only adds four columns to the repositories. It waits at most 5 seconds for its lock; if that takes longer, the new version stops at startup with `migration failed`. Start it again, at a quieter moment if it happens again.
- **Forward proxy per repository.** A global administrator can give a proxy repository its own mode (`inherit`, `direct`, `proxy` or `custom`). The new `OPENARTIFACT_PROXY_UPSTREAM_CUSTOM_PROXIES` (`workers.proxyUpstreamCustomProxies`) lists the proxy URLs that `custom` may use; empty, the default, turns `custom` off ([#648](https://github.com/openartifact/openartifact/pull/648), [#601](https://github.com/openartifact/openartifact/issues/601)). See [Choosing the forward proxy per repository](../repositories/hosted-proxy-group.md#choosing-the-forward-proxy-per-repository).
- **Empty the whole trash.** `DELETE /api/v1/trash` (admin), Settings > Trash > Empty trash and `oa trash purge --all` purge the trashed items of every repository at once; trashed repositories stay ([#649](https://github.com/openartifact/openartifact/pull/649), [#642](https://github.com/openartifact/openartifact/issues/642)). See [Trash](../operations/trash.md).
- **Group metadata timeouts.** `OPENARTIFACT_GROUP_METADATA_WAIT_TIMEOUT` (`workers.groupMetadataWaitTimeout`, default `2m`) and `OPENARTIFACT_GROUP_METADATA_GENERATION_TIMEOUT` (`workers.groupMetadataGenerationTimeout`, default `15m`) set how long a request waits for a deb, rpm, pacman or apk group's metadata and how long one generation may run ([#650](https://github.com/openartifact/openartifact/pull/650), [#639](https://github.com/openartifact/openartifact/issues/639)).
- **Findings of artifacts clients can no longer fetch are hidden.** Findings of trashed or purged package files and of Docker images without a live tag or manifest are no longer listed or counted; restoring from the trash brings them back (migration `044`, [#652](https://github.com/openartifact/openartifact/pull/652), [#643](https://github.com/openartifact/openartifact/issues/643), [#644](https://github.com/openartifact/openartifact/issues/644)).

### 0.30.0

**What you must do**

- Stop every old process before you start any process of the new version, whatever its role (`all`, `web` or `worker`) and however many replicas you run. Do not use a rolling update for this upgrade; on Kubernetes, scale the old version to zero first. An old process that runs beside a new one can spoil scan results:
  - An old `all` or `worker` process does not check that its scan is still the current one, so its late result can replace a newer one.
  - An old `all` or `web` process that starts a scan overwrites the scan a new process is running and clears its findings until a scan finishes.
  - An old `all` or `web` process that receives a new SBOM for an image being scanned does not ask for another scan, so the newer SBOM is not scanned.

  Scans queued for a worker while the processes are stopped are kept, and the new workers run them.

- Migrations `037` to `041` need no action. They only add columns and two new tables and rewrite no existing data. Each waits at most 5 seconds for its lock; if that takes longer, the new version stops at startup with `migration failed`. Start it again, at a quieter moment if it happens again.
- After the upgrade a background job reads the Maven poms already stored, hosted and cached, to list their dependents. It runs at startup and every 6 hours, a few poms at a time, so on a large instance the Dependents tab fills in over several passes.
- Before you upgrade, look for two kinds of proxy repositories: those with upstream credentials and an `http://` `upstream_url` that is not a loopback address, and docker proxies of a non-loopback `http://` registry that asks for a token.
- After the upgrade these proxies refuse each upstream request that would carry credentials or a token, and the server log says why. A refused request gets a fresh cached file, an expired one only per [serve-stale](../repositories/hosted-proxy-group.md#upstream-failures-and-serve-stale), and otherwise `502`.
- Switch each one to `https`. Removing the credentials also works for the first kind, but not for a docker proxy whose registry asks for a token: it needs an `https` registry.
- An apk, deb, pacman or rpm group that includes such a proxy can leave that member's packages out of its published index until the proxy is fixed. After fixing it, check that each such group's index lists them again.
- Changing the upstream URL or credentials clears the proxy's cache, except a raw proxy's retained files. Make the change when that cache can be filled again.

**Vulnerability scans queued or running during the upgrade.** You do not need to start these again, except where the table says so:

| Scan at the time of the upgrade | What the new version does |
|---|---|
| Queued by an old process and not finished | A new worker takes it over and runs it once. If a newer scan of the same artifact started first, the queued one is dropped. |
| Image scan shown as `scanning` whose process stopped | Started again automatically, about 30 to 36 minutes after the scan's last change. |
| Package scan shown as `scanning` whose process stopped | Not started again by itself. Until about 13 minutes after the scan's last change, a new scan of it answers `409 conflict`; after that, start the scan again. |
| Image or package scan that an old process cut short when it was stopped, now shown as `failed` or `partial` | Not started again by itself. Start the scan again. |
| Image that may have received an SBOM while an old process was scanning it | The old version did not record that another scan was needed. Scan the image again, whatever the dates of its scan and SBOM say: the old scan can finish after the SBOM arrived without having read it. |

Start a scan again yourself only in these cases:

- A package scan still shown as `scanning` about 13 minutes after its last change. For a scan the old version started, any change to it, such as a quarantine decision, restarts that wait.
- An image or package scan that stopping the old version cut short, shown as `failed` or `partial` with a time around the stop.
- An image that may have received an SBOM during a scan by the old version, even if its scan looks newer than its SBOM.

**Changes.**

- **Only some upstreams through the forward proxy.** With `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true`, `OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS` (`workers.proxyUpstreamProxyHosts`) lists the hosts that use the proxy (`host`, `*.domain`); every other host is fetched directly. Empty, the default, keeps every upstream on the proxy ([#620](https://github.com/openartifact/openartifact/pull/620), [#601](https://github.com/openartifact/openartifact/issues/601)). See [Sending only some upstreams through the proxy](../repositories/hosted-proxy-group.md#sending-only-some-upstreams-through-the-proxy).
- **Maven dependents.** The artifact page of a Maven repository has a Dependents tab listing the packages whose pom declares this one, and `GET /api/v1/repositories/{name}/packages/{id}/dependents` returns them (migration `041`, [#624](https://github.com/openartifact/openartifact/pull/624), [#599](https://github.com/openartifact/openartifact/issues/599)). See [Maven](../formats/maven.md).
- **Download counts.** Hosted Conda and PyPI files now count downloads ([#603](https://github.com/openartifact/openartifact/pull/603)). For hosted apk, cargo, conda, gitlfs, nix, nuget, pypi and terraform repositories the version page shows the version's downloads and when it was last downloaded, and `GET /api/v1/repositories/{name}/packages/{id}` returns `download_count` and `last_downloaded_at` (migration `040`, [#623](https://github.com/openartifact/openartifact/pull/623), [#602](https://github.com/openartifact/openartifact/issues/602)).
- **Image scans and SBOMs on the version page.** The Security and SBOM tabs, the summary counts and quarantine of a docker tag read the results stored under its manifest digest, the findings page names an image by a live tag, and scans with findings appear in the repository activity under `scans` ([#625](https://github.com/openartifact/openartifact/pull/625)).
- **Quarantine decisions can name the scan they are about.** `POST /api/v1/repositories/{name}/{vuln,license,secrets}/scans/{id}/quarantine` takes an optional `if_updated_at`; when the scan changed since then, nothing changes and the answer is `409 scan_changed` ([#625](https://github.com/openartifact/openartifact/pull/625)).
- **Edit permission targets in the UI.** The Permissions page edits a target and manages who holds it; the Groups and Users pages show their permission targets ([#621](https://github.com/openartifact/openartifact/pull/621), [#610](https://github.com/openartifact/openartifact/issues/610)).
- **Group members in the API.** Repository responses of a group carry `member_repos`, its members in priority order. The group settings form no longer opens with an empty member list, where adding one member dropped the others ([#622](https://github.com/openartifact/openartifact/pull/622), [#609](https://github.com/openartifact/openartifact/issues/609)).
- **Proxy repository size includes the cache.** `size_bytes` of a proxy repository in the repository list and usage counts its cached files; project usage reports them separately as `cache_size_bytes` (migrations `037` and `038`, [#613](https://github.com/openartifact/openartifact/pull/613)).
- **CRAN proxy versions.** A CRAN proxy serves `Archive/<pkg>/`, so `remotes::install_version` works through it, and `oa check` and the MCP `check_dependencies` tool list its versions instead of `unknown` ([#600](https://github.com/openartifact/openartifact/pull/600), [#617](https://github.com/openartifact/openartifact/pull/617)).
- **PostgreSQL 18 to 19.** The compose file has run PostgreSQL 19 since 0.27.0, which does not start on a PostgreSQL 18 volume; [Move a PostgreSQL 18 volume to PostgreSQL 19](#move-a-postgresql-18-volume-to-postgresql-19) describes the move ([#619](https://github.com/openartifact/openartifact/pull/619), [#597](https://github.com/openartifact/openartifact/issues/597)).
- **A second scan of an artifact that is being scanned is refused.** `POST /api/v1/repositories/{name}/vuln/scan` answers `409 conflict` while a scan with the same scanners runs, for packages and images alike. When every scan slot is taken it answers `429 too_many_scans` instead, also for such a second scan. A `409` can also come back when no scan runs, because the stored result changed at the same moment, for example through a quarantine decision: send the request again. The earlier findings stay visible until the new scan finishes (migration `039`, [#626](https://github.com/openartifact/openartifact/pull/626)).
- **Image scans are no longer lost.** An SBOM that arrives during a scan of the image, or when every scan slot is taken, gets its own scan afterwards, and so does an image scan that a server stop cuts short. A worker starts such a scan once a scan slot is free, and looks for any left over every 5 minutes ([#626](https://github.com/openartifact/openartifact/pull/626)).
- **Upstream credentials need `https`.** Creating a proxy with credentials and an `http://` `upstream_url` that is not a loopback address is refused with `400`. So is an update that sends `upstream_url`, `upstream_username` or `upstream_password` and leaves that combination ([#627](https://github.com/openartifact/openartifact/pull/627)). See [Upstream URL and credentials](../repositories/hosted-proxy-group.md#upstream-url-and-credentials).
- **No credentials over plain `http`.** The proxy never sends credentials or a registry token over plain `http` to an address that is not loopback, also after a redirect.
- **A download from the former upstream is not cached.** When the upstream URL or credentials of a proxy change, a download still running with the old ones is no longer shared with requests that use the new ones, and its file is not cached ([#635](https://github.com/openartifact/openartifact/pull/635)).
- **`golang.org/x/net` v0.65.0 and `golang.org/x/crypto` v0.61.0** ([#633](https://github.com/openartifact/openartifact/pull/633)).

### 0.29.0

**What you must do**

- Nothing. Migrations `035` and `036` only add columns with defaults (each waits at most 5 s for its lock). After `036` the OSV re-match of the Maven ecosystem runs once in full, which flags existing metadata-only findings; expect one longer re-match after the upgrade.

**Changes.**

- **Serve under a path prefix.** Set `BASE_URL` with a path (`https://example.com/artifacts`) and the web UI, the API and every registry are served below it ([#579](https://github.com/openartifact/openartifact/pull/579)). See [Publish under a path prefix](installation.md#publish-under-a-path-prefix).
- **Metadata-only findings.** A finding of a proxied Maven version whose cache holds only the `.pom` is flagged `metadata_only`, can be filtered in the findings inbox, the API and the export, and a proxy repository can skip such findings with `skip_metadata_only_findings` (migration `036`, [#584](https://github.com/openartifact/openartifact/pull/584), [#580](https://github.com/openartifact/openartifact/issues/580)).
- **Proxy cache origin.** The first fill of a proxy cache entry records when, by whom (user, token or anonymous), from which IP and with which user agent; repository admins see it on the package page and the scan detail. Files cached before the upgrade show no origin ([#584](https://github.com/openartifact/openartifact/pull/584)). See [Metadata-only versions and cache origin](../security/findings.md#metadata-only-versions-and-cache-origin).
- **OIDC trust policies can issue access tokens.** `token_kind: access` makes the exchange return a token with the service account's rights, management API included; the default stays `deploy` (migration `035`, [#583](https://github.com/openartifact/openartifact/pull/583)). See [Tokens that can manage](../integrations/ci.md#tokens-that-can-manage).
- **`pkg/declarative`.** The `oa apply` engine is a public Go package with a per-object `Reconciler` ([#582](https://github.com/openartifact/openartifact/pull/582)); [provider-openartifact](https://github.com/openartifact/provider-openartifact), a Crossplane provider, is built on it. See [Embedding the engine](../integrations/declarative.md#embedding-the-engine).
- **`oa import` from Harbor** migrates container images from Harbor projects ([#573](https://github.com/openartifact/openartifact/pull/573)). See [Migrate from Harbor](../migration/harbor.md).
- **Go 1.27.5 and `golang.org/x/net` v0.64.0**, fixing GO-2026-7037, 7038, 7039, 7049, 7051 and 7052 ([#579](https://github.com/openartifact/openartifact/pull/579)).
- **Documentation in Chinese** under `docs/zh` ([#572](https://github.com/openartifact/openartifact/pull/572), [#588](https://github.com/openartifact/openartifact/pull/588)).

### 0.28.0

**What you must do**

- Nothing. The release has no migrations and no changed defaults.

**Changes.**

- **Faster GitHub Actions cache reads.** Lookups of the `github-actions` backend spend their share of GitHub's per-minute budget as a burst instead of one every 50 ms, and transient failures (connection errors, timeouts, 429, 5xx) are retried. A failed read still falls back to the upstream. Publishing uploads four blobs at a time, and a blob reserved by another job is retried later instead of failing ([#563](https://github.com/openartifact/openartifact/pull/563)).
- **`flushTimeout` storage option** for the `github-actions` backend (default `2m`): how long shutdown waits to publish pending blobs. At the deadline the error reports how many blobs remain unpublished ([#563](https://github.com/openartifact/openartifact/pull/563)). See [GitHub Actions cache](../operations/github-actions-cache.md).
- **GitHub Actions cache metrics:** `openartifact_github_cache_lookups_total`, `openartifact_github_cache_publications_total`, `openartifact_github_cache_publications_pending` and `openartifact_github_cache_request_retries_total` ([#563](https://github.com/openartifact/openartifact/pull/563)). See [Metrics](../reference/metrics.md).
- **Client setup over REST:** `GET /api/v1/repositories/{name}/client-setup` and `oa setup` return the URLs and config snippets per client ([#564](https://github.com/openartifact/openartifact/pull/564)).
- **`oa promote --dry-run`** previews a bundle promotion without changing anything ([#564](https://github.com/openartifact/openartifact/pull/564)).
- **Revocable CI tokens.** The OIDC exchange returns the token id, and `DELETE /api/v1/auth/tokens/self` lets an API token revoke itself ([#564](https://github.com/openartifact/openartifact/pull/564)). See [CI](../integrations/ci.md).
- **`oa check` reports `not_found`** for a package whose proxy upstream answered 404 or 410, instead of `unknown` ([#564](https://github.com/openartifact/openartifact/pull/564)).
- **Upstream 429 counts as an outage.** Proxy repositories serve a stale copy within `max_stale_seconds` when the upstream rate-limits, as they already did for 5xx ([#567](https://github.com/openartifact/openartifact/pull/567)).
- **S3: large Docker layers on RustFS.** Promoting a multipart upload no longer fails with `DIGEST_INVALID` on backends whose copy ETag differs from the multipart source ETag ([#569](https://github.com/openartifact/openartifact/pull/569), [#568](https://github.com/openartifact/openartifact/issues/568)).
- **GitHub Action:** [openartifact/setup-oa](https://github.com/openartifact/setup-oa) installs `oa`, logs in through the OIDC exchange and configures package clients, or runs an ephemeral dependency cache ([#280](https://github.com/openartifact/openartifact/issues/280)).

### 0.27.0

**What you must do**

- Route all of `/v2/`, including `/v2/token`, to OpenArtifact if a reverse proxy sits in front of it. `/v2/` now answers `401` with `Bearer realm="<public origin>/v2/token",service="openartifact"`, and the Docker client fetches a token from that realm. The proxy must pass the public `Host` and trusted `X-Forwarded-*` headers, or you set `BASE_URL`, so the realm carries the address clients use. A proxy that forwards only some `/v2/` paths breaks `docker pull` and `docker login`. See [Registry token service](../security/authentication.md#registry-token-service).
- Review the AI defaults if you rely on them. Without `ai.model` the model is now `gpt-6-luna` (was `gpt-4o-mini`), and `ai.maxTokens` defaults to `4096` (was `1024`). A pinned `ai.model` is not affected, and neither is a pinned `ai.maxTokens`. The `openai` provider now sends `max_completion_tokens` and no `temperature`; `azure`, `ollama` and `custom` keep `max_tokens` and `temperature: 0.1`. See [Request fields](../integrations/ai-analysis.md#request-fields) ([#558](https://github.com/openartifact/openartifact/pull/558)).
- Compose now runs `postgres:19-alpine` and will not start on a PostgreSQL 18 volume, so the `postgres` container keeps restarting. Your data is intact. Follow [Move a PostgreSQL 18 volume to PostgreSQL 19](#move-a-postgresql-18-volume-to-postgresql-19) before `make docker-up`, or pin `postgres:18-alpine` in the compose file ([#545](https://github.com/openartifact/openartifact/pull/545), [#597](https://github.com/openartifact/openartifact/issues/597)).
- Nothing else is required. Migration `034` applies at start: it adds the `retain_cached_files` setting of raw proxy repositories.

**Changes.**

- **Docker registry token flow.** `/v2/` answers with a Bearer challenge and `GET /v2/token` issues tokens valid for 10 minutes: for an access or deploy token sent as the Basic password (as `docker login` does; account passwords are still refused), or, without credentials, an anonymous token, so public repositories now pull without `docker login`. Clients that send a token preemptively (curl, kaniko, CI tools) work as before ([#557](https://github.com/openartifact/openartifact/pull/557)). See [Registry token service](../security/authentication.md#registry-token-service).
- **GitHub Actions cache storage backend** (`github-actions`) for ephemeral CI instances, with the `publishMode` option ([#550](https://github.com/openartifact/openartifact/pull/550)). See [GitHub Actions cache](../operations/github-actions-cache.md).
- **Proxy repositories through a forward proxy.** With `workers.proxyUpstreamEnvProxy` (`OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY`, default `false`) the upstream requests of proxy repositories honor `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` ([#560](https://github.com/openartifact/openartifact/pull/560)). See [Configuration](configuration.md).
- **`workers.proxyUpstreamStallTimeout` is applied.** The setting was read but the stall timeout was always 60 seconds; it now takes effect ([#561](https://github.com/openartifact/openartifact/pull/561)). The release also updates Go and web dependencies.
- **Raw proxy repositories can retain cached files** (`retain_cached_files`, migration `034`) ([#559](https://github.com/openartifact/openartifact/pull/559)). See [Raw](../formats/raw.md).
- **Dots in repository names.** A repository name may contain dots, but not as its first character ([#556](https://github.com/openartifact/openartifact/pull/556)).
- **MCP `copy_artifacts` and `move_artifacts`** tools, with the rules of the REST copy and move ([#541](https://github.com/openartifact/openartifact/pull/541)). See [MCP](../integrations/mcp.md) and [Copy and move](../repositories/copy-and-move.md).
- **`oa check` reads `Package.resolved`, `pubspec.lock`, `renv.lock` and `Podfile.lock`** ([#543](https://github.com/openartifact/openartifact/pull/543)). See [CI](../integrations/ci.md).
- **Availability batch check reports OSV vulnerabilities** from the local OSV mirror ([#537](https://github.com/openartifact/openartifact/pull/537), [#471](https://github.com/openartifact/openartifact/issues/471)).

### 0.26.0

**What you must do**

- Rename any repository named `cran`, `gitlfs`, `p2`, `pub` or `swift` before you upgrade. These names are now format prefixes (`/repos/<format>/REPO`), so a repository with one of them is no longer reachable by its generic URL, as already for `maven`, `raw`, `ivy` and `sbt`.
- Nothing else is required. The migrations apply at start and take no long lock:
  - `030` adds the index `idx_ai_results_tags_lower` with `CREATE INDEX CONCURRENTLY`, so it does not block writes.
  - `031` adds the nullable `deploy_target_id` column to `repositories`.
  - `032` adds the `artifact.copied` audit action. Like `033`, it widens its check constraint as `NOT VALID` and validates it in a separate file.
  - `033` adds the six new formats to the allowed repository formats. It widens `chk_repo_format` as `NOT VALID` in a short transaction and validates it in a separate `*_validate.no_tx` file without blocking writes. No table is created; the new formats use the generic package tables.

**Changes.**

- **Six new formats**, so every format of Sonatype Nexus Repository has an equivalent ([#522](https://github.com/openartifact/openartifact/issues/522)):
  - **Swift packages** (`swift`): hosted, proxy and group repositories speaking the Swift package registry protocol (SE-0292, publish per SE-0391) at `HOST/repos/swift/REPO` for `swift package-registry`. See [Swift](../formats/swift.md).
  - **CocoaPods** (`cocoapods`): proxy repositories of a CocoaPods CDN (`https://cdn.cocoapods.org` by default) for `pod install`, `pod search` and `pod spec cat`. Podspec sources over http and GitHub git sources are rewritten to download through the proxy; podspecs and source archives are cached and verified against their published checksums. See [CocoaPods](../formats/cocoapods.md).
  - **Pub** (`pub`): hosted, proxy (default upstream `https://pub.dev`) and group repositories for `dart pub` and `flutter pub` at `HOST/repos/pub/REPO`. See [Pub](../formats/pub.md).
  - **R packages** (`cran`): hosted, proxy (default upstream `https://cloud.r-project.org`) and group repositories with the CRAN layout (`src/contrib`, `Archive`, Windows and macOS binary trees) at `HOST/repos/cran/REPO` for `install.packages()` and `renv`. See [CRAN](../formats/cran.md).
  - **Git LFS** (`gitlfs`): hosted repositories serving the Git LFS batch API at `HOST/repos/gitlfs/REPO` (`lfs.url`), with the same tokens, quota, quarantine and trash as other formats. File locking is not supported (the locks endpoints answer `501`). See [Git LFS](../formats/gitlfs.md).
  - **Eclipse p2** (`p2`): proxy repositories of p2 update sites, including composite repositories, at `HOST/repos/p2/REPO/` for Eclipse and Tycho. The mirrors URL is removed from the artifact metadata so downloads stay on the proxy. See [Eclipse p2](../formats/p2.md).
- **Publishing through a group.** A group can name one of its hosted members as its `deploy_target` (`oa repo update GROUP --deploy-target MEMBER`, or the group's settings in the web UI). Clients then publish to the group's URL, the one they install from, and the upload is stored in that member, with the member's authorization, quota, policies, scans and webhooks; the audit entry records `via_group`. It covers ansible, cargo, composer, conan, conda, go, helm, ivy, maven, nix, npm, nuget, pypi, raw, rubygems, sbt and terraform; deletes through a group still answer `405` ([#510](https://github.com/openartifact/openartifact/issues/510)). See [Publishing through a group](../repositories/hosted-proxy-group.md#publishing-through-a-group-deploy-target).
- **Copy and move artifacts between hosted repositories** of the same format: `POST /api/v1/repositories/{source}/copy` and `/move`, `oa cp` and `oa mv`, and *Copy to…* / *Move to…* on the artifact page, each with a dry run. No bytes are copied; properties come along, scan results do not (the target scans per its own policy). A move puts the source files in the trash, where they can be restored. Read on the source and write on the target are needed, plus delete on the source for a move ([#511](https://github.com/openartifact/openartifact/issues/511)). See [Copy and move](../repositories/copy-and-move.md).
- **Native server packages.** Each release ships `.deb` and `.rpm` packages of the server (with a systemd unit) and of the `oa` CLI, for amd64 and arm64. See [Native packages](installation.md#native-packages-deb-and-rpm).
- **Scoped tokens use the intersection of their scopes and the owner's rights.** A token created with `scopes` naming a permission target that is not assigned to its owner (typically an admin's token limited to a fresh, narrow target) was denied everything. It now works as documented: a request is allowed when one scope target covers it and the owner's own targets allow it too. Access never exceeds the owner's rights, and a token whose scopes are assigned to the owner behaves as before.
- **AI analysis results in the web UI.** Administrators see the latest analysis of a version on the **Security** tab of the artifact page whatever its outcome (a clean or failed run showed nothing before) and can re-run it there; a repository gets an **AI analysis** tab listing its analyses by status. See [AI analysis](../integrations/ai-analysis.md).
- **Search by AI tag.** `GET /api/v1/search?q=TERM` and the web UI search also return the artifacts whose AI analysis has a tag equal to the term, case-insensitively, within the repositories you can read. See [Search by tag](../integrations/ai-analysis.md#search-by-tag).
- **`oa check` reads `go.sum`.** Every module version it lists is checked against a Go repository, also the ones it lists only as `/go.mod` (the go command fetches that file through the proxy too). `--fetch` requests the `.info` of each version, as a build does, and the version list of each module, so a release the module does not have is `not_found` instead of `unknown`. `go.sum` records neither requirers (no REQUIRED BY column, `"dependency_graph": false`) nor test-only modules (`--no-dev` is refused).
- **AI connection test and model list use the effective configuration.** `POST /api/v1/admin/ai/test` without a body and `GET /api/v1/admin/ai/models` read the same environment and YAML settings as the worker; with an environment-only setup they tested the default OpenAI endpoint ([#507](https://github.com/openartifact/openartifact/issues/507)).
- **NuGet search in Visual Studio.** The service index advertises the versioned `SearchQueryService/3.0.0-beta` and `SearchAutocompleteService/3.0.0-beta` resources, which Visual Studio's package manager needs to search a feed.
- **Conda uploads with out-of-range numbers.** A package index whose JSON holds a number PostgreSQL `jsonb` cannot store (such as `1e131072`) no longer fails the upload with `500`; the key is dropped, like keys holding a NUL.
- **Dependencies.** Go modules, web packages and build tools are updated.

### 0.25.1

**What you must do**

- Nothing is required.

**Changes.**

- **Security: PyPI version rules hold every spelling of a release** ([GHSA-8483-q77r-q9xm](https://github.com/openartifact/openartifact/security/advisories/GHSA-8483-q77r-q9xm)). A curation rule's version on a PyPI proxy matched only the version as the file name spells it, so a block on `2.0.0` still served the files spelled `2.0`, `2.0.0.0`, `02.0.0`, `v2.0.0` and the local build `2.0.0+cpu`. A plain version rule now matches every PEP 440 spelling of the release and its local builds; a glob is matched against the spelling and the canonical form (`2.0.*` does not cover a release spelled `2.0`: add the plain rule for it). The single availability check judges a version as the cached project page spells it, as the batch check does.
- **AI analysis trigger without a body.** `POST /api/v1/repositories/{name}/ai-analysis/{artifactID}/trigger` accepts a request with no body, as the documentation shows (it answered `400 invalid JSON body`). Malformed JSON is still refused.
- **Dependencies.** Go modules, web packages, the Go builder image (1.27.4), the runtime Alpine image (3.24) and the bundled scanners and tools (Trivy 0.76.2, Grype 0.122.0, cosign 3.1.5, oras 1.4.0) are updated.

### 0.25.0

**What you must do**

- Nothing is required.

**Changes.**

- **Batch availability for Go modules.** `POST /availability`, `check_dependencies` and `oa check` recognise a Go version by the `.info` a build cached, not only by the module's version list: a pseudo-version (never in the list) was `not_found`, and every version was `unknown` after a plain `go build`, which does not fetch the list. A pseudo-version nothing is cached of is `unknown`.
- **Batch availability: curation holds without cached metadata.** For proxies of formats that refuse a curated version from the request path (apk, Composer, Conan, Debian, Ivy, Maven, pacman, PyPI, RPM, sbt), `POST /availability`, `check_dependencies` and `oa check` report a version a curation rule hides as `held` even when the package was never fetched (it was `unknown`).
- **`oa check --fetch` and "required by".** `--fetch` warms the repository's proxies by requesting each package's metadata before checking, so a fresh proxy no longer answers `unknown` for everything. The table names the locked packages that pull in a dependency that is not available (`-` when no locked package does), and `--format json` adds `required_by`.
- **`oa check` reads `pnpm-lock.yaml` and `yarn.lock`.** pnpm lockfiles of pnpm 7 and later and the `yarn.lock` of Yarn 1 and of Yarn 2 and later are checked like `package-lock.json`, against an npm repository. `yarn.lock` does not mark development dependencies, so `--no-dev` is refused for it.
- **`oa check` reads `poetry.lock`, `uv.lock` and `Cargo.lock`.** Python lockfiles are checked against a PyPI repository and `Cargo.lock` against a cargo repository; `--fetch` requests the simple API project page or the sparse index file of each package. `--no-dev` is refused for `Cargo.lock` and for a `poetry.lock` written by Poetry 1.5 to 1.8, which do not mark development dependencies.
- **PyPI versions in any PEP 440 spelling.** `POST /availability`, `check_dependencies` and `oa check` find a version a lockfile names in its normalized form (`1.0.0rc1`, `0.6rc11`) when the proxy's files spell it another way (`1.0.0-rc1`, `0.6c11`), where they answered `not_found`, and judge it with the curation rules as the files spell it, as the proxy does when it serves them. The minimum age and a hosted repository's grouping of uploads into releases now also treat every PEP 440 spelling of a version as one release (`1.0-1` and `1.0.post1`, `1.0alpha1` and `1.0a1`).
- **`oa check` reads `Gemfile.lock` and `packages.lock.json`.** Bundler lockfiles are checked against a RubyGems repository (a gem locked for several platforms is one version) and NuGet lockfiles against a NuGet repository; `--fetch` requests the compact index info file or the flat container version list of each package. Neither marks development dependencies, so `--no-dev` is refused for them. RubyGems and NuGet proxies now answer from the metadata `bundle install` and `dotnet restore` fetch: a RubyGems proxy without a minimum age, and a NuGet package whose registration nuget.org splits into pages, answered `unknown` before.
- **`oa check` reads `pylock.toml`.** The PEP 751 lockfile (`pylock.toml` or `pylock.<name>.toml`) of `uv export` and `pip lock` is checked against a PyPI repository. It records neither development dependencies (`--no-dev` is refused) nor, usually, which package requires which: the table then has no REQUIRED BY column, and `--format json` adds `dependency_graph` (`false` for such a file, `true` for every other lockfile).
- **`oa check` distrusts the lockfile.** `--fetch` percent-escapes package names and does not request a name that is not one (a `..` segment, a control character), which is counted as not fetched; the table replaces control and invisible formatting characters in names and reasons; and a status this `oa` does not know (a newer server) is an error instead of passing as nothing held.
- **pacman client setup under a path prefix.** The private-repository `Server =` line of the pacman snippets keeps the path prefix of the public URL (it was built from the host and `/repos/NAME` only).
- **npm `latest` with very large version numbers.** When the npm metadata picks the highest version, a version part too large for a 64-bit number no longer compares equal to another such part.
- **`pnpm-lock.yaml` with a non-numeric `lockfileVersion`** is refused as an invalid lockfile instead of being read as version 0.

New: `oa check` for `pnpm-lock.yaml`, `yarn.lock`, `poetry.lock`, `uv.lock`, `pylock.toml`, `Cargo.lock`, `Gemfile.lock` and `packages.lock.json`, `--fetch` to warm proxies, and PyPI versions matched in any PEP 440 spelling.

### 0.24.0

**What you must do**

- Nothing is required. Migration `029` adds the index `idx_artifact_properties_key_value` with `CREATE INDEX CONCURRENTLY`, so it does not block writes.

**Changes.**

- **`oa upload` to raw.** It sends each file's content type instead of `application/octet-stream`, so a PDF, an image or a text file uploaded that way displays in the browser. Files uploaded before keep their type; upload them again to change it. See [CI](../integrations/ci.md#supported-formats).
- **Search by property.** `GET /api/v1/search` and the MCP `search_artifacts` tool find artifacts by property across every readable repository: `prop:KEY=VALUE` in the query, or the repeatable `prop` parameter for values with spaces; `q` may be left out. Files and docker image tags match. See [the REST API](../integrations/api.md).
- **Property search names docker tags.** `GET /api/v1/repositories/{repo}/artifacts/search` and `oa props search` give the image name, tag and format of a docker tag id, as they already did for file ids. See [properties](../repositories/properties.md#search-results).
- **MCP `get_repository` lists a group's members.** For a group repository the answer adds `members` in group order, without the members you cannot read, so an assistant knows which repository to ask `check_availability`. See [MCP server](../integrations/mcp.md).
- **Check many package versions at once.** `POST /api/v1/repositories/{name}/availability` and the MCP tool `check_dependencies` answer up to 1000 package versions in one call, also through a group, the way the group serves them, with `not_found` and `unknown` states. See [check many versions at once](../repositories/hosted-proxy-group.md#check-many-versions-at-once).
- **`oa check`.** Checks the dependencies of a `composer.lock`, `package-lock.json` or `npm-shrinkwrap.json` against a repository before installing, and exits 1 when one is held or not found. See [CI](../integrations/ci.md#check-dependencies-before-installing).
- **Client setup snippets.** The npm and pnpm token line is scoped to the full registry URL, so it also works when the server is published under a path prefix (it was scoped to the host and `/repos/NAME/` only). The docker snippet passes the token with `--password-stdin` instead of `-p`.
- **Composer proxy: the minimum age holds every dist of a version.** A dist URL of a version held back by the minimum age is refused with `403` whatever reference it carries (a reference the proxy does not publish used to answer `404`). In a group this stops a later member from serving a version an earlier Composer proxy holds back.

New: search by property (`prop:KEY=VALUE`), batch availability checks through a group, and `oa check` for `composer.lock` and `package-lock.json`.

### 0.23.0

**What you must do**

- Check scripts that read the text output of `oa props search` line by line: the table now has a `NAME` column after `ARTIFACT_ID`. `--format json` still prints the list of ids.
- In a search query, a word starting with `project:` or `project_role:` is now a filter rather than search text.
- Retry on `503` in clients that treat any non-2xx answer on a credentialed request as a bad credential: while the database cannot answer, the server now returns `503 service_unavailable` with `Retry-After` instead of `401` (token lookup) or `500` (authorization lookup).
- Nothing else is required. Migration `028` is additive (nullable columns on `federation_units`).

**Changes.**

- **Federation conflicts.** `conflicts_total` and `openartifact_federation_conflicts_total` now count concurrent writes only. Log entries carry the stamp of the state they replaced (`base`), so a member that overwrites a unit after receiving the other member's change (a moved Docker tag, an npm dist-tag) is no longer a conflict, and a local change that is newer than a peer's concurrent change is counted when the peer's entry is skipped. Migration `028` adds the base columns; existing log rows have no base. A change without a base (written before the upgrade, or by a peer on an older version) is treated as concurrent with a local change it replaces, as before. Counting is exact once both members run this version. See [conflicts](../operations/federation.md#how-conflicts-are-decided).
- **Database outage during authentication.** A failed database lookup while resolving a token (Bearer, Basic password, the MCP endpoint) or evaluating permissions is answered with `503` and `{"error": ..., "code": "service_unavailable"}` plus `Retry-After: 5`. Before, a token lookup failure looked like an invalid token (`401`) and an authorization lookup failure was a `500`. An unknown, revoked or expired token is still `401`. The federation peer endpoint (`/federation/v1`) does the same with peer tokens: a pulling peer now reports `upstream_error (HTTP 503)` and backs off, where it reported `upstream_error (HTTP 500)`, or `unauthorized (HTTP 401)` when the repository lookup failed.
- **Property search.** `GET /api/v1/repositories/{name}/artifacts/search` also returns `artifacts`: the same ids, each with the name, version and format of the file it names when it is a file of that repository. `artifact_ids` is unchanged. See [search results](../repositories/properties.md#search-results).
- **Search by project.** `GET /api/v1/search` and the MCP `search_artifacts` tool narrow by project: the `project` and `project_role` parameters, or `project:` and `project_role:` in the query. `project_role=viewer` lists what others shared with you. Both only narrow what the caller can already read; a global admin counts as owner of every project. `400 query_too_broad` suggests `project:<project>` to callers that hold a project role. See [the REST API](../integrations/api.md).

New: project filters in search (`project:`, `project_role:`, and **Shared with me** on the Packages page), file names in property search results, and federation conflict counts that only report concurrent writes.

### 0.22.0

**What you must do**

- Page through `GET /api/v1/repositories/{name}/license/scans` in scripts that read it: it now returns 50 scans per page by default (`page`, `per_page` up to 100, `total`, `has_more`) instead of all of them. The web UI and `oa license list` already page.
- Check `mcp.httpPath` if you set it: the server refuses to start unless it starts with `/`, is not `/`, does not end with `/` and does not overlap `/api`, `/repos`, `/v2`, `/federation` or `/.well-known`.
- Repositories of formats that cannot enforce curation (terraform, nix) now reject a `curation_mode` other than `off` on create and update.
- Nothing else is required. Migrations `026` and `027` are additive: `026` serialises the election of the latest scan per artifact, `027` adds the vendor VEX feed and VEX suggestion tables and the `vex.*` audit actions (`027_vex_import_validate.no_tx.sql` validates the widened audit constraint without locking writes).

New: [vendor CSAF VEX feeds](../security/vex-feeds.md) and VEX decisions shared between federated peers.

### 0.21.0

**What you must do**

- Check clients that parse the body of a proxy or group download refused by a policy (curation, quarantine, license or vulnerability block): it is now `403` with a JSON body (`code: BLOCKED_BY_POLICY`) and an `X-OA-Block-Reason` header. Docker keeps the OCI `DENIED` error.
- Nothing else is required. Migrations `020` to `025` are additive: `020` adds key discovery settings to CI OIDC trust policies, `021` adds the `honour_quay_expiry` repository setting and the manifest expiry (`021_docker_quay_expiry_index.no_tx.sql` builds its index without locking writes), `022` adds the attestation tables, `024` adds bundle checks and the `bundle.check_reported` audit action, and `025` adds the tables of the Quay API facade. There is no migration `023`.

**Changes.**

- **Konflux and Tekton.** A Tekton catalog (`integrations/tekton/`) and the `ghcr.io/openartifact/oa-tekton` image publish, gate and promote from a pipeline, and an optional Quay-compatible API (`quayApi.enabled`) lets the Konflux image-controller provision repositories and robot accounts. See [Konflux](../integrations/konflux.md), [Tekton](../integrations/tekton.md) and [Konflux image-controller](../integrations/konflux-image-controller.md).
- **CI OIDC.** Trust policies can discover keys anonymously, from a static key set or with the server's Kubernetes service account, and match dotted claim paths. See [CI](../integrations/ci.md#kubernetes-and-tekton-service-accounts).
- **Attestations.** Signatures and in-toto attestations pushed next to an image are verified and listed, a repository can define its attestation trust, and promotion can require provenance (`422 PROVENANCE_REQUIRED`). See [Attestations](../security/attestations.md).
- **Bundle checks.** CI reports named checks on a bundle (`oa bundle check report`); a stage with `required_checks` refuses promotion until they pass (`422 CHECKS_REQUIRED`).
- **Scanning.** Docker images are scanned from an attached SBOM when present, and `POST /api/v1/repositories/{name}/vuln/scans/import` accepts SARIF and osv-scanner results with `write` access. The gate endpoints now need only `read` on the repository.
- **Webhooks.** New events `scan.completed`, `vulnerability.found`, `quarantine.changed` and `bundle.check_updated`.
- **Registry.** Cosign signature tags follow their image through cleanup, garbage collection and promotion, the referrers API filters by `artifactType`, and repositories with `honour_quay_expiry` delete images after their `quay.expires-after` label.
- **Web UI.** Reloading a page no longer shows the navigation for a moment before the login page, or with administrator entries locked for an administrator, while the session is checked.
- **Hermetic builds.** RubyGems answers `/downloads/{file}`, and the Go proxy relays checksum database lookups (`workers.proxyGoSumdbHosts`, default `sum.golang.org`).

### 0.20.0

**What you must do**

- Check CI jobs that call the vulnerability gate: it now answers `pass:false` for a scan that has not completed, and when `kev` or `epss_min` is requested while that exploit feed is not loaded. See [Exploit signals](../security/exploit-signals.md).
- Conan 1 clients are unaffected, but scripts that `POST` to the Conan v1 delete or remove-files routes must send `Content-Type: application/json`.
- Nothing else is required. Migration `019` adds the quota reserved by staged nix NAR files; it is additive. Migration `015` builds indexes without locking writes (`CREATE INDEX CONCURRENTLY`), which can take a while on a large `proxy_cache` or `package_versions` table. Migration `016` merges global groups that share a name into the oldest one (members, project grants and permission assignments move to it) and then makes global group names unique. Migration `017` adds the image to Docker upload sessions; a layer push that was in progress during the upgrade is restarted by the client. Migration `018` adds an `icon` column to SSO providers (empty, so the login page picks the icon automatically); it is additive.

**Changes.**

- **Dex.** OIDC providers have a new optional `oidc_config.dex_connector_id` that ties a provider to one connector of a Dex server and checks it on login. Existing providers are unchanged, and no action is required. See [Dex](../security/sso.md#dex).
- **SSO icons.** SSO providers have an optional `icon`, and the login page shows the vendor icon. Providers keep working unchanged: the icon is derived from the configuration unless you set one. The public provider list gains `icon`, and the admin API gains `icon`, `resolved_icon` and `callback_url`. The admin form also gets vendor presets and, for Dex, a generated Dex configuration snippet. See [Admin UI](../security/sso.md#admin-ui-presets-icons-and-the-callback-url).
- **Groups.** Creating a global group with the name of an existing one answers `409`; SSO provisioning no longer creates duplicates under concurrent logins.
- **npm.** Publishing a version with build metadata (`1.0.0+build`) is refused with `400`: npm strips it, so two such versions collided.
- **Cargo.** Publishing a crate whose name differs from an existing one only in `-` versus `_` is refused, as crates.io does.
- **PyPI.** An upload whose version equals an existing release under PEP 440 (`1.0` and `1.0.0`) joins that release instead of creating a second one.
- **Raw.** A `PUT` to a path with empty, `.` or `..` segments answers `400 invalid path`.
- **Webhooks.** Deliveries also carry `X-Oa-Timestamp` and `X-Oa-Signature-V2`, an HMAC over the timestamp, delivery id and body, so a receiver can reject replays. `X-Hub-Signature-256` is unchanged. See [Webhooks](../operations/webhooks.md).
- **Login** deletes the session the browser already had before creating the new one.
- **AI analysis** takes the format, name and version from the stored artifact; the fields in the request are ignored.
- **License policies** evaluate SPDX expressions with `AND` before `OR` and honor parentheses; a comma-joined list needs every license allowed, deprecated `-with-…-exception` ids match their base license, and text that is not a valid expression needs every identifier allowed. See [License scans and policies](../security/scanning.md#license-scans-and-policies).
- **Docker garbage collection** no longer frees blobs while a manifest's body is missing from storage, and reports such manifests in `manifests_missing_body`.
- **Admin user edits** write only the fields sent, so they no longer undo a concurrent password change or disable. Clearing the email or full name in the web UI now works.
- **Repository edits** that move a repository to another project and change its settings are applied together or not at all. A storage backend's kind or config change and its busy check are one transaction.
- **Cleanup** triggered during shutdown answers `503`.
- **`oa` CLI.** Downloaded files are created `0600` (an overwritten file keeps its mode); Ctrl-C cancels requests and removes partial downloads; logging in with a password over plain `http://` prints a warning; a blank token is refused; the saved token is only sent to the server it was saved for. See [CLI](../integrations/cli.md).
- **Groups of Helm, Conda, Ansible, Maven and OCI repositories** do not cache a merged answer built while a member failed.
- **Docker uploads.** A blob upload session belongs to the image it was started for; continuing it through another image answers `404 BLOB_UPLOAD_UNKNOWN`. See [Docker](../formats/docker.md).
- **Every format answers repositories of its own format only.** The shared `/repos/{name}` routes and the isolated `/repos/raw|maven|ivy|sbt/{name}` routes now return `404` for a repository of another format, for every hosted format (before, only npm and Go checked). A client that pointed one format at a repository of another, for example a `PUT /repos/raw/<pypi-repo>/...` or a `twine upload` into an npm repository, now gets `404`; it used to write into that repository's rows. The Helm `index.yaml` lists Helm charts only, and a raw `PUT` never overwrites a file of another format.
- **Docker `DELETE /v2/<name>/blobs/<digest>` is per image.** It removes the blob only from the image in the URL. The repository's record of the blob, and its storage quota, are released only when no other image of the repository links it and no manifest references it; otherwise the blob stays for the others. A blob a live manifest of the same image references answers `409 DENIED` (delete the manifest first); before, the delete removed the blob for every image of the repository. See [Docker](../formats/docker.md#limits-and-behaviour).
- **Promotion** checks the target's license policy for conda, ansible, NuGet, Helm, Maven, Ivy, sbt and npm as well. Under a blocking policy, a package file whose license cannot be read stops the promotion with `422 LICENSE_METADATA_UNREADABLE`. License scans now read Helm charts (`artifacthub.io/license`). See [Licenses](../security/licenses.md).
- **License metadata.** Cargo crates are read from the `[project]` table when `[package]` declares no license, and a non-string `license` is unreadable instead of clean. PyPI eggs and Windows installers match version rules and minimum-age by their release version.
- **Admin edits** of projects, webhooks, groups, SSO providers, permission targets and promotion pipelines write only the fields sent, so they no longer undo a concurrent edit of other fields.
- **Storage.** GCS `hmacKey`/`hmacSecret` sent in camelCase are encrypted and hidden from `GET /api/v1/admin/storage` like the snake_case names. If you configured them that way, re-save the backend so the stored values are encrypted.
- **Secret scanning** keeps no token tail in a finding's line hint, detects encrypted and PGP private keys and fine-grained GitHub tokens, and caps the combined findings of a scan.
- **`/ready`** caches the S3 bucket check for 2 seconds with a 3 second timeout. A shutdown that runs out of `server.shutdownTimeout` now closes the remaining connections.
- **Tiering.** A blob delete whose cold-tier copy fails to delete is retried instead of leaving the bytes behind.
- **Uploads racing deletes.** Deleting or purging a version while another version of the same package is uploaded no longer removes the uploaded file.
- **Quarantine.** Re-running a secret or vulnerability scan keeps an existing quarantine; only the release endpoints lift it. The vulnerability gate response gains `scan_status` and `failed_scanners`.
- **Cleanup.** Docker tags and manifests of an image in a release bundle are kept by cleanup policies and registry garbage collection. A cleanup policy `PUT` with `null` clears `keep_last_n`, `keep_since_days` or `keep_downloaded_since_days`.
- **Signed metadata.** When signing fails, deb and rpm metadata generation fails and keeps the previous signed index instead of publishing an unsigned one. `InRelease` is signed with the signing subkey, like `Release.gpg`; importing a key with no usable signing key is refused.
- **Administrators.** The seeded `admin-all` and `anonymous-read` permission targets cannot be renamed, changed or deleted (`409`). Unassigning or disabling the last enabled administrator answers `409`.
- **CSRF.** A state-changing request with browser-cached Basic credentials that comes from another site is refused on every path, not only under `/api/v1`.
- **Quotas.** A raw `PUT` checks the quota before reading the body. Staged nix NAR files count against the quota, and a NAR upload with no length answers `411` on a repository with a size limit.
- **SSO.** Creating a provider with an existing slug answers `409`.
- **Webhooks.** A receiver's response body that is not valid UTF-8 no longer stops the delivery result from being saved.
- **Backups** leave out administrator service accounts and OIDC trust policies (see [Backup](../operations/backup.md#what-is-not-included)).
- **Server.** An unknown subcommand prints the usage and exits with an error instead of starting the server.
- **`oa` CLI.** Shell completion sends the saved token only to the server it was saved for. `oa upload` matches globs that start with `./`.

### 0.19.2

**What you must do**

- Check that `server.shutdownTimeout` (`SERVER_SHUTDOWN_TIMEOUT`) is not `0`. It must now be at least 1 and `0` is rejected at startup; it used to give the graceful shutdown an already-expired deadline.
- If you use the [MCP server](../integrations/mcp.md) with OIDC access tokens, set `BASE_URL`. Without it, OIDC tokens on the MCP endpoint are no longer accepted (API tokens always work).
- Before upgrading, take a database backup and keep it until you are sure you will not roll back: new secrets are written as `enc:v2:` (see below) and an older release cannot read them.

**Changes.**

- **Stored secrets use `enc:v2`.** New and re-saved secrets are encrypted with a key derived from `OPENARTIFACT_SECRET_KEY` with HKDF-SHA256 and written with the prefix `enc:v2:`. Existing `enc:v1:` values stay readable with no migration, and each is rewritten as `enc:v2:` the next time its record is saved. The secret key itself is unchanged; use a high-entropy value (`openssl rand -base64 32`). **Rollback warning:** earlier releases cannot read `enc:v2:` values. After a rollback, every secret written or re-saved since the upgrade (webhook secrets, upstream passwords, SSO client secrets, AI keys, storage credentials, signing and SAML private keys) is unreadable until you restore the pre-upgrade database backup or re-enter it. See [Stored secrets](../operations/storage.md).
- **MCP without `BASE_URL`.** The protected-resource metadata, the `WWW-Authenticate` `resource_metadata` challenge and the OIDC audience no longer use the `http://localhost:8080` default when `BASE_URL` is unset. The metadata resource is derived from the request (`X-Forwarded-*` only from trusted proxies).
- **Secret scan findings** show `redacted_value` as `****` only; it used to keep up to the first four characters. Findings stored before the upgrade keep their old value until the artifact is rescanned.
- **Backups.** Lists are read in full (they were silently cut at 100,000 rows) and a table that cannot be read in full fails the backup. Storage backend and OIDC config secrets are removed at any nesting depth, including keys named `creds`, `connStr` and `conn_str`; a config row that is not a JSON object fails the backup instead of being dropped. A Docker repository with 1,000,000 or more tags fails the backup. Restore streams each table and inserts as it reads, so a damaged table can leave the records before the damage inserted.
- **Cron schedules** with a stepped wildcard in a day field (`*/2` in day-of-month or day-of-week) now follow Vixie cron: the field counts as a wildcard, so `0 0 */2 * 1` runs on odd days that are Mondays instead of on either.
- **Webhooks and quotas.** Delivery-status writes and quota refunds after a cancelled request are bounded by a timeout, so shutdown no longer waits on a stuck database.
- **Federation.** A peer that sends a log page that does not advance, an entry behind the cursor, or an entry for a different unit than requested is rejected (`invalid_response`, `invalid_unit`) instead of looping or applying the wrong unit. A unit's failure count resets after it applies.
- **SBOM and licenses.** Distinct free-form license names that sanitise to the same SPDX id no longer share one extracted license; an empty SPDX 3 justification is omitted; an artifact id ending in `@` is read as unversioned; a dependency equal to the subject no longer duplicates its `bom-ref`; `WITH` exceptions are no longer checked against license allow and deny lists.
- **`oa import`** refuses asset paths from the source that contain `..`, empty segments or backslashes (recorded as failures) instead of writing them to the destination URL, and caps the decompressed npm tarball scan at 1 GiB.
- **MCP rate limiter** keeps its bucket table within a hard cap.

### 0.19.1

**What you must do**

- Nothing is required. Migration `014` runs at startup and adds journal triggers to `release_bundles`, `release_bundle_items` and `promotion_pipelines`; their existing rows are written to the journal by the next reconcile.

**Changes.**

- **Release bundles survive `openartifact rebuild`.** Bundles, their items and promotion pipelines are now journaled, so a rebuild from storage restores them and the blobs they pin are no longer collected as orphans. See [Rebuild from storage](../operations/rebuild-from-storage.md).
- **Blob locking.** A blob lock lost while its work was running (for example a session killed by `idle_in_transaction_session_timeout`) is now reported as an error instead of success, and lock transactions no longer time out on that server setting. Docker referrer attaches no longer take blob locks inside the slot lock, which could deadlock the server under concurrent attaches.
- **Orphan blob collection** counts only blobs it actually deleted, and the scheduled sweep, trash purge and repository delete each keep their own scan position, so no window is skipped.
- **Trash and tiers.** The retention purge re-checks that an item is still expired before deleting it. A storage tier or backend that still has old copies queued for deletion can no longer be deleted.
- **Hardening against oversized uploads and upstream documents.** RubyGems gemspecs, Terraform and Ansible archives, xz dictionaries and zstd windows (Pacman, Nix, Debian, RPM), and upstream Debian `Packages` indexes are capped. An RPM upstream document over its size cap is now an error instead of being silently truncated.
- **RBAC.** A request with an empty repository name (`/repos//…`, `/v2//…`) is answered `404`, and a percent-encoded repository name segment `400`.
- **Caching.** Files served by a proxy repository carry `Cache-Control` and `Vary: Authorization` (`public` only for anonymous reads of public repositories). A corrupt cached metadata render is answered `500` instead of an empty `200`.
- **Error responses.** Declarative plan/export failures and presigned multipart upload errors no longer include upstream or filesystem error text.
- **Web UI.** The package start page shows an error with a retry when its lists fail to load; numbers and sorting follow the selected language; downloads of keys and attestations no longer get cancelled by some browsers.

### 0.19.0

**What you must do**

- Nothing is required. Migrations `010` to `013` run at startup (`010` builds indexes concurrently, so it can take a while on a large database); the repository list fills in within a few seconds of the first start.
- If a client or script fetches `Packages.xz` from a Debian repository or an `*.xml.xz` file from an RPM repository, switch to the gzip file (`Packages.gz`, `*.xml.gz`). Hosted and group deb and rpm repositories no longer publish `.xz` indexes; `Release` and `repomd.xml` list the files that exist, so apt, dnf and yum need no change.
- Expect Docker pushes that are in progress during the upgrade to fail with `404 BLOB_UPLOAD_UNKNOWN`; retry them (see below).
- Expect the package and security counts of the repository list to lag changes by up to `workers.repoStatsInterval` (15 s), and package download counters by up to 5 s.
- If an image or script runs `oa` from a separate binary, note that the image now ships one binary: `oa` is a symlink to the server binary.

**Changes.**

- **Uploads no longer leave temp files behind.** The PyPI, Debian, RPM, NuGet, Alpine and Ansible upload endpoints read the multipart body in one streaming pass into a single spool file. Before, a large upload (over 32 MiB for PyPI, Debian and RPM) left a full-size `multipart-*` file in the temp directory that nothing removed, and the endpoints held up to 128 MiB of the form in memory. An upload over its size limit is now answered with `413` by every one of these endpoints.
- Go module paths of any length are served from a hosted Go repository. `@latest` and the `@v/...` files of a module whose path has one or two segments after the host (`example.com`, `example.com/mod`) were answered `404 repository not found` or with another format's document.
- A hosted npm repository answers `GET /<package>/<version>` and `GET /@scope/<package>/<version>` with the version document, and `latest` or any other dist-tag stands for its version, as the npm registry and an npm proxy do. They were `404`.
- A Docker blob `GET` honours a single `Range` header (`206` with `Content-Range`, `416` past the end of the blob) so an interrupted layer pull resumes.
- A hosted raw file `GET` and `HEAD` send a strong `ETag` (the sha256 of the file) and `Last-Modified`, answer `If-None-Match` and `If-Modified-Since` with `304`, and honour `Range` and `If-Range`.
- **Deb, RPM, apk and pacman groups update their owner table incrementally.** A regeneration used to delete and reinsert every `group_package_owners` row (19 000 dead rows per upload on a group of that size); it now writes only the rows that changed. Deb groups also keep the rendered `Packages` stanzas of hosted members in memory (bounded at 256 MiB, rebuilt from the database after a restart) and keep the stored `Packages.gz`/`Packages.xz` of an index that did not change, so a regeneration after a proxy refresh, a member's upload to another distribution or a no-op notification does not compress it again. Nothing to do on upgrade; the published files and their checksums are the same as before.
- Download counters of cargo, nuget, apk, nix and terraform packages are batched: a download is counted in memory and written with the next flush (`DB_DOWNLOAD_COUNT_FLUSH_INTERVAL`, default 5s), so the counter lags by up to that long and the counts of a crashed process since its last flush are lost. A clean shutdown flushes. Counting a download no longer changes the file's `updated_at`. See [Download counters](../operations/performance.md#download-counters).
- **Docker chunked pushes move each layer once.** A blob upload is one growing object in the blob store instead of one object per `PATCH` that the final `PUT` read back and wrote again. On S3 each `PATCH` is one multipart part (what is left under 5 MiB waits in a small tail object), on Azure one block, on the filesystem one file that is hard-linked into place. The database keeps the running SHA-256 state, so the `PUT` verifies the digest without reading the data again and finishing a layer is a copy or a rename. Migration 013 adds `hash_state`, `stage_state`, `lease_token` and `lease_until` to `docker_uploads` and drops `docker_upload_chunks`.
- Docker blob uploads in progress during the upgrade answer `404 BLOB_UPLOAD_UNKNOWN`, and the client starts that push again (`docker push` does so on its own). Upgrade all replicas together if you push through several: a replica of the old release cannot continue an upload a new one started.
- A request that works on a Docker upload takes a short lease on its row. A second request for the same upload, on any replica, gets `409 BLOB_UPLOAD_INVALID` with the current `Range` until the first one finishes or its lease runs out (two minutes without a sign of life). The upload sweeper aborts the multipart upload of an expired session, so its parts stop costing storage.
- **Faster web UI start.** The session check starts with the language catalog and the code of the first page right after it, instead of one request after another once the app has mounted. A repository page loads its Members, Security, Trash and Settings tabs only when opened, each translated language is one file instead of one plus 19 small ones, and the Inter font is preloaded. The dashboard asks for its activity feed together with its other blocks.
- **Packages with many versions load in parallel.** The package page and the security scan drawer fetch the pages of a long version list a few at a time instead of one after another.
- **`GET /api/v1/system/info` gains `frontend_telemetry_enabled`.** The web UI asks for `/api/v1/telemetry/frontend` only when it is true, so a server with frontend telemetry off no longer answers a 404 on every page load.
- **Background tabs stop polling.** The backup list, the Dependency-Track push status and a running AI analysis skip their refresh while the browser tab is hidden.
- **The repository list reads stored figures.** `GET /api/v1/repositories` (the web UI landing page) used to count packages, find the newest publication and add up the security counts of every artifact on each request: about 270 ms of database time and 299 000 buffers per page of 25 repositories on a database of 77 000 packages and 114 000 scan jobs; it now takes under a millisecond and about 70 buffers. Migration `011` adds `repo_stats`, one row per repository, and a background worker (`workers.repoStatsInterval`, `OPENARTIFACT_REPO_STATS_INTERVAL`, default 15 s) recomputes the rows of the repositories that changed. The response shape is unchanged. **The package count, the newest publication and the security counts now lag uploads, deletes, trash, restores and scans by at most the interval** (the size and the quota stay current); a repository whose row was never computed reads as zeros until the first pass, which runs at startup, so the list of a freshly upgraded server fills in within seconds to minutes depending on the number of repositories. The worker also recomputes every row older than one hour, which repairs drift that a restore from a database backup brings back. Nothing needs to be configured, and the new tables are rebuildable, so they are not journaled by the [recovery journal](../operations/disaster-recovery.md).
- **Scans are marked as the latest per artifact and type.** `scan_jobs.is_latest` (migration `011`) marks the newest job of each artifact and scan type; a trigger keeps it, and the security views read it instead of electing the latest job per row. A summary of one repository no longer reads every vulnerability result of the instance. The repository list now counts only the latest secret and license scan of an artifact, as the findings pages do; before, a second scanner configuration counted its findings twice.
- **Uploads are written once.** The server spools an upload while it hashes it and stores that file: on `filesystem` storage it is hard-linked into the blob root (the spool lives in `<storage.path>/spool`, on the same filesystem), on `s3`, `azure`, `gcs` and `oci` it is sent from the spool without a second copy and hash. Disk writes and hashing CPU per upload are halved or better. The `<storage.path>/spool` directory is new; leftovers older than an hour are removed at startup. The temporary space used by a running upload is the same as before (one copy of the body) but now sits on the blob filesystem when it is a `filesystem` store; make sure it has room for the concurrent uploads.
- **Deb and RPM metadata is gzip only.** Hosted and group deb and rpm repositories build `Packages.gz` and `*.xml.gz` and no longer generate or serve `Packages.xz` or `*.xml.xz` (about ten times the CPU of gzip for 5 % smaller output). `Release` and `repomd.xml` list exactly the stored files. The gzip level of rpm metadata and of `APKINDEX` is 6 instead of 9.
- **One binary.** The container image ships the server binary once; `oa` is a symlink to it and picks its role from the name it is called by. Release archives of `oa` are unchanged.
- **Migrations `010` to `013`.** `010` indexes (`CREATE INDEX CONCURRENTLY`), `011` `repo_stats` and `scan_jobs.is_latest`, `012` a recovery journal that marks a row once per transaction, `013` the Docker upload state. All are additive and safe for a rolling upgrade, except that a replica of the previous release cannot continue a Docker upload a new one started.
- **Maven checksums.** A Maven file uploaded from now on has its SHA-256 and SHA-1 recorded; `GET <file>.md5` and `GET <file>.sha512` hash the stored file when asked (files uploaded before keep their recorded values). The artifact detail view shows no MD5 for a new file.

### 0.18.0

**What you must do**

- If a script or CI job calls `oa` with a long flag that has one dash (`oa repo list -format json`, `oa repo delete r -confirm r`), write it with two dashes (`--format json`, `--confirm r`). The CLI no longer guesses: `-format` fails with `did you mean --format?` and exit 1, without sending a request. One-letter flags exist only for `-h`, `-f`/`-R` (`apply`, `diff`), `-o` (`apply`, `diff`, `export`, `audit export`), `-r` (`--repo`) and `-y` (`--yes`).
- If a script passes more arguments than a command takes (`oa repo show a b`), remove them: extra arguments are now a usage error (exit 1) where they used to be ignored.
- If a script reads the text of a flag or usage error, match the new wording (`unknown flag: --x`, `Usage: oa repo show <name> (see ...)`); the exit code is unchanged.
- If a script gives `--format` after `repo create`, `sbom generate`, `vex get` or `audit export` and means the output format, put it before the command (`oa --format json repo create r --format npm`): after the command name `--format` is the command's own flag.
- If a script runs `oa repo create NAME` without `--format`, add it (`oa repo create NAME --format npm`): the command no longer sends the request and lists the accepted formats.
- Repository and project names must start with a letter or digit. A script that creates a name starting with `_` or `-` now fails (`400` from the API, a usage error from `oa`); existing names keep working.
- If a script checks the exit code of `oa import` for a bad flag or flag value, expect 1 where it was 2. A usage error such as a missing `--repo` still exits 2.
- Optional: install shell completion (`oa completion bash|zsh|fish|powershell`, see [CLI](../integrations/cli.md#shell-completion)); the release archives of `oa` now include the scripts.

**New features.**

- **Shell completion.** `oa completion bash|zsh|fish|powershell` prints a completion script for commands, flags, flag values and file names, and completes repository, project, user, group, webhook, storage, backup, GPG key and token names, and the ids of cleanup policies, SBOMs, scans, VEX decisions, packages and group and project members (for example `oa cleanup show REPO <Tab>`), from the server (best effort, about two seconds at most, nothing when the server or token is unavailable). The `oa` release archives carry the scripts in `completions/`.
- **`oa --version`**, next to `oa version`.
- **Flags anywhere.** Flags may come before or after the arguments of every command (`oa project create --display-name X p`, `oa upload repo f.bin --flat`); `-r` for `--repo` and `-y` for `--yes` are new short forms.
- **Six more MCP tools.** `check_availability` explains why a package version can or cannot be installed (minimum age with the unlock time, curation rule, quarantine, license policy, not found). `list_held_back_versions` and `list_proxy_versions` list the upstream versions of a proxy package. `get_licenses` and `get_sbom` read the stored license scan and SBOM of an artifact. `get_repository_activity` reads a repository's recent events. They are read-only and follow the permissions of the REST endpoints they mirror: `get_licenses` and `get_sbom` need global `manage`, and the `cleanup`, `settings`, `curation` and `federation` activity categories need repository admin. A test now fails when the REST API gains a GET capability without a decision for the MCP server. See [MCP server](../integrations/mcp.md#availability-licenses-sboms-and-activity).

**Behaviour changes.**

- **`oa` is built on cobra and pflag** (GNU flag syntax). Commands, subcommands, aliases, flags, environment variables, the config file, stdin modes, prompts, output and exit codes are unchanged (1 for errors, `oa diff` 0/2/1), except as listed here. `--help` and `-h` print the help of the command, exit 0 and make no request; `oa` alone or a command group without a subcommand prints help to stderr and exits 1; an unknown subcommand is `unknown command "x" for "oa group"` with suggestions.
- **Long flags need two dashes** (see above). A name, id or path argument that starts with `-` is refused with a hint, unless it follows a bare `--`.
- **Argument counts are enforced.** Extra positional arguments fail with `Usage: oa COMMAND ARGS (see ...)` and no request; `oa delta get` without a destination and `oa import config` without `openartifact` are usage errors too.
- **Import flag errors exit 1.** An unknown flag or a bad flag value on `oa import ...` exits 1 with the flag parser's message; it used to exit 2. A usage error such as a missing `--repo` still exits 2.
- **`oa import` source defaults.** `--source-url` and `--source-user` show no default in `--help`; `OA_IMPORT_SOURCE_URL` and `OA_IMPORT_SOURCE_USER` still apply when the flag is absent or empty.
- **`oa auth login --server`** applies only when given; otherwise the global `--server`, `OA_SERVER` or the saved server is used.
- **`oa repo create` requires `--format`** and lists the accepted formats when it is missing; the CLI no longer sends names that start with `-` (see [Flags](../integrations/cli.md#flags)).

### 0.17.0

**What you must do**

- Migrations 008 (adds the `huggingface` format to the allowed repository formats) and 009 (the `docker_upload_chunks` table) apply on start; there is no configuration change.
- Docker uploads are now staged in the blob store, so a shared upload volume is no longer needed. With the `oci` storage backend, `workers.dockerUploadDir` must still be shared by the replicas (or run one replica).
- If you probe `/healthz`, `/livez` or `/readyz`, they are now real probes (aliases of `/health` and `/ready`) and may report unhealthy where the web UI used to answer `200`.
- If a script calls the quarantine endpoints directly, send the `quarantined` field in the body: requests without it now fail with `400`.
- A PyPI proxy created or updated with `https://pypi.org` stores `https://pypi.org/simple`.

**New features.**

- **Hugging Face proxy and group repositories.** The new `huggingface` format mirrors the Hugging Face Hub for `hf download`, `huggingface_hub` and `transformers`, caches every file per commit with checksum verification, and honours minimum age and package curation. It exists only as proxy or group: a hosted `huggingface` repository is refused. See [Hugging Face](../formats/huggingface.md).

**Behaviour changes.**

- **Quarantine requests need `quarantined`.** `POST .../vuln|secrets|license/scans/{id}/quarantine` answers `400` when the body has no `quarantined` field instead of treating it as a release, and releasing a scan that is not quarantined no longer writes an `artifact.released` audit event. `oa vuln quarantine` and `oa secret quarantine` now send the field (they always failed with `400` before) and take `--release` to lift a quarantine.
- **`oa artifact upload` follows the repository format.** It looks the repository up and uploads like `oa upload` does (raw, Maven, Ivy, sbt, deb, rpm, pacman, Ansible, Composer; `*.apk` into Alpine repositories), instead of sending every non-deb file to the RPM endpoint. Other formats are refused with a message.
- **Docker chunked uploads work across replicas.** The chunks of an in-progress blob upload are now stored in the blob store and listed in the new `docker_upload_chunks` table, instead of a directory on the replica that took the `PATCH`. A `docker push` or `podman push` whose requests land on different replicas completes, where it failed with `404 BLOB_UPLOAD_UNKNOWN` ("upload data lost") or `500`. No shared volume is needed on the filesystem, S3-compatible and Azure backends. The `oci` storage backend cannot hold chunks, so there `workers.dockerUploadDir` keeps its role and must be shared by the replicas (or run one). A completing `PUT` now reads the chunks back from the blob store, so a push of an S3-backed repository moves each layer through the server three times instead of once. Two `PATCH` requests of one session that race are ordered by the database: the loser gets `409 BLOB_UPLOAD_INVALID`. Upload sessions that an older replica opened and left half-finished during a rolling upgrade cannot be completed: the client gets `404 BLOB_UPLOAD_UNKNOWN` and pushes again. See [Docker push behaviour](../formats/docker.md#push-behaviour) and [scaling](../operations/scaling.md#limits).

**Fixes found by a test campaign on a two-replica deployment.**

- **npm routes answer npm repositories only.** `GET /repos/{name}/{package}`, its version, tarball and dist-tags forms return `404` for a repository of another format instead of an npm document.
- **Curation rules read the database.** `GET /api/v1/repositories/{name}/curation-rules` (and the availability explanation) no longer go through the 2 s auth cache, so a list read right after a write, on any replica, shows the write and `oa diff` after `oa apply` shows no spurious change. Enforcement on proxy requests keeps using the cache.
- **Proxy cache follows the upstream.** Changing `upstream_url`, `upstream_username` or `upstream_password` of a proxy repository drops its cached upstream responses (metadata and negative entries), so a 404 or a document of the old upstream is not served for the new one. A PyPI proxy created or updated with `https://pypi.org` stores `https://pypi.org/simple`. See [proxy settings](../repositories/hosted-proxy-group.md) and [PyPI](../formats/pypi.md#proxy).
- **Probe aliases.** `/healthz` and `/livez` answer as `/health`, `/readyz` as `/ready`; they used to return the web UI with `200`. See [monitoring](../operations/monitoring.md).
- **Curation in the activity filter.** The repository activity endpoint and tab have a `curation` category (admins) for `curation.rule_created`, `curation.rule_updated` and `curation.rule_deleted`.
- **Installable app name.** The web manifest's `short_name` is cut at a word boundary (`Zextras Artifact Hub` shows as `Zextras`) instead of mid-word. See [branding](../operations/branding.md).
- **Smoke scripts.** `scripts/smoke-formats.sh` works with podman (including the docker format) and its Terraform TLS proxy forwards to an https server under its own host name.

### 0.16.1

**What you must do**

- If an OIDC trust policy uses an `http://` issuer, or its issuer's discovery document points `jwks_uri` at `http://`, on a host other than `localhost`, `127.0.0.1` or `::1`, move it to `https://`: new policies are refused and the token exchange fails for such an issuer.
- Otherwise nothing: the migration that shortens stored scan errors applies on start, and there is no configuration change.

**Security fixes.**

- **OIDC issuer and JWKS over https.** Trust policies and the exchange verifier accept an `http` issuer or `jwks_uri` only for a loopback host (`localhost`, `127.0.0.1`, `::1`); every other host needs `https`. See [Tokenless CI](../integrations/ci.md#tokenless-ci-oidc-token-exchange).
- **Conan 1 curation.** The Conan 1 paths (snapshot, download URLs, digest and `v1/files` downloads) of a proxy repository are gated by package curation like the Conan 2 paths.
- **Disabled accounts.** A regression test pins that a token of a disabled account authenticates nothing.
- **Federation API descriptions.** The federation endpoints require the global manage permission (administrators have it); a repository-scoped permission or a project role is not enough. The API reference and OpenAPI document now say so, and the unused repository-admin fallback is removed.

**Behaviour changes.**

- **Failed scans no longer keep the raw scanner error.** Failed vulnerability scans stored earlier have their `scan_error` replaced by `scan failed` when the database is migrated. See [scanning](../security/scanning.md#scanner-failures).

**Web UI and documentation.**

- The quickstart, first-repository guide, format, repository, operations, integrations and security pages are rewritten task-first (scanner setup and the OSV mirror are separate pages); `make docs-check` also checks links, anchors and the index; the docs site's `latest` is the newest release and `dev` follows main.
- **Palette and contrast.** The command palette resets when opened; the rail tooltip and upload zone contrast are guarded in both themes.
- **Cleanup name pattern in the editor.** The cleanup policy editor now has a package name pattern field (the policy's `name_pattern`, a regular expression), so editing a policy that has one keeps it instead of leaving it out of the request, and the live preview takes it into account. A pattern that is not a valid regular expression is flagged before saving.
- **Live preview for project defaults.** The project cleanup defaults editor shows the same live preview, added up over the repositories the policy would cover, backed by the new `POST /api/v1/projects/{project}/cleanup-policies/dry-run`. See [Cleanup](../repositories/cleanup-and-quotas.md#api).
- **Empty hosted repositories teach.** The **Packages** tab of an empty hosted repository shows, for its format, the publish and consume commands with the repository's own URL (the same snippets as the connect panel), a link to create an access token (publish with tokens, never your account password) and the **Upload a package** button where the web UI can upload. An empty group explains that it serves its members' packages. No API or configuration change.
- **Go publish snippet.** The connect panel of a hosted Go repository now shows the `curl -X PUT` module upload (documented in [Go](../formats/go.md#publish)).
- **Admin pages for attestations, declarative config, recovery and the scan gate.**
  - Settings has four new administrator pages: **Attestations** (signing key, public key, verify command, attaching attestations to docker images), **Declarative config** (paste or load YAML, review the change list, apply after a confirmation, download the live configuration), **Recovery** (journal health and the rebuild commands) and **Scan gate** (KEV and EPSS criteria, a gate check per scan, blocking and releasing).
  - They are backed by the new admin-only `POST /api/v1/admin/declarative/diff`, `POST /api/v1/admin/declarative/apply` and `GET /api/v1/admin/declarative/export`, which run the `oa apply` engine in the server with your own credentials; secrets for `env` references come from the request and `file` references are refused.
  - See [Declarative config](../integrations/declarative.md#web-ui).
- The web UI uploads packages to hosted repositories of every format a browser can publish: raw, npm, pypi, maven, helm, rubygems, nuget, conda, composer, terraform, ansible and go, next to the existing apk, deb, rpm and pacman (nix keeps its `nix copy` instructions). The *Upload* button also shows for users with write permission on the repository, not only admins. Cargo, Conan, Docker, Ivy and sbt have no upload button because their clients compute metadata or push many files; see [web upload](../formats/README.md#upload-from-the-web-ui). No server or API change.
- **Proxy package versions.**
  - `GET /api/v1/repositories/{name}/proxy-versions?package=` lists every version of a proxy package that the cached upstream metadata names, each `available` or `held` (with the reasons), with its publish time and whether a file of it is already cached (`cached`, meaningful when `cache_known`).
  - The proxied-package page of the web UI uses it: it lists the versions newest first (paged, filterable) with Available, Cached and Held badges and an install command for each version that can be installed.
  - Like `held-back-versions` it reads the cache only and never asks the upstream.
  - No migration.

### 0.16.0

**What you must do**

- Migrations `004` to `007` apply on start and change no behaviour of an existing installation. No action needed for them.
- If you run `oa apply --prune-all` and manage users or service accounts, name them explicitly with `--kind User` or `--kind ServiceAccount`.

Migrations `004` to `007` apply automatically on start; none changes behavior for an existing installation (new columns default to off, new tables start empty). The `*_validate` migrations and the `CONCURRENTLY` index build run without long locks.

- **Migrations.**
  - `004_repository_min_age` adds `repositories.min_age_hours` (default `0`).
  - `005_curation` and `005_curation_validate` add `repositories.curation_mode` (default `off`), the `curation_rules` table (part of the recovery journal) and the `curation.rule_*` audit actions.
  - `006_audit_repository_activity` replaces the single-column audit index on `repository_id` with `(repository_id, created_at DESC, id)` (built `CONCURRENTLY`) and `006_audit_cleanup_run` adds the `cleanup.run_completed` audit action.
  - `007_service_accounts_oidc` and `007_service_accounts_oidc_validate` add the `service_account` user kind, the `oidc_trust_policies` table and the `service_account.*`, `oidc_policy.*` and `auth.oidc_exchange*` audit actions.
- **Minimum age.** Proxy repositories can set `min_age_hours` to hide versions the upstream published less than that many hours ago. See [Minimum age](../repositories/hosted-proxy-group.md#minimum-age).
- **Package curation.** Proxy repositories can restrict which upstream packages and versions they serve with a denylist or an allowlist of rules, managed through `curation_mode` and `/api/v1/repositories/{name}/curation-rules`. `GET /api/v1/repositories/{name}/availability` explains why a version is or is not served, and `GET /api/v1/repositories/{name}/held-back-versions?package=` lists the versions held back by the minimum age or curation (every format the gate filters, from cached metadata only). See [Package curation](../repositories/hosted-proxy-group.md#package-curation).
- **Service accounts and CI OIDC token exchange.**
  - Service accounts are non-human principals administrators manage under `/api/v1/service-accounts` (**Settings > Service accounts**, or `ServiceAccount` in `oa apply`); they hold roles and own tokens like users but cannot sign in.
  - A GitHub Actions or GitLab CI job can trade its ID token for a deploy token of at most one hour through the unauthenticated, rate-limited `POST /api/v1/auth/oidc/exchange`, governed by trust policies (`/api/v1/oidc-trust-policies`: issuer, audience, claim conditions with glob matching, service account, TTL).
  - Nothing changes until an administrator creates a policy.
  - See [Tokenless CI](../integrations/ci.md#tokenless-ci-oidc-token-exchange).
- **Repository activity.** The repository **Activity** tab lists uploads, deletions, trash restores and purges, promotions, quarantine, settings changes, cleanup runs and federation events. `GET /api/v1/repositories/{name}/activity` is readable by anyone who can read the repository: readers see the artifact events only, repository admins see everything ([Project activity](../security/projects.md#project-activity)).
- **Cleanup preview.** The cleanup policy editor shows a live preview of what the policy would delete (rows, size, a sample), backed by `POST /api/v1/repositories/{name}/cleanup-policies/dry-run`; the dry-run answer gains a `bytes` field. See [Cleanup](../repositories/cleanup-and-quotas.md#api).

**Web UI.**

- **Proxy repositories.** Upstream, cache TTLs, serve-stale window, minimum age and blocked state are editable (**Edit proxy settings** on the repository page); the upstream URL, username and password fields moved there from the Settings tab. A proxy with nothing cached yet shows its client command and where the first request is fetched from. See [Editing proxy settings in the web UI](../repositories/hosted-proxy-group.md#editing-proxy-settings-in-the-web-ui).
- **Availability.** A package or version page explains why a version is or is not available (minimum age with a countdown, curation rule, quarantine, license policy, blocked repository); the Versions tab of a proxy package shows held-back versions greyed out. The package page of a proxy no longer lists the cached upstream metadata as a version: it opens the newest downloaded version, or says none was downloaded and lists the held-back versions.
- **Command palette.** It runs actions (create a token, repository or project, open a repository's settings, copy its install command, switch theme or language, sign out) and lists the ones you ran under Recent; actions you may not run are no longer shown locked. See [Command palette](web-ui.md#command-palette).
- **Layout.** Tooltips and menus are drawn above everything and flip at the screen edge; the "new version available" offer is a row under the header; the UI honours the operating system's reduced-motion setting; a development server (version `dev`) no longer registers the service worker.
- **Translations.** The UI is fully translated again in all seven languages (cleanup preview, proxy settings, curation, activity filter and palette actions were showing English).

**Behaviour changes.**

- `bun run i18n:check` now fails on any missing translation. This strict gate is for development only; it does not affect running servers. See [Translating the web UI](../development/translations.md).
- A deb upload stores the package row and its control data (Depends, Maintainer, Description, ...) in one transaction. Before, a `Packages` index regenerated while a concurrent upload ran could list the package with a stripped stanza until the next regeneration. Existing packages are unaffected.
- `oa apply --prune-all` skips the `User` and `ServiceAccount` kinds unless you name them with `--kind User` or `--kind ServiceAccount`. See [Declarative configuration](../integrations/declarative.md).

### 0.15.1

**What you must do**

- Nothing. This release replaces 0.15.0 in place and has no migration.

No migrations; replaces 0.15.0 in place. Fixes found by the fuzzers (#336):

- **Grouped package listing of docker repositories.** `GET /api/v1/repositories/{name}/packages?group=package` (the package view of the web UI) answered `500` on every docker repository; it lists the images again.
- **Cleanup policies with a huge `keep_since_days`.** A value above about 2.4 million days made the dry run answer `500` and the scheduled run fail (`timestamp out of range`); such a value now keeps every artifact, as intended. Stored policies need no change.
- **`GET /api/v1/users` with a huge `page`** answered `500`; `page` is now capped at 10000 like the other lists.
- **OpenAPI corrections.** `StorageBackend.kind` and `status` list the values the server returns, `GET /api/v1/admin/storage/primary` documents its response, and the `403`/`405` answers of `PUT .../comps` and `DELETE .../packages/{id}` (proxy and group repositories are read-only) are documented.

### 0.15.0

**What you must do**

- **Coming from 0.14:** you cannot upgrade in place. Start 0.15 on an empty database and copy the data with `oa import openartifact`, following the [runbook](../migration/openartifact.md#runbook-014-to-015).
- Set `OPENARTIFACT_SECRET_KEY` and `AUTH_HMAC_KEY` in `docker/.env` (`openssl rand -hex 32` each). Docker Compose refuses to start without them.
- If a script drives a browser session, send `X-CSRF-Token` on every state-changing request and read the new `oa_csrf` cookie after login.
- If you use federation, upgrade every member to 0.15 and re-enable federation.
- If you set `OPENARTIFACT_OTLP_AUDIT=true` and do not want every audit event sent to the collector, set it to `false` before upgrading. If you run `OPENARTIFACT_ROLE=web`, start at least one `worker`.

> **Breaking: 0.15 cannot be upgraded in place.** The package tables were replaced by a generic schema and the 99 migrations of 0.x were squashed into one baseline (`migrations/001_baseline.sql`). A 0.15 server started on a 0.14 database refuses to start (`database predates the 0.15 schema baseline`). Move the data with `oa import openartifact` into an empty 0.15 database, as below. Design: [format plugins](../design/format-plugins.md).

> **Also breaking: compose, secrets, config and CSRF (#334).** Before starting 0.15:
> - `docker compose` refuses to start unless `OPENARTIFACT_SECRET_KEY` and `AUTH_HMAC_KEY` are set in `docker/.env` (`openssl rand -hex 32` each; keep them stable).
> - The attestation signing key is no longer generated without `OPENARTIFACT_SECRET_KEY`: the attestation endpoints answer `409 secret_key_required` until it is set.
> - An unparsable environment value or configuration file now fails startup instead of being ignored.
> - Browser sessions must send `X-CSRF-Token` on every state-changing request (including `/repos/**` and `/v2/**`); scripts that drive a session must read the new `oa_csrf` cookie after login.
> - New settings and migrations `002`/`003` apply; details in the list below.

**Procedure.** Follow the [runbook: 0.14 to 0.15](../migration/openartifact.md#runbook-014-to-015): deploy 0.15 beside 0.14 with its own empty database (the same object-storage bucket may be shared), copy the configuration with `oa import config openartifact` and `oa apply`, copy the content with `oa import openartifact` (dry run first; resumable with `--state-file`), verify, switch clients and DNS, decommission 0.14.

- **No rolling upgrade is possible.** 0.14 and 0.15 cannot share a database or a federation. Stop publishing to 0.14 (or run the import twice, the second run copies the delta), run the final import, switch, then stop 0.14.
- **Duration.** Every hosted artifact is republished through the normal upload of its format, so the import is as slow as uploading the same content with a client, and it downloads from 0.14 at the same time. It runs per repository and is idempotent; a re-run copies only what is missing. The runbook gives no measured figures; time a `--dry-run` and a first repository to extrapolate, and plan the two-pass delta for a busy 0.14.
- **Not carried over** (see [what is not reachable](../migration/openartifact.md#what-is-not-reachable)): passwords, password hashes, tokens and other secrets, signing keys (clients must trust the new instance's keys; a Terraform signing key must exist on the server before its repository is installed from), scan results, audit logs, sessions, proxy caches (they refill on demand), storage backends and server configuration, untagged docker manifests that are not referrers of a tag, quarantined packages (they fail to download), and go modules that have only a `.mod`.
  - Proxy and group repositories are recreated empty by `oa import config`.
- **Ids change.** Every row gets a new uuid; artifact ids in links, scan references and VEX statements from 0.14 do not resolve. The conda `repodata` ETag and every cached `ETag` revalidate once.
- **Backups and rebuild.** Backup archives written by 0.14 are refused (the archive version is now 2.0) with a pointer to `oa import`; legacy organization entries are not restorable. Restore assigns new package ids derived from the repository id and the old id. Recovery sidecars of 0.14 (magic 1) are refused; a rebuild that finds only legacy sidecars fails. Take a fresh backup and let the journal rewrite its sidecars after the import. A backup fails for a non-docker repository whose format has no storage layout registered.
- **Federation protocol 2.** Peers of 0.14 are refused ("upgrade the peer to 0.15 or later"). Upgrade every member, then re-enable federation. Enabling federation now locks the package tables against writes during its initial backfill, which blocks package writers of all repositories.
- **Conan validation is stricter.** `@` and `#` are rejected in the name, version, user and channel of a reference, and `#` in a file name (they delimit the revision key). The listed row's `filename` is the full reference; the file name is in the artifact's attributes.

**Behaviour changes** (HTTP bodies and ordering are otherwise unchanged):

- *Duplicates and names.* Publishing an existing version answers with the duplicate error for npm, nuget, cargo, go, apk, pacman, deb, rpm and pypi (pypi still answers 409).
  - Cargo crate names are unique by lowercase name and NuGet ids are case-insensitive: ids that differ only in case are one package. pypi no longer collapses `--` in project names; release metadata is per version.
  - A conda build is one version with one file per extension.
  - A rubygems empty platform behaves like `ruby`.
  - A go version without a live zip is not found.
  - Composer's delete removes by file id. deb and rpm `size_bytes` is NULL when 0.
  - The ivy file name no longer repeats the extension.
- *Packument ETag.* The npm packument ETag is `packages.updated_at`, bumped on version publish, deprecate, tag change, trash, restore and purge.
- *Listing.* The format filter applies to the package's format; only listed live files are listed; the stored-package listing returns one row per (repository, name, version); the component views cover deb and rpm only. Listing rows are files: an npm package is listed by its tarball.
- *Search.* ivy and sbt names are `org:module` and `group:artifact`; the path is the file name. sha256 search is by blob over all live files; sha1 matches the `sha1` and `shasum` keys and md5 the `md5` key; **sha512 and npm `integrity` are no longer searchable** (no index). Results carry the file name (it was empty for conan, conda and go).
- *Artifact detail.* Info entries that were `"0"` are omitted when absent; go dependencies come from the sibling `go.mod` file; the terraform name is `modules/...` or `providers/...`; only listed files resolve to an artifact id.
- *Trash and tiering.* Terraform providers list under the trash kind `terraform_module`. Tiering `path_glob` matches `package_files.path`. Trash list sizes of a version-scoped unit (go) are the version sum. A purge frees the number of primary files and the bytes of all files of the unit. A trash kind needs a registered format.
- *Cleanup.* `keep_since_days` ages by the file's `created_at`; the candidate id is the listed file id; `name_pattern` matches `packages.name` (maven `group:artifact`); terraform provider cleanup ranks per platform.
- *Quota.* A go module reserves its zip as one artifact and its `.mod` as zero; quota entries are matched by exact size and count.
- *Promote.* There is one promoter. A go module's zip and `go.mod` are copied as separate files, so a differing `go.mod` is a conflict. A deb promotion may add distribution, component and architecture rows. Maven promotion sends no regeneration notification. npm `latest_version` is synced to the `latest` tag after a copy.
- *Plugin layer.* apk now gets a publisher (webhook events); the rpm stale hook notifies even when the stale mark fails; the gpg key refresh notifies every GPG-signed format with a stale hook; the docker GC busy case returns no error; the audit package kinds now include nix.
- *Webhook paths.* The path of a federation-applied event is the keyed file's repository path.

**Other changes in 0.15.0.**

- **Keyset paging of the repository package listing (additive).**
  - `GET /api/v1/repositories/{name}/packages` (per-file, newest first) now returns `has_more` and, while it is true, `next_cursor`; passing it as `cursor` fetches the next page without counting, so the response has no `total` and `page` is ignored.
  - Offset paging (`page`) is unchanged, but its `total` is now optional in the schema (still present on every request without a cursor).
  - `cursor` is rejected with `400` together with `group=package` or `sort=name`.
  - The web UI walks by cursor.
  - On a repository of 1.2M files page 5000 (limit 100) took about 175 ms by offset (135 ms of it the page query, the rest the count) against about 3 ms by cursor, on a local Postgres 18.
- **Invalid environment values now fail startup.** An unparsable integer, boolean, duration or `key=value` list in an environment variable (for example `SERVER_PORT=80x`) used to be ignored with a warning; startup now fails with an error naming the variable (never its value). A blank integer/boolean/duration value still counts as unset. An explicitly empty list variable (`CORS_ORIGINS=`, `OPENARTIFACT_TRUSTED_PROXIES=`, ...) now clears the list set in YAML instead of keeping it.
- **Server limits.** New `server.idleTimeout` (`SERVER_IDLE_TIMEOUT`, default 120 s) and `server.maxHeaderBytes` (`SERVER_MAX_HEADER_BYTES`, default 1 MiB). Before, idle keep-alive connections were never closed. Startup now rejects negative or absurd `server.*` timeouts (over 24 h), `maxBodyBytes`, `rateLimitRps` and a `maxHeaderBytes` outside 1024..16 MiB (0 keeps the Go default).
- **`-healthcheck` honours TLS and `server.host`.** It probes `https` when `server.tlsEnabled` is set and uses `server.host` when it is a concrete address (else `127.0.0.1`). The certificate is verified against the file named by `server.tlsCert` (the probe trusts that certificate and checks the name it was issued for), so a different certificate on the port fails the probe.

- **OCI storage: `stagingPath` is now required, and `ociInsecure` is enforced.**
  - With `type: oci`, startup fails unless `storage.stagingPath` (`STORAGE_STAGING_PATH`) names a persistent directory while uploads are relayed through the server (always, unless no public URL is derivable); the old `<tmp>/openartifact-staging` default also held the relay signing key and lost it on reboot.
  - An `http://` registry endpoint is refused unless `ociInsecure` (`STORAGE_OCI_INSECURE`) is set; TLS verification is never disabled.
  - A relay that cannot start (unwritable staging directory, key error) is now logged instead of silently disabling presigned uploads.
- **New `storage.spoolPath` (`STORAGE_SPOOL_PATH`).** `s3`, `azure` and `oci` spool each blob to disk while verifying it; point this at a dedicated directory instead of the system temp dir. Leftovers of a crash older than an hour are swept at startup. Unset keeps the system temp dir (not swept).
- **Filesystem storage crash safety.** The `.meta` sidecar is written before the blob appears (and restored when a duplicate upload finds it missing); stale `blob-upload-*.tmp` files in the shard directories are swept at startup; a retried relay part drops its completion marker before the bytes are overwritten.
- **Package-client URLs no longer need `BASE_URL`.** Nothing breaks for an install that sets it: it stays an explicit override and every URL is as before, except the ones that became relative (below). Without it, the URLs follow the request: `Host`, or `X-Forwarded-Host`/`X-Forwarded-Proto` when the TCP peer is in `OPENARTIFACT_TRUSTED_PROXIES`, so one instance works under several host names. What changes in the documents clients read:
  - **Relative:** Helm `index.yaml` chart `urls` (`charts/NAME-VERSION.tgz`), the PyPI simple pages (HTML and JSON) and the Terraform / OpenTofu provider and module download links (path-absolute, only a path prefix from `BASE_URL` is kept). Helm, pip, Terraform and OpenTofu resolve them against the URL they fetched. A tool that reads a Helm `index.yaml` without resolving `urls` against the repository (some chart indexers) needs an absolute URL; none ships in this repository.
  - **Request origin instead of `BASE_URL`:** npm `dist.tarball`, Cargo `config.json` and `login_url`, NuGet, Conan 1.x, Composer `dist.url`, Ansible, the legacy PyPI `json/` API, MCP download URLs and the filesystem and OCI upload-relay URLs. The Composer `packages.json` fields `metadata-url`, `list` and `search` are path-absolute.
  - **Still `BASE_URL`:** SSO and SAML callbacks, webhook and event links, SBOM ids, MCP OAuth metadata and the CSRF and `Secure` cookie decisions. `BASE_URL` now defaults to empty in the config reference; those features still fall back to `http://localhost:8080` with a startup warning.
  - **Behind a reverse proxy without `BASE_URL`,** set `OPENARTIFACT_TRUSTED_PROXIES` and forward the public host with its port in `X-Forwarded-Host`; otherwise the URLs name the backend address. Docker Compose now passes `OPENARTIFACT_TRUSTED_PROXIES` through.
  - **Validators:** the npm packument `ETag` gained an origin suffix and the Helm index `ETag` lost the base URL, so conditional requests revalidate once after the upgrade. The hosted Cargo `config.json` now sends an `ETag` (it differs per origin). Responses built from a derived origin send `Vary: Host, X-Forwarded-Host, X-Forwarded-Proto`.
  - Details and the per-protocol evidence: [the public URL](installation.md#the-public-url-and-base_url).
- **Docker Compose now requires `OPENARTIFACT_SECRET_KEY` and `AUTH_HMAC_KEY`.**
  - `docker compose` refuses to start while either is unset in `docker/.env` (it used to start with stored credentials in plaintext and a database-generated HMAC key).
  - An existing install keeps working only if it already sets both; otherwise generate each with `openssl rand -hex 32` before upgrading.
  - Keep the key stable afterwards.
  - `docker/.env.example` no longer ships `POSTGRES_PASSWORD=CHANGE_ME` (it is empty and still required) and lists `OPENARTIFACT_ROLE`.
  - The image tag of the stack started by `scripts/smoke-stack.sh` is now `openartifact:<project>`.
- **Release workflow.** A tag is released only after CI succeeded on its commit, the `latest` image tag moves only for the highest stable version, and the Trivy gate scans the arm64 image as well.
- **New `server.role` (`OPENARTIFACT_ROLE`): `all` (default), `web` or `worker`.**
  - Nothing changes for an install that does not set it: `all` serves HTTP and runs every background worker as before.
  - `web` serves HTTP and starts no worker or scheduler; `worker` runs them and serves only `/health`, `/ready` and `/metrics` (and the profiler when `pprofEnabled` is on).
  - A `web` process hands metadata regeneration, webhook delivery, vulnerability scans, Dependency-Track pushes and federation sync to the workers through PostgreSQL, so **a deployment that runs `web` needs at least one `worker`**.
  - Migration `097` adds the `worker_requests` table (new table, no foreign keys; old replicas ignore it), so a rolling upgrade works.
  - See [scaling](../operations/scaling.md); the compose example gains an optional `openartifact-worker` service (profile `worker`) and its images are now tagged `openartifact:${OPENARTIFACT_VERSION:-dev}`.
- **Slim server builds.** Building the server with `-tags noai` and/or `-tags nomcp` leaves AI analysis and/or the MCP server out of the binary (`make build-slim`, or `docker build --build-arg GO_TAGS=grpcnotrace,noai,nomcp`); such a binary refuses to start with `ai.enabled` or `mcp.enabled` on, and answers the AI routes `501 feature_unavailable`. The official binaries and image are unchanged and carry both features. See [build tags](../development/README.md#build-tags). No action required.
- **`telemetry.otlp.audit` (`OPENARTIFACT_OTLP_AUDIT=true`) now streams every audit event over OTLP.** It only started the log provider until now (see 0.13.0: "no records yet"). An install that already sets it sends each audit event to the collector as an `openartifact.audit` log event from the first start of this release, with client addresses and actor identifiers (personal data). Set `OPENARTIFACT_OTLP_AUDIT=false` before upgrading to keep the old behaviour. See [streaming over OTLP](../operations/monitoring.md#streaming-over-otlp).
- **An audit entry's `created_at` is now the time the event was recorded**, not the time of the database insert, so the row and the OTLP event share it. Entries can commit slightly out of `created_at` order while the audit queue is backed up: a job that polls `oa audit export --since` should overlap its windows and drop duplicates on `id` (see [behaviour to know](../operations/monitoring.md#shipping-the-log-to-a-siem)). The `details` of an entry gain `outcome`, `username`, `token_id`, `request_id` and `status`. No migration.
- **OpenTelemetry hardening (only with `telemetry.otlp.enabled`; no setting, no migration).**
  - **Log records are scrubbed before export.** With `telemetry.otlp.logs`, URLs in the exported attributes, error text and message lose userinfo, query string and fragment; request paths lose download tickets; `query` fields are replaced by `[redacted]`. The log output (stdout or file) is unchanged. A collector rule that matched those values to redact them now sees `[redacted]` or the shortened URL.
  - **Anonymous callers no longer force sampling.** A request without credentials (no `Authorization`, `X-Api-Key` or session cookie) is sampled at `sampleRatio` whatever its `traceparent` says; requests with credentials still follow a sampled or unsampled parent. With `sampleRatio: 1` nothing changes.
  - **The frontend telemetry relay validates what it forwards.** The body must be a valid OTLP protobuf export for the signal (`400` otherwise), with at most 256 spans or log records, bounded attributes and strings, and a fixed resource (`service.name=openartifact-web`); each user is limited to 2 requests per second with a burst of 20 (`429`). The web UI stays inside these limits. The UI no longer exports the message or stack of an `ApiError`, only its type. See [frontend telemetry](../operations/monitoring.md#frontend-telemetry-experimental).
  - **More outbound calls are traced:** federation peers, and the Azure, OCI and GCS compose requests of the blob store (client spans carry method, host and status only).
  - **`X-Trace-Id`:** a client-sent value is echoed only when it is 32 lowercase hex characters; anything else is replaced by a generated id.

- **Proxy and group repositories share one pipeline.** Behaviour is the same, with three small differences. The `ETag` of a generated or merged proxy/group document is now the full SHA-256 of its body (it used to be a 16-byte prefix for some formats), so each client revalidates once after the upgrade. A proxy whose cached metadata row has lost its blob now refetches it for every format (helm and pypi already did). Error responses of the proxy formats now carry `Cache-Control: no-store`. No migration, no configuration change.
- **The database layer is split into one store per domain.** Internal only: there is no schema change, no new setting and no behaviour change. The single large database interface and its mock are gone: every handler, worker and middleware now declares the small interface it needs. Forks and out-of-tree patches that build on the database package have to follow; see [the architecture](../development/architecture.md).
- **More administrative changes are audited, and migration `002_audit_actions` allows the new actions.**
  - The audit log gains `bundle.created`, `bundle.sealed` (signed or unsigned, with the signing GPG key fingerprint), `bundle.archived`, `auth.token_revoked` for `DELETE /api/v1/admin/tokens/{tokenId}`, `backup.restore_started`, `cleanup.policy_changed`, `cleanup.run_started`, `license.policy_changed`, `dependency_track.config_changed` (the API key is reported only as replaced, cleared or unchanged) and seven `federation.*` events;
    [Monitoring](../operations/monitoring.md#audit-log) lists them.
  - The migration only widens the `audit_logs.chk_audit_action` check constraint (a second `.no_tx.sql` file validates it without blocking writes); nothing to do on upgrade.
  - Rolling back to the previous version needs no action either, but an older binary would not record these events.
- **Admin requests that cannot work are refused before anything changes.**
  - `PUT /api/v1/admin/groups/{id}/members` is all-or-nothing: an unknown user id answers `400 validation_failed` and the group keeps its previous members (it used to remove the old members before failing).
  - Creating a token whose `scopes` hold an id that is not a UUID answers `400 validation_failed` (it was a `500`), `DELETE` of a group or permission target that does not exist answers `404` instead of `204` (nothing is audited), and `PATCH /api/v1/admin/users/{id}` with `"email": ""` clears the email instead of storing an empty string.
  - A `PATCH` of a storage backend without `config` (for example only `name`) now works and keeps the stored encrypted secrets; it used to fail or lose them.
- **A JSON request body over 1 MiB answers `413 request_entity_too_large`** instead of `400 invalid_json`. Clients that retried the `400` should treat the `413` as final.
- **rpm and deb uploads report a database failure while looking up the repository as `500`** (it was `404 repository not found`), and `DELETE` of an rpm or deb package with an id that is not a UUID is `404` instead of a database error. A failed or replaced npm publish no longer leaves its spooled body in `$TMPDIR`, and the npm publish concurrency slot is taken only after the request body has been read, so a slow client no longer holds one.
- **A group no longer asks its members for a compressed document.** A hosted member gzips a page for a client that accepts it, and a group that forwarded `Accept-Encoding` merged the compressed bytes as if they were the page: a pypi group with a hosted member answered `pip` (which accepts gzip) an empty project page, so `pip install` of the hosted package failed with "no matching distribution". Members are now asked for the plain document; no action is needed.
- **CSRF protection now covers browser sessions on `/repos/**` and `/v2/**`, and the token is bound to the session.**
  - A state-changing request authenticated by the `oa_session` cookie (not a Bearer/Basic token) must send `X-CSRF-Token` there too, or it gets `403 csrf_protection`; the web UI already does.
  - Package clients and CI use tokens and are unaffected.
  - The token is now derived from the session, so a cookie from another session or planted by a sibling subdomain is refused; the web UI picks up the new `oa_csrf` cookie on its next API read, and a script that drives a session must read `oa_csrf` after logging in, not reuse an old value (see [authentication](../security/authentication.md#csrf)).
  - The `Secure` flag of the seeded cookie and the origin check for browser Basic requests now believe `X-Forwarded-Proto`/`X-Forwarded-Host` only from `OPENARTIFACT_TRUSTED_PROXIES`: behind a TLS-terminating proxy without `BASE_URL` set to `https://`, add the proxy there.
  - No migration.
- **A cross-origin redirect now drops every request header except a short allowlist** (`Accept*`, `User-Agent`, `Range` and the conditional `If-*` headers), so a custom credential header such as `X-Api-Key` or `Private-Token` no longer follows a proxy upstream, AI, SSO or other outbound call to another origin. A cross-origin `307`/`308` that would replay a request body is refused. The Dependency-Track client refuses any redirect to another scheme or host. Same-origin redirects behave as before.
- **The attestation signing key is no longer generated without `OPENARTIFACT_SECRET_KEY`.** It used to be stored as plaintext in the database. Without the secret key the public-key, info and attest endpoints answer `409 secret_key_required`; a key already stored, or a key file, keeps working. Set `OPENARTIFACT_SECRET_KEY` before the first attestation.
- **Storage backends defined in the admin API are checked at connection time, and an Azure `account` must be a real account name.**
  - S3, GCS, Azure and OCI backends stored in the database now refuse to connect to loopback, private, link-local or cloud-metadata addresses when the connection is made (a DNS answer that changes after saving no longer gets through); private addresses are allowed only with `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`, as already required at save time.
  - An Azure `account` must be 3-24 lowercase letters and digits, and an Azure `endpoint` goes through the same outbound check.
  - The primary store from the config file is unchanged.
  - The GCS and Azure test answers no longer echo the client error.
- **An AI API key that cannot be decrypted is no longer sent, and the stored key follows only the endpoint it was saved for.**
  - After `OPENARTIFACT_SECRET_KEY` changes, analysis fails until the key is entered again, instead of sending the ciphertext as the bearer token.
  - `POST /api/v1/admin/ai/test` with another provider or `base_url` needs its own `api_key` (an explicit empty string tests a keyless endpoint), else `400 api_key_required`.
  - `PUT /api/v1/admin/ai/config` applies the same rule: changing the provider or `base_url` while keeping the stored key (omitted or masked `api_key`) answers `400 api_key_required`; send the key again, or `""` to clear it.
- **Federation hardening.**
  - A pull no longer trusts the peer for the clock, the sizes or the references of a unit.
  - New `federation.maxClockSkew` (`OPENARTIFACT_FEDERATION_MAX_CLOCK_SKEW`, default `5m`): a change whose stamp is further ahead of the local clock (or has an implausible counter) is parked as `clock_skew` and applied once the clock catches up, instead of moving the repository's clock for good.
  - A unit must declare the size of every blob (positive, `0` only for the empty blob); a pull is held to it, the quota is checked on it before the download, `server.maxBodyBytes` caps one blob (`blob_too_large`), and the recorded size is what was received.
  - **A blob another repository of the instance already holds is now downloaded from the peer and verified** instead of linked on its digest.
  - `last_error` of a peer and of a deferred unit is now a fixed reason (`unreachable`, `unauthorized (HTTP 401)`, ...), not the upstream text, and `PATCH .../peers/{id}` with a different `base_url` now needs `token` in the same request (`400` otherwise).
  - No migration.
  - A unit that lists a non-empty blob with size `0` (a blob row whose size was never recorded) is parked as `invalid_blob`.
- **Quarantine now blocks downloads on every format, and fails closed.**
  - A quarantine set from the UI, by a license policy or by the OSV worker is recorded under the package's id, and the PyPI, Cargo, NuGet, Conda, Alpine, Maven, Go, Conan, Raw, Ivy and sbt download handlers did not look that id up, so the package stayed downloadable (Docker manifest pulls and `HEAD`, which was not checked at all, were affected the same way: they now count the id of every tag that points at the manifest).
  - Federation peers are refused a unit quarantined by id as well.
  - Packages quarantined before this release are blocked from the first start; no migration.
  - A quarantine lookup that cannot run (no checker wired, database error) now answers `500` instead of serving the file.
- **npm and Go-module writes refuse repositories of another format.** Publish, unpublish, dist-tag changes (npm) and module uploads (Go) answer `404` unless the repository's format is `npm` / `go`; before, the handlers acted on any repository the caller could write to.
- **Release bundles: who may sign, what an item must be, and the audit trail.**
  - Choosing `gpg_key_id` at seal time needs the global `manage` permission or a new `gpg.bundleSigners` grant (`GPG_BUNDLE_SIGNERS`, `<key id or fingerprint>=<username>`, comma separated); others get `403`.
  - A CI job that sealed with a key before needs a grant.
  - The `gpg.keyPath` key (`config`) is no longer accepted for bundles, for anyone.
  - Adding an item verifies that the source repository holds an artifact with that `sha256` located by `artifact_path`, and that `format` is the repository's, else `400`; the owner is decided on the user id; creating, sealing (with the signing fingerprint) and archiving write `bundle.created`, `bundle.sealed` and `bundle.archived` audit events.
- **A failed-login count for a username no longer locks the account out.** The limit per (username, IP) is unchanged; once a username has failed 100 times across addresses, only logins from an address that has not logged in as that user in the last 30 days (kept in memory, per process) are limited, to 3 attempts a minute, so an attacker cannot lock the owner out from the usual address.
- **Argon2id parameters in a stored password hash are bounded** (memory at most 256 MiB, time at most 10, parallelism at most 16, salt 8-64 and key 16-64 bytes). A hash outside the bounds, which OpenArtifact never writes, fails verification instead of allocating the memory or panicking.
- **Error details stay in the log.** The rpm/deb upload form errors and the rpm signing failure answer a fixed message; a failed backup job's `error_message` and the replication status `last_error` are a fixed reason per failure class (blob missing, snapshot, timeout, ...) instead of the raw error with paths, keys and driver text. Jobs and operations that already failed keep their old text. Unique violations are recognised on the PostgreSQL error code, not its text.
- **SAML relay state expires.** A signed relay state is valid for ten minutes and carries a domain-separated MAC; a SAML login started before the upgrade and finished after it fails once and must be restarted.
- **Presigned downloads declare a safe type.** The `Content-Type` signed into a presigned download URL is kept only for archives, package types, JSON and plain text; any other type chosen by an uploader (HTML, SVG, XML, scripts) becomes `application/octet-stream`, and the response is always `Content-Disposition: attachment`.
- **A presigned upload is completed by its creator's user id,** not the username. Uploads started before the upgrade that are still pending can only be completed by an administrator.
- **Webhook deliveries carry `X-OA-Delivery` and `X-OA-Event`.** `X-OA-Delivery` is the id of the delivery and stays the same across its retries, so a receiver can drop a duplicate; `X-OA-Event` is the event type. The signature is unchanged (still the HMAC of the body alone, the new headers are not signed). A delivery that waited so long in a worker's batch that its 2 minute claim could no longer cover the request is now left for the retry loop instead of being sent, so it is no longer sent twice; delivery stays at-least-once. See [webhooks](../operations/webhooks.md#retries).
- **Binary delta generation is bounded.** `GET /api/v1/repositories/{name}/packages/{id}/delta` answers `503` with `Retry-After: 10` when more than 8 generations already wait for one of the 2 slots, or more than 32 callers wait on the same one, and a caller that gives up no longer cancels the run the others share. A caller that is not signed in (public repositories) gets `413` for a package over 8 MiB (64 MiB for signed-in callers); a delta already stored is served at any size. See [the API](../integrations/api.md).
- **Maven parent licenses are re-evaluated in the background.**
  - Storing a pom-packaged pom no longer rescans the poms waiting for a parent inside the upload request.
  - The scan runs after the upload has answered, once per repository at a time and at most every 10 seconds however many poms were uploaded, so a pom that inherits its license from a parent stored after it, and the quarantine that follows from a blocking policy, can take up to about 10 seconds longer to show.
  - A restart drops a scan that has not run yet; the next parent upload (or the on-demand license scan of the pom) picks the pom up.
- **AI settings saved through one server process now reach the others.** Replicas of the API and processes with `server.role: worker` read the stored AI settings every 30 seconds and apply a change (switch-off, model, key rotation), where they used to keep the settings they started with until a restart. No action is needed. See [AI analysis](../integrations/ai-analysis.md).
- **`oa apply` and `oa export` calls time out after 2 minutes.** A server that stops answering used to hang them forever.

- **A scan that ran several scanners now reports one finding per vulnerability, matched by id or alias.**
  - OSV reports a `GHSA-…` and lists the `CVE-…` as an alias where `trivy` and `grype` report the `CVE-…`; the two used to be counted twice and inflated every severity count.
  - They are now one finding that keeps the first scanner's id, the highest severity and CVSS score, lists the other ids as `aliases` and holds the union of references and CWEs.
  - Counts of scans stored before the upgrade do not change; scan again to see the merged result.
  - The `trivy` CVSS is now the highest v3 score of the vulnerability (it depended on map order before), the OSV scanner follows `next_page_token` (an advisory list longer than one page was cut after the first page; an endless token or a failing later page fails the scan as an upstream failure), and a CVSS v2 vector is scored when there is no v3 one.
  - A **CVSS v4 vector is not scored**: such a record gets its severity from `database_specific.severity` or a numeric score when it has one, and stays `UNKNOWN` otherwise.
- **The OSV mirror follows the source more closely.**
  - An advisory that is no longer in an ecosystem's export is deleted from the mirror and the packages it affected are re-matched, so its findings close (an empty export never clears anything).
  - An advisory already stored is applied again when you add an ecosystem it affects to `osvMirror.ecosystems`, so the new ecosystem's packages are matched on the next import.
  - An archive that decompresses to more than 32 times `osvMirror.maxArchiveBytes` aborts the import, and when the export comes from Google Cloud Storage its `X-Goog-Hash` CRC32C is verified (a corrupted transfer fails the import like any other download error and leaves the stored state untouched; OSV publishes no signature, so this is an integrity check, not authentication).
  - The "osv mirror import finished" log line gains a `removed` count.
  - No schema change and no setting to change.
  - See [Local OSV mirror](../security/osv-mirror.md).
- **The secret scan runs in linear time and returns at most 1000 findings per text and per metadata object.**
  - Matches beyond the cap are dropped (the rules the scanner tries first win) but still masked in the `line_hint` of the findings that are reported, and the server logs `secret scan findings truncated`.
  - The time of a scan used to grow with the square of the number of matches (measured: a text with 20 000 matches took 5 to 17 seconds, now 0.08 s).
  - A `line_hint` where two secrets touch or overlap now shows one `****` for both instead of a second, partial mask.
  - See [Secret scans](../security/scanning.md#secret-scans).
- **SBOM Package URLs: deb and rpm subjects get a namespace, and `:` is escaped.**
  - The subject of a CycloneDX or SPDX document for a deb or rpm used to be `pkg:deb/openssl@…`, which no vulnerability report matched; it is now `pkg:deb/debian/openssl@…` (`ubuntu` for an Ubuntu package, `pkg:rpm/redhat/…` for `.el9`, `fedora` for `.fc39`, or the vendor the package file names).
  - An rpm with neither vendor nor release tag stays without a namespace.
  - A purl now writes `:` as `%3A` (`pkg:deb/ubuntu/zlib1g@1%3A1.2.11`), as the vulnerability side of OpenArtifact already does: **a consumer that stored the old purls sees the changed ones as new components** after the next export.
  - See [SBOM](../security/sbom.md#what-a-document-contains).
- **License expressions are also split on `/`, `;` and `|`.**
  - `GPL-3.0/MIT`, `GPL-3.0;MIT` and `MIT|GPL-3.0` used to be one unknown identifier, so a deny list for `GPL-3.0` did not see it.
  - Each identifier is now matched; an allow list needs **every** identifier of such a string allowed (nothing says which one applies), so `MIT/Apache-2.0` is admitted by an allow list of `MIT` and `Apache-2.0` and refused by one of `MIT` alone.
  - Existing policies can therefore report new violations on artifacts whose license string uses those separators.
  - See [License scans and policies](../security/scanning.md#license-scans-and-policies).
- **The in-memory throttle of token `last_used_at` writes is bounded.** It kept an entry for every token ever seen by a process and never dropped one; it now prunes entries older than the one-minute interval once it holds 10 000, and evicts the rest down to half if all are recent (a token evicted early costs one extra write). No behaviour change otherwise.

- **SSO failures now redirect to the sign-in page.**
  - `GET /api/v1/auth/sso/{oidc,saml}/{slug}/login`, the OIDC `callback` and the SAML `acs` used to answer a failed sign-in with a JSON error (`403 user_not_provisioned`, `400 saml_invalid` and so on) that the browser showed as raw text.
  - They now answer `303` to `/login?sso_error=<code>` and the page shows a translated message (codes: [sign-in failures](../security/sso.md#sign-in-failures)).
  - A script or test that drives these endpoints without a browser reads the `Location` header instead of the JSON body.
  - When the IdP reports an error, only `access_denied` is passed on; every other value becomes `oidc_error`.
  - The SAML `metadata` and OIDC `logout` endpoints are unchanged.
  - The sign-in page also passes the page the user came from to the SSO login as `?redirect=`, so a deep link survives an SSO sign-in.
- **`GET /api/v1/system/info` reports `ai_available`.** `false` in a `-tags noai` build; the web UI then hides the AI settings, search results and health row, and shows "not part of this build" on `/settings/ai` instead of a raw `501`. Absent on older servers, which the UI treats as available. No action required.
- **The "session expired" message follows the user's language** and a request that fails late with `401` keeps `?next=` on the redirect to the sign-in page. The password and storage-backend form fields now have labels for screen readers. No action required.
- **The seal dialog lists only the keys you may sign with.** `GET /api/v1/bundles/signing-keys` (any signed-in user) returns the stored keys the caller may send as `gpg_key_id`: every stored key for an administrator, the keys a `gpg.bundleSigners` grant names for anyone else, never the `config` key. The web UI offers exactly those and no signing selector when there are none. A refused `gpg_key_id` now answers `403` with the error code `signer_forbidden` (was `forbidden`); clients that matched on the code must accept the new one. No action required.
- **Release bundle items: one reading of `artifact_path` when adding and promoting.**
  - The verification added with the item check and the promotion engine now resolve `artifact_path` through the same rule: the stored path, the file name the listing and search show, the repository URL path (an Ivy or sbt group written with slashes, `com/example/lib/1.0/lib-1.0.jar`, names the file stored under `com.example/...`) and each of them behind a leading `/` or a `repos/<repository>/` prefix.
  - A path naming another repository (`repos/<other>/...`) is no longer accepted, and a promotion whose item path names one of several files with the same content now copies only that file (an Ivy or sbt item added with its URL path used to copy all of them).
  - `oa bundle add --path` works again for Ivy repositories (it looked for a listing name the server no longer produces).
  - No migration.
- **A failed metadata regeneration is retried.** In the web/worker split a regeneration that failed on a database or storage error used to delete its durable worker request, leaving the metadata stale until the next change; the request now stays and is claimed again after its 30 s lease. A worker that shuts down gives back the claims of unfinished requests, so another worker takes them over at once.
- **The recovery journal switch (`recovery.journal.enabled`) is applied only by processes that run workers** (`server.role` `all` or `worker`). A `web` process no longer writes the global flag, so a web pod with a different value cannot flip it on each restart and queue a full resync.
- **Group repositories treat a member that writes an empty response as an empty `200`**, as `net/http` does, instead of a failed member (a Helm group answered 502 for a hosted member with an empty probe document).
- **Lower memory at startup and under a login flood.**
  - Nothing to configure.
  - The first import of the exploit feeds (EPSS, about 400,000 rows) writes through one reused batch instead of allocating per batch, and still runs only where the workers run (`all`, `worker`).
  - The embedded web UI is no longer recompressed at every start: a build without `web/scripts/precompress.js` gzips each file on its first request, and files are streamed from the binary rather than held in memory.
  - Password hashing (login, password change) now runs at most `auth.argon2MaxConcurrent` at a time (`OPENARTIFACT_ARGON2_MAX_CONCURRENT`; default the CPU count clamped to 2..4, so at most 256 MiB instead of 64 MiB per CPU); on a host with more than 4 CPUs a burst of simultaneous logins now queues.
  - Set the key to raise it.

- **Cheaper audit listing and deb uploads.**
  - Internal; no setting, no schema change, no action required.
  - The audit views (`/api/v1/admin/audit` and the project and repository activity feeds) no longer rebuild the list of package formats for every row, which cut the per-page cost of naming each entry's subject by about 30×.
  - A deb upload no longer rewrites the distribution, component and architecture rows it publishes into: it reads them, and only the first upload of a name inserts.
  - A busy deb repository therefore stops churning those three tables (and their recovery-journal rows) on every upload, and concurrent uploads no longer queue on one distribution row.
  - The `updated_at` of an existing distribution, component or architecture row no longer moves on each upload.
- **Helm `index.yaml` is rendered with about 60 times less memory.** Internal; no setting, no schema change, no action required. A repository of 10,000 chart versions allocated about 710 MB each time the index was rebuilt (after every upload or delete, and on the first request after a restart) and now allocates about 12 MB. The document is byte for byte what it was, apart from the `generated` timestamp, and the `ETag` is unchanged.
- **Faster package lists, search filters and repository counts; two new migrations.** Migrations `003_perf_recovery_trigger` and `003_perf_indexes` (a no-transaction file; the indexes are built `CONCURRENTLY`, so reads and writes continue, but on a very large `package_files` table the build takes minutes). Old replicas keep serving during the rollout.
  - *Indexes.* New: a trigram index on `package_versions.version` (the `q` filter of the package list), and plain `(repository_id)` indexes on `package_files` and `package_versions` (deleting a repository no longer scans both tables once per row). Dropped: the partial `idx_package_versions_repo`, which the plain index replaces.
  - *Package list (`GET /repositories/{name}/components`).* `q` is still a literal, case-insensitive substring match, now answered from the trigram indexes when it matches few versions. A `format` filter for a format the repository has no package of answers at once instead of walking the listing. On a repository of 1.17M files, a rare `q` went from 5.6 s to 10 ms and a `format` filter with no match from 4.9 s to 8 ms; a `q` that matches most of the repository (under 3 characters, or more than 2000 versions) still walks the listing and is about 20% slower than before.
  - *Package rollup (`group=package`, the repository's package page) and package counts.* They are now read from the versions rather than grouped over every file, and `GET /repositories` counts packages with a live version.
    - On the same repository, the default rollup went from 5.6 s to 0.17 s and `GET /repositories` package counts from 0.83 s to 0.12 s.
    - A package's `updated_at` is now the newest of its versions' `updated_at` and of its latest version's files, so a download of an older version (which bumps that file's row) no longer moves it.
    - The `version_count` of a package under `q` still counts the versions that match.
  - *Recovery journal.* A download no longer queues the file's row for a new journal sidecar: an update that changes only `download_count` and `updated_at` is skipped (`download_count` was already excluded from the sidecar), so a busy download load stops rewriting one journal row per downloaded file.
  - *Search.* The `400 query_too_broad` answer of `GET /api/v1/search` now also carries `max_results` (the cap, 10000) and `narrow_by` (the filters the query has not used yet: `name:`, `format:`, `repo:` in `q`, `flagged=true`), and its message names them. The code and status are unchanged.

### 0.14.0

**What you must do**

- Upgrade from 0.12.x through 0.13.x first, not directly.
- Create the first Nix, Ansible or Composer repository only after every replica runs 0.14.
- If you set `OTEL_LOGS_EXPORTER=otlp` and do not want every log line sent to the collector, set it to `none` before upgrading.
- Optional: the exploitation-signal feeds (CISA KEV, FIRST EPSS) are on by default and make outbound requests once a day. Set `OPENARTIFACT_EXPLOIT_ENABLED=false` to turn them off.

Migrations `091` to `096`, all rolling-safe from 0.13.2: `091` drops `storage_backends.is_default` and its index (no 0.13.x pod references the column; **upgrade from 0.12.x through 0.13.x first**, because 0.12.x pods still read it); `092` (Nix), `095` (Ansible) and `096` (Composer) widen `chk_repo_format` with `NOT VALID`, validate it in a separate no-transaction file and add new tables; `093` (exploitation signals) adds new tables, two metadata-only columns on
`vuln_results`, a view that only appends columns and a concurrently built index; `094` (OSV mirror) adds four new tables and extends the audit-action check with `NOT VALID`, validated separately. Replicas still on 0.13.2 keep serving during the rollout; they do not know the new formats, so create the first Nix or Ansible repository only after every replica is upgraded.

Highlights: a Nix binary cache (hosted, proxy and group); Ansible collections (hosted, proxy and group); Composer (PHP) packages (hosted); a local OSV mirror with continuous re-matching of stored packages (off by default); CISA KEV and FIRST EPSS priority on findings (on by default, outbound requests once a day); application logs over OTLP; RubyGems and Ivy licenses are now read by the license scan; apk key download documented for BusyBox `wget`; rpm-ostree, bootc and OSTree client setup docs.

- **Exploitation signals (CISA KEV and FIRST EPSS).**
  - Migration `093` is additive: new tables `kev_entries`, `epss_scores` and `exploit_feeds`, two new columns on `vuln_results` (`kev_count`, `max_epss`), and an index built concurrently.
  - Old replicas keep serving during the rollout.
  - New config keys `exploit.enabled`, `exploit.kevUrl`, `exploit.epssUrl`, `exploit.interval`, `exploit.epssThreshold` (`OPENARTIFACT_EXPLOIT_ENABLED`, `OPENARTIFACT_EXPLOIT_KEV_URL`, `OPENARTIFACT_EXPLOIT_EPSS_URL`, `OPENARTIFACT_EXPLOIT_INTERVAL`, `OPENARTIFACT_EXPLOIT_EPSS_THRESHOLD`; defaults `true`, CISA's catalog, `https://epss.empiricalsecurity.com/epss_scores-current.csv.gz`, `24h`, `0.1`; see [configuration](configuration.md#exploitation-signals-exploit)).
  - **The server now makes outbound HTTPS requests to `cisa.gov` and `epss.empiricalsecurity.com` once a day by default**: add them to an egress allow-list, mirror the two files and set the URLs, or set `OPENARTIFACT_EXPLOIT_ENABLED=false`.
  - Existing findings are annotated as soon as the first import finishes (the aggregates of stored results are recomputed after it).
  - Results stored before the upgrade have no aliases for non-CVE ids (such as GHSA) until they are scanned again.
  - See [Exploitation signals](../security/exploit-signals.md).

- **Nix proxy and group repositories.** `repo_type: proxy` (default upstream `https://cache.nixos.org`; narinfo and `nix-cache-info` cached, NARs cached only after they match the narinfo `FileHash`/`FileSize`) and `repo_type: group` are now accepted for the `nix` format. A group asks hosted members first, appends its own signature to narinfo from hosted members and passes proxy members' narinfo through unchanged; the nix-key API now also works for group repositories. See [Nix](../formats/nix.md#proxy). No migration.

- **Local OSV mirror (off by default).**
  - Migration `094` adds four tables (`osv_advisories`, `osv_advisory_aliases`, `osv_affected`, `osv_mirror_state`); they hold derived data that a re-import rebuilds, and old replicas ignore them.
  - Nothing changes until you set `osvMirror.enabled: true` (`OPENARTIFACT_OSV_MIRROR_ENABLED=true`): a background worker then imports the OSV advisory exports, re-matches stored package versions and records findings like manual `osv` scans.
  - New: the `vulnerability.new` [webhook event](../operations/webhooks.md), the `scan.vuln_resolved` [audit action](../operations/monitoring.md#audit-log), `openartifact_osv_mirror_*` metrics and `GET /api/v1/vuln/osv-mirror` (admin).
  - OSV data is licensed CC-BY 4.0 and is attributed in the web UI.
  - See [Local OSV mirror](../security/osv-mirror.md).

- **The `storage_backends.is_default` column and its `idx_storage_backends_default` index are dropped.** Nothing has read or written them since 0.13.0 (migration `087`), so 0.13.x replicas keep serving during the rollout. 0.12.x pods still referenced the column: **upgrade from 0.12.x through 0.13.x first**, then to this release. No action required otherwise.

- **`telemetry.otlp.logs` (`OTEL_LOGS_EXPORTER=otlp`) now exports the application log lines.** It only started the log provider until now (see 0.13.0: "no records yet"). An install that already sets it sends every log line at or above `LOG_LEVEL` to the collector from the first start of this release, with the fields of the line (`path`, `remote_addr`, `request_id`, error text). The log output is unchanged. Set `OTEL_LOGS_EXPORTER=none` before upgrading to keep the old behaviour. See [log records over OTLP](../operations/monitoring.md#log-records-over-otlp).

- **New format: Nix (`nix`), hosted.** `format: nix` repositories are Nix binary caches served at `HOST/repos/REPO`; publish with `nix copy --to`. `.narinfo` files are signed with a per-repository ed25519 key (`GET`/`POST /api/v1/repositories/{name}/nix-key`, needs `OPENARTIFACT_SECRET_KEY`). Proxy and group repositories are covered in the entry above. See [Nix](../formats/nix.md).

- **New format: Ansible collections (`ansible`), hosted.**
  - `format: ansible` repositories serve the Galaxy API v3 under `HOST/repos/REPO/api/` to `ansible-galaxy`: collections are published with `ansible-galaxy collection publish` (or `oa upload`) and installed with `ansible-galaxy collection install`; API tokens may be sent as `Authorization: Token <TOKEN>`.
  - Migration `095` (`ansible_collections`) widens `chk_repo_format` with `NOT VALID` in a short transaction, validates it in a separate `*_validate.no_tx` file without blocking writes, and creates the new table; no existing table is rewritten.
  - Older instances keep running against the migrated schema but do not know the format, so create the first Ansible repository only after every replica is upgraded.
  - Proxy and group repositories are covered in the next entry.
  - See [Ansible collections](../formats/ansible.md).

- **Composer proxy and group repositories.** `format: composer` repositories can now be proxy (default upstream `https://repo.packagist.org`) or group repositories. No migration and no schema change, so a rolling upgrade works; existing hosted repositories are unaffected. Upstream credentials are sent to the upstream origin only, never to the hosts dists are downloaded from. See [Composer](../formats/composer.md#proxy).
- **Ansible proxy and group repositories.** `format: ansible` repositories can now be proxy (default upstream `https://galaxy.ansible.com`) or group repositories. No migration and no schema change, so a rolling upgrade works; existing hosted repositories are unaffected. See [Ansible](../formats/ansible.md#proxy).

- **New format: Composer (`composer`), hosted.**
  - `format: composer` repositories are Composer repositories (`packages.json` and the `p2/` metadata) served at `HOST/repos/REPO`: packages are published with a `PUT` of the dist zip to `HOST/repos/REPO/packages/upload/VENDOR/NAME/VERSION` (or `oa upload`) and installed with `composer require`.
  - Migration `096` (`composer_packages`) widens `chk_repo_format` with `NOT VALID` in a short transaction, validates it in a separate `*_validate.no_tx` file without blocking writes, and creates the new table; no existing table is rewritten.
  - Older instances keep running against the migrated schema but do not know the format, so create the first Composer repository only after every replica is upgraded.
  - Proxy and group repositories come later.
  - See [Composer](../formats/composer.md).
- **Quarantine now also covers Docker blobs and Terraform download links minted earlier.**
  - A quarantined Docker image (quarantined under its manifest, digest or a tag's row id) used to refuse only manifest pulls; its config and layer blobs could still be fetched by digest.
  - A blob `GET`/`HEAD` of a blob a quarantined image references now answers `403 ARTIFACT_QUARANTINED` (and answers `500` if the quarantine state cannot be read), a cross-repository blob mount and a promotion of such a blob are refused too.
  - A layer shared with a clean image is refused for that image as well while the quarantined image holds it.
  - The Terraform/OpenTofu download URLs are signed tickets valid for 15 minutes; redeeming one now re-checks the quarantine, so a link minted before the quarantine stops working at once.
  - No action needed.

### 0.13.2

**What you must do**

- Nothing. There is no migration.

No migrations.

- **New optional `server.shutdownDelay`** (`SERVER_SHUTDOWN_DELAY`, seconds, default `0`) fixes the few failed requests during a Kubernetes rolling update.
  - On `SIGTERM`/`SIGINT` the server now flips `/ready` to `503` first (`/health` stays `200`), turns HTTP keep-alives off and keeps serving for the delay so the Service drops the pod from its endpoints before the listener closes; a second signal skips the delay.
  - With the default `0` nothing changes.
  - If you set it, keep `terminationGracePeriodSeconds` at or above `shutdownDelay + shutdownTimeout` plus about 20 s.
  - See [graceful shutdown](../operations/monitoring.md#graceful-shutdown-and-rolling-updates).
- **A new metric counts OTLP log records dropped on a full export queue**: `openartifact_telemetry_log_records_dropped_total`, by instrumentation scope. When the log export queue is full the newest record is now dropped (and counted) instead of silently overwriting the oldest. Only relevant if you export logs or audit events over OTLP (`telemetry.otlp.logs` / `telemetry.otlp.audit`); no action needed.

### 0.13.1

**What you must do**

- Nothing. There is no migration and no configuration change.

No migrations and no configuration changes; a rolling upgrade from 0.13.0 works. Maintenance release:

- **The web UI offers package delete for `apk` and `terraform` repositories** and lets you activate GPG keys on `pacman` and `terraform` repositories; the server already supported both. The vulnerability ecosystem dropdown follows the format registry order.
- **Package formats now come from one registry**, and the web format lists are generated from it. There is no behaviour change except that the `only hosted ... repositories are signed` error message lists the signing formats alphabetically.
- Test fixes for two flaky tests (federation conflict counters, an unknown-blob fixture); no product change.

### 0.13.0

**What you must do**

- Coming from 0.10.x or older, go through 0.11 and 0.12 first. A rolling upgrade from 0.12.x works.
- Create the first Terraform, apk or pacman repository only after every replica runs 0.13.
- If you generate code from `/api/v1/openapi.json`, use a generator that supports OpenAPI 3.1.
- Expect `/health` to report `degraded` when the primary storage is unreachable. It used to say `ok`.
- Do not name a storage backend `replication` or `primary`; both names are reserved.

Migrations `087` to `090`, all rolling-safe: **a rolling upgrade from 0.12.x works** (0.12.x replicas keep serving against the migrated schema). Upgrading from 0.10.x or older still needs the 0.11/0.12 steps below first. `087` deletes the unused seeded `local` storage backend row (a single guarded `DELETE`, no schema change).
`088` (Terraform), `089` (apk) and `090` (pacman) each widen the `chk_repo_format` check with `NOT VALID` in a short transaction (10 s `lock_timeout`), validate it in a separate `*_validate.no_tx` file without blocking writes, and create new tables; no existing table is rewritten.
Replicas still on 0.12.x do not know the new formats or tables until they are replaced, so create the first Terraform, apk or pacman repository only after the rollout has finished.

Highlights: new formats (Terraform and OpenTofu registry, Alpine apk, Arch Linux pacman), proxy and group repositories for RubyGems, Conda, sbt, Ivy and Conan, the OpenAPI document moving to 3.1.1 (code generators must support 3.1), the new `workers.proxyUpstreamStallTimeout` setting (`OPENARTIFACT_PROXY_UPSTREAM_STALL_TIMEOUT`) with HTTP/2 upstream health checks, and `/health` reporting the real storage status.

- **The OpenAPI document is now OpenAPI 3.1.1** (it was 3.0.3). `nullable: true` became `type: [T, "null"]` (or `anyOf` with a `{"type": "null"}` member for a nullable `$ref`), schema `example` became `examples`, `exclusiveMinimum` is numeric, file bodies use `contentMediaType` instead of `format: binary`, and `info.license` carries an SPDX `identifier` instead of a `url`. Clients that generate code from `/api/v1/openapi.json` or `/api/v1/openapi.yaml` need a generator that supports OpenAPI 3.1. The REST API itself is unchanged.
- **RubyGems repositories can be proxies and groups.**
  - A proxy mirrors a gem server (default `https://rubygems.org`) through the compact index and caches `.gem` files after checking them against the info line's SHA-256; a group merges hosted and proxy members, hosted members winning the names they hold (see `merge_proxy_versions`).
  - Hosted RubyGems repositories now also serve the compact index (`/versions`, `/names`, `/info/<gem>`), so bundler uses it instead of the legacy spec indexes.
  - Limits: generated (hosted and group) index files ignore `Range`, hosted info lines omit the `ruby:` and `rubygems:` requirements, a group does not serve `specs.4.8.gz` (`gem search -r` needs a single member), and a proxy refetches the whole `versions` file (about 25 MB for rubygems.org) when its TTL expires.
- **New format: Arch Linux (`pacman`), hosted.**
  - `format: pacman` repositories serve `HOST/repos/REPO/os/<arch>/` to pacman: packages are uploaded with the new endpoint `PUT /repos/{name}/os/{arch}/{file}` (`.pkg.tar.zst`/`.xz`/`.gz` and an optional `.sig`), the `.db`/`.files` databases are generated and signed with the repository's GPG key.
  - `repo_type: proxy` is supported too (a path mirror of an Arch mirror root, default upstream `https://geo.mirror.pkgbuild.com`); group repositories are described in the next entry.
  - Migration `090` (`pacman_packages`) is additive and rolling-safe: it creates the `pacman_packages` table and widens `chk_repo_format` to accept `pacman`; older instances keep running against the migrated schema but do not know the format.
  - The trash gains the kind `pacman`.
  - `pacman` is a GPG-key-managed format: hosted repositories of this format appear in the GPG key assignment next to deb and rpm ones, and packages uploaded without a `.sig` are signed by the server with that key.
  - See [Arch Linux (pacman)](../formats/pacman.md).
- **pacman group repositories.** `repo_type: group` is now accepted for the `pacman` format: a group merges the databases of hosted pacman repositories and of pacman proxies over Arch mirror sections (`upstream_url` such as `https://geo.mirror.pkgbuild.com/extra`) per architecture, signs them with the server-wide key and serves packages from the member that owns them. Clients use `Server = HOST/repos/GROUP/os/$arch`; see [pacman groups](../formats/pacman.md#group). Hosted pacman repositories now also notify groups of changes.
- **Conda proxy and group repositories.**
  - A conda repository can now be a proxy of a channel (`upstream_url` such as `https://conda.anaconda.org/conda-forge`, required) or a group of hosted and proxy members.
  - The proxy serves `repodata.json`/`.zst`/`.bz2`, `current_repodata` and `channeldata.json` byte for byte and only serves packages the upstream repodata lists, verified against its digest; `repodata.jlap` and sharded repodata answer `404`.
  - A group merges `repodata.json` and `current_repodata.json` (plain and `.zst`) with hosted members winning a package name.
  - See [conda](../formats/conda.md#proxy).
  - Migration `none`; two new queries (`ListCondaPackageNames`, `HasCondaPackageName`) read existing tables.
- **New format: Alpine (apk) repositories (migration `089`).** A hosted repository of format `apk` serves `.apk` packages and a signed `APKINDEX.tar.gz` per `<branch>/<repo>/<arch>` directory to `apk` on Alpine 3.6 or later. Clients need the repository's public key in `/etc/apk/keys`; see [Alpine (apk)](../formats/apk.md) for setup, upload and key handling.
  - **Migration `089`** widens the `chk_repo_format` check with `apk` (added `NOT VALID` in the short transaction; `089_apk_validate.no_tx` then validates the existing rows without blocking writes) and creates the `apk_packages` and `apk_signing_keys` tables. No existing table is rewritten.
  - **New endpoints.** `POST /api/v1/repositories/{name}/apks` (upload), and `GET`/`POST /api/v1/repositories/{name}/apk-key` (read, rotate or import the index signing key; global manage permission). Both are listed in the [REST API reference](../reference/api/repositories.md).
  - **Set `OPENARTIFACT_SECRET_KEY`.** The RSA signing key is sealed with it. Without it the index is served unsigned and clients need `--allow-untrusted`.
  - **Not in backups.** The signing key is not part of backups or declarative export: after a restore or rebuild a new key is generated and clients must install its public key ([backup and rebuild](../formats/apk.md#backup-and-rebuild)).
  - **Downgrading** to a version that does not know the format: delete every `apk` repository first and purge it from the [trash](../operations/trash.md#purge); the widened constraint and the two empty tables stay in the database and are harmless.
- **Alpine (apk) repositories can be proxies.**
  - `format: apk` accepts `repo_type: proxy` with an `upstream_url` that is the mirror root (no default; for example `https://dl-cdn.alpinelinux.org/alpine`).
  - `APKINDEX.tar.gz` is passed through unmodified with the upstream signature and cached for the repository TTL; a `.apk` is cached for good once its checksum matches the upstream index, a package the index does not list answers `404` and one that does not match `502`.
  - Clients keep using the Alpine keys they already trust and install no key from OpenArtifact: see [proxy repositories](../formats/apk.md#proxy).
  - No migration.
- **Alpine (apk) repositories can be groups.**
  - `format: apk` accepts `repo_type: group` over hosted and apk proxy members.
  - The group publishes an `APKINDEX.tar.gz` per `<branch>/<repo>/<arch>` directory, merged from its members in priority order (hosted members win a package name over proxies unless `merge_proxy_versions` is `true`) and signed with the group's own key, which clients install from `HOST/repos/GROUP/public.key`; package files come from the member whose entry the index lists.
  - It needs `OPENARTIFACT_SECRET_KEY` like hosted apk repositories.
  - See [group repositories](../formats/apk.md#group).
  - No migration.
- **Ivy and sbt repositories can be proxies and groups.** `format: ivy` and `format: sbt` now accept `repo_type: proxy` (a path mirror of `upstream_url`, no default; for example `https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases`) and `repo_type: group`. A release file is checked against the `.sha256`/`.sha1`/`.md5` the upstream publishes before it is cached; groups resolve first-hit and apply the hosted-wins rule per organisation/group and module. No migration; existing hosted repositories are unchanged. See [Ivy and sbt](../formats/ivy-sbt.md#proxy).
- **Conan proxy and group repositories.**
  - `repo_type` `proxy` and `group` are now accepted for the `conan` format (default upstream `https://center2.conan.io`).
  - A proxy caches a Conan remote that serves the Conan 2 API with revisions (recipe and package revision lists, file lists and files; `latest` and the lists for the cache TTL, files for good) and serves Conan 1 clients from it; searches pass through.
  - Upstream credentials (a user and password, or only a token as the password) are stored encrypted.
  - A group merges revisions and searches across its members, and hosted members win a recipe name over proxy members unless `merge_proxy_versions` is `true`.
  - Proxy and group repositories are read-only (`conan upload` answers `405`).
  - `ping` of a proxy or group advertises `revisions` only.
  - No migration and no action required.
  - See [Conan proxies](../formats/conan.md#proxy).
- **`/health` reports the real storage status.**
  - The public `/health` (and the `status` of `/api/v1/system/info`, `storage_status` of `/api/v1/admin/system/info`) always said `ok` for storage, or only probed S3-family stores, because the metrics wrapper around the store did not expose a health check.
  - Every wrapping layer (metrics, tiers, replication, presigned redirects) now forwards the check to the primary backend, so a lost filesystem directory, Azure container or OCI registry shows as `degraded` too (`"status":"error"`, `"message":"unavailable"`, no detail; the cause is logged).
  - The probe is cached for 10 seconds and bounded to 3 seconds, so `/health` stays cheap.
  - A filesystem store that is read-only or full now reports `error` on `/health`; `/ready` is unchanged (S3-family stores only), so such a pod is not taken out of rotation.
  - See [monitoring](../operations/monitoring.md).
  - **`replication` is a reserved storage backend name**, like `primary`: `/api/v1/admin/storage/replication` is the replication status endpoint and takes precedence over `/{name}`.
    - Creating or renaming a record to `replication` (or `primary`) answers `400`.
    - No migration touches existing rows: a record that already has one of these names stays in the list and keeps working for `PATCH` and `DELETE` by name (and `POST .../{name}/test` for `replication`), but `GET /api/v1/admin/storage/replication` (or `primary`) answers the static endpoint.
    - To get it back under a normal name, rename it through the API (the CLI and the web page keep the name read-only): `curl -X PATCH -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"name": "archive"}' https://<server>/api/v1/admin/storage/replication`.
    - Nothing else refers to a record by name (tiers use its id), so the rename is safe.
  - **The storage backends page counts the primary store** in the stat tiles, and **Test all** tests it with the records.
- **The storage backends page shows the real primary store.**
  - Every install used to carry a seeded record `local` (filesystem, `./storage`, flagged default) that never described the store the server runs on (`STORAGE_*`, for example an S3 bucket): the page listed it as unreachable with 0 B and the real store was invisible.
  - Migration `087` deletes that record when it is still exactly what the installer wrote (name `local`, kind `filesystem`, config `{"path": "./storage"}`) and no tier, tier move, queued deletion or blob refers to it; a record you renamed, re-pointed or used is kept.
  - It is rolling-safe (0.12 pods only list and test records; the `is_default` column and its index stay until a later release drops them).
  - `GET /api/v1/admin/storage` gains a read-only `primary` object (kind, non-secret location, live status, usage), `GET /api/v1/admin/storage/primary` returns it and `POST /api/v1/admin/storage/primary/test` probes it; `PATCH` and `DELETE` of `primary` answer `405`.
  - See [the primary store in the admin API](../operations/storage.md#the-primary-store-in-the-admin-api).
  - **`is_default` is removed** from the storage backend API, the UI and `oa storage` (`--default` and the DEFAULT column are gone). Nothing ever read it: the default store is the one configured with `STORAGE_*`. A request that still sends `is_default` is accepted and the field ignored. A kept record that was flagged default can now be deleted like any other. The name `primary` is reserved for the configured store; creating or renaming a record to it answers `400`.
  - A filesystem store reports healthy when its directory exists and a temporary file can be created and removed in it.
- **The server refuses to start with a signing key that cannot sign.** A configured `gpg.key_path` that held a public-only key, a passphrase-protected key without `gpg.passphrase`, or a revoked or expired key used to start and then panic on the first signed `InRelease` request. Loading it now fails at startup with an error naming the cause.
- **A recovered panic answers with the standard JSON error body.** A handler panic used to produce a `500` with the plain-text body `Internal Server Error`; it now answers `500` with `{"error":"internal server error","code":"internal_error"}` and `Content-Type: application/json`, like other errors. The panic text is still only logged.
- OpenTelemetry has per-signal switches under `telemetry.otlp`: `traces` (`OTEL_TRACES_EXPORTER`), `metrics` (`OTEL_METRICS_EXPORTER`, unchanged), `logs` (`OTEL_LOGS_EXPORTER`) and `audit` (`OPENARTIFACT_OTLP_AUDIT`).
  - `enabled` stays the master switch and `traces` defaults to `true`, so an existing `enabled: true` (or `OPENARTIFACT_OTLP_ENABLED=true`) keeps tracing exactly as before; set `OTEL_TRACES_EXPORTER=none` to export metrics, logs or audit without traces, which also removes the HTTP tracing middleware.
  - `enabled: true` with every signal off is accepted and logs one warning at startup.
  - `logs` and `audit` start an OTLP log provider on the same endpoint (no records yet).
  - The compose file has an opt-in `otel-collector` profile with a baseline `otelcol-contrib` configuration and passes the OpenTelemetry variables from `docker/.env` to the server.
  - See [monitoring](../operations/monitoring.md#opentelemetry).
- **New format: Terraform and OpenTofu registry (migration `088`).** A hosted repository of format `terraform` is a private registry for modules and providers: `terraform init` and `tofu init` install from it with a `credentials` block, and the server signs provider checksums with the repository's active GPG key. See [Terraform and OpenTofu](../formats/terraform.md) for the requirements (HTTPS, a registry host name with a dot, `BASE_URL` set to the public HTTPS URL) and the publish API. Nothing changes for existing repositories.
  - **Migration `088`** widens the `chk_repo_format` check with `terraform` (added `NOT VALID` in the short transaction, so no table scan runs under the lock; `088_terraform_validate.no_tx` then validates the existing rows without blocking writes) and creates the `terraform_modules` and `terraform_providers` tables with their indexes and triggers.
    - No existing table is rewritten, so it is rolling-safe: replicas still on the previous version keep serving every other format against the migrated schema, and do not know the new tables or the format until they are replaced.
    - Create the first `terraform` repository only after every replica runs the new version.
  - **New public routes.** `GET /.well-known/terraform.json` (service discovery) and `GET`/`HEAD /terraform/dl/<ticket>/<file>` (15-minute download URLs; the clients send no credentials there) are answered without authentication. If a reverse proxy only forwards `/repos/`, `/api/` and the like, forward these two paths as well. Replicas must share `AUTH_HMAC_KEY`, since tickets are signed with a key derived from it.
  - **Downgrading** to a version that does not know the format: delete every `terraform` repository first and purge it from the [trash](../operations/trash.md#purge). The older binary does not know the tables or the format, so such repositories would show up without content and every Terraform client would fail against them; the widened constraint and the two empty tables stay in the database and are harmless. Restoring the pre-upgrade backup works as for any other migration ([above](#database-migrations)).
- **Terraform and OpenTofu proxy and group repositories.**
  - `repo_type` `proxy` and `group` are now accepted for the `terraform` format (no migration).
  - A proxy mirrors `registry.terraform.io` (the default `upstream_url`) or `registry.opentofu.org`; its **name must be the upstream namespace** (`hashicorp` serves `HOST/hashicorp/random`).
  - Provider and module archives that the upstream hosts elsewhere are fetched through the server on first use and served through the existing 15-minute download tickets; provider zips are checked against the upstream `shasum` and `SHA256SUMS` before they are stored and keep the upstream's signing keys.
  - Modules are fetched from `github.com` sources (`git::https://github.com/ORG/REPO?ref=...`, the form the public registries use, mapped to a codeload tarball) and plain archive URLs, both with `//subdir` selectors; they are repacked without the wrapper directory (symlinks, hard links, traversal and oversized archives are refused with `502`) and pinned to the digest of the first copy, so a moving branch or tag answers `502` after the cache entry expires.
  - Other go-getter sources (`git::` on other hosts, `s3::`, `hg::`, ...) answer `501`.
  - A group merges hosted and proxy members, hosted members winning a module name or provider type they hold.
  - See [Terraform and OpenTofu](../formats/terraform.md#proxy-repositories).
  - The download tickets of a proxy repository need the same `AUTH_HMAC_KEY` on every replica, as for hosted repositories.

### 0.12.0

**What you must do**

- Coming from 0.11.x: nothing. A rolling upgrade works.
- Coming from 0.10.x: stop all pods before starting 0.12, or go through 0.11 first.

Migration `086`. It drops the stored `search_tsv` columns (`deb_packages`, `rpm_packages`, `maven_artifacts`, `npm_versions`) and `rpm_repos.signing_key_id` / `signing_key_fingerprint`, with their indexes, in a transaction with a 10 s `lock_timeout`. **A rolling upgrade requires coming from 0.11.x**: 0.10.x pods still select these columns. Upgrading directly from 0.10.x must stop all pods first, or go through 0.11.

- **Smaller binaries.**
  - The `linux/amd64` server goes from 55.0 to 44.0 MB (the container image shrinks by the same amount; compressed layer: 19.2 to 17.0 MB), `resetpw` from 19.8 to 10.1 MB, `oa` is unchanged.
  - Two causes: the release builds use `-tags grpcnotrace`, which drops gRPC's `net/trace` debug pages (`EnableTracing` was never set, so nothing is served or configurable differently), and the web UI is embedded gzipped once instead of plain.
  - There is no configuration or behaviour change, including OTLP `protocol: grpc` and `http`.
  - If you build the server from source, add `-tags grpcnotrace` to get the same size (the binary works without it); `make build` does.
  - See [binary size](../development/README.md#binary-size).
- **Docker groups serve proxied images when a hosted member is empty.**
  - A docker group whose hosted member held no image of that name answered `MANIFEST_UNKNOWN` for the proxy members' images unless `merge_proxy_versions` was `true`, because a hosted docker repository answered `tags/list` of any image with `200` and an empty list, which the group read as "this hosted member holds the image".
  - `GET /v2/<repo>/<image>/tags/list` of a hosted docker repository now answers `404 NAME_UNKNOWN` while the image has no manifest (an image with manifests but no tag still lists as empty), as other registries do; groups fall through to their proxy members for such images.
  - Images that a hosted member does hold stay hosted-only unless `merge_proxy_versions` is set.
  - Scripts that read the tag list of an image that was never pushed must expect `404` instead of `{"tags":[]}`; `docker`, `skopeo` and `crane` are unaffected.
  - No action required.
- **A request to `/repos/REPO/upload` of a hosted Debian or RPM repository answers `404` with the real endpoint.** `POST` and `PUT` there have no route; they used to reach the conda or npm handlers and fail with an unrelated `filename required` or `invalid JSON`. The body now names `POST /api/v1/repositories/REPO/debs` (deb) or `/packages` (rpm). Other formats and methods are unchanged. A test (`cmd/server/upload_routes_test.go`) keeps the Upload column of the [format matrix](../formats/README.md#format-matrix) in line with the registered routes.
- **RPM groups over a proxy of a tree of repositories.**
  - A group whose RPM proxy members have no `repodata/repomd.xml` at their upstream root (a mirror directory holding several repositories in sub-directories) now serves the sub-paths of such a member, for example `HOST/repos/GROUP/9/BaseOS/x86_64/os/repodata/repomd.xml` and the packages below it, from the proxy as it would, unmerged.
  - When the group has no other package to list, `HOST/repos/GROUP/repodata/repomd.xml` answers `404` with a message naming the members instead of an empty index.
  - A group that already published an empty index keeps serving that empty index until a package appears in it.
  - See [Deb and RPM groups](../repositories/hosted-proxy-group.md#deb-rpm-and-pacman-groups).
- **The `annotate` permission is now enforced.**
  - Until now a permission target could list `annotate` but it granted nothing.
  - `PUT` and `PATCH` of an artifact's properties and `DELETE` of one property now succeed with either `annotate` or `write` on the repository (reading them still needs `read`); `write` behaves exactly as before.
  - `annotate` authorizes nothing else: no uploads, package changes or deletes.
  - A principal that holds `annotate` without `write` on a target (the seeded `admin-all` holds both) can therefore now edit properties on the repositories the target matches; review such targets before upgrading.
  - See [RBAC](../security/rbac.md#which-action-a-request-needs).
- **deb groups over a large proxy build their metadata much faster.**
  - Generating the merged `Release` and `Packages` indexes of a group over a proxy of a full distribution archive (about 78,000 packages) now reads and parses the upstream indexes and compresses the merged ones concurrently, and no longer reads the cached upstream `Packages.xz` one byte per system call: on a synthetic archive of that size the first request drops from about 10.3 s to about 3.8 s.
  - The published files are byte-identical to before.
  - A generation now uses several CPU cores for those seconds and holds the parsed indexes in memory (about 570 MB peak on that archive instead of about 285 MB).
  - No action required.
- **The web UI is translated** into Italian, German, French, Spanish, Brazilian Portuguese, Simplified Chinese and Japanese.
  - The language follows the browser (`navigator.languages`) until a user picks one under **Language** in the user menu or on the sign-in page; the choice is stored in that browser's local storage only, nothing on the server changes and no setting is needed.
  - Dates, numbers and sort order follow the language.
  - Anything without a translation is shown in English.
  - See [Language](language.md).
  - No action required; the web bundle grows by one small chunk per language, downloaded only for users of that language.
- **Fixes found by the new coverage tests.** Backup jobs, license policies, storage backends and bundle items created without an explicit timestamp now get the current time instead of the zero time. In the web UI, saving a proxy's settings requires the upstream URL, the AI settings page disables Save and Test when its configuration failed to load, the SBOM tab merges components that share `name@version` and sorts reports without a date last, and upload progress and status now reach the upload list. No action required.

### 0.11.0

**What you must do**

- Nothing. Old web UI routes and `/swagger` redirect to their new places, and all migrations are rolling-safe.

Migrations `081` to `085`. All are rolling-safe: 0.10.0 pods keep serving while the new pods migrate.

- First-admin provisioning: new `bootstrap.*` settings (`OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE`, `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD`, `OPENARTIFACT_BOOTSTRAP_FORCE_PASSWORD_CHANGE`, `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_FILE`, `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_TTL`, `OPENARTIFACT_BOOTSTRAP_GENERATED_PASSWORD_TTL`) let an empty instance start with an operator-chosen admin password and an admin API token instead of a printed password (see [first login](installation.md#first-login)).
  - They are ignored on an existing instance.
  - **Behaviour change for new instances only:** a generated, printed admin password now stops working for login after 24 hours (`bootstrap.generatedPasswordTtl`; `0` keeps the old never-expires behaviour); change the password in time or reset it with `cmd/resetpw`.
  - Existing admins are unaffected.
  - Migration `083_password_expires_at.sql` adds the nullable `auth_users.password_expires_at` (metadata-only `ADD COLUMN`, rolling-safe: older pods never read it).
  - Run `cmd/resetpw` from a release that includes this change only after the server has migrated, because it now clears that column.
- **Federation resumes interrupted blob pulls.**
  - The peer `/federation/v1/blob` endpoint now serves `Range: bytes=N-` (`206`, `416` for an unsatisfiable range, `Accept-Ranges: bytes`), and a pulling member downloads each blob into a partial file in a spool directory and continues it after a dropped connection instead of starting over; the digest is still verified over the whole blob.
  - New settings (all optional): `federation.spoolDir` (`OPENARTIFACT_FEDERATION_SPOOL_DIR`, default a directory under the OS temp dir; use a persistent volume to resume across restarts, one per instance), `federation.maxPartialBytes` (10 GiB) and `federation.maxPartialAge` (24h); a non-positive value is rejected at startup.
  - New metrics `openartifact_federation_resumed_total` and `openartifact_federation_partial_bytes`.
  - No migration; rolling-safe, because an older peer that ignores `Range` just makes the transfer restart from 0.
  - A peer that ends a blob body cleanly before its declared size is now treated as a bad blob (`digest_mismatch`) like a longer one.
  - Nothing to do on upgrade.
- The interactive API documentation moved from `/swagger/` (Swagger UI loaded from `unpkg.com`) to a self-hosted [Scalar](../integrations/api.md#api-reference) page at `/api/reference` that needs no internet access.
  - `/swagger` and `/swagger/` answer `301` to the new path, so existing links keep working. "Test request" now sends the CSRF header for session calls.
  - The OpenAPI spec reports the running server version and the `AGPL-3.0-or-later` licence, and its `cookieAuth` scheme names the real `oa_session` cookie.
  - Set `api.docs.enabled: false` (`OPENARTIFACT_API_DOCS_ENABLED=false`) to turn the page and the redirects off (404); the spec endpoints stay.
  - A reverse proxy or firewall rule that matched `/swagger` needs to allow `/api/reference` too.
- Migrations `081_drop_dead_columns.sql` and `082_drop_redundant_indexes.no_tx.sql` remove schema nothing used: `blobs.ref_count`, `release_bundles.source_query`, `scan_jobs.started_at`, and 31 btree indexes that duplicate a unique constraint or are a prefix of a wider index (37 fewer indexes in all once the stored `search_tsv` columns go in a later release).
  - Inserts get cheaper (10000 `npm_versions` rows: about 1.3 s before, 0.9 s after, table plus indexes 8.0 MB down to 4.4 MB with every change applied).
  - The upgrade is rolling-safe: 0.10.0 pods never read or write the dropped columns and never name an index, so they keep serving while the new pods migrate.
  - `081` runs in a transaction with a 10 s `lock_timeout`; each `ALTER TABLE` takes a brief `ACCESS EXCLUSIVE` lock without rewriting the table, and retries on the next start if it times out.
  - `082` uses `DROP INDEX CONCURRENTLY IF EXISTS` and does not block reads or writes.
  - The `search_tsv` columns (`deb_packages`, `rpm_packages`, `maven_artifacts`, `npm_versions`) and `rpm_repos.signing_key_id` / `signing_key_fingerprint` stay in the schema for now because 0.10.0 still selects them; nothing in this release reads them, and they are dropped one release later.
  - If you ran a build from `main` that applied an earlier version of `081` (it also dropped those columns), the migrator reports checksum drift for it; fix it with `UPDATE schema_migrations SET checksum = '53091a3254773095ff0d335316ad503a4aceeb0828316ca9f008d7520245b6bc' WHERE version = '081_drop_dead_columns.sql';` or reset the development database.
- Ivy and sbt paths with a `.` or `..` segment or a backslash are now rejected with 404 on upload, download and delete (before, they were stored under those literal coordinates). `oa import` skips such source paths the same way. Clients never publish them; no action required.
- Web UI: revoking an API token and deleting a package property now ask for confirmation in the app's dialog instead of the browser's native prompt; downloading a GPG public key signs you out cleanly when the session has expired. No action required.
- **Web UI reorganised into seven areas** (Home, Repositories, Packages, Projects, Bundles, Security, Settings); see [Web UI](web-ui.md). No action required, but URLs moved:
  - **Old routes redirect**, with the query string kept, so bookmarks and links in documents keep working: `/stats` to `/`, `/search` to `/packages`, `/repos/new` to `/repos?new=1`, `/repos/NAME/{edit,settings,browse,graph,trash}` to the tabs of `/repos/NAME`, `/security/{vulns,licenses,secrets,ai-analysis}` to `/security?type=...`, `/admin` and `/admin/*` to `/settings` and `/settings/*` (`/admin/system` is `/settings/health`, `/admin/gpg` is `/settings/signing`, `/admin/storage` is `/settings/backends`), and `/admin/projects` to `/projects?scope=all`.
    - Artifact links `/repos/NAME/packages/FORMAT/PACKAGE?version=V` become `/repos/NAME/packages/PACKAGE/versions/V`.
    - Update links you publish; the full map is in [Web UI](web-ui.md#where-the-old-urls-went).
  - **Settings is the instance and account hub.** Repository settings (quota, cleanup policies, federation, deletion) are on the repository's Settings tab, project settings on the project. The administration pages are settings sections in seven groups.
  - **Access tokens are one list** in **Settings > Access tokens**: personal, project and federation tokens, filtered by type. Project tokens are no longer managed on a project tab; they are created and revoked there (the API routes under `/projects/{project}/tokens` are unchanged).
  - **Projects has a single entry.** The admin projects page is gone: every project, and for administrators the whole list, is under **Projects** (`?scope=all`); who may create projects is **Settings > Project creation policy**.
  - **The command palette** (Ctrl+K, Cmd+K on macOS) also finds settings sections, projects, bundles and users, and looks up a checksum in **Packages**.
  - **Security is visible to project maintainers.** `/security` and `GET /api/v1/security/findings` list the findings of the repositories of the projects where the caller is maintainer or owner; global admins see all. Developers and viewers get `403` there and the counts on the repository and artifact pages. `GET /api/v1/security/health` stays admin only.
- New API endpoints behind the new UI (all documented in the [REST API](../integrations/api.md) and the generated reference): `GET /api/v1/security/findings`, `/security/findings/summary`, `/security/findings/export` and `/security/health` ([Security findings](../security/findings.md)); `GET /api/v1/repositories/{name}/security/summary` (counts only, repository read permission); `GET /api/v1/tokens`; `GET /api/v1/repositories/{name}/activity` and `GET /api/v1/repositories/{name}/usage`; `GET /api/v1/admin/quotas`.
  - Existing endpoints gained parameters or fields: `GET /api/v1/repositories` returns `stats` per item and accepts `q`, `flagged`, `near_quota`, `unscanned` and `sort`; `GET /api/v1/repositories/{name}/packages?group=package` and per-version `security` and `scanned_at`; `GET /api/v1/packages/recent?mine=`; `GET /api/v1/search` with `group=package`, `flagged=true` and `checksum=`; audit entries carry `actor_name` and `subject`.
  - Responses only add fields, existing clients keep working.
- Trash items carry `expires_at` (when the item is purged) and `deleted_by_name` (the deleter's name) next to the fields they had; `purge_at` still holds the same value as `expires_at`, so `oa trash list` and scripts are unaffected. Prefer `expires_at`.
- One shared rule now decides what a path segment may be (not empty, not `.` or `..`, no `/`, backslash or NUL) in every format handler, proxy, group and upload path.
  - Requests that were accepted before and are now refused with 404: a deb, rpm or Helm file URL whose name is a percent-encoded `.` or `..`; a Debian group request whose distribution is `..` or empty, or an RPM or Debian group package path with an empty, `.` or `..` segment or a backslash.
  - A package path or CI upload `--target-path` with a backslash is also refused.
  - Names that merely contain two dots (`foo..bar`, `..hidden`) are now accepted where they were refused before (RPM header fields, Debian pool paths).
  - Clients do not send the refused shapes; no action required.
- API robustness fixes found by fuzzing the OpenAPI description.
  - Requests that answered `500` now answer a client error: a malformed id in a webhook, cleanup-policy, backup or admin-token route answers `404`; a NUL byte in a URL or JSON body, a NUL in a declarative ownership marker, an unknown user in a group's member list and a cleanup policy name over 255 bytes answer `400`.
  - `keep_last_n` and `keep_since_days` beyond the 32-bit range are rejected with `400` instead of being wrapped to a negative number.
  - Empty lists in the backups, bundles, cleanup, license, SBOM, secrets, vulnerability and pipeline-stage endpoints now answer `[]` instead of `null`; clients that tested for `null` must treat an empty array as empty.
  - Quarantining an npm version from the UI now also blocks the native tarball download.
  - No action required.

### 0.10.0

**What you must do**

- Nothing. There is no migration.

No migrations.

- New optional [white-label branding](../operations/branding.md): `branding.*` (`OPENARTIFACT_BRANDING_*`) and Settings > Branding set the product name, logos, favicon, accent colour, login message, support link and source-code link; the unauthenticated `GET /api/v1/branding` and `/manifest.webmanifest` serve them.
  - With nothing configured the UI shows the OpenArtifact brand, now with the new logo lockups, favicon, app icons and self-hosted Inter and JetBrains Mono fonts (no request to a font CDN).
  - A "Powered by OpenArtifact" line and a source-code link stay visible in the About dialog and on the login page.
  - `web/public/manifest.webmanifest` is no longer a static file: the server generates it, so a reverse proxy that serves it directly must forward the path.
  - No migration; settings live in `system_settings`.
- S3 staging promotion no longer depends on the backend enforcing `If-Match` / `x-amz-copy-source-if-match`: OpenArtifact now also compares the ETag returned by the read or copy and discards the copy on a mismatch. This closes the post-verification overwrite window on backends that ignore conditional reads (for example Garage 1.x). No action required.
- Uploads no longer hold a database connection and lock while the object store `PUT` runs. Bytes are written first (content-addressed, idempotent), then the per-blob lock covers only the database rows, after re-checking that the object still exists. Concurrent uploads per pod are no longer capped by the connection pool, and a large upload no longer blocks other uploads or deletes of the same blob. No configuration change.
- New optional [audit log retention](../operations/audit-retention.md): `audit.retentionDays` (`OPENARTIFACT_AUDIT_RETENTION_DAYS`) deletes audit entries older than that many days in small paced batches, one replica at a time, with `openartifact_audit_retention_*` metrics. The default `0` keeps the log forever, so nothing changes unless you set it; nothing is exported before deletion (use `oa audit export`). No migration.
- Package search no longer slows down as the set of repositories a user can read grows: planning a query took about 11 ms at 2000 readable repositories and about 50 ms at 10000, and is now about 1.5 ms at any size (a set of up to 1000 repositories is unchanged). Results, their order and totals are unchanged; no migration, nothing to do on upgrade.
- **CI commands and least-privilege CI tokens.**
  - `oa` gains `upload`, `bundle create|add|seal|show` and `promote` ([CI integration](../integrations/ci.md)).
  - To let a non-admin CI token drive them, artifact-property routes now need `read`/`write` on the repository (they needed global `manage`) and the release-bundle routes decide per bundle (creator or admin changes a bundle; read on every source repository to see it; write on the target repository to promote) instead of requiring an admin.
  - Deploy tokens can therefore reach these two route groups; `GET /api/v1/bundles` (the list) and `/api/v1/pipelines` stay admin-only.
  - Administrators are unaffected; permission targets need no change.
  - `POST /api/v1/bundles` accepts a `pipeline` name next to `pipeline_id`, and `target_repo` of a promotion may be omitted when the stage fixes a repository.
  - See [release bundle permissions](../repositories/release-bundles.md#permissions).

### 0.9.0

**What you must do**

- Update dashboards and alerts that use the `path` label of `openartifact_http_requests_total` (for example `path="/v2"` becomes `path=~"/v2.*"`).
- Scripts that call `DELETE /api/v1/users/{id}` now hard-delete the account. Use `PATCH` with `{"disabled": true}` to keep it.
- Expect extra blob-store writes after the first start while the recovery journal backfills. Set `OPENARTIFACT_RECOVERY_JOURNAL_ENABLED=false` to turn the journal off.
- With `read_only: true` and a `tmpfs` on `/tmp`, size that tmpfs for your concurrent large uploads, or point `TMPDIR` at a volume.

Migrations `067` to `071` and `080`.

- **Metrics label changes** (update dashboards and alerts, see [monitoring](../operations/monitoring.md#metric-families)):
  - `openartifact_http_requests_total` and `openartifact_http_request_duration_seconds`: the `path` label of catch-all routes now keeps its `/*` (`/repos/raw/{name}/*`, `/repos/maven/{name}/*`, `/repos/ivy/{name}/*`, `/repos/sbt/{name}/*`, `/repos/{name}/*`; before, `/repos/raw/{name}`, ...), the web UI catch-all is `/*` (before, an empty string), and OCI registry traffic, which was one `/v2` series, is split into `/v2/{name}/manifests/{reference}`, `/v2/{name}/blobs/{digest}`,
    `/v2/{name}/blobs/uploads`, `/v2/{name}/blobs/uploads/{uuid}`, `/v2/{name}/tags/list`, `/v2/{name}/referrers/{digest}` and `/v2/*`. Queries that matched `path="/v2"` must use `path=~"/v2.*"`.
  - `openartifact_uploads_total{format,result}` now covers every format (`helm`, `rubygems`, `docker`, `pypi`, `cargo`, `go`, `nuget`, `conda`, `conan`, `ivy`, `sbt` and the direct `raw` `PUT` were missing; it had `deb`, `rpm`, `npm`, `maven` and the presigned `raw` completion). `result` is only `success` or `error`: the presigned raw upload no longer emits `rejected`, `failure` and `aborted`, and an abort is not counted.
  - New `openartifact_db_pool_*` metrics for the two database connection pools (`pool="pgx"` and `pool="sql"`).
- New optional [blob replication](../operations/replication.md): set `storage.replica` (environment `OPENARTIFACT_STORAGE_REPLICA_*`) to keep an asynchronous second copy of every blob on another backend, with read fallback, a verify/repair pass and `openartifact_replication_*` metrics.
  - Migration `067` adds the `blob_replication` queue and the `blob_replication_state` table; with no replica configured nothing changes.
  - New admin endpoints `GET /api/v1/admin/storage/replication` and `POST /api/v1/admin/storage/replication/verify`.
  - A storage backend record named `replication` is no longer reachable through `GET /api/v1/admin/storage/replication` (use the list).
- **Disaster-recovery row journal (migration 068).** Every package row change is mirrored as a small JSON sidecar blob in the blob store by a background worker, so `openartifact rebuild` can re-index an empty database from storage ([rebuild from storage](../operations/rebuild-from-storage.md)). The journal is **enabled by default** (`recovery.journal.enabled`, `OPENARTIFACT_RECOVERY_JOURNAL_ENABLED=false` turns it off).
- On the first start after the upgrade a backfill writes one sidecar per existing package row. It is paced (it pauses while the queue is long) but on a large installation expect extra blob store writes for a while; watch `GET /api/v1/admin/recovery/status` and `openartifact_recovery_journal_backlog`.
- The migration adds the `recovery_*` tables and a trigger on each package table (a small insert per changed row). Migrations are forward-only; rolling back the binary leaves the triggers in place; they keep queuing small rows in `recovery_dirty` until a binary with the journal drains them.
- New subcommand `openartifact rebuild` (`/app/openartifact rebuild` in the container image).
- Migration `069` builds two indexes on `recovery_sidecars` (concurrently, so writes are not blocked) that the replication verify pass uses to restore the sidecars of a lost primary store.
- Federated repositories ([federation](../operations/federation.md)): migration `070` adds the `federation_*` tables and the `repositories.federated` column, and `071` adds capture triggers on the format unit tables. They do nothing until a repository is federated. New `federation.*` configuration keys (`OPENARTIFACT_FEDERATION_*`, off by default), new admin endpoints under `/api/v1/repositories/{name}/federation` and new peer endpoints under `/federation/v1`. Nothing to do on upgrade.
- New [disaster recovery runbook](../operations/disaster-recovery.md) and [PostgreSQL point-in-time recovery guide](../operations/postgres-pitr.md) (CloudNativePG, Barman Cloud plugin, Helm chart). Documentation only.
- `DELETE /api/v1/users/{id}` now hard-deletes the account. Before, it only disabled the user and kept the row. The user's API tokens, sessions, project memberships, group links, permission assignments and SSO link are removed, and an SSO login with the same external ID provisions a fresh user. It is refused for your own account and, with `409`, for the last enabled admin. To keep an account, disable it with `PATCH /api/v1/users/{id}` and `{"disabled": true}`; the Users page now offers separate Disable/Enable and Delete actions.
- Uploads to the S3 backend: a blob of up to 16 MiB is now stored with a single `PutObject` that reuses the already verified sha256 as the signed payload hash, instead of going through the transfer manager (which buffered the whole body in memory and hashed it twice more).
  - The integrity guarantee is unchanged (the object store still rejects a body that does not match), memory per upload drops from the blob size to a constant, and larger blobs still use multipart.
  - The spool copy buffer is pooled for every backend.
  - New metric `openartifact_blob_operation_duration_seconds` and `storage.*` spans for blob store calls; see [monitoring](../operations/monitoring.md).
  - Nothing to do on upgrade.
- Migration `080` adds the `user.deleted` audit action; disabling a user through `PATCH` now records `user.disabled`.
- **Uploads no longer buffer the whole body in memory.** sbt, Ivy, Conan, Conda, Helm, RubyGems, Go module and Cargo uploads are hashed while they are read; the part above 1 MiB goes to a temporary file in `$TMPDIR` (one per concurrent upload, removed when the request ends) and is parsed and stored from there.
  - PyPI and NuGet read the multipart part in place instead of copying it again.
  - Heap use per upload is now bounded instead of 2-5x the body size.
  - Size limits, quota checks and responses are unchanged.
  - With `read_only: true` and `tmpfs: /tmp` (the shipped compose file) the spool counts against that tmpfs; size it for your concurrent large uploads, or point `TMPDIR` at a volume.
  - Blob downloads and uploads also copy through pooled buffers.
- Package search ranks its matches with fewer string operations (the name is lowered once per row and compared with `=`/`starts_with` instead of up to four `ILIKE` and two regular expressions), which cuts about a fifth of the database CPU of a broad `/api/v1/search` query. Results, their order and totals are unchanged; no migration, nothing to do on upgrade.

### 0.8.1

**What you must do**

- Nothing.

Migration `066`.

- New `oa apply`, `oa diff` and `oa export` commands manage users, groups, projects, repositories, permission targets, SSO providers, webhooks, storage tiers and tier policies from YAML manifests; see [declarative configuration](../integrations/declarative.md). Migration `066` adds the `declarative_objects` table that records which objects `oa apply` manages (the ownership marker `--prune` relies on). The table is not part of backups: after a restore, `--prune` deletes nothing until the next `oa apply` records ownership again.
- New admin endpoints `GET`/`PUT`/`DELETE /api/v1/admin/declarative` (ownership markers) and `GET /api/v1/permission-targets/{id}/assignments`.
- The container image now ships the `oa` CLI at `/usr/local/bin/oa`, so a Kubernetes Job or Argo CD hook can run `oa apply` from the server image.

### 0.8.0

**What you must do**

- Multi-tenant Entra ID users get new external IDs (`<tid>:<sub>`). Back up and re-link them.
- If an OIDC provider relied on the default scopes to receive groups, set `oidc_config.scopes` explicitly.
- Scripts that match the old SSO conflict error codes must handle `403 sso_login_denied`.
- Review the `keep_*` settings of stored cleanup policies for formats that never ran before: they execute on their next schedule.
- If you use `MCP_ENABLED=true`, send an API token as a bearer; session cookies and Basic auth no longer work on `/mcp`.

Migrations `054`, `056`–`059`, `061`, `063`, `064` and `065`. Multi-tenant Entra identities change their external ID to `<tid>:<sub>` (see [SSO changes](#sso-oidc-and-saml-changes)).

- Migration `064` flags every hosted RPM repository's metadata stale so the worker regenerates it at the first start (repositories created by 0.7.0 or earlier keep `<Location>` in `primary.xml` until then, and dnf cannot install from them). Every upload to an RPM repository now also flags it stale; before, a package uploaded after the first one was missing from the metadata.
- Cleanup policies now run on every hosted format (npm, maven, ivy, sbt, cargo, rubygems, conda, conan, raw and docker join deb, rpm, helm, pypi, nuget and go). Policies already stored for these formats, which used to fail on every run, now execute on their next schedule: review their `keep_*` settings, or use the new `POST /api/v1/repositories/{repo}/cleanup-policies/{id}/dry-run` to see what a run would remove. Quarantined packages are now also skipped by cleanup for every format. See [cleanup policies](../repositories/cleanup-and-quotas.md#supported-formats).
- `DELETE /api/v1/repositories/{repo}/packages/{id}` now works for every hosted format (it answered `400 UNSUPPORTED_FORMAT` for all but deb and rpm); the web UI offers package delete for all of them. Rows go to the [trash](../operations/trash.md) when the repository keeps one.
- SPDX `documentNamespace` and OpenVEX `@id` are now minted under `BASE_URL` (`urn:openartifact:...` when it is empty) instead of `openartifact.io`. Documents already stored keep their identifiers.
- Creating or updating a cleanup policy on a repository whose format the cleanup worker cannot process now answers `400 UNSUPPORTED_FORMAT`; such policies previously failed on every run.
- `POST /api/v1/admin/storage/{name}/test` runs a real bucket or container check for `gcs` and `azure` backends instead of answering `not_implemented`.
- SBOM components are now read from the stored package file (manifest and lockfile) for npm, pypi, maven, sbt, ivy, cargo, go, nuget, rubygems, helm, conda, deb, rpm and conan, and merged with the `dependencies` property. SBOMs generated after the upgrade list more components than before. `artifact_id` may also be a package-listing row id. `POST …/sbom/generate` answers `422 unsafe_artifact` for a package file that cannot be read safely. See [SBOM and VEX](../security/sbom.md#components-read-from-the-package-file).
- The web UI can record, list and delete VEX decisions and download OpenVEX / CycloneDX VEX documents (Security → Vulnerability scans).
- `POST /api/v1/bundles/{name}/{version}/promote` now promotes: it copies every item of a sealed bundle into the target repository and records the promotion, instead of answering `501 not_implemented`. Clients that treated the `501` as "feature unavailable" must handle `200`, and the new `409`/`403`/`507` outcomes ([Release bundles](../repositories/release-bundles.md#promoting-a-bundle)). Administrators can pass `?force=true` to replace conflicting content in the target. Webhooks and SIEM integrations can subscribe to the new `bundle.promoted` event.
- Migration `058` adds three tables (additive): two for the Dependency-Track integration and the per-repository switch for attaching attestations to docker images.
- **Signed SBOM and VEX.** `GET …/sbom/{id}/download` and `GET …/vex` accept `?attest=true` (a DSSE envelope, in-toto attestation) or `?attest=bundle` (a Sigstore bundle that `cosign verify-blob-attestation` reads). The key is `attestation.keyPath` (`ATTESTATION_KEY_PATH`) or, when unset, an ECDSA P-256 key generated on first use and stored encrypted in `system_settings`; its public half is at `/.well-known/openartifact/attestation-key.pem`. Nothing changes for existing callers. See [SBOM and VEX](../security/sbom.md#signed-sbom-and-vex-attestations).
- **SPDX 3.0.1** JSON-LD: `format` `spdx3-json`.
- **Dependency-Track.** An admin-configured integration (global, with per-repository overrides) pushes the CycloneDX BOM on upload and after each scan, then the VEX decisions after Dependency-Track's analysis. It is off until configured: nothing leaves the server by default. The URL goes through the same outbound-address check as other outbound requests, so a Dependency-Track on a private address needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`. See [Dependency-Track](../security/dependency-track.md).
- **Attestations as OCI referrers.** A hosted docker repository can attach the signed SBOM and VEX of an image to it as OCI referrers (`POST …/sbom/{id}/attach`, `POST …/vex/attach`, or automatically after SBOM generation and scans with `PUT …/attestation-attach`). Off by default. See [Attaching to an OCI image](../security/sbom.md#attach-to-an-image-hosted-docker-repositories).
- `oa dtrack`, `oa sbom download --attest` and `oa vex get --attest`.
- Migration `061` makes the storage quota counters exact: reservations and deletes leave a short-lived entry in the new `quota_pending` table, package-row triggers consume it, and the reconcile counts rows plus pending entries instead of overwriting the counter, so a recount no longer drifts by the operations in flight. The triggers add a small cost to package inserts and deletes; the index is built concurrently. See [quotas](../repositories/cleanup-and-quotas.md#keeping-the-counters-correct).
- `POST /api/v1/repositories/{name}/registry-gc` and the docker GC worker no longer have a `501 not_implemented` path; they run on every deployment.
- Tiered storage now removes the copy a write leaves on the wrong tier when it races a move, and presigned-upload completion follows the blob's placement. See [storage tiering](../operations/storage-tiering.md).
- Grype and Trivy scans of deb and rpm packages now run with the distribution release derived from the package, or are routed to osv when it is unknown (or, for Trivy, a Fedora rpm), instead of failing with `unsupported_ecosystem`. The `scanner` field shows what ran. See [scanning](../security/scanning.md).
- **`oa import` covers every hosted format.** Besides Maven, Debian, RPM and raw it now imports npm, PyPI, Docker/OCI, Helm, NuGet, RubyGems, Cargo, Go, Conda, Conan (v2 layout), Ivy and sbt from Nexus 3 and Artifactory, preserving creation times, with checksum verification and resumable runs. See [Migrating from Nexus and Artifactory](../migration/nexus-artifactory.md).
- **`X-OA-Import-Created-At` is honored by every hosted upload** (for `manage` principals only), not just Maven, raw, Debian and RPM. A backup restore now also keeps the backed-up `created_at` of those rows instead of stamping the restore time. No migration.
- Maven poms that declare no license now inherit it from their `<parent>` pom stored in the same repository or in a group it belongs to (including poms a proxy member already cached), for the upload license policy, the license scan and the SBOM. A blocking policy can therefore reject a child whose parent declares a denied license. Existing scan results are not rewritten: scan the pom again. See [Maven parent poms](../security/licenses.md#maven-parent-poms).

#### Conan 1.x clients (migration `057`)

A Conan 1.x client can now use a conan repository (see [Conan](../formats/conan.md#conan-1x)). Migration `057` adds `md5` and `sha1` columns to `conan_packages` and an index on `sha1` (`CREATE INDEX CONCURRENTLY`); it also stops the `updated_at` trigger from firing on a digest-only change, because that column is the revision time. The migration is additive and safe for a rolling upgrade.

- Files stored by earlier versions have no digests. A Conan 1 client's file listing fills in the MD5 on first read; the SHA-1 is recorded then too. Those files only take part in checksum deploy after that, or after being uploaded again.
- The ping now advertises `revisions,checksum_deploy`. Conan 2 clients start sending an empty `PUT` with `X-Checksum-Deploy: true` before uploads and fall back to the normal upload on `404`; nothing to change on the client.
- Set `BASE_URL` to the address clients use: Conan 1 URLs in `upload_urls` and `download_urls` are absolute.

#### Docker catalog, trashed blobs, proxy digest eviction (migration `063`)

- `GET /v2/_catalog` now exists: it lists the docker images the caller may read, paginated with `n`/`last`. See [Docker](../formats/docker.md#install-and-consume).
- A layer or config blob that only trashed manifests reference now answers `404 BLOB_UNKNOWN` by digest until a manifest that references it is restored. Before, it stayed downloadable while the image sat in the trash.
- Docker proxy repositories used to keep manifests and blobs addressed by digest forever. They are now evicted after `workers.proxyDockerDigestTtl` (default `720h`, env `OPENARTIFACT_PROXY_DOCKER_DIGEST_TTL`) without a pull, and a pull renews them; the next pull of an evicted digest goes to the upstream again. Set it to `0` to keep the old behavior. Migration `063` gives the entries already cached the default 30 days from the upgrade, so content nobody pulls in that time is evicted by the proxy cache worker.

#### GPG key management (migration `054`)

Migration `054` (GPG key management; additive) creates `gpg_keys` and `gpg_key_repositories` and widens the `chk_audit_action` constraint with the `gpg_key.*` audit actions (`NOT VALID`, then validated by `054_gpg_keys_validate.no_tx.sql`). A rolling upgrade is fine.

- **GPG keys are managed at runtime.** `/api/v1/admin/gpg/keys`, `oa gpg` and the **Settings > GPG keys** page now work (they were stubs). A key configured with `gpg.keyPath` keeps signing exactly as before and appears as a read-only `config` entry; a key you activate takes precedence over it. Storing keys requires `OPENARTIFACT_SECRET_KEY`; without it the page shows how to enable it.
- **`gpg.autoGenerate` now works.** With no key configured and none stored, the first start generates an RSA-4096 key (global, active) and logs its fingerprint. It needs `OPENARTIFACT_SECRET_KEY`; without it a warning is logged and nothing is generated. It was a no-op before, so an existing `GPG_AUTO_GENERATE=true` starts producing a key on upgrade.
- **APT repositories serve `public.key`.** `HOST/repos/REPO/public.key` used to return `404` for Debian repositories; it now returns the key that signs the repository, from the next metadata regeneration (or when a key is activated).
- **RPM `primary.xml` lists packages under `<location>`** (it was written as `<Location>`, which dnf cannot download from). Fixed; migration `064` flags every hosted RPM repository for regeneration, so they are rewritten at the first start after the upgrade with no new upload. (Debian `public.key` still appears at the repository's next regeneration: any upload, delete or key change.)
- **Bundles can be sealed with a GPG signature** (`gpg_key_id`, previously `501`), with `GET .../manifest` and `.../manifest.asc` to verify it.
- **RPM repositories can sign packages.** Migration `054` also adds `repositories.sign_packages` (default `false`, so nothing changes on upgrade). Enabling it on a hosted RPM repository signs every later upload with the repository's signing key, so dnf works with the default `gpgcheck=1`; the stored file is the signed one (new SHA-256), existing packages are not re-signed and key rotation does not touch them ([RPM](../formats/rpm.md#signing-packages-sign_packages)). Debian needs no change: apt trusts the signed `Release`.

- **Deb and RPM group repositories** can now be created. Migration `059` adds `group_metadata_state` and `group_package_owners` (and one `CREATE INDEX CONCURRENTLY`); it is additive and a rolling upgrade is fine. Groups of these formats generate their metadata at startup for groups that have none, and when members change; see [Deb and RPM groups](../repositories/hosted-proxy-group.md#deb-rpm-and-pacman-groups) for what is merged, signing and access control.

#### Multipart and universal presigned uploads (migration `056`)

- Migration `056` adds `part_size` and `multipart_id` to `presigned_uploads`. It is additive; a rolling upgrade is fine.
- **Presigned raw uploads work on every storage backend** and files above 5 GiB (up to 5 TiB) are uploaded in parts: `POST /api/v1/repositories/{name}/uploads` takes `multipart` and `part_size`, `.../uploads/{id}/parts` signs part URLs and `.../uploads/{id}/abort` discards an upload. `oa artifact upload --presigned` switches to multipart above 5 GiB (`--multipart`, `--part-size`, `--parallel`). A size above 5 GiB without `multipart` is refused with `400 invalid_size`. See [Presigned uploads](../operations/storage.md#presigned-uploads).
- Azure gets SAS URLs for uploads and (with `presignDownloads`) downloads, and a new `azureEndpoint` / `OPENARTIFACT_AZURE_ENDPOINT` for Azurite or sovereign clouds.
- Filesystem and OCI storage serve the upload themselves through `PUT /upload-relay/{id}/{part}` with a short-lived HMAC-signed URL. It is built from `baseUrl`, so set `BASE_URL` to an address clients can reach; without it the create call still answers `501 presign_unsupported`. The filesystem backend keeps its staging data in `<path>/staging` (never listed as blobs); OCI spools in `stagingPath` / `STORAGE_STAGING_PATH`.
- `complete` timeouts now scale with the object size (30 minutes plus one second per 20 MiB, at most 6 hours), and promoting an S3 object above 4 GiB uses ranged `UploadPartCopy`.
- Add an `AbortIncompleteMultipartUpload` lifecycle rule (2 days) to the bucket as defence in depth; the cleanup worker aborts abandoned multipart uploads itself.

#### Release bundles in the web UI

- New admin pages **Release bundles** (`/bundles`, `/bundles/{name}/{version}`): list and filter bundles, create drafts, add and remove items, seal (optionally signing the manifest with a GPG key), promote a sealed bundle to the next pipeline stage, archive, delete drafts, and download the manifest and signature. No API, schema or configuration change. See [release bundles](../repositories/release-bundles.md#web-ui).
- MCP server ([MCP](../integrations/mcp.md)), now on the official Go SDK (specification 2026-07-28, older revisions are negotiated). No migration. Changes to check if you use `MCP_ENABLED=true`:
  - The endpoint accepts only `Authorization: Bearer`. The session cookie and Basic auth no longer work on `/mcp`; clients that relied on them must send an API token as a bearer. Project tokens are refused with 403.
  - Read-only tokens can now use the read tools: the HTTP gate no longer needs global `write`, each tool checks the caller's own permission (`read` on the repository, `write` for `trigger_ai_analysis`, global `manage` for `get_vulnerabilities`).
  - A request with an `Origin` header must match the `BASE_URL` origin or an entry of the new `MCP_ALLOWED_ORIGINS`, otherwise it gets 403. Browser-based MCP clients on another origin must be added; CLIs and desktop agents send no `Origin` and are unaffected.
  - New limits: request body 1 MiB (`MCP_MAX_BODY_BYTES`), 600 requests per minute per principal (`MCP_RATE_LIMIT_PER_MINUTE`) and 10 `trigger_ai_analysis` calls per minute (`MCP_AI_TRIGGER_PER_MINUTE`). `0` disables the two rate limits.
  - JSON-RPC batch arrays are refused with 400 when `MCP-Protocol-Version` is `2025-06-18` or later. Tools reject unknown arguments (input schema with `additionalProperties: false`), and argument errors are now tool errors (`isError: true`) instead of JSON-RPC errors.
  - Results gained `content_trust` and `notice` fields (and a trailing `NOTE:` text block) wherever they carry third-party text, and every tool has an `outputSchema` and annotations. `trigger_ai_analysis` now always checks that the artifact exists in the given repository.
  - New public endpoints `/.well-known/oauth-protected-resource` and `/.well-known/oauth-protected-resource<MCP_HTTP_PATH>` (RFC 9728), and OIDC access tokens whose `aud` is `<BASE_URL><MCP_HTTP_PATH>` are accepted for users already linked through an enabled OIDC provider (needs `BASE_URL`).

#### SSO (OIDC and SAML) changes

SSO changes (see [sso.md](../security/sso.md)); no migration beyond the new per-session SSO table, applied automatically:

- **Default OIDC scopes** are now `openid email profile`; `groups` is no longer requested by default. A provider that relied on the default must set `oidc_config.scopes` explicitly (for example `["openid","email","profile","groups"]`), or its groups claim disappears.
- **Groups semantics.** `group_mapping` replaces SSO-managed memberships only when the IdP actually sent the groups claim/attribute. An absent claim (or an unresolved Entra overage) keeps memberships and logs a warning; a present but empty claim clears them. SAML needs `groups_attribute` configured and present in the assertion. `permission_mapping` stays add-only.
- **Error codes.** Identity conflicts (email already used by another account, identity bound elsewhere, ambiguous email) now return a generic `403 sso_login_denied` instead of `409 email_already_in_use`, `409 identity_conflict` and `500 email_link_ambiguous`; the reason is only in the server log. `user_not_provisioned` and `account_disabled` (403) are unchanged. Update clients or scripts that matched the old codes.
- **Logout.** `POST /api/v1/auth/logout` and `POST /api/v1/auth/sso/oidc/{slug}/logout` require a same-origin request. For an OIDC session whose IdP advertises `end_session_endpoint` the response is `200 {"end_session_url": ...}` (the web UI navigates there) instead of `204`. Register `BASE_URL/login` at the IdP as a post-logout redirect URI. A hint or redirect in the request body is ignored.
- **Session rotation.** Every SSO login revokes the pre-login session and issues a new session and CSRF token.
- **Generated keys are persisted.** Without `AUTH_HMAC_KEY` a random key is generated once and stored in `system_settings` (shared by replicas); without `OPENARTIFACT_SAML_SP_CERT`/`_KEY` a self-signed SP keypair is generated once and stored encrypted. A SAML SP certificate previously regenerated at each start is now stable; re-register it at the IdP once. Without `OPENARTIFACT_SECRET_KEY` the stored SP key is unencrypted. Multi-replica SSO needs no manual key step any more.
- **Entra multi-tenant.** Issuers `https://login.microsoftonline.com/{common|organizations|consumers}/v2.0` now require `allowed_tenants`; external IDs for them become `<tid>:<sub>`, so existing multi-tenant identities will not match (back up and re-link).
- **New OIDC options:** `type` (`github`, `oauth2`; `github` requires `allowed_orgs`), `hosted_domain`, `require_email_verified` (Google always enforces `email_verified`), `graph_groups`/`graph_endpoint`, `authorization_url`, `token_url`, `userinfo_url`, `auth_base_url`, `api_base_url`.
- **SAML:** IdP metadata is refreshed every `idp_metadata_refresh_seconds` (default 3600; stale copy served up to 24 h); static `idp_metadata_xml` never refreshes, so include old and new signing certificates for a rollover. IdP-initiated login stays off unless `allow_idp_initiated` is `true` (it carries a login-CSRF risk).

### 0.7.0

**What you must do**

- Update dashboards that used the `path` label of the HTTP metrics: it holds route patterns now.
- Read `packages` instead of `results` in `GET /api/v1/search` responses.
- Scripts that address containers by name (`openartifact`, `openartifact-postgres`) must use `docker compose exec` instead.
- Remove `artifact.downloaded` from webhook subscriptions; it was never emitted and is rejected now.
- With a `block` license policy, uploads whose licenses cannot be read from the file are refused.

Migrations `041` (scan overview index, `CREATE INDEX CONCURRENTLY`), `051` (webhook payload format), `052` (VEX statements) and `053` (license source and unresolved licenses). All are additive; a rolling upgrade from 0.6.0 is fine. Migration `041` is numbered below `051`–`053` on purpose; the migrator applies every file not yet recorded, whatever its number.

#### License policies read the package itself (migration `053`)

- Licenses now come from the uploaded file (wheel `METADATA` / sdist `PKG-INFO`, npm `package.json`, Cargo `Cargo.toml`, NuGet `.nuspec`, Maven `.pom`; RubyGems already did). Upload form fields are only a fallback, so a client can no longer bypass a license policy by omitting or faking them. See [licenses](../security/licenses.md).
- **Under an enabled `block` policy, an upload whose licenses cannot be read from the file is refused** with `422 LICENSE_METADATA_UNREADABLE` (for example a PyPI `.egg`/`.exe`, a damaged archive, an unparsable `.pom`). A re-scan of such a stored package fails with `422 unreadable_artifact`. Without a block policy the client-declared fields stay the fallback.
- Scan results gain `license_source` (`artifact` or `client_declared`; existing rows read as `client_declared`) and `unresolved_licenses` (names such as `BSD` that do not map to one SPDX id). Existing results are not rewritten: re-scan to refresh them.

#### SBOM and VEX (migration `052`)

- SBOMs default to CycloneDX 1.5 (1.4 and 1.6 via `spec_version`) with purls, hashes, SPDX license expressions, the dependency graph and vulnerabilities; SPDX 2.3 is available as `spdx-json` and tag-value. Old `format` / `spec_version` values still work.
- New VEX documents (OpenVEX 0.2.0, CycloneDX VEX) and admin-recorded `not_affected` decisions: `GET /api/v1/repositories/{name}/vex`, `GET`/`PUT …/vex/statements`, `DELETE …/vex/statements/{id}`; `oa vex`. Decisions are included in backups. See [SBOM and VEX](../security/sbom.md).

#### Exports

- Scan exports: `GET …/vuln/scans/{id}/export`, `GET /api/v1/vuln/scans/export`, `GET …/secrets/scans/export` and `…/secrets/scans/{id}/export` with `format=sarif|csv|json`. Secret exports never contain the matched value. See [scanning](../security/scanning.md).
- Audit exports: `GET /api/v1/admin/audit/export` and `GET /api/v1/projects/{p}/activity/export` (`jsonl` or `csv`), `oa audit export`. The field sets are an append-only contract. See [monitoring](../operations/monitoring.md).
- New cross-repository scan overview for admins: `GET /api/v1/vuln/scans` and `GET /api/v1/vuln/scans/summary`.

#### OpenTelemetry

- Optional OTLP tracing (and OTLP push of the Prometheus metrics), **off by default**: `OPENARTIFACT_OTLP_ENABLED=true` plus the standard `OTEL_EXPORTER_OTLP_*` variables. Inbound `baggage` is never forwarded to upstreams, webhooks or AI providers. The server binary is about 14 MB larger. See [monitoring](../operations/monitoring.md).

#### Docker Compose and the web UI

- The compose file no longer sets `container_name`; containers are named by the compose project (`docker-openartifact-1`, …). Scripts that address `openartifact` / `openartifact-postgres` by name must use `docker compose exec openartifact …` instead. The published port is `OPENARTIFACT_PORT` (default `8080`).
- The web UI is an installable app (web manifest and a service worker that caches only the hashed static assets, never API or repository responses). It needs HTTPS (or `localhost`); a reverse proxy must pass `/sw.js` and `/manifest.webmanifest` through without long-lived caching. See [installation](installation.md).

#### Prometheus `path` label

- The `path` label of `openartifact_http_requests_total` and `openartifact_http_request_duration_seconds` was always `unknown` (the middleware could not see the matched route). It now holds the route pattern (`/api/v1/repositories/{name}`, trailing `/*` removed), and `unmatched` for requests that match no route. Dashboards and alerts that select `path="unknown"` must be updated; series cardinality stays bounded by the route table.

#### Trivy and Grype scanner setup

- **Scan behavior.** `trivy` and `grype` scans no longer download their vulnerability database themselves. A background task downloads it at start and every `OPENARTIFACT_SCANNER_UPDATE_INTERVAL` (default `6h`) into `OPENARTIFACT_SCANNER_CACHE_DIR`; a scan whose database is not there yet fails at once with `scanner_db_unavailable`. If you already run `trivy` / `grype` on `PATH`, expect an outbound download of several GB after the upgrade (Trivy about 1.6 GB, Grype about 3.3 GB), or set `OPENARTIFACT_SCANNER_OFFLINE=true` and provide the databases.
- **Scanner environment.** `trivy` and `grype` subprocesses no longer inherit the server's whole environment (database password, signing keys and the like stay out); they get `PATH`, `HOME`, temp, locale, proxy and CA variables, `DOCKER_CONFIG` and any `TRIVY_*` / `GRYPE_*` variable. A setup that passed other variables through to the scanners must rename them to `TRIVY_*` / `GRYPE_*`; see [scanning](../security/scanner-setup.md#databases-and-the-cache-directory). Trivy now refreshes its database in a staging directory, so keep room for a second copy while it updates.
- **Errors.** A scan that selects a scanner that is not installed now reports `scanner is not available on the server (scanner_unavailable), setup guide: <url>`; the first part is unchanged, so matching on the old prefix still works. New failure kind `database_unavailable`.
- **API.** New admin endpoint `GET /api/v1/repositories/{name}/vuln/scanners` reporting per-scanner readiness; the web UI disables scanners that are not ready.
- **Runtime install.**
  - New opt-in `OPENARTIFACT_TRIVY_INSTALL=auto` / `OPENARTIFACT_GRYPE_INSTALL=auto` (default `none`): the server downloads a pinned, sha256-verified Trivy / Grype release into `<cacheDir>/bin` when the binary is not configured or on `PATH`, and executes it.
  - The archives come from `OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL` (default `https://github.com`; an https mirror serving GitHub's release paths).
  - `GET …/vuln/scanners` gains `install_state` and the codes `scanner_installing`, `scanner_install_failed`, `scanner_install_noexec`; new metric `openartifact_scanner_install_attempts_total`.
  - Nothing changes unless you set it.
  - See [Runtime download](../security/scanner-setup.md#runtime-download-install-auto).
- **Config.** New `scanners` section (`cacheDir`, `updateInterval`, `offline`, `downloadBaseUrl`, `trivy.{path,install,dbRepository,javaDbRepository}`, `grype.{path,install,dbUrl}`) with `OPENARTIFACT_SCANNER_*`, `OPENARTIFACT_TRIVY_*` and `OPENARTIFACT_GRYPE_*` environment overrides; see [configuration](configuration.md#vulnerability-scanners-scanners).
- **Docker.** New build argument `SCANNERS` (`none` default, `trivy`, `grype`, `all`) and a `scanner_cache` volume in the compose file. The image now sets `OPENARTIFACT_SCANNER_CACHE_DIR=/var/cache/openartifact/scanners` (owned by uid 10001, declared a `VOLUME`) and `PATH`; the default image otherwise holds the same files.

#### Search ranking, grouping and the command palette

- **`GET /api/v1/search` no longer returns the `results` key.** It was a copy of `packages` kept from before 0.5.0; read `packages`. `oa search` is updated and its own `--format json` output keeps `results`.
- Results are ordered by relevance, then newest first: an exact name match, then names starting with the query, then other substring matches, with the row id as the last tie-break so paging is stable. Repositories are ranked the same way, then by name. Before, the order was the newest first only.
- New query parameter `group=package` returns one hit per package (its latest version) and counts packages in `total`. The command palette uses it. Without it nothing changes except the order.
- Migration `040` builds a trigram index on `repositories.name` (`CREATE INDEX CONCURRENTLY`, re-runnable, same `pg_trgm` requirement as migration `030`). It is numbered 040 on purpose, so migrations 035 to 039 stay free for changes prepared in parallel; the migrator orders by file name only, so the gap is harmless.
- The set of repositories a user may read is cached per user for `DB_AUTH_CACHE_TTL_MS` and dropped by the same writes that clear the auth cache, so a permission change made through this instance applies at once and one made through another replica within the TTL; see [Auth lookup cache](../operations/performance.md#auth-lookup-cache). `0` disables it.
- Creating a repository now clears the auth cache too, so a new repository shows up in permission-derived lists at once.
- Web UI: the Ctrl+K palette tells a too broad query ("Refine your query") from a failed request (inline error with Retry) and from an empty result, cancels the request of an outdated query, lists a package once, and links to `/search?q=…` for all results. The header trigger is a real button and shows ⌘K on Apple platforms, Ctrl K elsewhere. The duplicate "Open profile" command is gone ("Open settings" opens the same page).

#### Webhook payload formats (migration `051`)

- New per-webhook `payload_format`: `openartifact` (the default, body unchanged), `cloudevents`, `slack`, `teams` or `discord`; see [webhooks](../operations/webhooks.md#payload-formats). Existing webhooks keep `openartifact`, so nothing changes until a format is chosen. Migration `051` adds the column with a CHECK constraint (a metadata-only change on a small table).
- **`artifact.downloaded` is no longer an accepted event.** It could be subscribed to but nothing ever emitted it; creating or updating a webhook with it now fails with 400, and migration `051` removes it from existing subscriptions. A webhook that subscribed only to it is left with no events and never fires. The audit log does not record downloads either; use the download metrics.

### 0.6.0

**What you must do**

- **Recreate upgrade:** stop every 0.5.x replica before 0.6.0 starts.
- Set a real database password. The server refuses the `CHANGE_ME` placeholder.
- Replace `/api/v1/orgs*` calls and `oa org` with the projects API and `oa project`.
- Check merged views of groups: hosted members now win a package name over proxy members.
- If you use the shared `API_KEY`, set `LEGACY_API_KEY_ENABLED=true`.

> **Recreate upgrade required, and set a real database password first.** Stop every 0.5.x replica before 0.6.0 starts (Kubernetes: `strategy: Recreate`, or scale to 0): migration `025` renames tables the old binaries query. The server no longer starts with the `CHANGE_ME` example database password, and PostgreSQL must allow the `pg_trgm` extension. Both are detailed below.

#### Security hardening and configuration

Migrations `028` (delta patch blob index), `029` and `031` (audit actions). Changes that can break an existing deployment or client:

- **Config.** The server refuses to start when the database password is still the `CHANGE_ME` placeholder from the example files. With Docker Compose, set a real `POSTGRES_PASSWORD` in `docker/.env` **and** change it in PostgreSQL (`ALTER USER ... PASSWORD ...`) before upgrading. A `POSTGRES_PASSWORD` exported in the shell overrides `docker/.env`.
- **Config.** The legacy shared `API_KEY` is off by default; set `LEGACY_API_KEY_ENABLED=true` to keep using it (a warning is logged when `API_KEY` is set but disabled). `DB_MAX_OPEN_CONNS=1` (or negative) is rejected. `OPENARTIFACT_DEV` is ignored by release builds.
- **Config.** New `SERVER_MAX_BODY_BYTES` / `server.maxBodyBytes` (default 16 GiB, `0` disables) caps every request body (`413`); PyPI uploads are capped at 512 MiB, NuGet at 100 MiB, Maven POMs at 4 MiB. Docker Compose now passes `OPENARTIFACT_SECRET_KEY` and `BASE_URL` through.
- **Login.** `POST /api/v1/auth/login` accepts only a same-origin JSON body (form posts are gone); logout must be same-origin. The session cookie is `Secure` whenever `BASE_URL` is https.
- **SSO.** OIDC issuers and SAML metadata URLs must be https (http only on loopback). A SAML assertion without `email_verified` is treated as unverified. SSO usernames are restricted to `[A-Za-z0-9_-]{3,64}`.
- **RBAC.** `npm unpublish` (`PUT .../-rev/...`) needs the `delete` permission, not `write`. Delta downloads check quarantine of both components. Quarantine also applies to raw `HEAD`, Go module and Maven checksum requests.
- **Proxies.** `X-Forwarded-For` walks every header line; the login limiter keys IPv6 clients per /64.
- **API.** Unique-constraint conflicts are `409` (were `500`); unknown or non-UUID ids are `404`/`400`. Values beginning with `enc:` are refused (`400`) where a secret is accepted. `/health` no longer reports uptime or the hostname.
- **Docker.** Hosted Docker endpoints answer `404` on non-docker or non-hosted repositories. Re-uploading an existing Go module version or an ambiguous RubyGems/Helm/PyPI filename is `409`.
- **Backups.** Archives now carry permission targets and assignments, group membership and quota limits; restores are exclusive (`409` while one runs). Archives from 0.5.x restore without those.
- **Audit.** Admin changes to users, groups, permission targets, SSO providers and tokens issued for other users are audited (`user.*`, `group.*`, `permission_target.*`, `sso_provider.*`, `token.created_for_user`).
- **`resetpw`.** Defaults to `sslmode=require`.

#### Storage tiers (migration `032`)

Migration `032` adds `blobs.last_accessed_at` and `blobs.tier_changed_at` (nullable, no rewrite), the tables `storage_tiers`, `storage_policies` and `storage_tier_moves`, and seeds the tier `hot`, which is the configured primary store.
`032_storage_tiers_indexes` builds an index with `CREATE INDEX CONCURRENTLY` (re-runnable); migration `034_blobs_tier_promote_index` replaces it with the ordered partial index `idx_blobs_tier_promote` (also concurrent, re-runnable) that serves promote-on-read, and drops the old `idx_blobs_tier_reads`. Reads are recorded only while a cold tier exists.
Nothing moves until you add a tier and a policy: with only `hot` the mover is a no-op and every blob keeps its placement. Download times start being recorded after the upgrade, so an idle-based policy treats older blobs as "idle since creation". New settings: `tiering.*` ([configuration](configuration.md)). See [storage tiers](../operations/storage-tiering.md).

#### Consistent backups and deferred blob deletion (migration `035`)

Migration `035` adds the tables `blob_deletions` and `backup_leases` (no rewrite of existing tables). Behaviour changes:

- `full` backups read all records from one database snapshot and the blobs from the `blobs` table of that snapshot instead of listing the store, so they work on S3, GCS, Azure and OCI too. A backup holds a database transaction and up to five connections while it runs; keep `idle_in_transaction_session_timeout` off or longer than your longest backup. The manifest gains `snapshot_at` and `blob_count`.
- Deleting a blob no longer removes its bytes at once: they are queued and removed by a sweeper after `blobDeletion.grace` (default `24h`) and once no running backup needs them. Disk and bucket usage therefore fall up to a day after a delete or purge. Set `OPENARTIFACT_BLOB_DELETION_GRACE=0` to remove bytes as soon as no backup needs them. The same applies to the old copy left by a storage tier move.
- New settings: `backup.leaseTtl`, `blobDeletion.grace`, `blobDeletion.sweepInterval`, `blobDeletion.sweepBatch` ([configuration](configuration.md)).
- Mixed versions during a rolling update: an older replica still deletes bytes at once, so run no full backup until every replica runs this version.

#### Database indexes and the `pg_trgm` extension

Migration `030` needs the PostgreSQL `pg_trgm` extension (`CREATE EXTENSION IF NOT EXISTS pg_trgm`). It is a trusted extension since PostgreSQL 13, so the database owner can create it; it ships in the official `postgres` images and in the `postgresql-contrib` package of distributions that split it. On a managed service, allow-list it first, or run `CREATE EXTENSION pg_trgm` as an administrator before the upgrade. Without it the migration fails and the server exits at startup.

What changes:

- The transactional part creates the extension; the no-transaction part `030_perf_indexes_build` builds the indexes with `CREATE INDEX CONCURRENTLY` (reads and writes continue; on a very large database the trigram indexes take minutes). A build interrupted midway leaves an invalid index that the next start drops and rebuilds.
- New: `(repository_id, filename)` indexes on `deb_packages`, `rpm_packages` and `pypi_packages` (pool and file downloads were sequential scans), a partial expression index for PyPI names stored with `--`, 16 trigram indexes behind package search, and indexes for the foreign keys `deb_packages.component_id`, `auth_user_groups.group_id` and `repository_group_members.member_repo_id`.
- Dropped: the duplicate indexes `idx_blobs_sha256`, `idx_proxy_cache_repository_key` and `idx_vuln_results_scan_job`, which a unique or primary index already covers.
- The proxy cache eviction and the retention cleanup now work in batches (2000 expired cache entries, 200 package versions per round trip), so one long run no longer rolls back as a whole when it hits its timeout.
- `GET /api/v1/search` answers from one query (total and page together). Behavior is unchanged: a query matching more than 10000 rows is still `400 query_too_broad`.

#### Groups hide proxy versions of hosted package names

Migration `029` adds `repositories.merge_proxy_versions` (`boolean NOT NULL DEFAULT false`).

**Existing groups get the new default (hosted members win), which changes what merged views show.** For a package name that a readable hosted member holds, the versions, metadata entries and files that proxy members offer under that name disappear from the group (npm, pypi, go, cargo, nuget, maven, helm, docker; raw is unchanged). Names no hosted member holds are unaffected.
This closes a dependency-confusion path: a public package with the same name as an internal one could previously add a higher version to the group. To restore the union for a group, an administrator sets `merge_proxy_versions=true` (`PATCH /api/v1/repository/{name}`, or the repository's settings page); see [hosted members win](../repositories/hosted-proxy-group.md#hosted-members-win-a-package-name).

Proxy repositories:

- Changing a proxy's `upstream_url` origin (scheme, host, port) or `upstream_username` in a `PATCH` clears the stored `upstream_password` unless the same request sends a new `upstream_password`. Update credentials together with such changes.
- The `Authorization` header is dropped on any redirect that changes scheme or host, and the outbound-address block list now also covers NAT64, 6to4, Teredo and reserved IPv4 ranges.
- Concurrent upstream fetches are bounded (16 at a time per server), and the upstream documents the proxy and group parse in memory (pypi, helm, nuget, cargo, OCI tag lists) share one concurrency gate.
- Maven, deb and rpm files without a published digest are no longer cached "forever" everywhere: `archetype-catalog.xml`, `.deb`/`.udeb` outside a `pool/` directory and `.rpm` outside a `Packages/` directory use `cache_ttl_seconds`, and an HTML `200` answer for a package path is refused with `502`. Already cached files keep their old expiry until evicted.

#### Organizations become projects

**Requires a Recreate upgrade.** Stop all old replicas before starting the new version; do not use a rolling upgrade. The migration renames tables the old binaries still query, so old and new replicas cannot run side by side.

Schema:

- Tables `organizations` -> `projects` and `organization_members` -> `project_members`; columns `org_id` -> `project_id` (repositories, members, audit log). New table `project_groups` (group grants on a project) and policy columns on `projects`.
- Audit actions for these objects are now `project.*`.

Role mapping of existing members: `admin` -> `maintainer`, `member` -> the project's old `member_role` (`read` -> `viewer`, `write` -> `developer`, `admin` -> `maintainer`). `owner` is unchanged. Where this raises access (a plain member whose old `member_role` was `admin` becomes `maintainer`, which can also delete) it is safe, because organizations could only be managed by global admins, so memberships were created by admins. `member_role` is removed from the API.

Project tokens (migration `026`): `auth_users` gains `kind` and `project_id`, `auth_tokens` gains `project_id`, `created_by` and `project_role`. Project tokens are not part of backups; reissue them after a restore.

Defaults for existing projects: hosted repositories only, all formats, repository name prefix `<slug>-`, at most 50 repositories, token TTL 365 days. These policies are stored now and enforced in later releases.

Breaking changes:

- **API.** `/api/v1/orgs*` is replaced by `/api/v1/projects*` (members and new `groups` routes included); the list key is `projects`. The project API is no longer global-admin only: project owners and maintainers manage their own project, see [Projects](../security/projects.md).
- **API.**
  - **Verb change:** updating a project is `PATCH /api/v1/projects/{project}` and changing a member's role is `PATCH /api/v1/projects/{project}/members/{user_id}`; `PUT` on those two routes is no longer accepted, so clients written against the earlier projects API (including pre-release builds) must switch.
  - Adding a member accepts `username` as well as `user_id`; `PUT`/`DELETE …/groups/{group}` takes a group id or exact name.
  - A caller who is not a member of a project gets `404` on its routes, the same as for an unknown project.
  - `GET /api/v1/projects` returns `my_role` per project and `can_create`, and a new setting `projects.self_create` (`OPENARTIFACT_PROJECTS_SELF_CREATE`, default off) lets any user create projects.
- **Repositories.** The `org` field of repository responses and of `POST`/`PATCH` bodies is now `project`.
- **CLI.** `oa org` is now `oa project` (new `groups`, `add-group`, `rm-group`; `add-member --role` takes `viewer|developer|maintainer|owner`, default `viewer`; `add-member` also takes `--username`; new `update` and `set-role`, both sending `PATCH`).
- **Audit log.** The `org_id` column/field is `project_id`.

Project quotas and cleanup defaults:

- **Quotas.** A project can carry a storage quota (`PUT /api/v1/projects/{project}/quota`, global admin only) over the total of its repositories. An upload must fit the repository's limit and the project's (`507`), and a repository limit above the project limit is refused (`400 validation_failed`). Counters are maintained only while a project limit is set; reconcile repairs drift. Projects start unlimited, so nothing changes until an admin sets a limit. See [project quotas](../repositories/cleanup-and-quotas.md#project-quotas).
- **Projects.** Transferring a repository moves its storage usage to the target project and fails with `409 project_quota_exceeded` when the target's quota cannot take it (usage counters were not moved before). `GET /api/v1/projects/{project}/usage` reports totals and a per-repository breakdown.
- **Cleanup.** Projects can define default cleanup policies (`/api/v1/projects/{project}/cleanup-policies`), applied to hosted repositories without an enabled policy of their own. See [project default cleanup policies](../repositories/cleanup-and-quotas.md#project-default-cleanup-policies).
- **Web UI.** Project page: new **Usage** section for all members; **Settings** gains the project quota (admin-editable) and the cleanup defaults.

Web UI and package listing:

- **API.** `GET /api/v1/repositories/{name}/packages` accepts `q` (case-insensitive substring of the package name or version, at most 200 characters; raw and proxy-cache repositories match the name only) and `sort` (`created`, the default, newest first, or `name`). Any other `sort` value is `400`.
- **Web UI.** The artifact browser pages, searches and sorts on the server, so repositories with more than 2000 packages are browsable in full (the grid view is paged too).
- **Web UI.** Package downloads stream to disk without buffering the file in the browser; a refused download (for example a quarantined artifact) shows an error message instead of replacing the page.
- **Web UI.** The Security pages and navigation are shown to administrators only (the scan endpoints already required the global `manage` permission). A failed session check no longer blanks the app: it opens the sign-in page with a notice and re-checks on the next navigation. Signing out keeps you signed in and shows an error when the server could not end the session.
- **Web UI.** Install commands quote a value only when it contains characters outside `A-Za-z0-9._@/+:=-`.

Backup archives written by older versions still restore: the old table names `organizations` and `organization_members` are accepted.

### 0.5.1

**What you must do**

- Nothing. There is no migration.

No migrations. Fixes a startup deadlock between replicas: a replica waiting for the migration lock could deadlock with one running a `CREATE INDEX CONCURRENTLY` migration (`deadlock detected`, `SQLSTATE 40P01`) and exit. Waiting replicas now poll the lock instead of blocking on it.

### 0.5.0

**What you must do**

- **Recreate upgrade:** stop every pre-0.5.0 replica before the new version starts.
- With Helm chart 0.1.4 or older, upgrade the chart to 0.2.0 or set `database.waitForDatabase=false`.
- Go module repositories on 0.4.1 or earlier leaked zips across repositories: read the security note and re-upload versions that could not be repaired.
- Scripts that delete repositories must send `?confirm=<name>`; `oa webhook create` no longer accepts `--secret`.
- The image has no shell. For debugging and custom CAs see [operating the shell-less image](installation.md#operating-the-shell-less-image).

> **Before upgrading a multi-replica deployment:** stop every pre-0.5.0 replica before the new version starts (Kubernetes: `strategy: Recreate`, or scale to 0 first). Migrations `018`, `019` and `022` change unique indexes and tables that older binaries write to, so old and new replicas cannot run side by side. The runtime image no longer contains a shell: with Helm chart 0.1.4 or older set `database.waitForDatabase=false` (the server waits for the database itself), or upgrade to chart 0.2.0.

> **Security: Go module repositories on 0.4.1 and earlier leak zips across repositories and projects.** Up to 0.4.1 the Go module upload stored every zip's database row without a digest, so all Go module versions of an instance shared one blob record that points at the **first** zip ever uploaded. Every `.zip` download in every Go repository, of any project, returned that one zip: a user who could read any Go repository could read the source of the first module published anywhere on the instance. **Upgrade, then check your Go repositories.**
>
> - Affected: every Go repository whose versions were uploaded on **0.4.1 or earlier**. Versions uploaded after the upgrade are not affected.
> - **Fail closed:** the new version answers `404` for any Go module zip whose blob has no valid sha256 and logs `refusing to serve go module zip ... re-upload the version or run the gomod repair` (repository, module, version). Nothing is served from the shared record any more, even if the repair below cannot fix a row.
> - **Automatic repair:** at every start a background task, run by one replica at a time (a database lock keeps it to one at a time), looks for Go versions (trashed ones included) that still point at such a record.
>   - If there are none it exits at once.
>   - Otherwise it recovers each real zip from the blob store (the zips of later uploads were stored under their true sha256 and never deleted), checks it (content matches its sha256, every entry under one `<module>@<version>/` prefix, its `go.mod` equals the stored one) and relinks the version to it.
>   - The shared record is then deleted from the database; its object is never deleted, because it is a real module's zip.
>   - A version that matches several different stored zips (for example two forks publishing the same module path and version) is **not** guessed: it stays unservable.
> - **Re-run on demand:** `openartifact -repair-gomod` runs one repair pass and exits (same configuration and environment as the server; `0` when everything was repaired, non-zero when versions remain). It prints a summary and lists every unrepairable `repository: module@version`; the same lines are logged as warnings at startup.
> - **Re-upload what could not be repaired.** Those versions keep answering `404`; delete them and `PUT` the zip again ([Go modules](../formats/go.md#publish)). On storage backends that cannot list objects (`oci`) only the zip of the shared record itself can be recovered, so all other affected versions must be re-uploaded.
> - **Backups taken on 0.4.1 or earlier:** their Go module records carry no zip digest, so restoring skips those versions (logged, and the restore reports as incomplete); re-upload them. Migration `021` adds a database check (`blobs_sha256_hex`) so a blob record without a 64-hex sha256 can no longer be written; it does not scan existing rows, so the repair can still replace them.
> - Treat the first module's source as having been disclosed to every user who could read any Go repository on the instance, and rotate anything sensitive in it.

Migration `016` runs automatically at first start (adds `repositories.presign_downloads` and the `presigned_uploads` table). Default behavior is unchanged: downloads still stream through the server until you opt in to presigned URLs ([storage](../operations/storage.md#presigned-urls)).

Migrations `017` and `018` run at first start: `017` adds the soft-delete columns (`deleted_at`, `deleted_by`) to the repository and per-format package tables and the per-repository `trash_retention_days` and `immutable_releases` settings; `018` turns the uniqueness constraints of those tables into partial unique indexes over live rows. Neither rewrites table data; see the locking notes in the table below. Behavior changes:

- **Image base.** The runtime image is now a shell-less hardened base (`dhi.io/static`, Debian 13): it has no `sh`, `wget`, `nc` or `apk`. It still runs as uid/gid 10001 with the binary at `/app/openartifact`; the health check is `openartifact -healthcheck` (a `GET` on `127.0.0.1:<configured port>/health`, exit 0 on 200).
- **Debugging and custom CAs.** See [operating the shell-less image](installation.md#operating-the-shell-less-image).
- **trivy / grype.** The `trivy` and `grype` vulnerability scanner backends need those static binaries; see [Scanner setup](../security/scanner-setup.md) (the Docker build argument `SCANNERS` bundles them), or use the default `osv` scanner.
- **Helm chart.** Chart `<= 0.1.4` runs a wait-for-database init container that needs `sh` and `nc` from this image and fails with the new image. Upgrade the chart, or set `database.waitForDatabase=false`: the server now waits itself, retrying the initial database connection with capped backoff for `DB_CONNECT_TIMEOUT` (`database.connectTimeout`, default `60s`, `0` fails immediately).
- **Database startup.** New `DB_CONNECT_TIMEOUT` / `database.connectTimeout`: the server retries the first database connection for up to this long (each wait is logged at info level) instead of exiting at once.
- **Security (Go).** Go module zips are served only when their blob has a real sha256 (`404` otherwise), and every blob upsert (all formats) rejects a sha256 that is not 64 lowercase hex characters. Versions published on 0.4.1 and earlier are repaired automatically at start, or with `openartifact -repair-gomod`; see the security note above.
- **Config.** `database.options` and `storage.options` now have env overrides, `DB_OPTIONS` and `STORAGE_OPTIONS` (comma-separated `key=value` pairs merged over YAML); `STORAGE_TYPE` is listed in `.env.example`.
- **Security (login).** The failed-login lockout is now per (username, client IP) instead of per username, so an attacker can no longer lock the real user out from another address.
- **Docker.** Pushing a manifest whose config or layer blobs are not stored in the repository now fails with `400 MANIFEST_BLOB_UNKNOWN` instead of storing a manifest that cannot be pulled.
- **Docker.**
  - Blob visibility is now per image: an image can only `GET`/`HEAD`/`DELETE`, mount from or reference in a manifest blobs that were pushed to it, mounted into it or referenced by one of its manifests, so an RBAC `path_pattern` limited to one image no longer reaches other images' layers in the same repository.
  - Migration `022` adds `docker_blob_images` and `docker_blobs.size_bytes` and links existing blobs through the manifests that reference them; images whose manifests are not indexed yet keep access to the repository's existing blobs until registry GC indexes them.
  - Clients that push an image sharing layers with a sibling image of the repository re-send those layers once (or mount them with `from=`).
  - Blob responses use the verified size and `Content-Type: application/octet-stream`.
- **Security (storage).** Every blob store (filesystem, S3/GCS, Azure, OCI) now verifies the `sha256` it is given against the streamed bytes before the object becomes visible and rejects a mismatch; an object that already exists is never overwritten. Docker upload sessions are serialised, so a `PATCH` racing the completing `PUT` can no longer change the stored bytes.
- **Docker.** The shared `blobs` row keeps the first writer's `media_type` and corrects a recorded size of `0`; Go `.mod` and Cargo blobs record their real size. A manifest push re-checks its blobs under the registry GC lock.
- **API.** `GET .../packages/{id}/delta` now also finds deb source packages and no longer scans the whole repository. MCP `list_ai_analyses` honors `license_concern`; MCP `search_artifacts` and REST search resolve readable repositories with one permission lookup. Removing a bundle item races safely with sealing (`409` if sealed). The OpenAPI spec documents the deb/rpm upload, delete, comps and delta routes and corrected schemas.
- **Config.** New opt-in keys `storage.presignDownloads`, `presignMinSize`, `presignEndpoint`, `presignUploadTtl`, `presignMaxPendingUploads` (default 20 outstanding uploads per user, `0` = unlimited; env `STORAGE_PRESIGN_*`). `presignTtl` (`STORAGE_S3_PRESIGN_TTL`) now takes effect: it is the lifetime of presigned download URLs, clamped to 1 m - 1 h. A negative `presignMinSize` stops startup.
- **Downloads.** With `presignDownloads` on (s3 and gcs backends), blob downloads of every format answer `307` with a presigned URL; metadata is still streamed. Per-repository override `presign_downloads` (`true`, `false`, `null` to inherit) on the repository API and in the repository Settings tab.
- **API.** New `POST /api/v1/repositories/{name}/uploads` and `POST /api/v1/repositories/{name}/uploads/{id}/complete` for presigned raw uploads (s3 and gcs backends; `501` elsewhere). RBAC treats them as repository write; only the creator or an admin can complete an upload, and `complete` is idempotent.
- **CLI.** `oa artifact upload --presigned` uploads a raw file straight to the object store; the server then reads it back to verify the sha256.
- **Metrics.** New counter `openartifact_blob_downloads_total{mode,reason}`.
- **Caveats.** Set `presignEndpoint` when `endpoint` is a cluster-internal address clients cannot reach. Clients must reach the object store host directly. The object store answers with `Content-Disposition: attachment; filename="..."`. ivy and sbt clients do not follow redirects across schemes: set `presign_downloads` to `false` on those repositories unless the store uses the same scheme. A worker removes abandoned presigned-upload staging objects; a bucket lifecycle rule expiring the `staging/` prefix after 1-2 days is recommended as defence in depth.
- **SSO (SAML).** The IdP metadata URL is fetched through the outbound-address check (1 MiB cap, 10 s timeout). Metadata URLs on private or loopback addresses need `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`.
- **SSO (SAML).** Signed responses or assertions with more than 1000 XML elements (large group lists) are accepted again; SAML now uses the `openartifact/saml` fork of crewjam/saml.
- **Migration locks.** `017` runs in one short transaction: metadata-only `ADD COLUMN` on `repositories` and the 17 per-format package tables, and the `audit_logs` action constraint re-created `NOT VALID` (no table scan; new actions are accepted immediately). It holds `ACCESS EXCLUSIVE` locks only for that moment, whatever the table sizes, and gives up (rolls back; the next start retries) if a lock is not granted within 10 s, rather than queueing every query behind a long-running one such as a backup.
- **Migration index builds.**
  - `018` runs without a transaction.
  - Per table it builds the live-row unique index and the `idx_<table>_deleted` index with `CREATE INDEX CONCURRENTLY` (reads and writes continue; the time is proportional to the table size, and instant on an empty database), then drops the old unique constraint (an `ACCESS EXCLUSIVE` lock for an instant, abandoned after 10 s and retried at the next start).
  - Uniqueness is enforced at every step.
  - It ends with `VALIDATE CONSTRAINT chk_audit_action`, which scans `audit_logs` under `SHARE UPDATE EXCLUSIVE` and does not block inserts.
  - The server serves requests only once the migrations are done (other replicas wait on the migration lock), so on a very large database run `./openartifact -migrate` ahead of the rollout ([migrating separately](#migrating-separately-from-the-rollout)).
  - A `018` that was interrupted or failed is safe to re-run: indexes left invalid by a cancelled build are dropped and rebuilt, finished steps are skipped.
  - Long transactions (a running `pg_dump`) delay `CREATE INDEX CONCURRENTLY`; schedule the upgrade outside the backup window.
- **Rolling upgrade.** Stop the old replicas before the new version migrates. Once `018` has dropped the old unique constraints, a previous version's upserts (`ON CONFLICT (...)` without the `WHERE deleted_at IS NULL` predicate) on raw, maven, nuget, docker manifests and docker tags fail with SQLSTATE `42P10`, and old binaries do not hide trashed rows. Between `017` and `018` the old constraints still hold, so a previous version keeps working.
- **Deletes.** Soft by default. Deleting an artifact, version, tag or repository moves it to the [trash](../operations/trash.md) for 7 days (`OPENARTIFACT_TRASH_RETENTION` / `trash.retentionDays`) instead of destroying it; a background purge removes it afterwards (`OPENARTIFACT_TRASH_PURGE_INTERVAL`, default `15m`). Set `OPENARTIFACT_TRASH_RETENTION=0` for the previous immediate behavior, or `trash_retention_days` per repository.
- **Repository delete.** `DELETE /api/v1/repository/{name}` needs a confirmation: `?confirm=<name>` or a JSON body `{"confirm":"<name>"}`, otherwise `400 confirmation_required`. The CLI takes `oa repo delete <name> --confirm <name>` (prompts on a terminal, fails without `--confirm` otherwise). Update scripts that delete repositories.
- **API.** New endpoints `GET /api/v1/trash`, `GET /api/v1/repositories/{name}/trash`, restore (`POST .../restore`) and purge (`DELETE /api/v1/trash/{kind}/{id}`); repository create/update/read gain `trash_retention_days` and `immutable_releases`.
- **Immutable releases.** New per-repository `immutable_releases` option (default off): deleting or overwriting a released version is `409` unless an admin passes `?force=true`. Cleanup policies never remove released versions of such repositories.
- **Webhooks and audit.** New events `artifact.restored`, `artifact.purged`, `repository.restored`, `repository.purged`. `artifact.deleted` and `repository.deleted` also fire for soft deletes. Review webhook subscriptions that treat `*.deleted` as "bytes are gone".
- **Quotas.** Soft-deleted bytes keep counting against a repository's quota (and the quota reconcile counts them) until the item is purged.
- **Repository names.** The name of a repository in the trash stays reserved: creating a repository with it is `409` until the old one is purged or restored.
- **Storage.** Blobs of trashed items are kept; disk usage drops only when the purge worker runs. [Docker GC](../formats/docker.md#garbage-collection) does not collect trashed manifests.
- **Backups.** Items in the trash are not included in backups (a backup holds live data only).
- **Repository names.** Creating a repository named `new`, `settings`, `trash`, `raw`, `maven`, `sbt` or `ivy` (case-insensitive) is `400 validation_failed`: they collide with web UI routes and isolated format URL namespaces. Existing repositories with those names are not touched (see [repositories](../repositories/hosted-proxy-group.md)).
- **Web UI.**
  - Deep links (reload, bookmark, new tab) now work for package pages whose name contains `/` (scoped npm, docker, go modules) and for `/repos/<name>/settings` (opens the repository's Configuration tab).
  - The package "Properties" tab shows stored properties.
  - Package pages and the security scan pickers look packages up on the server instead of loading at most 2000 rows.
  - Row and bulk delete buttons appear only for deb and rpm repositories (the only formats the server can delete by id). "Empty trash" shows and offers the repository's full trash count regardless of the kind filter.
  - The unused Notifications settings page was removed.
- **API.** `GET /api/v1/repositories/{name}/packages` accepts `package_name` (exact listed name) next to `format`.
- **CLI.** `oa webhook create` and `oa webhook repo create` no longer accept `--secret` (visible in `ps`); use `--secret-file FILE` (`-` for stdin) or `OA_WEBHOOK_SECRET`. `oa auth logout --revoke --username U --password-stdin` also revokes the saved server-side token. A corrupt `config.json` no longer blocks `oa auth login`, `help` and `version`. `oa import` resumes assets without a source SHA-256 (falls back to SHA-1, then size).
- **CLI.** New `oa trash list|restore|purge`; `oa repo create|update` accept `--trash-retention-days` and `--immutable-releases`.
- **Security (proxies).** `X-Forwarded-For` is read right to left and the first hop that is not in `trustedProxies` is the client IP (before: the leftmost entry, which a client could forge). Rate limits, the IP allowlist, login throttling and audit now see the real client. `X-Real-IP` is honored only when it is not itself a trusted proxy.
- **Security (IP allowlist).** `ipAllowlist` accepts bare IPs as well as CIDRs, and an unparsable entry now stops startup instead of silently disabling the allowlist.
- **Security (raw/artifact downloads).** All `/repos/...` responses carry `Content-Security-Policy: sandbox; default-src 'none'`, and HTML, SVG, XML and other actively rendered types are served with `Content-Disposition: attachment` (stored XSS fix). Browsers download instead of rendering such files.
- **Security (users).** A non-admin can no longer change their own `email` (`PATCH /api/v1/users/{id}` returns `403`); admins still can. This closes pre-claiming a victim's address to be linked by SSO `link_by_email`.
- **Security (CSRF).** Basic-token requests carrying `Sec-Fetch-Site: cross-site/same-site` or a foreign `Origin` now need the CSRF token like session requests. CLI clients are unaffected.
- **Sessions.** The session and CSRF cookies' `Max-Age` is the absolute session lifetime (30 days) instead of the 24 h idle window, so the sliding expiry works for active users.
- **Audit.** `PATCH` requests are audited like POST/PUT/DELETE.
- **SSO.** A new SSO user whose username already exists gets a suffixed username (`alice-1a2b3c`) instead of a permanent 500. OIDC discovery, JWKS and token requests now go through the outbound-address check; an IdP on a private address needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`. `POST /api/v1/admin/sso-providers/{slug}/test` returns a fixed failure message (details are in the server log).
- **SSRF.** The cloud metadata addresses `168.63.129.16` and `100.100.100.200`, and `0.0.0.0/8`, are always blocked, even with `ALLOW_PRIVATE_UPSTREAMS`.
- **Webhooks.** Queued and retried deliveries of a disabled webhook are dropped (marked `failed`) instead of being sent; `webhook.test` is unaffected.
- **Caching.** Delta downloads (`.../packages/{id}/delta`) are `Cache-Control: private, no-cache` unless an anonymous read of a public repository.
- **Docker login.** `GET /v2/` (the registry ping behind `docker login`) now succeeds for any authenticated user, including users whose only grants are scoped to specific repositories (it was `403`). It stays `401` for anonymous callers. (AUTH-2)
- **Docker tags.** `GET /v2/<name>/tags/list` is paginated: `n` (default 100, at most 1000) and `last`, with a `Link: <...>; rel="next"` header when more tags exist. Clients that follow `Link` (docker, skopeo, crane) see no change; scripts reading the raw JSON now get at most 100 tags per call. Invalid `n` is `400 PAGINATION_NUMBER_INVALID`. (FMTA-2)
- **Docker upload.** Manifest `PUT` bodies over 4 MiB are rejected with `413 SIZE_INVALID`. Chunk `PATCH`/`PUT` now verify the staged file against the recorded offset instead of appending to stray bytes. (FMTA-13, FMTA-11)
- **Docker upload sweep.** Abandoned blob-upload sessions and their staged files are removed after `workers.dockerUploadTtl` (`OPENARTIFACT_DOCKER_UPLOAD_TTL`, default `24h`, `0` disables); staging directory `workers.dockerUploadDir` (`OPENARTIFACT_DOCKER_UPLOAD_DIR`, default `/tmp/openartifact/docker-uploads`). (FMTA-12)
- **npm.** `npm deprecate` now works: a publish request that changes only `deprecated` on existing versions updates the stored version (an empty message un-deprecates). dist-tag changes now refresh the packument ETag immediately, and dist-tag `PUT` bodies over 1 KiB are rejected. (FMTA-3, FMTA-4, FMTA-13)
- **npm.** In an npm repository, packages named `charts`, `index.yaml`, `config.json` or `public.key` are reachable again (they were shadowed by the helm, cargo, rpm and deb routes). (FMTA-14)
- **Maven.** `foo-1.0-SNAPSHOT.<ext>` and `foo-1.0-SNAPSHOT-<classifier>.<ext>` resolve to the newest build of that exact file (they could return the wrong classifier or extension). `HEAD` now answers like `GET`: snapshot names, metadata, checksums, quarantine and a real `Content-Length`. (FMTA-5, FMTA-6)
- **PyPI.** Package names use full PEP 503 normalization (runs of `-_.` collapse to one `-`); uploads with an empty name or version, or a filename that does not belong to the declared name and version, are `400`. Files are resolved by filename, and a filename shared by several packages is `409` on delete. Rows stored by older versions with a run of `-` remain reachable. (FMTA-7, FMTA-8, FMTA-9)
- **Raw.** Listing a directory (`GET /repos/<repo>/dir/`) returns only paths under `dir/`, no longer siblings such as `dir-old/`. (FMTA-10)
- **Storage (Azure).** Blob uploads sign every `x-ms-*` header sent: metadata (such as `repo_id`, `content-type`) no longer causes `403 AuthenticationFailed`, metadata names are sanitized to Azure identifiers (`content-type` becomes `content_type`), and empty blobs upload. Proxy caching and rpm/deb metadata on Azure now work. (STOR-2)
- **Storage (filesystem).** At startup, `blob-upload-*.tmp` files older than 1 h left in the storage directory by a crashed upload are removed. (STOR-11)
- **Proxy repositories.** A proxy repository keeps at most 10 000 live negative (404) cache entries; further missing paths are not negative-cached (each is fetched from upstream again). (STOR-10)
- **Operations.** The auth cache (`DB_AUTH_CACHE_TTL_MS`) can serve a trashed repository on other replicas for up to the TTL; documented in [trash](../operations/trash.md#multiple-replicas-and-the-auth-cache).
- **Uploads.** Helm chart and npm tarball scans stop after 1 GiB of decompressed data. (FMTA-13)
- **Backups.** `full` backups of S3 and Azure stores now contain the blobs (the S3 listing returned object keys, so the archive held none); the OCI backend cannot enumerate blobs and a `full` backup on it now fails explicitly. Go module repositories and the members of group repositories are now part of a backup, and a restore regenerates rpm, deb and maven metadata. A failed table export or archive write now fails the backup job instead of yielding an incomplete archive.
- **Storage.** Azure and OCI blob backends no longer cut transfers off after 30 s (large blobs); dial, TLS and response-header timeouts still apply. The orphan blob scan is windowed and cursor-based. Maven `maven-metadata.xml` blobs replaced by a regeneration, or left behind by a deleted or purged repository, are now freed.
- **Cleanup policies.** A policy run that removed rpm or deb packages now refreshes the repository's repodata or `dists/` index; background workers survive a panic in one pass instead of stopping.
- **Proxy cache.** A close-delimited upstream response (no `Content-Length`, not chunked) of an immutable file is cached with the repository TTL instead of forever.
- **Presigned uploads.** The pending-upload cap (`presignMaxPendingUploads`) is now enforced atomically; completing an upload that already expired no longer deletes its staging object while another complete is still verifying it (`409` instead).
- **Groups and listings.** Group members with equal priority resolve in a stable order; updating a repository together with its `member_repos` is one transaction. Repository, bundle and policy listings have a stable tie-breaker.
- **Config.** New `workers.webhookDeliveryRetentionDays` (`OPENARTIFACT_WEBHOOK_DELIVERY_RETENTION_DAYS`, default 30, `0` keeps everything): finished webhook deliveries older than that are deleted hourly. Migration `020` adds the `webhook_deliveries` indexes (built concurrently).
- **Cargo.** Downloading a yanked version now answers `200` with the `.crate` instead of `410`: yank only sets `"yanked": true` in the index, so lockfiles that pin the version keep building ([Cargo](../formats/cargo.md#yank-and-unyank)).
- **Cargo.** Crate names are matched case-insensitively (index, download, yank, unyank), as cargo lowercases them in URLs. Publishing a name that differs from an existing crate only in case is `409`.
- **Cargo.** `GET /api/v1/crates` returns one entry per crate (highest non-yanked stable `max_version`, summed `downloads`) and `meta.total` counts matching crates, not returned entries.
- **Cargo.** `config.json` of a private repository carries `"auth-required": true`, and is now also served at `/index/config.json`, where cargo looks for it. Before, `cargo` could not read it from a sparse index URL.
- **Cargo.** Publish validates `name` (letters, digits, `-`, `_`, at most 64, not starting with a digit or `-`) and `vers` (full SemVer 2.0, at most 100 characters) with `400`; a version that already exists is `409` (was `500`), decided before the crate body is read. The declared crate length is no longer allocated up front.
- **Go modules.** `@v/list` and `@latest` rank versions by SemVer precedence instead of as strings (`v1.10.0` above `v1.9.0`); `@latest` is the highest release, falling back to the highest pre-release only when there is no release ([Go modules](../formats/go.md#version-ordering)).
- **Go modules.** The version in the URL is case-decoded (`!r!c` = `RC`) like the module path, on upload and on every GET; versions are stored and listed in plain form. Rows stored earlier under an encoded form (a version with uppercase letters) are unreachable until uploaded again.
- **Go modules.** Upload requires a canonical version (`vMAJOR.MINOR.PATCH[-pre][+incompatible]`), the module's `go.mod` at `<module>@<version>/go.mod` in the zip (as `go mod` and `golang.org/x/mod/zip` produce it) and a `module` line equal to the URL's module path, else `400`. Zips whose `go.mod` sat under a shortened prefix, or whose module line named another module, are no longer accepted.
- **Go modules.** Every module version now keeps its own zip. Uploads before this release stored the zip's blob without its digest, so all zips of an instance resolved to the first one ever uploaded and `go get` of any other version failed with `unexpected file`. Those versions cannot be repaired from the stored rows: upload them again (delete the old version, or use a new version number).
- **GPG signing.**
  - `Release.gpg` (Debian) and `repodata/repomd.xml.asc` (RPM) were armored twice, so `gpgv`, `gpg --verify` and dnf `repo_gpgcheck=1` rejected them (apt only worked through `InRelease`); they are now standard ASCII-armored detached signatures.
  - Migration `019` flags every RPM repository for regeneration at startup, which rewrites `repomd.xml.asc`; a Debian repository gets a valid `Release.gpg` the next time its indexes are regenerated (any upload or delete).
  - `repo_gpgcheck=0` and `[trusted=yes]` workarounds can be dropped ([RPM](../formats/rpm.md#signing), [Debian](../formats/debian.md#signing)).
- **RPM.** `primary.xml` now carries each package's real installed and archive size (they were `0`); packages stored earlier are re-read from storage during the startup regeneration, which also corrects the `installed_size` and `archive_size` columns.
- **RPM upload.** Headers are bounded: more than 65535 index entries or a dependency list over 100000 entries is `400 invalid rpm package`, and a file list over 100000 files or 16 MiB of path strings is stored truncated (`filelists.xml` lists a prefix) instead of exhausting memory ([RPM](../formats/rpm.md#publish)).
- **RubyGems push.** A gem whose `metadata.gz` is a Marshal stream nested deeper than 64 levels no longer crashes the server (a fatal stack overflow); it is treated as unparseable metadata ([RubyGems](../formats/rubygems.md#push-validation)).
- **Debian metadata.** Regeneration deletes a superseded index blob only after re-checking, under the per-blob lock, that no repository's metadata and no package references it, and re-stores any blob a concurrent regeneration removed, so identical indexes shared by several repositories no longer end up as rows without an object (HTTP 500 on `apt update`).
- **NuGet restore.** `GET /v3/package/<id>/index.json` (the PackageBaseAddress version list) is served and the `.nuspec` of a version is downloadable at `/v3/package/<id>/<version>/<id>.nuspec`. Before, `dotnet restore` could not resolve any package from the feed ([NuGet](../formats/nuget.md#service-index)).
- **NuGet versions.** Versions are stored, listed and matched in NuGet's normalized lower-case form (`1.0.0.0` and `1.0` are `1.0.0`, `2.0-Beta+abc` is `2.0.0-beta`); URLs accept any spelling. A nuspec with an invalid version is `400 invalid package`. Migration `019` rewrites the stored versions. A live row whose normalized form is already taken by another live version of the same package keeps its old spelling (as does all but the oldest of several that normalize alike) and is not reachable at the normalized URL: delete it or push it again ([NuGet](../formats/nuget.md#versions)).
- **NuGet push.** Pushing an id and version that already exist is `409` (was `201` while the stored package kept the old content and the new blob stayed in storage unreferenced); `dotnet nuget push --skip-duplicate` skips it. Delete the version first to publish it again.
- **NuGet registration.** Registration pages carry `@id`, `lower` and `upper`, items carry `@id` and `catalogEntry.@id`, `catalogEntry.listed` and `published`; versions are ordered by SemVer instead of by upload time; new leaf route `GET /v3/registration/<id>/<version>.json`.
- **NuGet search.** `/v3/query` returns one entry per package with a `versions` array (`@id`, `version`, `downloads`), the latest stable version (else the highest prerelease) as `version`, and summed `totalDownloads`; `totalHits`, `skip` and `take` count packages, not versions. The `packageUrl` field is gone from entries. Autocomplete lists each id once.
- **Conda names.** Package names containing `-` (`scikit-learn-1.0-py39_0.tar.bz2`) are parsed from the right (build = last part, version = the one before, name = the rest) on upload, download and delete; they were split at the first two hyphens and stored as name `scikit`, version `learn`. Migration `019` re-splits rows stored that way, so they appear under their real name and download under the file name repodata always listed ([Conda](../formats/conda.md#publish)).
- **Conda `.conda`.** `.conda` files are listed under `packages.conda` and served under their own name (they were advertised as `.tar.bz2` under `packages`, which conda could not unpack); the `.tar.bz2` and the `.conda` of one build can both be uploaded. Rows stored before `019` are all `.tar.bz2`, including files uploaded with a `.conda` name: delete and upload those again. Uploading a file that already exists is `409` (was a `500`).
- **Conda repodata.** Entries carry `build_number`, `subdir`, `md5`, `timestamp`, the real `depends` and, when the package declares them, `constrains`, `license`, `license_family`, `noarch`, `arch`, `platform`, `features` and `track_features`, read from `info/index.json` at upload. Packages stored before `019` keep an empty `depends`, build number `0` and no `md5` or `timestamp` until uploaded again, so conda cannot resolve their dependencies ([Conda](../formats/conda.md#repodatajson)).
- **Conda upload.** Reading `info/index.json` for the license policy is bounded: at most 256 MiB of the decompressed archive and 100000 archive entries, so a decompression bomb cannot exhaust CPU or memory. A package whose index lies beyond that, or cannot be read, is accepted without license, dependencies and timestamp.
- **Migration `019` (nuget, conda).**
  - One short transaction: metadata-only `ADD COLUMN` on `conda_packages` (`extension`, `build_number`, `md5`, `timestamp_ms`, `index_extra`), a bounded `UPDATE` of `nuget_packages.version` and of the `conda_packages` rows with a hyphenated name, and a `NOT VALID` extension check.
  - The no-transaction part `019_formats_b_indexes` builds the new live-row unique index of `conda_packages` (now including `extension`) with `CREATE INDEX CONCURRENTLY` before dropping `conda_packages_live_coords_key`, then validates the check.
  - A previous version's `ON CONFLICT` upserts on `conda_packages` fail after `019`: stop old replicas first.
- **Conan upload.** Every file of a recipe revision and of a package revision is stored under its own name (`conanfile.py`, `conan_export.tgz`, `conan_sources.tgz`, `conanmanifest.txt`, `conan_package.tgz`, `conaninfo.txt`, ...). Before, the second file of a recipe hit a unique constraint and `conan upload` failed with `500`. Download serves the file named in the URL with its real size, the file listing reports real sizes, and the recipe and package revisions in the URL are honored instead of being collapsed into revision `0` ([Conan](../formats/conan.md)).
- **Conan protocol.** New endpoints: `GET /v1/ping` and `/v2/ping` (`X-Conan-Server-Capabilities: revisions`), `users/authenticate` and `users/check_credentials`, `.../latest` and `.../revisions` for recipes and packages, `HEAD` on file URLs, and the `DELETE` forms for a recipe, a recipe revision, the packages of a revision and one package revision (all answer `200`). A revision is listed once its `conanmanifest.txt` is stored, and a package upload needs its recipe revision to be published (`404` otherwise).
- **Conan overwrite.** Uploading the same bytes again is an idempotent `201`; different bytes replace the file. With `immutable_releases` on, a different upload over an existing file and every delete is `409` (every Conan version is a release).
- **Conan data.** Migration `019` adds `package_id`, `package_revision` and `filename` to `conan_packages`. Packages stored by earlier releases have no file names and are not offered to Conan clients: upload them again with `conan upload "*" -r REPO --confirm`. They remain in the UI listing and can be removed with `DELETE /v2/conans/<name>/<version>/<user>/<channel>`. The UI listing and search show one entry per recipe revision, and with the trash on, each deleted file is its own trash item.
- **Migration `019` (conan).** Metadata-only `ADD COLUMN` (constant defaults, no rewrite) on `conan_packages` inside the short transaction. The no-transaction part builds the new per-file live-row unique index with `CREATE INDEX CONCURRENTLY` before dropping `conan_packages_live_coords_key`, so uniqueness holds throughout. A previous version keeps working against the new schema as it did before (its rows get an empty file name).
- **ivy and sbt probes.** `HEAD` on a file is answered (status, `Content-Length`, no body); it was `405`, so resolvers that probe with `HEAD` before fetching could not see the file.
- **ivy and sbt publish.** Publishing a file that exists replaces it (same bytes: idempotent `201`) instead of failing with `500`. With `immutable_releases` on, a different upload over a release version is `409`; `-SNAPSHOT` versions stay mutable.
- **ivy and sbt layout.** Maven-style paths with a multi-segment group (`com/example/lib/1.0/lib-1.0.jar`) are stored as group `com.example`, module `lib`, version `1.0` (they were split as org `com`, module `example`, revision `lib`, so the immutable-release check saw the wrong version). A dotted first segment (`com.example/...`) is the same group. Files published earlier under the mis-split coordinates are still served and deletable at their URL; publish them again to move them to the right coordinates ([Ivy and sbt](../formats/ivy-sbt.md#routes-and-layout)).
- **PyPI.** `info.version` in `/pypi/<pkg>/json` is the highest version by PEP 440 order, not by string order (`10.0.0` above `9.0.0`).
- **Raw.** Concurrent first uploads to one path of an `immutable_releases` repository: the loser now gets `409` instead of silently overwriting.
- **Cargo.** A private repository's `401` carries `WWW-Authenticate: Cargo login_url="<baseUrl>/login"`, so cargo sends its token for the index and downloads.
- **RubyGems.** `gem yank --platform` yanks only that platform; `/api/v1/search` with an empty or `*` query lists all gems (capped at 1000).
- **Debian.** Pool downloads accept percent-encoded file names (`libstdc%2b%2b6_...deb`).
- **RPM.** `primary.xml` `<time file=>` is the upload time (`build=` stays the RPM build time) and `<location href>` is percent-encoded. Uploading another epoch of an N-V-R.A already stored (same file name) is rejected with `409`.

There is deliberately no `OPENARTIFACT_REPO_DELETE_DELAY`: the trash window is the deletion delay.

### 0.4.1

**What you must do**

- If your AI endpoint is on a private or loopback address (for example a local Ollama), set `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`.

Security fixes; no migrations. Behavior changes:

- **AI analysis.** Endpoints on private or loopback addresses (e.g. a local Ollama) need `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`.
- **Cargo publish.** Declared metadata over 1 MiB or crate over 128 MiB is rejected with 413.
- **SSO.** Login redirects accept only same-origin relative paths; OIDC state and session cookies are `Secure` under TLS or an https base URL.
- **Group repositories.** Member content is served with `X-Content-Type-Options: nosniff`, defaulting to `application/octet-stream`.

### 0.4.0

**What you must do**

- Review configured webhooks before upgrading: deliveries now actually happen.
- Update scripts that wrote to group repositories (now `405`) or used `oa user create --admin` and `oa license delete` (removed).

Migrations `008`–`015` run at first start (RPM repositories regenerate their metadata once; the first Docker GC run backfills manifest references). Behavior changes:

- **Webhooks.** Deliveries actually happen now (they silently failed before). Review configured webhooks before upgrading.
- **Search API.** `repositories` is now `{name, format, description}` matched on repository names; version-less packages stay in `packages`.
- **RPM upload API.** Response fields are snake_case and include `id`.
- **Group repositories.** Writes return 405 (they used to go to the first hosted member). Proxy/group repos for formats other than maven, deb, rpm and raw are rejected at creation.
- **Docker.** Image names may contain `/`; the first path segment is the repository, the rest the image. Untagged manifests are garbage-collected after 24 h (`OPENARTIFACT_DOCKER_GC_GRACE_PERIOD`).
- **Licenses.** `block` policies are enforced: uploads with a denied license get 403 and late-detected licenses quarantine the artifact.
- **Scans.** A scanner failure is reported as `failed`/`partial`, no longer as a clean `completed`.
- **Organizations.** Organization membership granted access to the organization's repositories (since renamed to projects).
- **Audit API.** Keyset paging (`cursor`, `has_more`); `total` may be an estimate (`total_exact`).
- **CLI.** `oa search --format json` prints `{repositories, results}`; `storage create/update` take `--config-file`; `user create --admin` and `license delete` are removed.
- **Startup.** Failures exit with status 1 (was 0).
- **Web UI (trash).** A repository's Trash page is no longer admin-only: users with the repository-scoped `delete` permission can open it and restore items, and `Empty trash` is offered to users with `manage` on the repository (the API already enforced both). The global Trash page and Purge now stay admin only.
- **API.** `GET /api/v1/repository/{name}` now returns `permissions` (`write`, `delete`, `manage`: the caller's effective repository-scoped permissions); list responses do not.
- **Web UI.** Quota tab: a repository with only a `max_artifact_count` quota is shown as configured, with the count usage. Shared button, switch and confirm dialog components (focus trap, Escape) replace the hand-rolled variants; form controls and switch tracks use a stronger border (3:1 contrast); colours and font sizes come from theme tokens.

## Data stored by older releases, by format

Some formats changed how they store data. This section lists what to do when a repository was filled by an older release. Format pages describe only the current behaviour.

### Conan

- **Stores from 0.13 or older.** Older releases kept one record per recipe under revision `0` and could not serve every file a Conan client uploads. Upload the recipes again: `conan upload "*" -r REPO --confirm`.
- **Before 0.5.0.** The second file of a recipe failed with `500`. Several files per recipe and per package work since 0.5.0. No action is needed.

### Conda

- **Package names split wrongly.** Older releases split an uploaded file name at the first two hyphens, so `scikit-learn-1.0-py39_0.tar.bz2` was stored as name `scikit`, version `learn`. Current releases split from the right. If you still see such rows, delete and upload those packages again.
- **Missing repodata fields.** Packages stored before `info/index.json` was read have empty `depends`, build number `0`, no `md5` or `timestamp`, and are listed as `.tar.bz2` even if they were uploaded as `.conda` files. Delete and upload them again to get full repodata entries.

### Debian

Before 0.5.0 `Release.gpg` was ASCII-armored twice and only `InRelease` was usable. It is a standard detached signature now, rewritten the next time the repository's indexes are regenerated. Trigger one upload or delete in an older repository to refresh it.

### Docker

- **Blob links per image.** Blobs that existed before per-image links stay visible to the images whose manifests reference them. A blob no manifest references yet stays visible to every image of its repository until an image claims it. No action is needed.
- **Garbage collection index.** Manifests pushed before registry garbage collection existed, or restored from a backup, are indexed on the first run, which reads each manifest body once. Old unreferenced layers become collectable one grace period later.

### Go

- **Case-encoded versions.** An uppercase version uploaded as `v1.0.0-!r!c1` was stored with the `!`. It is no longer reachable. Upload it again under the same URL; the server stores the decoded `v1.0.0-RC1`.
- **Storage backend `oci`.** The shared-zip repair of 0.4.1 finds orphaned zips by listing the blob store, which the OCI specification cannot do per repository. On `oci` only the zip of the shared record is recovered. Upload the other affected versions again. See [0.5.0](#050).

### Ivy and sbt

Files published by earlier releases under a multi-segment group were stored under mis-split coordinates (organisation `com`, module `example`, and so on). They are still served by `GET` and `HEAD` and removed by `DELETE` at their old URL. Publish the files again to create records under the correct coordinates, then delete the old records.

### RPM

`primary.xml` now lists each package's installed size and archive size. Packages uploaded by earlier releases are re-read from storage the first time their repository's metadata is regenerated. The server flags repositories for regeneration on the first start after the upgrade, so no new upload is needed.
