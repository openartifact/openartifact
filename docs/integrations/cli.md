<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# CLI (`oa`)

Use `oa` to manage OpenArtifact from a terminal or a CI job: repositories, users, tokens, scans, webhooks, backups, declarative configuration from manifests (`oa apply`) and the Nexus/Artifactory importer. It is a single-binary client for the [REST API](api.md).

## Install

```sh
make build-cli          # builds bin/oa
go build -o bin/oa ./cmd/oa
```

Release archives are named `oa_<version>_<os>_<arch>` and exist for linux, darwin and windows (amd64, arm64). Native `deb` and `rpm` packages install `oa` with its completions on Debian 12/13, Fedora, RHEL, CentOS and openSUSE; see [installation](../getting-started/installation.md#native-packages-deb-and-rpm). Source: [`internal/oacli`](../../internal/oacli).

```sh
oa version              # prints "oa version <version>" ("dev" for an untagged build); also oa --version
oa help                 # full command list (also: oa --help); oa help COMMAND = oa COMMAND --help
```

## Server, token and config file

| Setting | Flag | Env | Default |
|---|---|---|---|
| Server URL | `--server URL` | `OA_SERVER` | value saved by `oa auth login`, else `http://localhost:8080` |
| API token | `--token TOKEN` | `OA_TOKEN` | value saved by `oa auth login`, used only when the server is the saved one |
| Output format | `--format table\|json` | n/a | `table` |

Precedence: flag, then environment variable, then the config file. The global flags go anywhere on the command line (`oa --format json repo list` and `oa repo list --format json` are the same), except where the command has a flag of that name itself (see [Flags](#flags)).

The config file is `~/.config/oa/config.json` on every OS (it does not follow `XDG_CONFIG_HOME` or the platform config dir). It holds `{"server": "...", "token": "..."}`. The directory is created with mode `0700` and the file is written atomically with mode `0600`.

Help: `-h` or `--help` anywhere after the command (`oa repo create --help`) prints the usage of that command and exits 0 without contacting the server. `oa` on its own, or a command group without a subcommand (`oa repo`), prints the help to stderr and exits 1.

### Flags

`oa` follows the GNU convention (it is built on [cobra](https://github.com/spf13/cobra) and pflag):

- **Long flags take two dashes**: `--format json`, `--confirm NAME`. A long flag with one dash is an error, not a guess: `oa repo list -format json` fails with `unknown flag -format: did you mean --format?` (exit 1, no request).
- **One-letter flags** exist only for `-h` (help); `-f` (`--file`) and `-R` (`--recursive`) on `apply` and `diff`; `-o` (`--output`) on `apply`, `diff`, `export` and `audit export`; `-r` (`--repo`) on `trash`, `bundle add` and `search`; and `-y` (`--yes`) on `trash purge`. Every other flag is long only.
- **Flags may come before or after the arguments** (`oa upload --flat repo f.bin` and `oa upload repo f.bin --flat`). Values can be given as `--flag value` or `--flag=value`.
- **A name, id or path argument that starts with `-` is refused** as a probable misplaced flag, before any request. Names starting with `-` (old repositories created before names had to start with a letter or digit): put them after `--`, which ends flag parsing, so `oa repo show -- -legacy2` and `oa repo delete --confirm -legacy2 -- -legacy2` work; flags go before the `--`.
- **Too many or too few arguments** is a usage error (exit 1) that names the expected arguments; extra arguments are never ignored.
- A flag the command does not know is an error (exit 1) with a suggestion when a close flag exists, and so is a `--format` other than `table` or `json`.
- `repo create`, `sbom generate`, `vex get` and `audit export` have a `--format` of their own (repository, SBOM, VEX or export format) and `auth login` has its own `--server`: after the command name the flag belongs to the command. To also choose the output format, put the global flag before the command: `oa --format json repo create r --format npm`.
- `oa search` takes its flags before or after the query.

`oa upload` reports the server's own text for a `409` (for example `artifact already exists`); `oa cleanup create` always sends `enabled` (default true); `oa vuln|secret quarantine ... --release[=false]` takes the bool form; `oa trash list --kind` with an unknown kind is an error (`400`); `oa audit export -o /dev/null` (or any device/pipe) writes directly; `oa vuln scan` prints `started; still running` when the server has only queued the scan.

Output: `--format json` prints indented JSON; anything else prints aligned tables. Errors go to stderr as `Error (<status>): <message>` and the exit code is 1. HTTP redirects that downgrade https to http are refused, and credentials are stripped when a redirect leaves the original host. A command that changes something on the server follows only a `307` or `308` to the same host, and only when it can send the request body again; any other redirect fails and names the address to configure. So give `--server` (or `OA_SERVER`) the URL the server is reached at, for example `https://` when a proxy redirects plain http.

## Login

```sh
oa auth login --server http://localhost:8080      # prompts for username and password (no echo)
oa auth whoami
oa auth logout                                    # clears the saved token locally
printf '%s\n' "$PW" | oa auth logout --revoke --username alice --password-stdin   # also revokes it on the server
```

Passwords are never accepted on the command line (`--password` is rejected). Non-interactive:

```sh
printf '%s\n' "$PW" | oa auth login --username alice --password-stdin
```

How `oa auth login` works:

1. Leave the username blank to paste an existing API token instead.
2. Otherwise the CLI signs in with `POST /api/v1/auth/login` on a temporary cookie session. The password is not stored.
3. If the account must change its password (bootstrap `admin`, reset account), the CLI asks for a new one first (with `--password-stdin`: the second stdin line) and signs in again.
4. It creates an `access` API token named `oa-cli` (`POST /api/v1/auth/tokens`), and saves server and token to the config file.

`oa auth logout` clears the local token and prints the server-side token id. The `oa-cli` token stays valid on the server unless you revoke it:

- Pass `--revoke --username U --password-stdin`. This needs a login saved by `oa auth login`.
- Or revoke it in the UI under **Settings > Access tokens**.

API tokens cannot revoke tokens, which is why a password is needed. `oa auth login` rewrites a corrupt `~/.config/oa/config.json`; `help` and `version` ignore it.

Webhook secrets are read from `--secret-file FILE` (`-` for stdin) or `OA_WEBHOOK_SECRET`, never from argv.

For CI, skip login: create a token in the UI and set `OA_SERVER` / `OA_TOKEN`. See [authentication](../security/authentication.md) for token kinds and scopes.

## Shell completion

`oa completion bash|zsh|fish|powershell` prints a completion script. It completes commands, subcommands and flags, the values of flags with a fixed set (`--format`, `--kind`, `--scanner`, `--unit`, ...), file names for path arguments, and, from the server, the names of repositories, projects, groups, webhooks, storage backends, backups, GPG keys and API tokens.

| Shell | Load in the current shell | Install for every session |
|---|---|---|
| bash (needs `bash-completion`) | `source <(oa completion bash)` | `oa completion bash > ~/.local/share/bash-completion/completions/oa` (one user), or `oa completion bash \| sudo tee /etc/bash_completion.d/oa` (Linux, all users), or `oa completion bash > "$(brew --prefix)/etc/bash_completion.d/oa"` (macOS with Homebrew) |
| zsh | `source <(oa completion zsh)` | `oa completion zsh > "${fpath[1]}/_oa"` (Linux) or `oa completion zsh > "$(brew --prefix)/share/zsh/site-functions/_oa"` (macOS with Homebrew); enable completion once with `autoload -U compinit; compinit` in `~/.zshrc` |
| fish | `oa completion fish \| source` | `oa completion fish > ~/.config/fish/completions/oa.fish` |
| PowerShell | `oa completion powershell \| Out-String \| Invoke-Expression` | add that line to your profile (`$PROFILE`) |

Start a new shell after installing. `--no-descriptions` leaves the descriptions out of the suggestions. The release archives of `oa` carry the generated scripts in `completions/` (`oa.bash`, `_oa`, `oa.fish`, `oa.ps1`), so a package or an install script can copy them without running `oa`.

Names from the server use the same server and token as the command (`--server`, `--token`, `OA_SERVER`, `OA_TOKEN`, then the config file, so a signed-in `oa` completes without further setup). They are best effort: a request takes at most about two seconds, and when the server does not answer, rejects the token, or no token is configured, nothing is suggested. Completion never prompts, never writes anything and never prints the token. Repository names are listed up to 500 entries.


## Commands

Commands marked *admin* need the global `manage` permission. IDs are the values shown by the matching `list`/`show` command.

| Command | Subcommands and key flags |
|---|---|
| `auth` | `login [--server URL] [--username U] [--password-stdin]`, `logout`, `whoami`, `passwd [--password-stdin]` (stdin: current password, then new, one per line), `token list`, `token create --name N [--kind access\|deploy] [--username U] [--password-stdin]`, `token revoke <id> [--username U] [--password-stdin]` |
| `repo` | `list`, `create <name> --format FMT [--description D] [--public] [--trash-retention-days N] [--immutable-releases] [--sign-packages] [--allow-full-unpublish]` (`--format` is required; the error lists the formats), `show <name>`, `update <name> [--description D] [--public[=false]] [--trash-retention-days N\|default] [--immutable-releases[=false]] [--sign-packages[=false]] [--allow-full-unpublish[=false]] [--merge-proxy-versions[=false]] [--login-challenge[=false]]` (only the flags you pass are sent; `--sign-packages` is for hosted rpm repositories; `--allow-full-unpublish` is for hosted npm repositories; `--merge-proxy-versions` is for group repositories and administrators only), `delete <name> --confirm <name>` (see [Deleting a repository](#deleting-a-repository)), `gc <name> [--dry-run] [--grace 24h] [--yes]` (see [Docker garbage collection](#docker-garbage-collection)), `packages <name>`, `members <name>` (the member repositories of a group repository) |
| `trash` | `list [--repo NAME] [--kind K]`, `restore <kind> <id> [--repo NAME]`, `purge <kind> <id> [--yes]`, `purge [--repo NAME] --all [--yes]` (see [Trash](#trash)) |
| `artifact` | `list <repo>`, `upload <repo> <file>`, `delete <repo> <id>` (moved to the [trash](../operations/trash.md) unless the repository retention is 0), `dependents <repo> <id> [--version V] [--paths]` (Maven: [who declares a dependency on a package](../formats/maven.md#dependents)) |
| `search` | `[--repo R] [--fmt F] [--limit N] <query>` (default limit 50; put flags before the query) |
| `user` *admin* | `list`, `create --username U --email E [--password-stdin] [--full-name N]`, `show <id>`, `update <id> [--email E] [--full-name N] [--disabled[=false]]`, `delete <id>` |
| `group` *admin* | `list`, `create <name> [--description D]`, `show <id>`, `delete <id>`, `members <id>`, `add-member <id> <user-id>`, `rm-member <id> <user-id>` |
| `project` | `list`, `create <name>`, `show <name>`, `update <name>`, `delete <name>`, `members <name>`, `add-member`, `set-role`, `rm-member`, `groups <name>`, `add-group`, `rm-group`; flags in [Project commands](#project-commands) |
| `token` *admin* | `list` (all tokens), `revoke <id>` |
| `gpg` *admin* | `list`, `import --key <armored-file\|-> [--name N] [--passphrase-stdin] [--activate\|--no-activate]`, `generate [--name N] [--algorithm ed25519\|rsa4096] [--user-name U] [--email E] [--comment C] [--activate\|--no-activate]`, `activate <key> [--repository R]`, `deactivate <key> [--repository R]`, `export <key> [--output FILE]`, `delete <key> [--force]`. `<key>` is an id, fingerprint or name; the passphrase comes from stdin or `OA_GPG_PASSPHRASE`, never a flag. See [signing](../security/signing.md) |
| `storage` *admin* | `list`, `create --name N [--type filesystem\|s3\|gcs\|azure\|garage\|seaweedfs\|oci] [--config JSON \| --config-file FILE\|-]`, `show <name>`, `update <name> [--config JSON \| --config-file FILE\|-]`, `delete <name>`, `test <name>` (exits 1 when the backend check fails) |
| `backup` *admin* | `list`, `create [--type full\|metadata-only]`, `show <id>`, `download <id> <dest>`, `restore <archive-file>` (uploads an archive written by `backup download`) |
| `audit` *admin* | `list [--limit N] [--action A] [--actor A]` (default limit 50; pages through the server's 100-row pages); `export [--format jsonl\|csv] [--since T] [--until T] [--actor A] [--action A] [-o FILE]` streams the whole log, see [audit export](../operations/monitoring.md#export) |
| `webhook` | `list`, `create --name N --url U --events E,E [--secret-file F\|-] [--active=false]`, `show <id>`, `update <id> [--name N] [--url U] [--events E,E] [--active[=false]]`, `delete <id>`, `test <id>`, `deliveries <id>`, `repo list <repo>`, `repo create <repo> --name N --url U --events E,E [--secret-file F\|-]` |
| `sbom` | `list <repo>`, `generate <repo> --artifact-id ID [--format cyclonedx\|spdx\|spdx-json\|spdx3-json] [--spec-version V]`, `show <repo> <id>`, `download <repo> <id> <dest> [--attest true\|bundle]`, `delete <repo> <id>` |
| `vex` | `get <repo> [--artifact-id ID] [--format openvex\|cyclonedx] [--spec-version V] [--output FILE] [--attest true\|bundle]`, `list <repo> [--artifact-id ID]`, `set <repo> --artifact-id ID --vuln CVE --status S [--justification J] [--impact T] [--action T]`, `delete <repo> <id>` |
| `dtrack` *admin* | `show <repo>`, `test <repo>`, `push <repo> --artifact-id ID`, `pushes <repo>`: the repository's [Dependency-Track](../security/dependency-track.md) integration (the global settings and API keys are set in **Settings > Dependency-Track** or the API) |
| `vuln` | `scan <repo> --artifact-id ID --package P --version V --ecosystem E [--scanner osv\|trivy\|grype]`, `list <repo>`, `show <repo> <id>`, `quarantine <repo> <id> [--release]`, `delete <repo> <id>` |
| `license` | `scan <repo> --artifact-id ID`, `list <repo>`, `show <repo> <id>` |
| `secret` | `scan <repo> --artifact-id ID [--content-file FILE\|-]`, `list <repo>`, `show <repo> <id>`, `quarantine <repo> <id> [--release]`, `delete <repo> <id>` |
| `cleanup` | `list <repo>`, `create <repo> --name N (--keep-count N \| --keep-days N \| --keep-downloaded-days N) [--name-pattern REGEX] [--schedule CRON] [--enabled=false]`, `show <repo> <id>`, `update <repo> <id> [same flags]` (only the flags you pass are sent), `delete <repo> <id>`, `run <repo> <id>` |
| `quota` | `show <repo>`, `set <repo> [--limit N [--unit MB\|GB\|TB]] [--max-artifacts N] [--warn-percent P]` (default unit `GB`; at least one flag), `delete <repo>` |
| `props` | `list <repo> <artifact-id>`, `set <repo> <artifact-id> <key> <value>`, `delete <repo> <artifact-id> <key>`, `search <repo> <key> <value>` |
| `upload` | `<repo> <file\|glob>... [--target-path P] [--flat] [--version V] [--property k=v]... [--build-name N] [--build-number M] [--build-url U] [--vcs-revision SHA]`: upload files with build properties, see [CI commands](#ci-commands) |
| `bundle` | `create <name> <version> [--description D] [--pipeline P]`, `add <name> <version> (--repo R --path P... \| --from-build NAME/NUMBER [--repo R]...)`, `seal <name> <version> [--gpg-key K]`, `show <name> <version>`: [release bundles](../repositories/release-bundles.md) for CI, see [CI commands](#ci-commands) |
| `promote` | `<name> <version> --stage S [--target-repo R] [--notes T] [--dry-run]`: promote a sealed bundle, see [CI commands](#ci-commands) |
| `delta` | `list <repo> <pkg-id>`, `get <repo> <pkg-id> --from <sha256> <dest>` |
| `apply`, `diff`, `export` *admin* | `apply -f PATH [flags]`, `diff -f PATH [flags]` (exits 2 when there are changes), `export [--kind K] [--with-members] [-o DIR]`: declarative configuration from YAML manifests, flags in [Declarative commands](#declarative-commands) |
| `import` | `nexus\|artifactory ...`, see [Importing](#importing-from-nexus-or-artifactory) |
| `system` | `info` (version, status, commit, build time, Go version, OS, arch, uptime, database and storage status; admins get the detailed endpoint, other users only version and status) |
| `version`, `help` | local only, no server call |

Boolean flags use Go syntax: `--public`, `--disabled`, and `--active=false` / `--enabled=false` to turn off a default-true flag. Update commands send only the flags you pass, so `--public=false` or `--disabled=false` change just that field.

`auth passwd`, `auth token create` and `auth token revoke` sign in with your account password on a temporary cookie session (the server refuses these for API-token callers). The password is prompted without echo, or read from stdin with `--password-stdin`; `--username` defaults to the saved token's owner.

`storage create|update --config` is for non-secret settings only: the CLI rejects an inline config containing a key that looks like a credential (`secret`, `password`, `key`, `token`, `cred`, `connstr`, `sas`), because argv is visible in the process list. Put credentials in a file and pass `--config-file FILE`, or `--config-file -` to read the JSON from stdin.

### Project commands

Roles are explained in [projects](../security/projects.md).

- `create <name> [--display-name N] [--description D] [--owner USERNAME]`: `--owner` is for global admins. Other users need `projects.self_create`.
- `show <name>` includes your role as `my_role`.
- `update <name> [--display-name N] [--description D]`: the project owner can run it.
- Admin-only policy flags on `update`: `--allowed-formats F,F`, `--allowed-repo-types T,T`, `--repo-name-prefix P`, `--allow-public-repos[=false]`, `--max-repositories N`, `--token-max-ttl-days N`.
- `add-member <name> (<user-id> | --username U) [--role viewer|developer|maintainer|owner]`: the default role is `viewer`.
- `set-role <name> <user-id> <role>` changes a member's role. `rm-member <name> <user-id>` removes a member.
- `groups <name>` lists project groups. `add-group <name> <group-id|group-name> [--role viewer|developer|maintainer]` adds one. `rm-group <name> <group-id|group-name>` removes one.

### Declarative commands

`apply`, `diff` and `export` need the global `manage` permission. See [declarative configuration](declarative.md).

```sh
oa apply -f manifests/ -R --prune
oa diff  -f manifests/ -R          # exits 2 when there are changes
oa export --kind Repository -o ./out
```

- Shared by `apply` and `diff`: `-f PATH` (file, directory or `-` for stdin; repeatable), `-R` (descend into subdirectories), `--kind K` (repeatable), `--prune`, `--prune-all`, `--force-secrets`, `-o json`.
- `apply` only: `--continue-on-error` keeps applying after a failure (the exit status is still 1). `--validate-only` checks the manifests offline and exits.
- `diff` exits `0` when the server matches the manifests, `2` when it finds a difference and `1` on error.
- `export [--kind K] [--with-members] [-o DIR]` writes the current configuration as manifests.

### Deleting a repository

`oa repo delete <name>` needs the repository name as confirmation, and the server rejects the request with `400 confirmation_required` without it:

```sh
oa repo delete old-repo --confirm old-repo     # scripts and CI
oa repo delete old-repo                        # on a terminal: prompts "Type the repository name to confirm:"
```

`--confirm` must equal the name; a mismatch fails locally without a request. With no `--confirm` and stdin not a terminal, the command exits 1 and tells you to pass `--confirm <name>`. The CLI sends the value as `?confirm=`. The repository is moved to the [trash](../operations/trash.md) for its retention period (default 7 days) instead of being destroyed, unless its retention is 0.

### Docker garbage collection

`oa repo gc <name>` runs [registry garbage collection](../formats/docker.md#garbage-collection) on a hosted Docker repository (global administrators).

```sh
oa repo gc images --dry-run        # list what would be deleted
oa repo gc images                  # on a terminal: asks "Type 'yes' to confirm"
oa repo gc images --yes            # scripts and CI
```

- Without `--yes` it asks before deleting, and refuses to run when stdin is not a terminal.
- `--grace` takes a duration in whole seconds (`24h`, `90m`). Without it the server's configured grace period applies. `0` disables the grace period and can remove content of a push in progress.
- If the repository deletes expired images, images past their [`quay.expires-after`](../formats/docker.md#quay-image-expiry) time are deleted too, even when tagged or younger than the grace period.
- The command waits for the run to finish. Stopping it does not stop the run on the server. A second run meanwhile fails with `409`.
- `--format json` prints the server's report. Freed bytes leave the storage backend after `blobDeletion.grace` (24 hours by default).

### Trash

```sh
oa trash list                                  # every trashed item, repositories included (admin)
oa trash list --repo my-repo --kind maven_artifact
oa trash restore raw_artifact <id> --repo my-repo
oa trash restore repository <id>               # admin
oa trash purge docker_tag <id>                 # asks "Type 'yes' to confirm"; --yes skips the prompt (admin)
oa trash purge --repo my-repo --all --yes      # empty that repository's trash (repository manage permission)
oa trash purge --all --yes                     # empty the whole trash: items of every repository, not trashed repositories (admin)
```

- `list` prints `ID`, `KIND`, `REPOSITORY`, `NAME`, `VERSION`, `SIZE`, `DELETED_AT`, `DELETED_BY` and `PURGE_AT` (all fields with `--format json`). Without `--repo` it uses the admin endpoint; with `--repo` it uses the repository endpoint, which needs only the delete permission on that repository. `--kind` filters by kind (`repository`, `maven_artifact`, `npm_version`, `docker_manifest`, ...; the full list is in [Trash](../operations/trash.md#kinds)).
- `restore <kind> <id>` restores one item and prints it with `--format json`. A conflict (the path or version was re-published meanwhile, or the repository is itself in the trash) exits 1 with the server's `409` message. Restoring a repository needs the admin endpoint (no `--repo`).
- `purge <kind> <id>` deletes the item permanently now. Without `--yes` it asks for confirmation on a terminal and refuses to run when stdin is not one.
- `purge --repo NAME --all` purges every trashed item of the repository (`DELETE /api/v1/repositories/{name}/trash`) and needs the repository `manage` permission instead of admin. `purge --all` without `--repo` empties the trash of every repository (`DELETE /api/v1/trash`, admin only; items only, trashed repositories stay for a per-item `purge <kind> <id>`). `--repo` requires `--all`, and both ask for the same confirmation (`--yes` skips it). The server purges at most 1000 items per request; the CLI repeats until none remain and prints the totals.
- `oa repo create|update --trash-retention-days N` sets the per-repository retention (`0` deletes immediately, `default` on `update` goes back to the server-wide setting); `--immutable-releases[=false]` blocks deleting or overwriting released versions. See [immutable releases](../operations/trash.md#immutable-releases).

### Copy and move

`oa cp <source> <target> <package>@<version>` copies a package version into another hosted repository of the same format and `oa mv` moves it (the source files go to the source's trash). Both take `--dry-run`, `--force` (administrators) and, instead of a version, `--sha256` with an optional `--path`. See [Copy and move](../repositories/copy-and-move.md).

### Client setup

`oa setup <repo>` prints the repository's base URL and, for each client of its format, the commands that configure and publish to it and where the client keeps its credential (the snippets of the web UI, with `<USERNAME>` and `<TOKEN>` as placeholders). `--client npm` keeps one client; `--format json` prints the document of [`GET /api/v1/repositories/{name}/client-setup`](ci.md#configure-package-clients-from-a-script).

### Transfers

Uploads and downloads stream through the CLI without buffering whole files.

| Command | Behavior |
|---|---|
| `oa artifact upload <repo> <file>` | uploads one file to a hosted repository. The repository's format picks the endpoint, and the formats are those of [`oa upload`](#oa-upload) (raw, Maven, Ivy, sbt, deb, rpm, pacman, Ansible, Composer); an Alpine repository takes `*.apk` files with `--branch`, `--apk-repo` and `--arch` (see [Alpine](../formats/apk.md#publish)). Any other format is refused with a message naming the native client to use (`npm publish`, `docker push`, ...), see [formats](../formats/README.md) |
| `oa artifact upload --presigned [flags] <repo> <file>` | direct-to-storage upload for raw repositories, see [Presigned uploads](#presigned-uploads) |
| `oa backup download <id> <dest>` | writes to a temp file next to `<dest>`, syncs, then renames onto `<dest>` |
| `oa sbom download <repo> <id> <dest>` | same |
| `oa delta get <repo> <pkg-id> --from <sha256> <dest>` | same; downloads the delta patch from the given base version |

A new downloaded file is readable by its owner only (mode 0600), so private artifacts and audit exports are never world-readable. Overwriting an existing file keeps that file's mode. A device or pipe such as `/dev/null` is written to directly. Ctrl-C or SIGTERM stops a transfer, removes the temp file and aborts a multipart upload on the server.

`oa auth login`, `oa auth logout --revoke` and the password commands warn when they send the password over plain http to a non-loopback server. `oa auth login` refuses an empty API token and leaves the saved credentials alone.

For CI uploads with build properties use [`oa upload`](#oa-upload); there is no `oa download` command.

### Presigned uploads

`oa artifact upload --presigned [--path P] [--content-type T] [--multipart] [--part-size SIZE] [--parallel N] <repo> <file>` uploads a file to a raw repository straight to the storage backend. It works on S3, GCS, Azure, and on filesystem or OCI storage through the server's signed relay URLs. See [Presigned URLs](../operations/storage.md#presigned-urls).

1. The CLI hashes the file and asks the server for a presigned `PUT` (`POST /api/v1/repositories/{repo}/uploads`).
2. It uploads the bytes to the object store. Your OpenArtifact token is never sent there.
3. It calls `.../uploads/{id}/complete`. The server reads the object back, verifies size and sha256 and records the artifact.

Flags:

- `--path P` is the remote path. It defaults to the file name.
- Files above 5 GiB upload in parts automatically. `--multipart` forces parts.
- `--part-size` sets the part size, for example `128M`.
- `--parallel N` sets the parts in flight: default 4, at most 16.

A failed part is retried with backoff. If a part fails for good, the server aborts the upload. The complete call is retried while the server answers `409 upload_in_progress`.

### CI commands

`oa upload`, `oa bundle` and `oa promote` are made for CI jobs: they print one JSON document with `--format json` (put the global flags before the command) and exit `0` on success, `1` on any failure, with `Error: <message>` on stderr. Setup, a non-admin token and plugin usage are in [CI integration](ci.md). They need `oa` 0.10.0 or newer; `oa --format json version` prints `{"version","go","os","arch"}` (`version` is `dev` for an unstamped build).

#### `oa upload`

```sh
oa --format json upload <repo> <file|glob>... [--target-path P] [--flat] [--version V] \
   [--property k=v]... [--build-name N] [--build-number M] [--build-url U] [--vcs-revision SHA]
```

Uploads to a hosted `ansible`, `composer`, `deb`, `ivy`, `maven`, `pacman`, `raw`, `rpm` or `sbt` repository. The token needs `read` and `write` on the repository.

- **ansible:** a collection `NAMESPACE-NAME-VERSION.tar.gz`, published through the Galaxy API ([ansible](../formats/ansible.md)).
- **composer:** a package zip, uploaded to `packages/upload/VENDOR/NAME/VERSION`. `vendor/name` and the version come from the zip's `composer.json` ([composer](../formats/composer.md)).
- **pacman:** the package and its `.sig`, stored under `os/<arch>/` by file name ([pacman](../formats/pacman.md)).
- **Other formats, proxy and group repositories:** refused with a hint to use the native client (`docker push`, `npm publish`, `twine`, ...).

Every uploaded artifact gets [properties](../repositories/properties.md): `build.name`, `build.number`, `build.url` and `vcs.revision` from the flags, plus any `--property k=v`. A custom property wins over a build flag of the same key.

Arguments are files or globs (`*`, `?`, `[...]`, and `**` for any depth); quote globs to keep the shell out of it. A pattern without a match, a directory or a missing file is an error before anything is uploaded.

Remote path (ivy, maven, raw, sbt; deb and rpm keep the name the server derives from the package and reject `--target-path`):

| Flags | Remote path of `dist/a/b.tgz` |
|---|---|
| none | `dist/a/b.tgz` (the path as given, relative to the working directory) |
| `--flat` | `b.tgz` |
| `--target-path rel/1.0/` | `rel/1.0/dist/a/b.tgz` (a trailing `/` makes it a directory prefix) |
| `--target-path rel/1.0/ --flat` | `rel/1.0/b.tgz` |
| `--target-path rel/b-1.0.tgz`, a single file | `rel/b-1.0.tgz` (exact path) |
| `--target-path rel`, several files | `rel/<path>` (a directory) |

`--version V` sets the package version for the formats whose file does not state it; only `composer` uses it, for a `composer.json` without a `version` field (it wins over a `version` the file has).

An absolute path or one that climbs out of the working directory (`..`) needs `--flat`. An Ivy, Maven or sbt path must be the repository layout (`com/acme/lib/1.0/lib-1.0.jar`).

Every file is hashed locally and the digest the server stored is compared with it (Maven through the `.sha256` sidecar); a mismatch fails the upload. Files are uploaded in order and the command stops at the first failure.

```json
{
  "uploaded": [
    {
      "repo": "releases",
      "path": "builds/42/dist/app.tar.gz",
      "sha256": "4be899fc...",
      "size": 7,
      "url": "https://oa.example.com/repos/raw/releases/builds/42/dist/app.tar.gz",
      "id": "659e256b-bbb2-4ef7-8daa-b4065fa505e0"
    }
  ]
}
```

`url` is the download URL (for deb and rpm the package download endpoint) and `id` the artifact id used by [properties](../repositories/properties.md). For deb and rpm `path` is the local file name; the stored file name, which `bundle add --path` and the bundle items use, comes from the package metadata. On failure, with `--format json`, stdout still carries what was uploaded before the error, plus the message:

```json
{"uploaded": [ ... ], "error": "unexpected response: PUT /repos/raw/releases/a.txt: HTTP 403: forbidden"}
```

#### `oa bundle` and `oa promote`

```sh
oa --format json bundle create <name> <version> [--description D] [--pipeline NAME]
oa --format json bundle add    <name> <version> --repo R --path P [--path P]...
oa --format json bundle add    <name> <version> --from-build NAME/NUMBER [--repo R]...
oa --format json bundle seal   <name> <version> [--gpg-key K]
oa --format json bundle show   <name> <version>
oa --format json promote       <name> <version> --stage S [--target-repo R] [--notes T] [--dry-run]
```

- `create` makes a [draft bundle](../repositories/release-bundles.md); `--pipeline` attaches an existing pipeline by name.
- `add --repo R --path P...` adds artifacts of one repository by their path as `oa upload` printed it (deb and rpm: the stored file name; Ivy and sbt: the repository path; Maven: the repository path; raw: the path). A path that matches nothing, or more than one artifact, is an error.
- `add --from-build NAME/NUMBER` adds every artifact whose properties are `build.name=NAME` and `build.number=NUMBER` (split at the **last** `/`, so `NAME` may contain slashes such as a Jenkins `folder/job/main`). It searches the hosted repositories the token can read, or only the `--repo` ones (repeatable). It is an error when nothing carries both properties. The same content added twice (by repository and SHA-256) counts once.
- `seal` freezes the bundle; `--gpg-key` signs its manifest with a key id, fingerprint or `config` (the operator hands the id to the job, the key list is admin-only).
- `promote` copies a sealed bundle into the repository of `--stage`. `--target-repo` is optional when the pipeline stage is bound to a repository. `--dry-run` runs every check of the promotion and reports what would be copied, but changes nothing (`promoted` then has `"dry_run": true`, and the bundle keeps its stage).

All bundle commands print the bundle:

```json
{
  "bundle": "shop",
  "version": "1.0.0",
  "state": "sealed",
  "url": "https://oa.example.com/bundles/shop/1.0.0",
  "description": "shop 1.0.0",
  "pipeline_id": "c8bafcff-1f5b-4665-bd51-ab6240c1e1cc",
  "current_stage": "prod",
  "created_by": "ci-bot",
  "sealed_at": "2026-10-24T12:02:14+02:00",
  "added": 3,
  "items": [{"repo": "ci-dev", "path": "builds/42/dist/app.tar.gz", "sha256": "4be899fc...", "size": 7, "format": "raw"}],
  "promoted": {"stage": "prod", "target_repo": "ci-prod", "items": 3, "copied": 3, "existing": 0, "replaced": 0}
}
```

| Field | Present |
|---|---|
| `bundle`, `version`, `state` (`draft`, `sealed`, `archived`), `url` | always; `url` is the web UI page `<server>/bundles/<name>/<version>`, which needs an administrator |
| `description`, `pipeline_id`, `current_stage`, `created_by`, `sealed_at`, `gpg_key_id` | when set |
| `added` | `bundle add`: the number of items sent (after removing duplicates) |
| `items` | `bundle add` (the items it added) and `bundle show` (all items) |
| `promoted` | `promote`: `items` = items in the bundle, `copied`/`existing`/`replaced` as in the [promotion response](../repositories/release-bundles.md#response-and-side-effects) |

Without `--format json` each command prints a one-line summary instead.

#### Permissions

None of these commands needs an administrator: a token with `read` and `write` on the repositories involved is enough. See [CI integration](ci.md#least-privilege-ci-token) and the [bundle permissions](../repositories/release-bundles.md#permissions).

### Importing from Nexus or Artifactory

Use `oa import` to copy repositories from another server.

- **Nexus 3 or Artifactory:** `oa import nexus|artifactory --source-url URL --repo SRC[:DST]...` copies hosted repositories. Formats: Cargo, Conan, Conda, Debian, Docker/OCI, Go, Helm, Ivy, Maven (also Gradle), npm, NuGet, PyPI, raw, RPM, RubyGems and sbt. It keeps created-at and properties, verifies checksums and resumes. Flags and details are in [Migrating from Nexus or Artifactory](../migration/nexus-artifactory.md).
- **Source credentials:** read from a file, stdin or `OA_IMPORT_SOURCE_TOKEN`, never from the command line.
- **OpenArtifact 0.14:** `oa import openartifact --source-url URL --all` copies every hosted repository of a 0.14 instance into a fresh 0.15 one, all formats.
- **Configuration:** `oa import config openartifact|nexus|artifactory --source-url URL --output DIR` writes the configuration (repositories, users, groups, permissions) as `oa apply` manifests with a mapping report. See [Migrating from OpenArtifact 0.14](../migration/openartifact.md#runbook-014-to-015) and [Migrating the configuration from Nexus or Artifactory](../migration/nexus-artifactory.md#migrating-the-configuration).
