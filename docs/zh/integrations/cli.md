<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 9b4f2a6871cb86dff39eea6c7ba30698ab3ab9d24fc3ef452c44377180edcb8c -->

# CLI (`oa`)

> 简体中文 · [English](../../integrations/cli.md)

用 `oa` 在终端或 CI 任务里管理 OpenArtifact:仓库、用户、令牌、扫描、Webhook、备份、从清单做声明式配置(`oa apply`),以及 Nexus/Artifactory 导入器。它是 [REST API](api.md) 的单二进制客户端。

## 安装

```sh
make build-cli          # builds bin/oa
go build -o bin/oa ./cmd/oa
```

发行归档命名为 `oa_<version>_<os>_<arch>`,并为 linux、darwin 和 windows(amd64、arm64)提供。原生 `deb` 和 `rpm` 软件包会在 Debian 12/13、Fedora、RHEL、CentOS 和 openSUSE 上安装 `oa` 及其补全脚本;见[安装](../getting-started/installation.md#原生软件包deb-与-rpm)。源码:[`internal/oacli`](../../../internal/oacli)。

```sh
oa version              # prints "oa version <version>" ("dev" for an untagged build); also oa --version
oa help                 # full command list (also: oa --help); oa help COMMAND = oa COMMAND --help
```

## 服务端、令牌与配置文件

| 设置 | 旗标 | 环境变量 | 默认值 |
|---|---|---|---|
| 服务端 URL | `--server URL` | `OA_SERVER` | `oa auth login` 保存的值,否则为 `http://localhost:8080` |
| API 令牌 | `--token TOKEN` | `OA_TOKEN` | `oa auth login` 保存的值,仅当服务端是已保存的那个时才使用 |
| 输出格式 | `--format table\|json` | 无 | `table` |

优先级:旗标,然后是环境变量,最后是配置文件。全局旗标可以放在命令行任意位置(`oa --format json repo list` 与 `oa repo list --format json` 相同),除非该命令自身有一个同名旗标(见[旗标](#旗标))。

配置文件在每个操作系统上都是 `~/.config/oa/config.json`(它不遵循 `XDG_CONFIG_HOME`,也不用平台配置目录)。其中保存 `{"server": "...", "token": "..."}`。目录以 `0700` 权限创建,文件以 `0600` 权限原子写入。

帮助:命令之后的 `-h` 或 `--help`(`oa repo create --help`)会打印该命令的用法并以 0 退出,不联系服务端。单独运行 `oa`,或运行一个不带子命令的命令组(`oa repo`),会把帮助打印到 stderr 并以 1 退出。

### 旗标

`oa` 遵循 GNU 惯例(它基于 [cobra](https://github.com/spf13/cobra) 和 pflag 构建):

- **长旗标用两个短横线**:`--format json`、`--confirm NAME`。一个短横线的长旗标是错误,不是猜测:`oa repo list -format json` 会以 `unknown flag -format: did you mean --format?` 失败(退出 1,不发请求)。
- **单字母旗标**只有 `-h`(帮助);`apply` 和 `diff` 的 `-f`(`--file`)与 `-R`(`--recursive`);`apply`、`diff`、`export` 和 `audit export` 的 `-o`(`--output`);`trash`、`bundle add` 和 `search` 的 `-r`(`--repo`);以及 `trash purge` 的 `-y`(`--yes`)。其他旗标都只有长形式。
- **旗标可以放在参数之前或之后**(`oa upload --flat repo f.bin` 与 `oa upload repo f.bin --flat`)。值可以写成 `--flag value` 或 `--flag=value`。
- **以 `-` 开头的名称、id 或路径参数会被拒绝**,视为可能放错位置的旗标,且在任何请求之前就拒绝。以 `-` 开头的名称(在名称必须以字母或数字开头之前创建的旧仓库):把它们放在 `--` 之后,`--` 会结束旗标解析,所以 `oa repo show -- -legacy2` 和 `oa repo delete --confirm -legacy2 -- -legacy2` 可用;旗标要放在 `--` 之前。
- **参数过多或过少**是用法错误(退出 1),会指出期望的参数;多余的参数绝不会被忽略。
- 命令不认识的旗标是错误(退出 1),若有相近旗标会给出建议;`--format` 取 `table` 或 `json` 以外的值同样是错误。
- `repo create`、`sbom generate`、`vex get` 和 `audit export` 有自己的 `--format`(仓库、SBOM、VEX 或导出格式),`auth login` 有自己的 `--server`:在命令名之后,该旗标属于该命令。要同时选择输出格式,把全局旗标放在命令之前:`oa --format json repo create r --format npm`。
- `oa search` 的旗标放在查询之前或之后都可以。

`oa upload` 对 `409` 会原样报告服务端自己的文本(例如 `artifact already exists`);`oa cleanup create` 总是发送 `enabled`(默认 true);`oa vuln|secret quarantine ... --release[=false]` 接受布尔形式;`oa trash list --kind` 遇到未知的 kind 是错误(`400`);`oa audit export -o /dev/null`(或任何设备/管道)直接写入;当服务端只是把扫描排入队列时,`oa vuln scan` 打印 `started; still running`。

输出:`--format json` 打印缩进 JSON,其他情况打印对齐的表格。错误以 `Error (<status>): <message>` 写到 stderr,退出码为 1。把 https 降级为 http 的 HTTP 重定向会被拒绝,重定向离开原始主机时会剥离凭据。在服务器上做改动的命令只跟随指向同一主机的 `307` 或 `308`,且仅当它能再次发送请求体时;其他任何重定向都会失败,并指出应当配置的地址。因此请给 `--server`(或 `OA_SERVER`)填写实际访问到服务器的 URL,例如当代理会重定向明文 http 时填 `https://`。

## 登录

```sh
oa auth login --server http://localhost:8080      # prompts for username and password (no echo)
oa auth whoami
oa auth logout                                    # clears the saved token locally
printf '%s\n' "$PW" | oa auth logout --revoke --username alice --password-stdin   # also revokes it on the server
```

密码绝不接受写在命令行上(`--password` 会被拒绝)。非交互式:

```sh
printf '%s\n' "$PW" | oa auth login --username alice --password-stdin
```

`oa auth login` 的工作方式:

1. 把用户名留空,改为粘贴一个已有的 API 令牌。
2. 否则 CLI 用 `POST /api/v1/auth/login` 在临时 cookie 会话上登录。密码不会被存储。
3. 如果账号必须改密码(引导 `admin`、被重置的账号),CLI 会先要求新密码(用 `--password-stdin` 时读 stdin 的第二行)并再次登录。
4. 它创建一个名为 `oa-cli` 的 `access` API 令牌(`POST /api/v1/auth/tokens`),并把服务端与令牌保存到配置文件。

`oa auth logout` 清除本地令牌并打印服务端的令牌 id。除非你吊销它,`oa-cli` 令牌在服务端仍然有效:

- 传入 `--revoke --username U --password-stdin`。这需要由 `oa auth login` 保存的登录。
- 或在 UI 的**设置 > 访问令牌**下吊销它。

API 令牌无法吊销令牌,所以需要密码。`oa auth login` 会重写损坏的 `~/.config/oa/config.json`;`help` 和 `version` 忽略它。

Webhook 密钥从 `--secret-file FILE`(`-` 表示 stdin)或 `OA_WEBHOOK_SECRET` 读取,绝不从 argv 读取。

CI 环境跳过登录:在 UI 里创建一个令牌并设置 `OA_SERVER` / `OA_TOKEN`。令牌种类与作用域见[认证](../security/authentication.md)。

## Shell 补全

`oa completion bash|zsh|fish|powershell` 打印补全脚本。它补全命令、子命令和旗标,有固定取值集合的旗标(`--format`、`--kind`、`--scanner`、`--unit` 等)的值,路径参数的文件名,以及来自服务端的仓库、项目、用户组、Webhook、存储后端、备份、GPG 密钥和 API 令牌的名称。

| Shell | 在当前 shell 中加载 | 为每个会话安装 |
|---|---|---|
| bash(需要 `bash-completion`) | `source <(oa completion bash)` | `oa completion bash > ~/.local/share/bash-completion/completions/oa`(单个用户),或 `oa completion bash \| sudo tee /etc/bash_completion.d/oa`(Linux,所有用户),或 `oa completion bash > "$(brew --prefix)/etc/bash_completion.d/oa"`(装有 Homebrew 的 macOS) |
| zsh | `source <(oa completion zsh)` | `oa completion zsh > "${fpath[1]}/_oa"`(Linux)或 `oa completion zsh > "$(brew --prefix)/share/zsh/site-functions/_oa"`(装有 Homebrew 的 macOS);先在 `~/.zshrc` 中用 `autoload -U compinit; compinit` 启用一次补全 |
| fish | `oa completion fish \| source` | `oa completion fish > ~/.config/fish/completions/oa.fish` |
| PowerShell | `oa completion powershell \| Out-String \| Invoke-Expression` | 把该行加到你的 profile(`$PROFILE`) |

安装后启动新的 shell。`--no-descriptions` 会从建议中去掉描述。`oa` 的发行归档在 `completions/` 中带有生成的脚本(`oa.bash`、`_oa`、`oa.fish`、`oa.ps1`),所以软件包或安装脚本可以复制它们,而无需运行 `oa`。

来自服务端的名称使用与命令相同的服务端和令牌(`--server`、`--token`、`OA_SERVER`、`OA_TOKEN`,然后是配置文件,所以已登录的 `oa` 无需额外配置即可补全)。它们是尽力而为的:一个请求最多约两秒,当服务端不响应、拒绝令牌或未配置令牌时不提供任何建议。补全从不提示、从不写入任何内容,也从不打印令牌。仓库名最多列出 500 条。


## 命令

标记为*管理员*的命令需要全局 `manage` 权限。id 是相应 `list`/`show` 命令显示的值。

| 命令 | 子命令与关键旗标 |
|---|---|
| `auth` | `login [--server URL] [--username U] [--password-stdin]`、`logout`、`whoami`、`passwd [--password-stdin]`(stdin:当前密码,然后新密码,每行一个)、`token list`、`token create --name N [--kind access\|deploy] [--username U] [--password-stdin]`、`token revoke <id> [--username U] [--password-stdin]` |
| `repo` | `list`、`create <name> --format FMT [--description D] [--public] [--trash-retention-days N] [--immutable-releases] [--sign-packages] [--allow-full-unpublish]`(`--format` 必填;错误会列出所有格式)、`show <name>`、`update <name> [--description D] [--public[=false]] [--trash-retention-days N\|default] [--immutable-releases[=false]] [--sign-packages[=false]] [--allow-full-unpublish[=false]] [--merge-proxy-versions[=false]] [--login-challenge[=false]]`(只发送你传入的旗标;`--sign-packages` 用于托管 rpm 仓库;`--allow-full-unpublish` 用于托管 npm 仓库;`--merge-proxy-versions` 用于组合仓库且仅管理员可用)、`delete <name> --confirm <name>`(见[删除仓库](#删除仓库))、`gc <name> [--dry-run] [--grace 24h] [--yes]`（见 [Docker 垃圾回收](#docker-垃圾回收)）、`packages <name>`、`members <name>`(组合仓库的成员仓库) |
| `trash` | `list [--repo NAME] [--kind K]`、`restore <kind> <id> [--repo NAME]`、`purge <kind> <id> [--yes]`、`purge [--repo NAME] --all [--yes]`(见[回收站](#回收站)) |
| `artifact` | `list <repo>`、`upload <repo> <file>`、`delete <repo> <id>`(除非仓库保留期为 0,否则移入[回收站](../operations/trash.md))、`dependents <repo> <id> [--version V] [--paths]`(Maven:[谁声明了对某个包的依赖](../formats/maven.md#依赖方)) |
| `search` | `[--repo R] [--fmt F] [--limit N] <query>`(默认 limit 50;旗标放在查询之前) |
| `user` *管理员* | `list`、`create --username U --email E [--password-stdin] [--full-name N]`、`show <id>`、`update <id> [--email E] [--full-name N] [--disabled[=false]]`、`delete <id>` |
| `group` *管理员* | `list`、`create <name> [--description D]`、`show <id>`、`delete <id>`、`members <id>`、`add-member <id> <user-id>`、`rm-member <id> <user-id>` |
| `project` | `list`、`create <name>`、`show <name>`、`update <name>`、`delete <name>`、`members <name>`、`add-member`、`set-role`、`rm-member`、`groups <name>`、`add-group`、`rm-group`;旗标见[项目命令](#项目命令) |
| `token` *管理员* | `list`(所有令牌)、`revoke <id>` |
| `gpg` *管理员* | `list`、`import --key <armored-file\|-> [--name N] [--passphrase-stdin] [--activate\|--no-activate]`、`generate [--name N] [--algorithm ed25519\|rsa4096] [--user-name U] [--email E] [--comment C] [--activate\|--no-activate]`、`activate <key> [--repository R]`、`deactivate <key> [--repository R]`、`export <key> [--output FILE]`、`delete <key> [--force]`。`<key>` 是 id、指纹或名称;口令来自 stdin 或 `OA_GPG_PASSPHRASE`,绝不用旗标。见[签名](../security/signing.md) |
| `storage` *管理员* | `list`、`create --name N [--type filesystem\|s3\|gcs\|azure\|garage\|seaweedfs\|oci] [--config JSON \| --config-file FILE\|-]`、`show <name>`、`update <name> [--config JSON \| --config-file FILE\|-]`、`delete <name>`、`test <name>`(后端检查失败时退出 1) |
| `backup` *管理员* | `list`、`create [--type full\|metadata-only]`、`show <id>`、`download <id> <dest>`、`restore <archive-file>`(上传由 `backup download` 写出的归档) |
| `audit` *管理员* | `list [--limit N] [--action A] [--actor A]`(默认 limit 50;按服务端的 100 行分页翻页);`export [--format jsonl\|csv] [--since T] [--until T] [--actor A] [--action A] [-o FILE]` 流式输出整个日志,见[审计导出](../operations/monitoring.md#导出) |
| `webhook` | `list`、`create --name N --url U --events E,E [--secret-file F\|-] [--active=false]`、`show <id>`、`update <id> [--name N] [--url U] [--events E,E] [--active[=false]]`、`delete <id>`、`test <id>`、`deliveries <id>`、`repo list <repo>`、`repo create <repo> --name N --url U --events E,E [--secret-file F\|-]` |
| `sbom` | `list <repo>`、`generate <repo> --artifact-id ID [--format cyclonedx\|spdx\|spdx-json\|spdx3-json] [--spec-version V]`、`show <repo> <id>`、`download <repo> <id> <dest> [--attest true\|bundle]`、`delete <repo> <id>` |
| `vex` | `get <repo> [--artifact-id ID] [--format openvex\|cyclonedx] [--spec-version V] [--output FILE] [--attest true\|bundle]`、`list <repo> [--artifact-id ID]`、`set <repo> --artifact-id ID --vuln CVE --status S [--justification J] [--impact T] [--action T]`、`delete <repo> <id>` |
| `dtrack` *管理员* | `show <repo>`、`test <repo>`、`push <repo> --artifact-id ID`、`pushes <repo>`:仓库的 [Dependency-Track](../security/dependency-track.md) 集成(全局设置和 API 密钥在**设置 > Dependency-Track** 或 API 中设置) |
| `vuln` | `scan <repo> --artifact-id ID --package P --version V --ecosystem E [--scanner osv\|trivy\|grype]`、`list <repo>`、`show <repo> <id>`、`quarantine <repo> <id> [--release]`、`delete <repo> <id>` |
| `license` | `scan <repo> --artifact-id ID`、`list <repo>`、`show <repo> <id>` |
| `secret` | `scan <repo> --artifact-id ID [--content-file FILE\|-]`、`list <repo>`、`show <repo> <id>`、`quarantine <repo> <id> [--release]`、`delete <repo> <id>` |
| `cleanup` | `list <repo>`、`create <repo> --name N (--keep-count N \| --keep-days N \| --keep-downloaded-days N) [--name-pattern REGEX] [--schedule CRON] [--enabled=false]`、`show <repo> <id>`、`update <repo> <id> [same flags]`(只发送你传入的旗标)、`delete <repo> <id>`、`run <repo> <id>` |
| `quota` | `show <repo>`、`set <repo> [--limit N [--unit MB\|GB\|TB]] [--max-artifacts N] [--warn-percent P]`(默认单位 `GB`;至少一个旗标)、`delete <repo>` |
| `props` | `list <repo> <artifact-id>`、`set <repo> <artifact-id> <key> <value>`、`delete <repo> <artifact-id> <key>`、`search <repo> <key> <value>` |
| `upload` | `<repo> <file\|glob>... [--target-path P] [--flat] [--version V] [--property k=v]... [--build-name N] [--build-number M] [--build-url U] [--vcs-revision SHA]`:带着构建属性上传文件,见 [CI 命令](#ci-命令) |
| `bundle` | `create <name> <version> [--description D] [--pipeline P]`、`add <name> <version> (--repo R --path P... \| --from-build NAME/NUMBER [--repo R]...)`、`seal <name> <version> [--gpg-key K]`、`show <name> <version>`:供 CI 使用的[发布捆绑包](../repositories/release-bundles.md),见 [CI 命令](#ci-命令) |
| `promote` | `<name> <version> --stage S [--target-repo R] [--notes T] [--dry-run]`:晋级一个已封存的捆绑包,见 [CI 命令](#ci-命令) |
| `delta` | `list <repo> <pkg-id>`、`get <repo> <pkg-id> --from <sha256> <dest>` |
| `apply`、`diff`、`export` *管理员* | `apply -f PATH [flags]`、`diff -f PATH [flags]`(有变更时退出 2)、`export [--kind K] [--with-members] [-o DIR]`:从 YAML 清单做声明式配置,旗标见[声明式命令](#声明式命令) |
| `import` | `nexus\|artifactory ...`,见[导入](#从-nexus-或-artifactory-导入) |
| `system` | `info`(版本、状态、commit、构建时间、Go 版本、操作系统、架构、运行时间、数据库和存储状态;管理员得到详细端点,其他用户只有版本和状态) |
| `version`、`help` | 仅本地,不调用服务端 |

布尔旗标用 Go 语法:`--public`、`--disabled`,以及 `--active=false` / `--enabled=false` 用来关闭一个默认 true 的旗标。更新类命令只发送你传入的旗标,所以 `--public=false` 或 `--disabled=false` 只改那个字段。

`auth passwd`、`auth token create` 和 `auth token revoke` 用你的账号密码在临时 cookie 会话上登录(服务端对 API 令牌调用者拒绝这些操作)。密码在提示时不回显,或用 `--password-stdin` 从 stdin 读取;`--username` 默认为已保存令牌的所有者。

`storage create|update --config` 只用于非机密设置:CLI 会拒绝内联配置中含看起来像凭据的键(`secret`、`password`、`key`、`token`、`cred`、`connstr`、`sas`),因为 argv 在进程列表中可见。把凭据放进文件并用 `--config-file FILE`,或用 `--config-file -` 从 stdin 读取 JSON。

### 项目命令

角色见[项目](../security/projects.md)。

- `create <name> [--display-name N] [--description D] [--owner USERNAME]`:`--owner` 供全局管理员使用。其他用户需要 `projects.self_create`。
- `show <name>` 以 `my_role` 显示你的角色。
- `update <name> [--display-name N] [--description D]`:项目所有者可以运行它。
- `update` 上仅管理员可用的策略旗标:`--allowed-formats F,F`、`--allowed-repo-types T,T`、`--repo-name-prefix P`、`--allow-public-repos[=false]`、`--max-repositories N`、`--token-max-ttl-days N`。
- `add-member <name> (<user-id> | --username U) [--role viewer|developer|maintainer|owner]`:默认角色是 `viewer`。
- `set-role <name> <user-id> <role>` 改变成员的角色。`rm-member <name> <user-id>` 移除成员。
- `groups <name>` 列出项目用户组。`add-group <name> <group-id|group-name> [--role viewer|developer|maintainer]` 添加一个。`rm-group <name> <group-id|group-name>` 移除一个。

### 声明式命令

`apply`、`diff` 和 `export` 需要全局 `manage` 权限。见[声明式配置](declarative.md)。

```sh
oa apply -f manifests/ -R --prune
oa diff  -f manifests/ -R          # exits 2 when there are changes
oa export --kind Repository -o ./out
```

- `apply` 和 `diff` 共用:`-f PATH`(文件、目录或 `-` 表示 stdin;可重复)、`-R`(下探子目录)、`--kind K`(可重复)、`--prune`、`--prune-all`、`--force-secrets`、`-o json`。
- 仅 `apply`:`--continue-on-error` 在失败后继续应用(退出状态仍为 1)。`--validate-only` 离线检查清单并退出。
- `diff` 在服务端与清单一致时退出 `0`,发现差异时退出 `2`,出错时退出 `1`。
- `export [--kind K] [--with-members] [-o DIR]` 把当前配置写成清单。

### 删除仓库

`oa repo delete <name>` 需要以仓库名作为确认,没有它会以 `400 confirmation_required` 拒绝请求:

```sh
oa repo delete old-repo --confirm old-repo     # scripts and CI
oa repo delete old-repo                        # on a terminal: prompts "Type the repository name to confirm:"
```

`--confirm` 必须等于名称;不匹配会在本地失败,不发请求。没有 `--confirm` 且 stdin 不是终端时,命令退出 1 并提示你传入 `--confirm <name>`。CLI 把该值作为 `?confirm=` 发送。仓库会移入[回收站](../operations/trash.md)并保留其保留期(默认 7 天),而不是被销毁,除非它的保留期为 0。

### Docker 垃圾回收

`oa repo gc <name>` 对托管 Docker 仓库运行[仓库垃圾回收](../formats/docker.md#垃圾回收)（全局管理员）。

```sh
oa repo gc images --dry-run        # 列出将删除的内容
oa repo gc images                  # 在终端中：询问 "Type 'yes' to confirm"
oa repo gc images --yes            # 脚本和 CI
```

- 不带 `--yes` 时，删除前会询问；标准输入不是终端时拒绝运行。
- `--grace` 接受整秒的时长（`24h`、`90m`）。不指定时使用服务器配置的宽限期。`0` 会关闭宽限期，可能删掉正在进行的推送内容。
- 如果仓库会删除已过期的镜像，超过 [`quay.expires-after`](../formats/docker.md#quay-镜像过期) 时间的镜像也会被删除，即使带有标签或仍在宽限期内。
- 命令会等到运行结束。停止命令不会停止服务器上的运行。其间再次运行会以 `409` 失败。
- `--format json` 打印服务器的报告。释放的数据在 `blobDeletion.grace`（默认 24 小时）之后才从存储后端删除。

### 回收站

```sh
oa trash list                                  # every trashed item, repositories included (admin)
oa trash list --repo my-repo --kind maven_artifact
oa trash restore raw_artifact <id> --repo my-repo
oa trash restore repository <id>               # admin
oa trash purge docker_tag <id>                 # asks "Type 'yes' to confirm"; --yes skips the prompt (admin)
oa trash purge --repo my-repo --all --yes      # empty that repository's trash (repository manage permission)
oa trash purge --all --yes                     # empty the whole trash: items of every repository, not trashed repositories (admin)
```

- `list` 打印 `ID`、`KIND`、`REPOSITORY`、`NAME`、`VERSION`、`SIZE`、`DELETED_AT`、`DELETED_BY` 和 `PURGE_AT`(`--format json` 时是所有字段)。不带 `--repo` 时使用管理员端点;带 `--repo` 时使用仓库端点,它只需要该仓库的删除权限。`--kind` 按 kind 过滤(`repository`、`maven_artifact`、`npm_version`、`docker_manifest` 等;完整列表见[回收站](../operations/trash.md#类别))。
- `restore <kind> <id>` 恢复一项,并用 `--format json` 打印它。冲突(路径或版本在此期间被重新发布,或仓库本身在回收站中)会以 1 退出并显示服务端的 `409` 消息。恢复仓库需要管理员端点(不带 `--repo`)。
- `purge <kind> <id>` 立即永久删除该项。没有 `--yes` 时,它会在终端上要求确认,stdin 不是终端时拒绝运行。
- `purge --repo NAME --all` 清空仓库的所有回收站项(`DELETE /api/v1/repositories/{name}/trash`),需要仓库 `manage` 权限而不是管理员。不带 `--repo` 的 `purge --all` 清空所有仓库的回收站(`DELETE /api/v1/trash`,仅管理员;只清除项,回收站中的仓库需用 `purge <kind> <id>` 逐个清除)。`--repo` 要求 `--all`,两者都要求同样的确认(`--yes` 跳过)。服务端每个请求最多清除 1000 项;CLI 重复直到不剩任何项,并打印总数。
- `oa repo create|update --trash-retention-days N` 设置按仓库的保留期(`0` 立即删除,`update` 上的 `default` 回到服务端范围的设置);`--immutable-releases[=false]` 阻止删除或覆盖已发布版本。见[不可变发布](../operations/trash.md#不可变发布)。

### 复制与移动

`oa cp <source> <target> <package>@<version>` 把某个包版本复制到另一个同格式的托管仓库,`oa mv` 则移动它(源文件进入源的回收站)。两者都接受 `--dry-run`、`--force`(管理员),以及用来替代版本号的 `--sha256` 和可选的 `--path`。见[复制与移动](../repositories/copy-and-move.md)。

### 客户端设置

`oa setup <repo>` 打印仓库的基础 URL,并为其格式的每个客户端打印配置和发布到它的命令,以及客户端把凭据保存在哪里(与 Web UI 相同的片段,以 `<USERNAME>` 和 `<TOKEN>` 作为占位符)。`--client npm` 只保留一个客户端;`--format json` 打印 [`GET /api/v1/repositories/{name}/client-setup`](ci.md#从脚本配置包客户端) 的文档。

### 传输

上传和下载通过 CLI 流式处理,不会缓冲整个文件。

| 命令 | 行为 |
|---|---|
| `oa artifact upload <repo> <file>` | 上传一个文件到托管仓库。仓库的格式决定端点,能用的格式就是 [`oa upload`](#oa-upload) 的那些(raw、Maven、Ivy、sbt、deb、rpm、pacman、Ansible、Composer);Alpine 仓库接受带 `--branch`、`--apk-repo` 和 `--arch` 的 `*.apk` 文件(见 [Alpine](../formats/apk.md#发布))。其他格式会被拒绝,并给出要使用的原生客户端的消息(`npm publish`、`docker push` 等),见[格式](../formats/README.md) |
| `oa artifact upload --presigned [flags] <repo> <file>` | raw 仓库的直传存储上传,见[预签名上传](#预签名上传) |
| `oa backup download <id> <dest>` | 先写到 `<dest>` 旁边的临时文件,同步后重命名到 `<dest>` |
| `oa sbom download <repo> <id> <dest>` | 同上 |
| `oa delta get <repo> <pkg-id> --from <sha256> <dest>` | 同上;从给定基础版本下载增量补丁 |

新下载的文件只对其所有者可读(权限 0600),所以私有制品和审计导出绝不会全局可读。覆盖已有文件时保留该文件的权限。像 `/dev/null` 这样的设备或管道会被直接写入。Ctrl-C 或 SIGTERM 停止传输,删除临时文件,并在服务端中止分片上传。

`oa auth login`、`oa auth logout --revoke` 和密码类命令在向非回环服务端用明文 http 发送密码时会发出警告。`oa auth login` 拒绝空 API 令牌,并不动已保存的凭据。

带构建属性的 CI 上传用 [`oa upload`](#oa-upload);没有 `oa download` 命令。

### 预签名上传

`oa artifact upload --presigned [--path P] [--content-type T] [--multipart] [--part-size SIZE] [--parallel N] <repo> <file>` 把一个文件直传到存储后端、写入 raw 仓库。它在 S3、GCS、Azure 上可用,在文件系统或 OCI 存储上通过服务端签名的中继 URL 也可用。见[预签名 URL](../operations/storage.md#预签名-url)。

1. CLI 对文件做哈希并向服务端请求预签名的 `PUT`(`POST /api/v1/repositories/{repo}/uploads`)。
2. 它把字节上传到对象存储。你的 OpenArtifact 令牌绝不发送到那里。
3. 它调用 `.../uploads/{id}/complete`。服务端把对象读回来,校验大小和 sha256,并记录该制品。

旗标:

- `--path P` 是远程路径。它默认为文件名。
- 大于 5 GiB 的文件自动分片上传。`--multipart` 强制分片。
- `--part-size` 设置分片大小,例如 `128M`。
- `--parallel N` 设置并发分片数:默认 4,最多 16。

失败的分片会带退避重试。如果某个分片彻底失败,服务端会中止上传。只要服务端返回 `409 upload_in_progress`,`complete` 调用就会重试。

### CI 命令

`oa upload`、`oa bundle` 和 `oa promote` 是为 CI 任务做的:用 `--format json` 打印一个 JSON 文档(把全局旗标放在命令之前),成功退出 `0`,任何失败退出 `1`,stderr 输出 `Error: <message>`。设置、非管理员令牌和插件用法见 [CI 集成](ci.md)。它们需要 `oa` 0.10.0 或更新;`oa --format json version` 打印 `{"version","go","os","arch"}`(未打过标记的构建中 `version` 为 `dev`)。

#### `oa upload`

```sh
oa --format json upload <repo> <file|glob>... [--target-path P] [--flat] [--version V] \
   [--property k=v]... [--build-name N] [--build-number M] [--build-url U] [--vcs-revision SHA]
```

上传到托管的 `ansible`、`composer`、`deb`、`ivy`、`maven`、`pacman`、`raw`、`rpm` 或 `sbt` 仓库。令牌需要该仓库上的 `read` 和 `write`。

- **ansible:** 一个 collection `NAMESPACE-NAME-VERSION.tar.gz`,通过 Galaxy API 发布([ansible](../formats/ansible.md))。
- **composer:** 一个软件包 zip,上传到 `packages/upload/VENDOR/NAME/VERSION`。`vendor/name` 和版本来自该 zip 的 `composer.json`([composer](../formats/composer.md))。
- **pacman:** 软件包及其 `.sig`,按文件名存储在 `os/<arch>/` 下([pacman](../formats/pacman.md))。
- **其他格式、代理仓库和组合仓库:** 拒绝,并提示使用原生客户端(`docker push`、`npm publish`、`twine` 等)。

每个上传的制品都会得到[属性](../repositories/properties.md):来自旗标的 `build.name`、`build.number`、`build.url` 和 `vcs.revision`,加上任何 `--property k=v`。自定义属性的同名键优先于构建旗标。

参数是文件或 glob(`*`、`?`、`[...]`,以及表示任意深度的 `**`);给 glob 加引号以免被 shell 展开。没有匹配的模式、目录或缺失的文件会在上传任何东西之前报错。

远程路径(ivy、maven、raw、sbt;deb 和 rpm 保留服务端从软件包推导的名称,并拒绝 `--target-path`):

| 旗标 | `dist/a/b.tgz` 的远程路径 |
|---|---|
| 无 | `dist/a/b.tgz`(给定路径,相对于工作目录) |
| `--flat` | `b.tgz` |
| `--target-path rel/1.0/` | `rel/1.0/dist/a/b.tgz`(结尾的 `/` 使它成为目录前缀) |
| `--target-path rel/1.0/ --flat` | `rel/1.0/b.tgz` |
| `--target-path rel/b-1.0.tgz`,单个文件 | `rel/b-1.0.tgz`(精确路径) |
| `--target-path rel`,多个文件 | `rel/<path>`(一个目录) |

`--version V` 为文件本身不声明版本的格式设置软件包版本;只有 `composer` 使用它,针对没有 `version` 字段的 `composer.json`(它优先于文件已有的 `version`)。

绝对路径或爬到工作目录之外的路径(`..`)需要 `--flat`。Ivy、Maven 或 sbt 路径必须是仓库布局(`com/acme/lib/1.0/lib-1.0.jar`)。

每个文件都在本地做哈希,并与服务端存储的摘要比较(Maven 通过 `.sha256` 附属文件);不匹配会使上传失败。文件按顺序上传,命令在第一次失败时停止。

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

`url` 是下载 URL(deb 和 rpm 为软件包下载端点),`id` 是[属性](../repositories/properties.md)使用的制品 id。对 deb 和 rpm,`path` 是本地文件名;存储的文件名(即 `bundle add --path` 和捆绑包项使用的那个)来自软件包元数据。失败时,带 `--format json` 的 stdout 仍会带上出错之前已上传的内容,外加消息:

```json
{"uploaded": [ ... ], "error": "unexpected response: PUT /repos/raw/releases/a.txt: HTTP 403: forbidden"}
```

#### `oa bundle` 与 `oa promote`

```sh
oa --format json bundle create <name> <version> [--description D] [--pipeline NAME]
oa --format json bundle add    <name> <version> --repo R --path P [--path P]...
oa --format json bundle add    <name> <version> --from-build NAME/NUMBER [--repo R]...
oa --format json bundle seal   <name> <version> [--gpg-key K]
oa --format json bundle show   <name> <version>
oa --format json promote       <name> <version> --stage S [--target-repo R] [--notes T] [--dry-run]
```

- `create` 创建一个[草稿捆绑包](../repositories/release-bundles.md);`--pipeline` 按名称附加一个已有流水线。
- `add --repo R --path P...` 按 `oa upload` 打印的路径添加一个仓库的制品(deb 和 rpm:存储的文件名;Ivy 和 sbt:仓库路径;Maven:仓库路径;raw:路径)。匹配不到任何制品,或匹配到多个制品的路径,是错误。
- `add --from-build NAME/NUMBER` 添加属性为 `build.name=NAME` 和 `build.number=NUMBER` 的每个制品(在**最后一个** `/` 处切分,所以 `NAME` 可以含斜杠,例如 Jenkins 的 `folder/job/main`)。它搜索令牌可读的托管仓库,或只搜索 `--repo` 指定的那些(可重复)。没有任何制品同时带有这两个属性时是错误。同一内容添加两次(按仓库和 SHA-256 计)只算一次。
- `seal` 冻结捆绑包;`--gpg-key` 用密钥 id、指纹或 `config` 对其清单签名(运维把 id 交给任务,密钥列表仅管理员可见)。
- `promote` 把已封存的捆绑包复制进 `--stage` 的仓库。当流水线阶段已绑定仓库时 `--target-repo` 可选。`--dry-run` 运行晋级的所有检查并报告会复制什么,但不改变任何东西(`promoted` 随后带 `"dry_run": true`,且捆绑包保持其阶段)。

所有捆绑包命令都会打印捆绑包:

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

| 字段 | 何时出现 |
|---|---|
| `bundle`、`version`、`state`(`draft`、`sealed`、`archived`)、`url` | 始终;`url` 是 Web UI 页面 `<server>/bundles/<name>/<version>`,它需要管理员 |
| `description`、`pipeline_id`、`current_stage`、`created_by`、`sealed_at`、`gpg_key_id` | 设置时 |
| `added` | `bundle add`:发送的项数(去除重复后) |
| `items` | `bundle add`(它添加的项)和 `bundle show`(所有项) |
| `promoted` | `promote`:`items` = 捆绑包中的项,`copied`/`existing`/`replaced` 同[晋级响应](../repositories/release-bundles.md#响应与副作用) |

不带 `--format json` 时,每个命令打印一行摘要。

#### 权限

这些命令都不需要管理员:一个在所涉仓库上具有 `read` 和 `write` 的令牌就够了。见 [CI 集成](ci.md#最小权限的-ci-令牌)和[捆绑包权限](../repositories/release-bundles.md#权限)。

### 从 Nexus 或 Artifactory 导入

用 `oa import` 从另一台服务端复制仓库。

- **Nexus 3 或 Artifactory:** `oa import nexus|artifactory --source-url URL --repo SRC[:DST]...` 复制托管仓库。格式:Cargo、Conan、Conda、Debian、Docker/OCI、Go、Helm、Ivy、Maven(也包括 Gradle)、npm、NuGet、PyPI、raw、RPM、RubyGems 和 sbt。它保留创建时间和属性,校验校验和并可续传。旗标和细节见[从 Nexus 或 Artifactory 迁移](../migration/nexus-artifactory.md)。
- **源凭据:** 从文件、stdin 或 `OA_IMPORT_SOURCE_TOKEN` 读取,绝不从命令行读取。
- **OpenArtifact 0.14:** `oa import openartifact --source-url URL --all` 把 0.14 实例的每个托管仓库复制进一个新的 0.15 实例,所有格式。
- **配置:** `oa import config openartifact --source-url URL --output DIR` 把配置写成 `oa apply` 清单,并带一份映射报告。见[从 OpenArtifact 0.14 迁移](../migration/openartifact.md#操作手册014-到-015)。
