<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 0ab8e60b4361c427fef4ae3b9a2da01bbc7848498e9eae65da1a07568808ada6 -->

# 升级

> 简体中文 · [English](../../getting-started/upgrading.md)

用本页把一个正在运行的 OpenArtifact 迁到更新的版本而不丢数据，并撤销出错的升级。你只替换二进制或镜像；服务端在启动时自行把数据库向前迁移。

先看[升级前](#升级前)，按[你的安装方式](#用-docker-compose-升级)照做，再读你当前版本到新版本之间每个版本的[版本说明](#版本说明)。[回滚](#回滚)说明如何退回去。

## 升级前

1. 读你跳过的每个版本的说明，从每节顶部的 **必须做的事** 列表开始。版本及其生成的说明见 [GitHub releases 页面](https://github.com/openartifact/openartifact/releases)。
2. 备份数据库和 blob 存储（[备份](../operations/backup.md)）。回滚两者都需要。blob 存储的副本请使用存储桶或卷的快照：`oa backup create` 生成的归档不包含[恢复日志](../operations/rebuild-from-storage.md)的边车记录。
3. 妥善保存[必须保留的机密](#必须保留的机密)，升级时原样复用。
4. 如果你运行多个副本，请查看版本说明里是否有 **Recreate 升级** 警告。有些版本（0.5.0 和 0.6.0）无法让新旧副本同时运行。
5. 可选：先单独跑一次迁移（[分开执行迁移](#与发布分开执行迁移)）。

升级后调用 `GET /health`。`version` 字段显示正在运行的版本，`status` 应为 `healthy`。

## 用 Docker Compose 升级

在新版本的检出目录里运行以下命令：

```sh
git fetch --tags && git checkout vX.Y.Z
diff docker/.env.example docker/.env   # look for new required variables
make docker-up                         # rebuilds the image and recreates the container
```

- 每次升级后都用 `docker/.env.example` 对比 `docker/.env`。新增的必需变量会让 `docker compose` 停下来，并给出点名该变量的提示。
- `make docker-up` 运行 `docker compose -f docker/docker-compose.yml --env-file docker/.env up -d --build`，并写入版本、提交和构建时间。
- 四个具名卷在升级后保留：`postgres_data`、`artifacts_data`、`backups_data` 和 `scanner_cache`。绝不要用 `docker compose down -v` 来升级，它会删除这些卷。
- 迁移在新容器启动时运行。
- 想直接运行已发布的镜像而不是本地构建，把服务镜像设为 `ghcr.io/openartifact/openartifact:X.Y.Z`，再运行 `docker compose pull && docker compose up -d`。
- compose 文件固定了 PostgreSQL 主版本，新版本可能改变它：0.27.0 把它从 18 升到 19，需要导出并恢复。见[把 PostgreSQL 18 卷迁移到 PostgreSQL 19](#把-postgresql-18-卷迁移到-postgresql-19)。

### 把 PostgreSQL 18 卷迁移到 PostgreSQL 19

从 0.27.0 起，compose 文件运行 `postgres:19-alpine`。PostgreSQL 19 无法启动由 18 写入的数据目录：`postgres` 容器会不断重启（`docker compose ps` 显示 `Restarting`），OpenArtifact 一直等待它。你的数据完好地保存在 `postgres_data` 卷中，只需要导出再恢复到 19 集群。

开始之前：

- 把下面的脚本保存为检出目录中的 `pg18-to-19.sh`，在检出目录中用 `sh pg18-to-19.sh` 运行，使用同一个 `docker/.env`。不要把它粘贴到交互式 shell 中：`set -e` 会在第一个错误时关闭该 shell。
- 脚本把文件放在检出目录之外的 `~/openartifact-pg18-backup` 中，因为 `make docker-up` 会把检出目录发送给镜像构建。该目录需要大约两倍于数据库大小的可用空间：导出文件和旧卷的副本。
- 脚本通过 Compose 项目找到卷，所以会遵循 `COMPOSE_PROJECT_NAME`。如果你给 `docker compose` 使用 `-p`，请在运行脚本时改为把 `COMPOSE_PROJECT_NAME` 设为该名称，这样最后的 `make docker-up` 会启动同一个项目。

```sh
set -euC  # 任何一步失败就停止；绝不覆盖已有文件
umask 077 # 下面的文件包含全部数据和密码哈希
C() { docker compose -f docker/docker-compose.yml --env-file docker/.env "$@"; }
B=$HOME/openartifact-pg18-backup
mkdir -p "$B"
VOL=$(C config | sed -n 's/^name: //p')_postgres_data
# 按 Compose 的解析方式读取数据库用户（docker/.env 不是 shell 脚本）。
PGUSER=$(C run --rm --no-deps -T --entrypoint printenv postgres POSTGRES_USER)
# 最多等待两分钟，通过 TCP 等待容器中的服务器就绪：镜像在初始化期间运行的
# 临时服务器只接受套接字连接。容器一旦不再运行，就输出它的日志并停止。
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
  # 恢复中途停止：在新卷上重新开始。$B 中的文件保留。
  C down
  docker volume rm "$VOL"
  rm -f "$B/pg18-restore.sql"
else
  docker volume inspect "$VOL" >/dev/null # 卷不存在就在这里停止

  # 1. 停止所有服务并保留卷（绝不要用 `down -v`）。
  C down

  # 2. 用临时的 PostgreSQL 18 容器挂载旧卷并导出，然后检查导出是否完整。
  docker run -d --name oa-pg18 -v "$VOL":/var/lib/postgresql docker.io/postgres:18-alpine
  ready oa-pg18
  docker exec oa-pg18 pg_dumpall --clean --if-exists -U "$PGUSER" > "$B/pg18-dump.sql"
  docker rm -f oa-pg18
  tail -n 3 "$B/pg18-dump.sql" | grep -q 'PostgreSQL database cluster dump complete'

  # 3. 备份旧卷并检查备份可读，然后用空卷替换它。
  docker run --rm -v "$VOL":/v:ro -v "$B":/b docker.io/alpine sh -c \
    "test ! -e /b/pg18-volume.tgz && umask 077 && tar czf /b/pg18-volume.tgz -C /v . \
     && tar tzf /b/pg18-volume.tgz >/dev/null && chown $(id -u):$(id -g) /b/pg18-volume.tgz"
  docker volume rm "$VOL"
fi

# 4. 在新卷上启动 PostgreSQL 19。
C up -d postgres
ready "$(C ps -aq postgres)"

# 5. 恢复，遇到第一个错误就停止。新集群中已经有你的用户，它不能删除或创建自己：
#    去掉这两条语句。pg_dumpall 只在需要时给名称加引号。
grep -vxF -e "DROP ROLE IF EXISTS $PGUSER;" -e "DROP ROLE IF EXISTS \"$PGUSER\";" \
          -e "CREATE ROLE $PGUSER;" -e "CREATE ROLE \"$PGUSER\";" \
          "$B/pg18-dump.sql" > "$B/pg18-restore.sql"
C exec -T -e PGOPTIONS=-cclient_min_messages=warning postgres \
  psql -X -q -v ON_ERROR_STOP=1 -U "$PGUSER" -d postgres < "$B/pg18-restore.sql" > /dev/null

# 6. 启动 OpenArtifact（如果运行已发布的镜像，改用 `C up -d`）。
make docker-up
```

- 任何一步失败，脚本都会停止；服务器停止或两分钟内没有就绪时，脚本会输出它的日志和状态后停止。在导出完整、卷备份可读之前，不会删除任何东西。
- 如果 `~/openartifact-pg18-backup` 中留有之前运行产生的 `pg18-dump.sql`、`pg18-restore.sql` 或 `pg18-volume.tgz`，脚本会停止而不是覆盖它们：请先把它们移走。
- 如果恢复因错误而停止，OpenArtifact 不会启动。先排除原因（通常是磁盘已满），再运行 `sh pg18-to-19.sh --restore-again`。它会删除恢复了一部分的 PostgreSQL 19 卷，并在新卷上重新恢复导出；这三个文件保留。
- 这三个文件只有你能读取。确认数据无误后再删除它们：登录并打开一个仓库。
- `artifacts_data` 卷不受影响。

如果想继续使用 PostgreSQL 18，请在运行脚本之前，把 `docker/docker-compose.yml` 中 `postgres` 服务的镜像改为 `docker.io/postgres:18-alpine`，然后运行 `make docker-up`。卷照常启动，无需导出。之后升级时需要再次固定它，因为新版本的检出目录带有 `postgres:19-alpine`。

脚本删除旧卷之后，仅固定 18 只会让 PostgreSQL 在空数据库上启动。要在那时回到 18，请在 OpenArtifact 使用它之前，用副本重建旧卷，按上面的方法固定 `postgres:18-alpine`，然后运行 `make docker-up`。使用脚本开头的 `C`、`B` 和 `VOL` 这几行：

```sh
C down
docker volume rm "$VOL"
docker volume create --label com.docker.compose.project="${VOL%_postgres_data}" \
  --label com.docker.compose.volume=postgres_data "$VOL"
docker run --rm -v "$VOL":/v -v "$B":/b:ro docker.io/alpine tar xzf /b/pg18-volume.tgz -C /v
```

## 用 Helm 升级

chart 有自己的版本，与应用版本分开。镜像标签默认为 chart 的 `appVersion`；用 `image.tag` 覆盖它。

```sh
helm upgrade openartifact oci://ghcr.io/openartifact/charts/openartifact \
  --namespace openartifact -f my-values.yaml
# classic repository: helm repo update && helm upgrade openartifact openartifact/openartifact -n openartifact -f my-values.yaml
```

- Pod 在启动时应用迁移（`config.migrateOnStart`，默认 `true`）。滚动更新期间，旧 Pod 继续针对已迁移的 schema 运行，直到被替换。较旧的版本不保证能配合较新的 schema。
- 只有一个 `ReadWriteOnce` 卷时，Deployment 使用 `Recreate`，所以升级会有短暂停机。对象存储或 `ReadWriteMany` 卷则允许滚动更新。
- chart 会生成一个 Secret（`AUTH_HMAC_KEY`、`OPENARTIFACT_SECRET_KEY`）并在升级时复用它。这对 `helm template` 无效，而 Argo CD 及类似工具用的正是它。请自行创建 Secret 并设置 `secrets.existingSecret`。

chart 的选项见 [chart README](https://github.com/openartifact/helm-charts/blob/main/charts/openartifact/README.md)。

## 升级二进制

1. 停掉旧进程。
2. 用新版本替换 `openartifact` 二进制（以及 `resetpw`）。
3. 检查配置：`./openartifact verify openartifact.yaml`。
4. 用同一份配置启动它。

把你的文件与新的 `openartifact.example.yaml` 和仓库根目录的 [`.env.example`](../../../.env.example) 对比，找出新增的键（[配置](configuration.md)）。

## 必须保留的机密

升级、恢复和副本之间都要让这些设置保持一致：

| 设置 | 它保护什么 |
|---|---|
| `OPENARTIFACT_SECRET_KEY` | 加密的值：Webhook 机密、上游密码、SSO 客户端机密、AI 密钥、存储凭据、签名密钥 |
| `AUTH_HMAC_KEY` | OIDC 和 SAML 登录的登录状态 |
| `OPENARTIFACT_SAML_SP_CERT` 和 `OPENARTIFACT_SAML_SP_KEY` | 在你身份提供商处注册的 SAML 服务提供者证书 |
| `BASE_URL` | Webhook 和事件里的 SAML 回调地址及链接 |

如果你丢失或改动了其中一个：

- **`OPENARTIFACT_SECRET_KEY`：**以加密形式存储的值（`enc:v1:...`）将无法再解密。移除该键会让读取它们失败。首次设置它时，既有的明文值仍可读。
- **`AUTH_HMAC_KEY`：**进行中的 OIDC 和 SAML 登录会失败。会话和 API 令牌不受影响。如果你不设置它，服务端会生成一次随机密钥，存入数据库并在副本间共享。已配置的值优先。
- **SAML 密钥和证书：**如果你不设置它们，服务端会生成一对自签名证书，存入数据库；设置了 `OPENARTIFACT_SECRET_KEY` 时加密存储。如果数据库丢失，新的一对必须在身份提供商处重新注册。
- **`BASE_URL`：**SAML 实体 ID 和 ACS URL 由它推导，所以改动它会破坏既有的身份提供商注册。不设置时，软件包元数据里的链接跟随请求的主机。

Docker Compose 需要 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY`，只要 `docker/.env` 里有一个未设置就拒绝启动。它还会透传 `BASE_URL` 和 `OPENARTIFACT_TRUSTED_PROXIES`。SAML 密钥和证书需要一份 compose 覆盖文件；见[安装](installation.md#docker-compose)。把 `docker/.env` 和任何 compose 覆盖文件放进你的备份。

## 版本与镜像标签

- 仓库根目录的 `VERSION` 文件是发布版本。发布从 `vX.Y.Z` 标签切出，除非 `VERSION` 等于去掉 `v` 的标签，否则发布工作流会失败。
- 带 `-` 的标签（例如 `v1.0.0-rc.1`）是预发布。
- 镜像发布到 `ghcr.io/openartifact/openartifact`，支持 `linux/amd64` 和 `linux/arm64`，标签为 `X.Y.Z`（无 `v`）和 `X.Y`。`latest` 标签只在没有预发布后缀的标签上移动。生产环境请固定到确切的 `X.Y.Z`。
- 发布归档（`openartifact_<version>_<os>_<arch>.tar.gz`、`oa_...`）和 `SHA256SUMS` 附在 GitHub release 上。要校验它们，见[安装](installation.md#发布归档)和[签名](../security/signing.md)。
- 不带 `-ldflags` 构建的二进制会报告版本 `dev`。compose 文件从检出目录构建，并从 `OPENARTIFACT_VERSION`、`OPENARTIFACT_COMMIT` 和 `OPENARTIFACT_BUILD_TIME` 取版本、提交和构建时间（默认 `dev`、`unknown`、`unknown`）。`make docker-up` 从 `VERSION` 文件和 git 填充它们。
- `openartifact -version` 打印二进制被打上的版本信息。

## 数据库迁移

- 迁移是构建进二进制的 SQL 文件，按文件名顺序应用。服务端把每个已应用的文件连同校验和记录在 `schema_migrations` 表里。
- 除非 `MIGRATE_ON_START=false`，否则每次启动都会运行。多个副本可以同时启动：每个迁移只会有一个应用它。
- 每个文件在自己的事务里运行。名为 `*.no_tx.sql` 的文件不放在事务里，因为 `CREATE INDEX CONCURRENTLY` 无法在事务中运行。
- **只向前。**没有回退迁移。如果某个已应用迁移的校验和与二进制里的不符，服务端会停下并报 `checksum drift` 错误。
- 失败的迁移会回滚，服务端记录 `auto-migrate failed` 并以状态 1 退出。
- 用新二进制对旧数据库运行会应用待执行的迁移。没有演练模式。
- **例外：**0.15 只带一个压缩基线，并拒绝 0.14 数据库。见 [0.15.0](#0150)。新的迁移从 `002` 开始。

### 与发布分开执行迁移

设置 `MIGRATE_ON_START=false`（必须就是这个全小写字符串），用同一份数据库设置，在启动新版本之前把迁移作为一次性步骤运行：

```sh
./openartifact -migrate                     # binary: applies migrations and exits
docker compose -f docker/docker-compose.yml run --rm openartifact ./openartifact -migrate
```

设置 `MIGRATE_ON_START=false` 后，服务端记录 `automatic migrations skipped`，不检查 schema 版本。新二进制对未迁移的数据库可能在查询时失败。从源码检出目录，`make migrate` 做同样的事。

## 回滚

迁移只向前，所以退回意味着恢复升级前做的备份：

1. 停掉新版本。
2. 恢复升级前做的数据库备份。
3. 恢复与该备份匹配的 blob 存储快照——如果其间有制品被上传或删除，或者[恢复日志](../operations/rebuild-from-storage.md)运行过：它会把边车记录写入 blob 存储。恢复日志默认开启。
4. 启动较旧的版本。

较旧的二进制不会拒绝迁移更新的数据库，因为它只检查自己知道的迁移。较新的 schema 不保证能配合它，所以不要跳过恢复。另见[灾难恢复](../operations/disaster-recovery.md)。

## 版本说明

最新的在前。每个版本以 **必须做的事** 开头；其下的文字列出细节。跳过版本时，读你当前版本与目标版本之间的每一节。

### 0.34.1

**必须做的事**

无。建议所有 0.34.0 及更早版本的安装升级。[迁移](#数据库迁移) `079` 只替换一个数据库函数。

**变化**

- **通过预签名 URL 上传。** 大小和 SHA-256 按实际存储的字节检查，与客户端设置的 `Content-Encoding` 无关。在 Google Cloud Storage 上，`complete` 拒绝以 `Content-Encoding: gzip` 存储的对象：上传时不要带该请求头。
- **NuGet 最小发布时长。** 上游尚未登记的版本，其 `.nupkg` 和 `.nuspec` 返回 `403`，与版本列表一致（列表本来就不包含它）。见 [NuGet 最小发布时长](../formats/nuget.md#最小发布时长与策展)。
- **修改密码。** 必须修改密码的用户要设置不同的密码：新密码与当前密码相同时，`POST /api/v1/auth/change-password` 返回 `400`。请检查设置首个密码的脚本。
- **Hugging Face 代理。** 慢速客户端不再拖慢对其他代理仓库的请求。
- **大型仓库。** 删除、清除或恢复含大量文件的仓库更快。
- **下载。** 范围下载直接从偏移处打开 blob。使用冷存储层或副本时，预签名下载保持启用。
- **Terraform 代理。** 移除已缓存的版本会删除它的文件。
- **Maven 组。** 成员的旧 `maven-metadata.xml` 在顶层写有发布版本时，各版本仍会列出。
- **npm。** 取消发布某个版本时，保留同时被移到其他版本的 dist-tag。没有变化时，`npm deprecate` 也会成功。
- **RubyGems。** `gem yank --platform ruby` 只撤回 `ruby` 构建。不带 `--platform` 时，与以前一样撤回该版本的所有构建。
- **CRAN 和 Conda 代理。** 查询归档期间，已归档的 CRAN 软件包不再返回 `404`。缓存索引中没有的 Conda 软件包会让代理刷新该索引，每分钟最多一次。
- **Docker。** 共享层的推送不再因数据库死锁而互相阻塞。
- **清理和配额。** 已删除文件的用量随删除一起归还，且只归还一次。
- **用户。** 编辑用户不再取消强制修改密码。
- **错误响应。** 托管仓库读取失败时，响应带 `Cache-Control: no-store`。
- **OSV webhook。** 某个生态系统的首次导入在完整匹配之前保持静默，重启后也是如此。

### 0.34.0

**必须做的事**

请检查适用于你的条目。除非另有说明，都在升级后进行。[迁移](#数据库迁移)改动过的数据行不会还原，请先备份。

- **制作新备份。** 只有本版本生成的归档才包含策展规则、许可证和存储策略以及隔离记录。
- **重新扫描 `deb` 软件包。** 扫描含有 `deb` 软件包的镜像和托管仓库：扫描现在按 Debian 源软件包查找，因此可能报告以前漏掉的公告（`libssl3` 的公告记在 `openssl` 名下）。
- **重新扫描许可证。** 许可证允许列表现在按每个文件或版本、依据软件包声明的许可证判断。请重新运行许可证扫描以更新已存结果。
- **镜像门禁。** 如果阻止型许可证策略设置了 `allowed_licenses`，`GET …/gate?digest=` 和 `oa gate` 可能会拒绝以前放行的镜像：SBOM 中的每个软件包都必须有允许的许可证。见[面向流水线的门禁](../security/scanning.md#面向流水线的门禁)。
- **扫描列表。** 脚本和 API 客户端要分页读取 `GET /api/v1/repositories/{name}/vuln/scans`：它默认每页返回 50 次扫描（`page`、`per_page` 最多 100、`total`、`has_more`）。
- **扫描列表中的漏洞。** 如果要读取每次扫描的 `vulnerabilities`，请向该接口传入 `include_vulnerabilities=true`：默认不返回。也不要再从 `oa vuln list --format json` 读取它。
- **扫描导入。** 对于与声明格式不符的文档、失败或没有 `results` 的 SARIF run，以及没有 ID 的发现项，`POST …/vuln/scans/import` 返回 `422`。请检查流水线。见[扫描导入](../security/scanning.md#容器镜像)。
- **代理的磁盘空间与上限。** 检查临时文件的可用空间：服务端同时从上游最多下载 32 个文件，每个仓库最多 16 个，元数据另有 32 个名额。
- **旧的下载上限。** 设置 `OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES=16` 可让文件保持 16 个名额。此时元数据也是 16 个，一个仓库在两者中各最多使用 8 个。
- **项目令牌。** 重新签发失效的令牌：角色高于其创建者当前角色的令牌会被撤销。
- **机密发现项。** 升级前存储的发现项，其 `line_hint` 为空。如有需要请重新扫描。
- **从存储重建。** 在依赖 `openartifact rebuild --deep` 之前，先[为现有边车记录签名](../operations/rebuild-from-storage.md#签名)：它会跳过丢失了元数据且未签名的对象。
- **封锁仓库。** `blocked` 现在也会拒绝对托管仓库和组仓库的读取和写入。如果仍在使用的仓库设置了它，请先将其设为 `false`。见[封锁仓库](../repositories/hosted-proxy-group.md#封锁仓库)。
- **`.deb` 文件的链接。** 托管的 `.deb` 只在软件包索引给出的路径上提供。请更新使用其他路径的脚本。
- **Quay 兼容 API。** 一个权限目标只覆盖一个镜像，不覆盖其名称之下嵌套的镜像。升级会删除不再属于任何仓库的机器人账号、团队和目标。
- **OIDC 信任策略。** 对于共享签发者，新建策略或修改其签发者或条件时，必须指明完整的所有者。现有策略继续有效，并记录一条警告。见[免令牌 CI](../integrations/ci.md#免令牌-cioidc-令牌交换)。
- **分层策略。** `path_glob` 现在匹配 Docker 清单和层的镜像名称，而不是 digest。请用模拟运行检查选择 Docker 内容的策略。见[策略](../operations/storage-tiering.md#策略)。
- **`oa apply` 清单。** `True` 和 `TRUE` 会被读作 `true`。如果清单使用这些写法（例如 `immutable_releases`），请运行 `oa diff`。
- **`oa` 的服务端 URL。** 会做出更改的命令只跟随指向同一主机的 `307` 或 `308`。请把 `--server` 或 `OA_SERVER` 设为访问服务端实际使用的 URL。
- **锁文件检查。** `oa check` 会读取 npm、pnpm 和 Yarn 锁文件中更多的条目，以前通过的作业可能失败。
- **Tekton。** 更新已安装的任务和 StepAction：上传失败或 Snapshot 无法读取时，任务现在会失败。
- **Alpine 镜像数据。** 如果你自行设置了 OSV 镜像的 `ecosystems`，请添加 `Alpine` 以扫描 `apk` 软件包。
- **回收站 API 客户端。** Terraform 提供商列在类别 `terraform_module` 下；API 和 CLI 不再有 `terraform_provider` 类别。

**变更。**

- **迁移。** `053` 到 `078` 添加列、表、视图、函数和索引。`062` 要求做一次完整的 OSV 重新匹配，`065` 修复 blob 键，`071` 清空已存机密发现项的 `line_hint`，`076` 收窄 Quay 目标，`077` 删除孤立的 Quay 对象。以前存储的 Maven POM 会在后台重新读取。见[数据库迁移](#数据库迁移)。
- **耗时的迁移与锁。** `059`、`060` 和 `073` 建索引时不阻塞写入，大表上需要一些时间。`057` 还会检查整个审计日志。部分迁移最多等待 5 或 10 秒获取锁；超时后启动以 `migration failed` 停止。请重新启动服务端；如果再次发生，请选择较空闲的时间。其他迁移会无限期等待，因此不要在数据库备份运行时升级。
- **所有副本都运行新版本之后再使用新设置。** 旧版本会忽略主机名映射、`security_read`、缓存保留期、`keep_downloaded_since_days` 和 `npm_audit_upstream`，也不记录下载。
- **独立主机名上的 Docker 仓库。** `docker.hostnames` 在某个主机名的根路径提供一个仓库，因此代理仓库可用作 registry mirror（[#726](https://github.com/openartifact/openartifact/pull/726)）。见[独立主机名上的仓库](../formats/docker.md#独立主机名上的仓库)。
- **只读安全访问。** `security_read` 权限动作授予发现项、扫描结果、SBOM 和 VEX 文档的读取权限，不含其他（[#727](https://github.com/openartifact/openartifact/pull/727)）。见[读取安全结果](../security/rbac.md#读取安全结果)。
- **Alpine 漏洞扫描。** 镜像和 `apk` 仓库中的 `apk` 软件包由 OSV、Trivy 和 Grype 扫描，支持 Alpine 3.2 到 3.25（[#728](https://github.com/openartifact/openartifact/pull/728)）。见 [Alpine 软件包](../security/scanning.md#alpine-软件包)。
- **清理保留有下载的版本。** `keep_downloaded_since_days` 保留近期被下载过的版本。已存储的内容视为在升级时使用过（[#729](https://github.com/openartifact/openartifact/pull/729)）。见[保留有下载的版本](../repositories/cleanup-and-quotas.md#保留有下载的版本)。
- **代理缓存保留期。** 代理仓库可以删除过旧或未使用的缓存文件，管理员也可以手动移除。两个保留期设置默认关闭（[#730](https://github.com/openartifact/openartifact/pull/730)）。见[缓存保留期](../repositories/hosted-proxy-group.md#缓存保留期)。
- **Dependency-Track 中的发布捆绑包。** 已封存的捆绑包可以作为一个项目推送，使用附加的 CycloneDX 文档或其条目合并后的 SBOM（[#731](https://github.com/openartifact/openartifact/pull/731)）。见[发布捆绑包](../security/dependency-track.md#发布捆绑包)。
- **`npm audit`。** npm 仓库根据本地 OSV 镜像数据回答。代理仓库可用 `npm_audit_upstream` 转发，默认关闭（[#732](https://github.com/openartifact/openartifact/pull/732)）。见 [npm audit](../formats/npm.md#npm-audit)。
- **Maven 依赖方。** 软件包版本会显示哪些已存 POM 声明了它，发现项可按引入它们的托管软件包筛选（[#733](https://github.com/openartifact/openartifact/pull/733)）。见[依赖方](../formats/maven.md#依赖方)。
- **被封锁的仓库。** `blocked` 拒绝所有内容读写，托管仓库和组合仓库同样适用，包括 Web 上传和下载、联邦和晋级（[#902](https://github.com/openartifact/openartifact/pull/902)）。见[封锁仓库](../repositories/hosted-proxy-group.md#封锁仓库)。
- **隔离与策展。** 两者同样适用于 Web 下载和缓存的代理文件。Docker 代理还会拦截被隔离镜像的层和子清单。清理和垃圾回收保留被隔离的内容（[#802](https://github.com/openartifact/openartifact/pull/802), [#902](https://github.com/openartifact/openartifact/pull/902), [#904](https://github.com/openartifact/openartifact/pull/904), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[隔离](../security/scanning.md#隔离)。
- **旧扫描造成的隔离会显示出来。** 仅被较早的扫描拦住的制品显示为已隔离，并列为发现项。扫描门禁页面的“放行”覆盖所有拦住它的扫描（[#861](https://github.com/openartifact/openartifact/pull/861), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[发现项列表](../security/findings.md#发现项列表)。
- **恶意软件包。** `MAL-` 公告定级为严重，重新匹配后已存发现项也一样（[#760](https://github.com/openartifact/openartifact/pull/760), [#792](https://github.com/openartifact/openartifact/pull/792)）。见[漏洞扫描](../security/scanning.md#漏洞扫描)。
- **漏洞与 SBOM 准确性。** `deb` 软件包按源软件包匹配，修复版本按发布线和完整的 RPM `epoch:version-release` 判断。没有修复版本的 SARIF 发现项不显示修复版本（[#855](https://github.com/openartifact/openartifact/pull/855), [#761](https://github.com/openartifact/openartifact/pull/761), [#803](https://github.com/openartifact/openartifact/pull/803), [#862](https://github.com/openartifact/openartifact/pull/862)）。见 [SBOM 与 VEX](../security/scanning.md#sbom-与-vex)。
- **安全数据导入。** 为空或远小于已加载数据的 KEV 或 EPSS 数据源会被拒绝，晚到的 OSV 记录会被导入，过大或格式错误的扫描结果会被拒绝（[#804](https://github.com/openartifact/openartifact/pull/804), [#857](https://github.com/openartifact/openartifact/pull/857), [#903](https://github.com/openartifact/openartifact/pull/903)）。见[数据与导入](../security/exploit-signals.md#数据与导入)。
- **API、UI 和 Dependency-Track 中的扫描。** 扫描列表分页，制品页面只加载该版本的扫描，被拒绝的 Dependency-Track 推送记为失败（[#776](https://github.com/openartifact/openartifact/pull/776), [#894](https://github.com/openartifact/openartifact/pull/894), [#863](https://github.com/openartifact/openartifact/pull/863)）。见[列出仓库的结果](../security/scanning.md#列出仓库的结果)。
- **许可证策略。** 每个文件、版本和组件单独判断，允许列表使用声明的许可证（[#858](https://github.com/openartifact/openartifact/pull/858), [#904](https://github.com/openartifact/openartifact/pull/904)）。见[许可证扫描与策略](../security/scanning.md#许可证扫描与策略)。
- **账号与令牌。** 不能通过组移除最后一名管理员。项目令牌不会超过其创建者的角色。共享 OIDC 签发者的处理更精确，数据库错误返回 `503`，而不是让你登出（[#860](https://github.com/openartifact/openartifact/pull/860), [#804](https://github.com/openartifact/openartifact/pull/804), [#904](https://github.com/openartifact/openartifact/pull/904), [#873](https://github.com/openartifact/openartifact/pull/873), [#766](https://github.com/openartifact/openartifact/pull/766), [#903](https://github.com/openartifact/openartifact/pull/903)）。见[项目令牌](../security/projects.md#项目令牌)。
- **不可变发布。** 并发写入和通过 Quay 兼容 API 删除时同样生效，返回 `409`（[#804](https://github.com/openartifact/openartifact/pull/804)）。见[不可变发布](../operations/trash.md#不可变发布)。
- **npm。** 基于过期的软件包元数据撤回发布返回 `409`，`npm deprecate` 保留 dist-tag。精简元数据会标明安装脚本，有版本的软件包总有 `latest` 标签。客户端会重新下载一次每个已缓存的软件包文档（[#770](https://github.com/openartifact/openartifact/pull/770), [#868](https://github.com/openartifact/openartifact/pull/868), [#759](https://github.com/openartifact/openartifact/pull/759), [#881](https://github.com/openartifact/openartifact/pull/881), [#763](https://github.com/openartifact/openartifact/pull/763)）。见 [npm](../formats/npm.md#撤回发布与弃用)。
- **`deb` 与 `rpm`。** 托管的 `.deb` 只在其 pool 路径上提供。源码 RPM 存为 `src` 或 `nosrc`。被替换的 RPM repodata 文件保留 15 分钟，`deb` 的 `all` 索引和 `Release` 现在正确（[#903](https://github.com/openartifact/openartifact/pull/903), [#886](https://github.com/openartifact/openartifact/pull/886), [#891](https://github.com/openartifact/openartifact/pull/891), [#887](https://github.com/openartifact/openartifact/pull/887), [#869](https://github.com/openartifact/openartifact/pull/869)）。见 [Debian](../formats/debian.md) 和 [RPM](../formats/rpm.md)。
- **其他格式。** 能找到转义过的文件名，能读取 ISO-8859-1 的 POM 和 Ivy 文件。修复了快照元数据、Cargo 的 `rust_version`、NuGet 自动补全和带外层目录的 Terraform 模块。中途中断的下载现在会失败（[#856](https://github.com/openartifact/openartifact/pull/856), [#864](https://github.com/openartifact/openartifact/pull/864), [#874](https://github.com/openartifact/openartifact/pull/874), [#865](https://github.com/openartifact/openartifact/pull/865), [#866](https://github.com/openartifact/openartifact/pull/866), [#802](https://github.com/openartifact/openartifact/pull/802), [#762](https://github.com/openartifact/openartifact/pull/762), [#771](https://github.com/openartifact/openartifact/pull/771), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[软件包格式](../formats/README.md)。
- **代理与组合仓库。** 一个仓库的慢速下载不再阻塞其他仓库。存储出错时保留缓存文件，校验和来源不可用时提供陈旧副本。无法检查成员权限的组合仓库返回 `503`（[#775](https://github.com/openartifact/openartifact/pull/775), [#758](https://github.com/openartifact/openartifact/pull/758), [#882](https://github.com/openartifact/openartifact/pull/882), [#883](https://github.com/openartifact/openartifact/pull/883), [#892](https://github.com/openartifact/openartifact/pull/892), [#893](https://github.com/openartifact/openartifact/pull/893), [#904](https://github.com/openartifact/openartifact/pull/904)）。见[代理仓库](../repositories/hosted-proxy-group.md#代理仓库)。
- **Docker 清理与恢复。** 垃圾回收保留被保留清单所依赖的内容，恢复的镜像会找回其共享层（[#765](https://github.com/openartifact/openartifact/pull/765), [#790](https://github.com/openartifact/openartifact/pull/790), [#799](https://github.com/openartifact/openartifact/pull/799), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[垃圾回收](../formats/docker.md#垃圾回收)。
- **存储与分层。** 主存储停机时，其他层级上的 blob 仍可读取，此时 `/ready` 保持就绪，因此请对 `/health` 设置告警。删除、重新上传和中断的 S3 连接现在处理正确（[#779](https://github.com/openartifact/openartifact/pull/779), [#781](https://github.com/openartifact/openartifact/pull/781), [#800](https://github.com/openartifact/openartifact/pull/800), [#872](https://github.com/openartifact/openartifact/pull/872), [#885](https://github.com/openartifact/openartifact/pull/885), [#899](https://github.com/openartifact/openartifact/pull/899)）。见[透明读取](../operations/storage-tiering.md#透明读取)。
- **备份、恢复与重建。** 恢复会保留策略、隔离记录、已存密钥和捆绑包签名，并能处理超过 2 GiB 的软件包表。镜像签名逐个判断（[#803](https://github.com/openartifact/openartifact/pull/803), [#900](https://github.com/openartifact/openartifact/pull/900), [#859](https://github.com/openartifact/openartifact/pull/859), [#755](https://github.com/openartifact/openartifact/pull/755)）。见[恢复会做什么](../operations/backup.md#恢复会做什么)。
- **后台任务与数据一致性。** 清理会记录失败的删除，慢速 webhook 端点不再拖延其他端点，中断的索引重新生成会再次运行。并发删除、配额重算和扫描不再冲突（[#757](https://github.com/openartifact/openartifact/pull/757), [#764](https://github.com/openartifact/openartifact/pull/764), [#772](https://github.com/openartifact/openartifact/pull/772), [#777](https://github.com/openartifact/openartifact/pull/777), [#801](https://github.com/openartifact/openartifact/pull/801), [#870](https://github.com/openartifact/openartifact/pull/870), [#888](https://github.com/openartifact/openartifact/pull/888), [#889](https://github.com/openartifact/openartifact/pull/889), [#890](https://github.com/openartifact/openartifact/pull/890), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[清理策略](../repositories/cleanup-and-quotas.md#清理策略)。
- **审计日志。** 删除、创建和撤销条目会写明仓库或令牌，项目活动加载更快，成功的可用性检查不再记录（[#767](https://github.com/openartifact/openartifact/pull/767), [#769](https://github.com/openartifact/openartifact/pull/769), [#768](https://github.com/openartifact/openartifact/pull/768)）。见[审计日志](../operations/monitoring.md#审计日志)。
- **CLI、清单与 Tekton。** `oa` 遇到会丢掉更改的重定向时报错，并检查更多锁文件条目。`oa import` 按路径匹配文件，`oa apply` 会发送缺少的上游密码（[#796](https://github.com/openartifact/openartifact/pull/796), [#853](https://github.com/openartifact/openartifact/pull/853), [#880](https://github.com/openartifact/openartifact/pull/880), [#852](https://github.com/openartifact/openartifact/pull/852), [#805](https://github.com/openartifact/openartifact/pull/805), [#854](https://github.com/openartifact/openartifact/pull/854)）。见 [CLI](../integrations/cli.md)。
- **Web UI。** 加载错误会显示出来，而不是空列表；分页和保存会保留你的位置和编辑内容；Docker 镜像可以加入发布捆绑包。配额编辑器保留精确的字节上限，并接受小数大小。一起选择的文件保留选择时的上传字段。韩语翻译已修正（[#756](https://github.com/openartifact/openartifact/pull/756), [#774](https://github.com/openartifact/openartifact/pull/774), [#805](https://github.com/openartifact/openartifact/pull/805), [#875](https://github.com/openartifact/openartifact/pull/875), [#876](https://github.com/openartifact/openartifact/pull/876), [#877](https://github.com/openartifact/openartifact/pull/877), [#878](https://github.com/openartifact/openartifact/pull/878), [#879](https://github.com/openartifact/openartifact/pull/879), [#884](https://github.com/openartifact/openartifact/pull/884), [#895](https://github.com/openartifact/openartifact/pull/895), [#896](https://github.com/openartifact/openartifact/pull/896), [#907](https://github.com/openartifact/openartifact/pull/907), [#909](https://github.com/openartifact/openartifact/pull/909), [#912](https://github.com/openartifact/openartifact/pull/912), [#914](https://github.com/openartifact/openartifact/pull/914), [#910](https://github.com/openartifact/openartifact/pull/910)）。见[存储配额](../repositories/cleanup-and-quotas.md#存储配额)。
- **依赖更新。** 更新了 Go、Web 和容器基础依赖，使用 `SCANNERS=grype` 或 `all` 构建的镜像包含 Grype 0.124.0（[#785](https://github.com/openartifact/openartifact/pull/785), [#788](https://github.com/openartifact/openartifact/pull/788), [#793](https://github.com/openartifact/openartifact/pull/793), [#795](https://github.com/openartifact/openartifact/pull/795)）。见[容器镜像](../security/scanning.md#容器镜像)。

### 0.33.0

**必须做的事**

升级前无需操作。现有仓库、分层策略和 Dependency-Track 设置的行为不变。升级后,如果下列情况适用,请检查:

- **漏洞扫描的 API 客户端。** 如果所请求的扫描器都不支持某个生态系统(例如 Helm 或 Swift),扫描现在返回 `400 validation_failed`。此前它会被保存为失败的扫描,对 Swift 则保存为没有漏洞的扫描。
- **证明(attestation)的 API 客户端。** 空的 `image=` 现在只表示默认镜像。要获取所有镜像,请省略该参数。
- **Dependency-Track 与容器镜像。** 旧版本创建的空项目会留在 Dependency-Track 中,请在那里删除。如果 `auto_push` 已开启且镜像通过过滤器,已有 SBOM 的镜像会在下次扫描时连同其组件一起推送;否则请用 `oa dtrack push` 推送。
- **含 `deb` 软件包的镜像。** 请重新扫描,以清除仅因缺少软件包 epoch 而报告的发现。
- **按 digest 部署的镜像。** 安全收件箱现在默认隐藏没有标签的镜像的发现。要查看它们,请在“镜像标签”筛选器中选择“有标签和无标签的镜像”。

**变更。**

- **迁移。** `048` 到 `052` 添加带默认值的列和一个 SQL 函数,不重写现有数据。`048`、`050`、`051` 和 `052` 最多等待 5 秒获取锁;超时后新版本会在启动时以 `migration failed` 停止。请重新启动它;如果再次发生,请选择较空闲的时间。
- **所有副本都运行新版本之后再使用新设置。** 旧版本会忽略 `upstream_urls`、`login_challenge`、新的分层策略条件和 Dependency-Track 过滤器。
- **一个 raw 代理使用多个上游。** `upstream_urls` 列出各上游,请求路径的第一段是主机名。可以通过 API 和 `oa apply` 设置;Web UI 只显示它([#700](https://github.com/openartifact/openartifact/pull/700))。见[一个 raw 代理中的多个上游](../repositories/hosted-proxy-group.md#一个-raw-代理中的多个上游)。
- **Maven 元数据不再列出被阻止的版本。** 启用策展时,Maven 代理的 `maven-metadata.xml` 不再列出被阻止的版本,其校验和与之匹配。没有剩余版本时返回 `404`;上游文档不是有效的元数据时返回 `502`。Ivy 和 sbt 代理不变([#723](https://github.com/openartifact/openartifact/pull/723)、[#684](https://github.com/openartifact/openartifact/issues/684))。见 [Maven](../formats/maven.md)。
- **Maven 代理的可用性检查。** 它现在根据缓存的 `maven-metadata.xml` 回答,而不是返回 `unknown`([#719](https://github.com/openartifact/openartifact/pull/719)、[#683](https://github.com/openartifact/openartifact/issues/683))。见[代理仓库与仓库组](../repositories/hosted-proxy-group.md)。
- **仓库组的登录质询。** `login_challenge` 默认关闭;开启后,当某个成员是私有的时,匿名请求得到 `401` 而不是 `404`([#722](https://github.com/openartifact/openartifact/pull/722)、[#687](https://github.com/openartifact/openartifact/issues/687))。见[登录质询](../repositories/hosted-proxy-group.md#登录质询)。
- **撤销发布任意时间的 npm 版本。** `allow_full_unpublish` 默认关闭;开启后取消托管 npm 仓库的 72 小时限制([#715](https://github.com/openartifact/openartifact/pull/715)、[#682](https://github.com/openartifact/openartifact/issues/682))。见 [npm](../formats/npm.md)。
- **在 Web UI 和 CLI 中运行 Docker 垃圾回收。** 仓库设置和 `oa repo gc` 都提供预览和运行([#714](https://github.com/openartifact/openartifact/pull/714)、[#699](https://github.com/openartifact/openartifact/issues/699))。见 [Docker](../formats/docker.md)。
- **按仓库类型的分层策略。** `repo_types` 选择托管或代理仓库,`exclude_repo_glob` 保护匹配仓库的 blob([#720](https://github.com/openartifact/openartifact/pull/720)、[#680](https://github.com/openartifact/openartifact/issues/680))。见[存储分层](../operations/storage-tiering.md)。
- **无标签镜像的发现。** 发现带有 `untagged` 字段,`untagged=true` 或 `untagged=false` 可筛选列表、汇总和导出。仪表板也不计入无标签镜像。CSV 导出新增最后一列 `untagged`([#724](https://github.com/openartifact/openartifact/pull/724)、[#692](https://github.com/openartifact/openartifact/issues/692))。标签已移动的镜像,其发现会保留名称([#713](https://github.com/openartifact/openartifact/pull/713))。见[安全发现](../security/findings.md)。
- **自动镜像扫描的扫描器。** `OPENARTIFACT_IMAGE_SCANNERS`(`scanners.image`,默认 `osv`)可从 `osv`、`trivy` 和 `grype` 中选择([#712](https://github.com/openartifact/openartifact/pull/712)、[#676](https://github.com/openartifact/openartifact/issues/676))。见[扫描](../security/scanning.md)。
- **漏洞扫描修复。** 镜像扫描保留 `deb` 软件包的 epoch([#695](https://github.com/openartifact/openartifact/pull/695)、[#677](https://github.com/openartifact/openartifact/issues/677))。Helm chart 和 Swift 软件包不再发送给无法匹配它们的 OSV([#696](https://github.com/openartifact/openartifact/pull/696)、[#693](https://github.com/openartifact/openartifact/issues/693)、[#706](https://github.com/openartifact/openartifact/pull/706)、[#694](https://github.com/openartifact/openartifact/issues/694)),不受支持的生态系统会被拒绝([#705](https://github.com/openartifact/openartifact/pull/705)、[#704](https://github.com/openartifact/openartifact/issues/704))。空仓库不再算作未扫描([#709](https://github.com/openartifact/openartifact/pull/709)、[#691](https://github.com/openartifact/openartifact/issues/691))。
- **Dependency-Track。** 容器镜像连同其 SBOM 的组件一起推送,每个标签一个项目。没有 SBOM 时,组件取自镜像的 `dependencies` 属性;完全没有组件的镜像为 `skipped`([#718](https://github.com/openartifact/openartifact/pull/718)、[#702](https://github.com/openartifact/openartifact/issues/702))。`releases_only`、`name_pattern` 和 `version_pattern` 限制自动推送([#721](https://github.com/openartifact/openartifact/pull/721)、[#686](https://github.com/openartifact/openartifact/issues/686))。见 [Dependency-Track](../security/dependency-track.md)。
- **Docker 镜像的证明。** Docker 镜像的 Attestations 标签页此前始终为空,现在会列出证明([#707](https://github.com/openartifact/openartifact/pull/707)、[#701](https://github.com/openartifact/openartifact/issues/701)),并且可以单独选择默认镜像([#717](https://github.com/openartifact/openartifact/pull/717)、[#710](https://github.com/openartifact/openartifact/issues/710))。见[证明](../security/attestations.md)。
- **DNS 查询有时间上限。** 保存主机名无法解析的 URL 时,10 秒后失败([#690](https://github.com/openartifact/openartifact/pull/690))。

### 0.32.0

**必须做的事**

无。所有现有的 SSO 提供商都保持 `client_auth: client_secret`,继续发送客户端密钥。

**变更。**

- **无客户端密钥的 SSO。** OIDC 提供商可以把 `oidc_config.client_auth` 设为 `private_key_jwt`(OpenArtifact 用一次性生成并加密保存在数据库中的密钥签署客户端断言,并在提供商表单和 API 中公布证书)或 `federated`(令牌文件,例如 Kubernetes 投射的服务账户令牌,每次登录都读取;或 AWS IAM 出站身份联合令牌)。两者都不需要 `client_secret`。新字段:`client_auth`、`client_key`、`federated_source`、`federated_token_file`、`federated_audience`。无迁移。`oa export` 和备份从不包含 `client_key`,恢复后这些提供商是停用的([#665](https://github.com/openartifact/openartifact/pull/665)、[#656](https://github.com/openartifact/openartifact/issues/656))。见[客户端身份验证](../security/sso.md#客户端身份验证)。
- **所有副本都运行新版本之后再切换提供商。** 旧版本会忽略 `client_auth`,不发送断言,所以在旧版本上通过已切换的提供商登录会失败。回退到旧版本之前,先把提供商改回 `client_secret`。旧版本保存提供商时会删除新字段。
- **同时编辑 SSO 提供商。** 带 `oidc_config` 的 `PATCH /api/v1/admin/sso-providers/{slug}` 在另一个请求同时更改它时返回 `409`。重新加载提供商后再试。
- **在 UI 中设置 SSO 用户组映射和权限映射。** 提供商表单可以编辑 `group_mapping`、`permission_mapping`、用户组 claim 和 SAML 用户组属性。用户组页面显示哪个提供商对应某个用户组,用户表单显示上次 SSO 登录时发送的用户组;升级后用户重新登录之前,该列表为空。迁移 `047` 为用户表添加一个空列,最多等待 5 秒获取锁([#669](https://github.com/openartifact/openartifact/pull/669)、[#646](https://github.com/openartifact/openartifact/issues/646))。见[在 UI 中映射用户组](../security/sso.md#在-ui-中映射用户组)。
- **`oa apply` 创建停用的 SSO 提供商时直接就是停用的。** 它不再先启用。
- **Void Linux(xbps)仓库。** 新格式 `xbps` 支持托管仓库和代理仓库;服务器生成索引并为软件包签名。托管仓库需要设置 `OPENARTIFACT_SECRET_KEY`。它的签名密钥不包含在备份或从存储重建中;PostgreSQL 转储会保留它。迁移 `046` 添加该格式和一个存放签名密钥的表,最多等待 10 秒获取锁([#667](https://github.com/openartifact/openartifact/pull/667))。见 [Void Linux (xbps)](../formats/xbps.md)。
- **恢复日志覆盖所有 Docker 行。** 此前它会跳过仓库默认镜像的 blob 和已索引 manifest 的标记,一致性扫描也可能以 `sidecar key does not match its row` 停止。下一次完整扫描(`recovery.journal.reconcileInterval`,默认 24 小时)会把缺失的边车记录加入队列,随后在后台写入。在该次扫描之后 `GET /api/v1/admin/recovery/status` 的 `backlog` 和 `retrying_rows` 都为 0 之前,从存储重建可能缺少这些行([#663](https://github.com/openartifact/openartifact/pull/663)、[#657](https://github.com/openartifact/openartifact/issues/657))。
- **Tekton:跳过的测试是错误。** `oa-report-check` 任务现在按文档所述,把 `SKIPPED` 的 `TEST_OUTPUT` 结果报告为 `error`,而不是 `success`。要报告其他状态,请设置 `STATUS`([#662](https://github.com/openartifact/openartifact/pull/662)、[#661](https://github.com/openartifact/openartifact/issues/661))。
- **`openartifact rebuild` 的版本不能低于写入边车记录的服务端。** 较旧的二进制不会恢复它无法读取的边车记录中的行,并把这些边车记录列为无效或不支持;它还会忽略自己不认识的列。重建只做合并:用当前的二进制再运行一次会恢复被跳过的行,但不会补上缺失的列;0.15 之前写入的边车记录[始终不会恢复](#0150)。如果较旧的二进制已经运行过重建,请让服务端保持停止,并先为 blob 存储做快照:服务端一旦启动,恢复日志就会替换仍保存着缺失值的原始边车记录。要找回这些值,请用当前的二进制从该快照重建到一个空数据库([#663](https://github.com/openartifact/openartifact/pull/663))。

### 0.31.0

**必须做的事**

无。所有代理仓库都保持 `inherit` 模式,所以它们的上游请求与之前一样。


**变更。**

- **Composer 策展规则匹配版本的每一种写法。** Composer 代理上针对 `1.1.0` 的规则现在也会挡住 `v1.1.0`、`1.1`、`1.1.0.0` 和 `1.1.0+build1`(Composer 把它们读作同一个版本),稳定性修饰符也不区分大小写。此前只挡住完全相同的写法,所以被阻止的版本换一种写法仍可安装。`allow` 规则同样变宽([#659](https://github.com/openartifact/openartifact/pull/659)、GHSA-68j2-445p-g6j5)。参见[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。
- 迁移 `045` 给 `group_package_owners` 加上可为空的 `sha256` 列,只改动目录(不重写表)。与 `042` 一样,它最多等待 5 秒获取锁。升级后每个 apk、deb、pacman 或 RPM 组合仓库的第一次完整重新生成,会把校验和一次性写入该组合仓库的每一行所有者记录。
- **Debian 组合仓库单独添加新发行版。** 对组合仓库尚未发布的发行版的首次请求只生成该发行版;已发布的发行版保持原样,直到下一次后台重新生成([#637](https://github.com/openartifact/openartifact/issues/637))。后台重新生成发现组合仓库的锁被占用时,现在会等待正在运行的生成,而不是大约 20 秒后放弃。参见 [Deb、RPM 和 pacman 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。
- 迁移 `043` 给延迟删除队列 `blob_deletions` 加上 `size_bytes` 列（`NOT NULL DEFAULT 0`）。与 `042` 一样，它最多等待 5 秒获取锁。运行迁移时已在队列中的条目按 0 字节计，因为它们的大小已无从得知；宽限期只是最短等待时间，这类条目可能在队列里停留得更久（备份租约占用、删除失败后重试，或清扫器已关闭），不承诺移除期限。新条目会记录大小。
- **存储页面显示待删除内容。** `GET /api/v1/admin/storage` 和 `/api/v1/admin/storage/primary` 返回 `pending_deletion`（`blob_count`、`size_bytes`），设置 > 存储后端把它显示在用量旁边，新指标 `openartifact_blob_deletions_pending_bytes` 导出字节数（[#651](https://github.com/openartifact/openartifact/pull/651)、[#654](https://github.com/openartifact/openartifact/pull/654)、[#645](https://github.com/openartifact/openartifact/issues/645)）。见[延迟删除 blob](../operations/storage.md#延迟删除-blob)。
- 迁移 `042` 只是给仓库表加四列。它最多等待 5 秒获取锁;如果超过这个时间,新版本会在启动时以 `migration failed` 停止。请再次启动,如果再次发生,请在更空闲的时候启动。
- **按仓库设置正向代理。** 全局管理员可以给代理仓库设置自己的模式(`inherit`、`direct`、`proxy` 或 `custom`)。新增的 `OPENARTIFACT_PROXY_UPSTREAM_CUSTOM_PROXIES`(`workers.proxyUpstreamCustomProxies`)列出 `custom` 可以使用的代理 URL;为空(默认)则关闭 `custom`([#648](https://github.com/openartifact/openartifact/pull/648)、[#601](https://github.com/openartifact/openartifact/issues/601))。见[按仓库选择正向代理](../repositories/hosted-proxy-group.md#按仓库选择正向代理)。
- **清空整个回收站。** `DELETE /api/v1/trash`(管理员)、设置 > 回收站 > 清空回收站以及 `oa trash purge --all` 会一次清除所有仓库中的回收站条目;回收站中的仓库保留([#649](https://github.com/openartifact/openartifact/pull/649)、[#642](https://github.com/openartifact/openartifact/issues/642))。参见[回收站](../operations/trash.md)。
- **组合仓库元数据超时。** `OPENARTIFACT_GROUP_METADATA_WAIT_TIMEOUT`(`workers.groupMetadataWaitTimeout`,默认 `2m`)和 `OPENARTIFACT_GROUP_METADATA_GENERATION_TIMEOUT`(`workers.groupMetadataGenerationTimeout`,默认 `15m`)设定请求等待 deb、rpm、pacman 或 apk 组合仓库元数据的时长,以及单次生成可运行的时长([#650](https://github.com/openartifact/openartifact/pull/650)、[#639](https://github.com/openartifact/openartifact/issues/639))。
- **隐藏客户端已无法获取的制品的发现。** 回收站中或已清除的软件包文件,以及没有存活 tag 或 manifest 的 Docker 镜像,其发现不再列出或计数;从回收站恢复后会重新出现(迁移 `044`,[#652](https://github.com/openartifact/openartifact/pull/652)、[#643](https://github.com/openartifact/openartifact/issues/643)、[#644](https://github.com/openartifact/openartifact/issues/644))。

### 0.30.0

**必须做的事**

- 启动任何新版本进程之前,先停止所有旧进程,无论其角色(`all`、`web` 或 `worker`)以及副本数量。这次升级不要使用滚动更新;在 Kubernetes 上,请先把旧版本缩容到零。与新进程同时运行的旧进程可能破坏扫描结果:
  - 旧的 `all` 或 `worker` 进程不检查它的扫描是否仍是当前的那一次,所以它迟到的结果可能替换更新的结果。
  - 旧的 `all` 或 `web` 进程启动扫描时,会覆盖新进程正在运行的扫描,并在某次扫描完成前清空其发现项。
  - 旧的 `all` 或 `web` 进程收到正在扫描的镜像的新 SBOM 时,不会请求再次扫描,因此较新的 SBOM 不会被扫描。

  进程停止期间,为 worker 排队的扫描会保留,由新的 worker 运行。

- 迁移 `037` 到 `041` 不需要任何操作。它们只添加列和两张新表,不重写任何已有数据。每个迁移最多等待锁 5 秒;如果超时,新版本会在启动时以 `migration failed` 停止。请再次启动它;如果再次发生,请换一个较空闲的时间。
- 升级后,一个后台任务会读取已存储的 Maven pom(托管的和缓存的),以列出它们的依赖方。它在启动时以及每 6 小时运行一次,每次处理少量 pom,所以在大型实例上,依赖方标签页会在几轮之后才填满。
- 升级前,找出两类代理仓库:带上游凭据且 `upstream_url` 为非回环地址 `http://` 的代理,以及要求令牌的非回环 `http://` registry 的 docker 代理。
- 升级后这些代理会拒绝每个会携带凭据或令牌的上游请求,服务器日志会说明原因。被拒绝的请求会得到未过期的缓存文件,过期文件只按[继续提供陈旧副本](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本)所述提供,否则返回 `502`。
- 把它们逐个改为 `https`。删除凭据也适用于第一类,但不适用于其 registry 要求令牌的 docker 代理:它需要 `https` registry。
- 包含此类代理的 apk、deb、pacman 或 rpm 组,在代理修复之前可能在其发布的索引中缺少该成员的包。修复代理后,检查每个这样的组的索引是否重新列出这些包。
- 修改上游 URL 或凭据会清空代理的缓存,raw 代理的保留文件除外。请在缓存可以重新填充的时候做这项修改。

**升级期间排队或运行中的漏洞扫描。** 除表中说明的情况外,你不需要重新启动它们:

| 升级时的扫描 | 新版本的处理 |
|---|---|
| 由旧进程排队且未完成 | 新 worker 接管并运行一次。如果同一制品已先启动了更新的扫描,排队的那次会被丢弃。 |
| 显示为 `scanning`、但其进程已停止的镜像扫描 | 自动重新启动,约在该扫描最后一次更改后 30 到 36 分钟。 |
| 显示为 `scanning`、但其进程已停止的软件包扫描 | 不会自行重新启动。在该扫描最后一次更改后约 13 分钟内,对它的新扫描返回 `409 conflict`;之后请重新启动扫描。 |
| 停止旧进程时被中断、现在显示为 `failed` 或 `partial` 的镜像或软件包扫描 | 不会自行重新启动。请重新启动扫描。 |
| 旧进程扫描期间可能收到 SBOM 的镜像 | 旧版本没有记录还需要再扫描一次。无论扫描和 SBOM 显示的日期如何,都请重新扫描该镜像:旧扫描可能在 SBOM 到达之后才完成,却没有读取它。 |

只有以下情况需要你自己重新启动扫描:

- 软件包扫描在最后一次更改约 13 分钟后仍显示为 `scanning`。对于旧版本启动的扫描,对它的任何更改(例如隔离决定)都会重新开始这段等待。
- 因停止旧版本而被中断的镜像或软件包扫描,显示为 `failed` 或 `partial`,时间在停止前后。
- 在旧版本扫描期间可能收到 SBOM 的镜像,即使其扫描看起来比 SBOM 新。

**变更。**

- **只让部分上游经过转发代理。** 在 `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true` 时,`OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS`(`workers.proxyUpstreamProxyHosts`)列出使用代理的主机(`host`、`*.domain`);其他主机都直接获取。为空(默认)时所有上游仍经过代理([#620](https://github.com/openartifact/openartifact/pull/620)、[#601](https://github.com/openartifact/openartifact/issues/601))。见[只让部分上游经过代理](../repositories/hosted-proxy-group.md#只让部分上游经过代理)。
- **Maven 依赖方。** Maven 仓库的制品页面新增依赖方标签页,列出其 pom 声明了本包的包;`GET /api/v1/repositories/{name}/packages/{id}/dependents` 返回它们(迁移 `041`,[#624](https://github.com/openartifact/openartifact/pull/624)、[#599](https://github.com/openartifact/openartifact/issues/599))。见 [Maven](../formats/maven.md#依赖方)。
- **下载次数。** 托管的 Conda 和 PyPI 文件现在会统计下载次数([#603](https://github.com/openartifact/openartifact/pull/603))。对于托管的 apk、cargo、conda、gitlfs、nix、nuget、pypi 和 terraform 仓库,版本页面显示该版本的下载次数和最后一次下载时间,`GET /api/v1/repositories/{name}/packages/{id}` 返回 `download_count` 和 `last_downloaded_at`(迁移 `040`,[#623](https://github.com/openartifact/openartifact/pull/623)、[#602](https://github.com/openartifact/openartifact/issues/602))。
- **版本页面显示镜像扫描和 SBOM。** docker 标签的安全和 SBOM 标签页、汇总计数以及隔离读取存储在其清单摘要下的结果;发现项页面用一个现存标签来命名镜像;有发现项的扫描会出现在仓库活动的 `scans` 类别中([#625](https://github.com/openartifact/openartifact/pull/625))。
- **隔离决定可以指明所针对的扫描。** `POST /api/v1/repositories/{name}/{vuln,license,secrets}/scans/{id}/quarantine` 接受可选的 `if_updated_at`;如果扫描在此之后发生了变化,则不做任何更改并返回 `409 scan_changed`([#625](https://github.com/openartifact/openartifact/pull/625))。
- **在界面中编辑权限目标。** 权限页面可以编辑目标并管理其持有者;用户组和用户页面显示其权限目标([#621](https://github.com/openartifact/openartifact/pull/621)、[#610](https://github.com/openartifact/openartifact/issues/610))。
- **API 返回组的成员。** 组仓库的响应带有 `member_repos`,即按优先级排列的成员。组设置表单不再以空的成员列表打开(此前添加一个成员会丢掉其他成员)([#622](https://github.com/openartifact/openartifact/pull/622)、[#609](https://github.com/openartifact/openartifact/issues/609))。
- **代理仓库大小包含缓存。** 仓库列表和用量中代理仓库的 `size_bytes` 计入其缓存文件;项目用量则单独以 `cache_size_bytes` 报告(迁移 `037` 和 `038`,[#613](https://github.com/openartifact/openartifact/pull/613))。
- **CRAN 代理的版本。** CRAN 代理提供 `Archive/<pkg>/`,因此 `remotes::install_version` 可以通过它工作,`oa check` 和 MCP `check_dependencies` 工具会列出其版本而不再是 `unknown`([#600](https://github.com/openartifact/openartifact/pull/600)、[#617](https://github.com/openartifact/openartifact/pull/617))。
- **PostgreSQL 18 到 19。** compose 文件自 0.27.0 起运行 PostgreSQL 19,它不会在 PostgreSQL 18 的卷上启动;迁移方法见[把 PostgreSQL 18 卷迁移到 PostgreSQL 19](#把-postgresql-18-卷迁移到-postgresql-19)([#619](https://github.com/openartifact/openartifact/pull/619)、[#597](https://github.com/openartifact/openartifact/issues/597))。
- **正在扫描的制品会拒绝第二次扫描。** 使用相同扫描器的扫描仍在运行时,`POST /api/v1/repositories/{name}/vuln/scan` 返回 `409 conflict`,软件包和镜像都是如此。当所有扫描槽位都被占用时,则返回 `429 too_many_scans`,对这样的第二次扫描也一样。没有扫描在运行时也可能返回 `409`,因为已存储的结果恰好同时被更改(例如隔离决定):请重新发送请求。在新扫描完成之前,先前的发现保持可见(迁移 `039`,[#626](https://github.com/openartifact/openartifact/pull/626))。
- **镜像扫描不再丢失。** 在镜像扫描期间或所有扫描槽位都被占用时到达的 SBOM,之后会得到自己的一次扫描;被服务器停止中断的镜像扫描也是如此。一旦有空闲的扫描槽位,worker 就会启动这类扫描,并每 5 分钟查找一次遗留的扫描([#626](https://github.com/openartifact/openartifact/pull/626))。
- **上游凭据需要 `https`。** 创建带凭据且 `upstream_url` 为非回环地址 `http://` 的代理会被以 `400` 拒绝。发送了 `upstream_url`、`upstream_username` 或 `upstream_password` 并留下这种组合的更新也一样([#627](https://github.com/openartifact/openartifact/pull/627))。见[上游地址与凭据](../repositories/hosted-proxy-group.md#上游地址与凭据)。
- **凭据不走明文 `http`。** 代理绝不会通过明文 `http` 把凭据或 registry 令牌发往非回环地址,重定向之后也一样。
- **来自旧上游的下载不会被缓存。** 当代理的上游地址或凭据变更时,仍在使用旧设置进行的下载不再与使用新设置的请求共用,其文件也不会被缓存([#635](https://github.com/openartifact/openartifact/pull/635))。
- **`golang.org/x/net` v0.65.0 和 `golang.org/x/crypto` v0.61.0**([#633](https://github.com/openartifact/openartifact/pull/633))。

### 0.29.0

**必须做的事**

- 没有。迁移 `035` 和 `036` 只添加带默认值的列(每个最多等待锁 5 秒)。`036` 之后,Maven 生态的 OSV 重新匹配会完整运行一次,为已有的仅元数据发现打上标记;升级后会有一次较长的重新匹配。

**变更。**

- **在路径前缀下提供服务。** 把 `BASE_URL` 设成带路径的地址(`https://example.com/artifacts`),Web UI、API 和所有注册表都在它下面提供([#579](https://github.com/openartifact/openartifact/pull/579))。见[发布在路径前缀下](installation.md#发布在路径前缀下)。
- **仅元数据的发现。** 代理的 Maven 版本若缓存里只有 `.pom`,其发现会标记为 `metadata_only`,可在发现收件箱、API 和导出中筛选;代理仓库可以用 `skip_metadata_only_findings` 跳过这类发现(迁移 `036`,[#584](https://github.com/openartifact/openartifact/pull/584)、[#580](https://github.com/openartifact/openartifact/issues/580))。
- **代理缓存来源。** 代理缓存条目第一次填充时会记录时间、发起者(用户、令牌或匿名)、IP 和 user agent;仓库管理员可在软件包页面和扫描详情中看到。升级前缓存的文件没有来源记录([#584](https://github.com/openartifact/openartifact/pull/584))。见[仅元数据的版本与缓存来源](../security/findings.md#仅元数据的版本与缓存来源)。
- **OIDC 信任策略可以签发访问令牌。** `token_kind: access` 让交换返回一个拥有服务账号全部权限(包括管理 API)的令牌;默认仍是 `deploy`(迁移 `035`,[#583](https://github.com/openartifact/openartifact/pull/583))。见[能管理的令牌](../integrations/ci.md#能管理的令牌)。
- **`pkg/declarative`。** `oa apply` 的引擎成为公开的 Go 包,带有逐对象的 `Reconciler`([#582](https://github.com/openartifact/openartifact/pull/582));Crossplane 提供者 [provider-openartifact](https://github.com/openartifact/provider-openartifact) 基于它构建。见[嵌入引擎](../integrations/declarative.md#嵌入引擎)。
- **从 Harbor 执行 `oa import`**,迁移 Harbor 项目中的容器镜像([#573](https://github.com/openartifact/openartifact/pull/573))。见[从 Harbor 迁移](../migration/harbor.md)。
- **Go 1.27.5 和 `golang.org/x/net` v0.64.0**,修复 GO-2026-7037、7038、7039、7049、7051 和 7052([#579](https://github.com/openartifact/openartifact/pull/579))。
- **中文文档**,位于 `docs/zh`([#572](https://github.com/openartifact/openartifact/pull/572)、[#588](https://github.com/openartifact/openartifact/pull/588))。

### 0.28.0

**必须做的事**

- 没有。本版没有迁移，也没有改变默认值。

**变更。**

- **更快的 GitHub Actions 缓存读取。** `github-actions` 后端的查找以突发方式消耗它在 GitHub 每分钟预算里的份额，而不是每 50 ms 一次；瞬时故障（连接错误、超时、429、5xx）会重试。读取失败仍会回退到上游。发布时一次上传四个 blob，被其他作业占用的 blob 稍后重试而不是直接失败（[#563](https://github.com/openartifact/openartifact/pull/563)）。
- **`flushTimeout` 存储选项**（`github-actions` 后端，默认 `2m`）：关闭时等待发布待处理 blob 的时长。到截止时间时，错误会报告还有多少 blob 未发布（[#563](https://github.com/openartifact/openartifact/pull/563)）。见 [GitHub Actions 缓存](../operations/github-actions-cache.md)。
- **GitHub Actions 缓存指标：** `openartifact_github_cache_lookups_total`、`openartifact_github_cache_publications_total`、`openartifact_github_cache_publications_pending` 和 `openartifact_github_cache_request_retries_total`（[#563](https://github.com/openartifact/openartifact/pull/563)）。见[指标](../../reference/metrics.md)。
- **通过 REST 获取客户端设置：** `GET /api/v1/repositories/{name}/client-setup` 和 `oa setup` 返回每种客户端的 URL 和配置片段（[#564](https://github.com/openartifact/openartifact/pull/564)）。
- **`oa promote --dry-run`** 预览捆绑包晋级而不做任何改动（[#564](https://github.com/openartifact/openartifact/pull/564)）。
- **可撤销的 CI 令牌。** OIDC 交换会返回令牌 id，`DELETE /api/v1/auth/tokens/self` 让 API 令牌撤销自己（[#564](https://github.com/openartifact/openartifact/pull/564)）。见 [CI](../integrations/ci.md)。
- **`oa check` 报告 `not_found`** 的代理上游返回 404 或 410 的软件包，而不是 `unknown`（[#564](https://github.com/openartifact/openartifact/pull/564)）。
- **上游 429 计为故障。** 上游限流时，代理仓库在 `max_stale_seconds` 内提供陈旧副本，和此前对 5xx 的行为一致（[#567](https://github.com/openartifact/openartifact/pull/567)）。
- **S3：RustFS 上的大 Docker 层。** 在复制 ETag 与分片源 ETag 不同的后端上，晋级分片上传不再以 `DIGEST_INVALID` 失败（[#569](https://github.com/openartifact/openartifact/pull/569)、[#568](https://github.com/openartifact/openartifact/issues/568)）。
- **GitHub Action：** [openartifact/setup-oa](https://github.com/openartifact/setup-oa) 安装 `oa`、通过 OIDC 交换登录并配置软件包客户端，或运行一个临时依赖缓存（[#280](https://github.com/openartifact/openartifact/issues/280)）。

### 0.27.0

**必须做的事**

- 如果前面有反向代理，把整个 `/v2/`（包括 `/v2/token`）路由到 OpenArtifact。`/v2/` 现在会回答 `401` 并带上 `Bearer realm="<public origin>/v2/token",service="openartifact"`，Docker 客户端会从该 realm 取令牌。代理必须传递公开的 `Host` 和可信的 `X-Forwarded-*` 头，或者你设置 `BASE_URL`，这样 realm 才带有客户端使用的地址。只转发部分 `/v2/` 路径的代理会破坏 `docker pull` 和 `docker login`。见 [Registry token service](../security/authentication.md#仓库令牌服务)。
- 如果你依赖 AI 默认值，请复查它们。没有 `ai.model` 时，模型现在是 `gpt-6-luna`（原来是 `gpt-4o-mini`），`ai.maxTokens` 默认 `4096`（原来是 `1024`）。固定了 `ai.model` 的不受影响，固定了 `ai.maxTokens` 的也不受影响。`openai` 提供商现在发送 `max_completion_tokens`，不发送 `temperature`；`azure`、`ollama` 和 `custom` 仍用 `max_tokens` 和 `temperature: 0.1`。见 [请求字段](../integrations/ai-analysis.md#请求字段)（[#558](https://github.com/openartifact/openartifact/pull/558)）。
- Compose 现在运行 `postgres:19-alpine`，不会在 PostgreSQL 18 的卷上启动，`postgres` 容器会不断重启。你的数据完好。请在 `make docker-up` 之前按[把 PostgreSQL 18 卷迁移到 PostgreSQL 19](#把-postgresql-18-卷迁移到-postgresql-19)操作，或在 compose 文件中固定 `postgres:18-alpine`（[#545](https://github.com/openartifact/openartifact/pull/545)、[#597](https://github.com/openartifact/openartifact/issues/597)）。
- 没有其他要求。迁移 `034` 在启动时应用：它新增 raw 代理仓库的 `retain_cached_files` 设置。

**变更。**

- **Docker registry 令牌流程。** `/v2/` 回答 Bearer 质询，`GET /v2/token` 签发有效期为 10 分钟的令牌：适用于以 Basic 密码发送的访问令牌或部署令牌（`docker login` 就是这么做的；账号密码仍被拒绝），或者在没有凭据时签发匿名令牌，所以公开仓库现在不用 `docker login` 也能拉取。预先发送令牌的客户端（curl、kaniko、CI 工具）照旧工作（[#557](https://github.com/openartifact/openartifact/pull/557)）。见 [Registry token service](../security/authentication.md#仓库令牌服务)。
- **GitHub Actions 缓存存储后端**（`github-actions`），面向临时 CI 实例，带 `publishMode` 选项（[#550](https://github.com/openartifact/openartifact/pull/550)）。见 [GitHub Actions 缓存](../operations/github-actions-cache.md)。
- **代理仓库经由正向代理。** 用 `workers.proxyUpstreamEnvProxy`（`OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY`，默认 `false`）时，代理仓库的上游请求会遵循 `HTTP_PROXY`、`HTTPS_PROXY` 和 `NO_PROXY`（[#560](https://github.com/openartifact/openartifact/pull/560)）。见[配置](configuration.md)。
- **`workers.proxyUpstreamStallTimeout` 已生效。** 该设置此前会被读取，但停滞超时始终是 60 秒；现在它真正生效（[#561](https://github.com/openartifact/openartifact/pull/561)）。本版本还更新了 Go 和 Web 依赖。
- **raw 代理仓库可以保留缓存文件**（`retain_cached_files`，迁移 `034`）（[#559](https://github.com/openartifact/openartifact/pull/559)）。见 [Raw](../formats/raw.md)。
- **仓库名中的点。** 仓库名可以包含点，但不能以点作为首字符（[#556](https://github.com/openartifact/openartifact/pull/556)）。
- **MCP `copy_artifacts` 和 `move_artifacts`** 工具，遵循 REST 复制和移动的规则（[#541](https://github.com/openartifact/openartifact/pull/541)）。见 [MCP](../integrations/mcp.md) 和[复制与移动](../repositories/copy-and-move.md)。
- **`oa check` 读取 `Package.resolved`、`pubspec.lock`、`renv.lock` 和 `Podfile.lock`**（[#543](https://github.com/openartifact/openartifact/pull/543)）。见 [CI](../integrations/ci.md)。
- **可用性批量检查会报告来自本地 OSV 镜像的 OSV 漏洞**（[#537](https://github.com/openartifact/openartifact/pull/537)、[#471](https://github.com/openartifact/openartifact/issues/471)）。

### 0.26.0

**必须做的事**

- 升级前重命名任何名为 `cran`、`gitlfs`、`p2`、`pub` 或 `swift` 的仓库。这些名字现在是格式前缀（`/repos/<format>/REPO`），所以用其中一个名字的仓库不再能通过通用 URL 访问，`maven`、`raw`、`ivy` 和 `sbt` 早已如此。
- 没有其他要求。迁移在启动时应用，且不会长时间加锁：
  - `030` 用 `CREATE INDEX CONCURRENTLY` 添加索引 `idx_ai_results_tags_lower`，所以不会阻塞写入。
  - `031` 给 `repositories` 添加可为空的 `deploy_target_id` 列。
  - `032` 添加 `artifact.copied` 审计动作。和 `033` 一样，它把检查约束以 `NOT VALID` 放宽，并在单独文件里校验。
  - `033` 把六个新格式加入允许的仓库格式。它在一个短事务里把 `chk_repo_format` 以 `NOT VALID` 放宽，并在单独的 `*_validate.no_tx` 文件里校验，不阻塞写入。不新建表；新格式使用通用的软件包表。

**变更。**

- **六个新格式**，于是 Sonatype Nexus Repository 的每种格式都有了对应（[#522](https://github.com/openartifact/openartifact/issues/522)）：
  - **Swift 软件包**（`swift`）：在 `HOST/repos/swift/REPO` 提供 Swift 包仓库协议（SE-0292，按 SE-0391 发布）的托管、代理和组合仓库，供 `swift package-registry` 使用。见 [Swift](../formats/swift.md)。
  - **CocoaPods**（`cocoapods`）：CocoaPods CDN（默认 `https://cdn.cocoapods.org`）的代理仓库，供 `pod install`、`pod search` 和 `pod spec cat` 使用。通过 http 的 podspec 源和 GitHub git 源会被改写为经代理下载；podspec 和源码归档会被缓存，并按其发布的校验和验证。见 [CocoaPods](../formats/cocoapods.md)。
  - **Pub**（`pub`）：在 `HOST/repos/pub/REPO` 提供托管、代理（默认上游 `https://pub.dev`）和组合仓库，供 `dart pub` 和 `flutter pub` 使用。见 [Pub](../formats/pub.md)。
  - **R 软件包**（`cran`）：在 `HOST/repos/cran/REPO` 提供托管、代理（默认上游 `https://cloud.r-project.org`）和组合仓库，采用 CRAN 布局（`src/contrib`、`Archive`、Windows 和 macOS 的二进制树），供 `install.packages()` 和 `renv` 使用。见 [CRAN](../formats/cran.md)。
  - **Git LFS**（`gitlfs`）：在 `HOST/repos/gitlfs/REPO`（`lfs.url`）提供 Git LFS 批处理 API 的托管仓库，令牌、配额、隔离和回收站与其他格式相同。不支持文件锁定（锁定端点回答 `501`）。见 [Git LFS](../formats/gitlfs.md)。
  - **Eclipse p2**（`p2`）：在 `HOST/repos/p2/REPO/` 提供 p2 更新站点的代理仓库，包括复合仓库，供 Eclipse 和 Tycho 使用。镜像 URL 会从制品元数据里移除，使下载留在代理上。见 [Eclipse p2](../formats/p2.md)。
- **通过组合仓库发布。** 组合仓库可以把它自己的一个托管成员指定为 `deploy_target`（`oa repo update GROUP --deploy-target MEMBER`，或 Web UI 里该组合仓库的设置）。客户端随后发布到组合仓库的 URL——也就是它们安装时用的那个——上传会存入该成员，并适用该成员的授权、配额、策略、扫描和 Webhook；审计条目记录 `via_group`。它覆盖 ansible、cargo、composer、conan、conda、go、helm、ivy、maven、nix、npm、nuget、pypi、raw、rubygems、sbt 和 terraform；通过组合仓库删除仍回答 `405`（[#510](https://github.com/openartifact/openartifact/issues/510)）。见[通过组合仓库发布](../repositories/hosted-proxy-group.md#通过组合仓库发布部署目标)。
- **在同格式的托管仓库之间复制和移动制品**：`POST /api/v1/repositories/{source}/copy` 和 `/move`、`oa cp` 和 `oa mv`，以及制品页面上的 *复制到…* / *移动到…*，每个都支持演练。不复制任何字节；属性会一并带上，扫描结果不会（目标按自己的策略扫描）。移动会把源文件放进回收站，那里可以恢复。需要对源有读权限、对目标有写权限，移动还需要对源有删除权限（[#511](https://github.com/openartifact/openartifact/issues/511)）。见[复制与移动](../repositories/copy-and-move.md)。
- **原生产品包。** 每个发布都附带服务端（含 systemd 单元）和 `oa` CLI 的 `.deb` 与 `.rpm` 包，支持 amd64 和 arm64。见[原生产品包](installation.md#原生软件包deb-与-rpm)。
- **受限令牌使用其范围与所有者权限的交集。** 用 `scopes` 指定了一个未分配给其所有者的权限目标（通常是管理员的令牌被限制在一个新建的狭窄目标上）创建的令牌此前被拒绝一切。它现在按文档工作：当某个范围目标覆盖该请求，且所有者自己的目标也允许时，请求才被允许。访问永远不超过所有者的权限，范围已分配给所有者的令牌行为如故。
- **Web UI 里的 AI 分析结果。** 管理员在制品页面的 **安全** 标签页上能看到某个版本的最新分析，无论结果如何（此前干净的或失败的运行什么都不显示），并能在那里重新运行；仓库会有一个 **AI 分析** 标签页，按状态列出其分析。见 [AI 分析](../integrations/ai-analysis.md)。
- **按 AI 标签搜索。** `GET /api/v1/search?q=TERM` 和 Web UI 搜索还会返回 AI 分析中有标签等于该词的制品，不区分大小写，范围限于你能读取的仓库。见[按标签搜索](../integrations/ai-analysis.md#按标签搜索)。
- **`oa check` 读取 `go.sum`。** 它列出的每个模块版本都会针对 Go 仓库检查，包括只以 `/go.mod` 列出的（go 命令也会经代理取该文件）。`--fetch` 会像构建那样请求每个版本的 `.info`，以及每个模块的版本列表，所以模块没有的发布是 `not_found` 而不是 `unknown`。`go.sum` 既不记录请求方（没有 REQUIRED BY 列，`"dependency_graph": false`），也不记录仅测试的模块（`--no-dev` 被拒绝）。
- **AI 连接测试和模型列表使用生效的配置。** 无请求体的 `POST /api/v1/admin/ai/test` 和 `GET /api/v1/admin/ai/models` 读取与工作进程相同的环境和 YAML 设置；此前在仅用环境变量的配置下，它们测试的是默认的 OpenAI 端点（[#507](https://github.com/openartifact/openartifact/issues/507)）。
- **Visual Studio 中的 NuGet 搜索。** 服务索引会公布带版本的 `SearchQueryService/3.0.0-beta` 和 `SearchAutocompleteService/3.0.0-beta` 资源，Visual Studio 的包管理器需要它们来搜索源。
- **带超范围数字的 Conda 上传。** 包索引的 JSON 里含 PostgreSQL `jsonb` 无法存储的数字（例如 `1e131072`）时，上传不再以 `500` 失败；该键被丢弃，就像含 NUL 的键一样。
- **依赖。** Go 模块、Web 包和构建工具已更新。

### 0.25.1

**必须做的事**

- 没有要求。

**变更。**

- **安全：PyPI 版本规则覆盖发布的所有拼写**（[GHSA-8483-q77r-q9xm](https://github.com/openartifact/openartifact/security/advisories/GHSA-8483-q77r-q9xm)）。PyPI 代理上一条策展规则的版本只匹配文件名写出的版本，所以对 `2.0.0` 的阻止仍会提供拼作 `2.0`、`2.0.0.0`、`02.0.0`、`v2.0.0` 的文件以及本地构建 `2.0.0+cpu`。普通版本规则现在匹配该发布的所有 PEP 440 拼写及其本地构建；通配符则针对拼写和规范形式各匹配一次（`2.0.*` 不覆盖拼作 `2.0` 的发布：为它加上对应的普通规则）。单次可用性检查和批量检查一样，按缓存的项目页所写的拼写判定版本。
- **无请求体的 AI 分析触发。** `POST /api/v1/repositories/{name}/ai-analysis/{artifactID}/trigger` 接受无请求体的请求，与文档所示一致（此前会回答 `400 invalid JSON body`）。格式错误的 JSON 仍被拒绝。
- **依赖。** Go 模块、Web 包、Go 构建镜像（1.27.4）、运行时 Alpine 镜像（3.24）以及捆绑的扫描器和工具（Trivy 0.76.2、Grype 0.122.0、cosign 3.1.5、oras 1.4.0）已更新。

### 0.25.0

**必须做的事**

- 没有要求。

**变更。**

- **Go 模块的批量可用性。** `POST /availability`、`check_dependencies` 和 `oa check` 通过构建缓存的 `.info` 识别 Go 版本，而不只是模块的版本列表：伪版本（从不出现于列表中）此前是 `not_found`，而普通 `go build` 之后每个版本都是 `unknown`，因为该命令不取列表。没有任何缓存的伪版本是 `unknown`。
- **批量可用性：无缓存元数据时的策展扣留。** 对于会从请求路径拒绝被策展版本的格式的代理（apk、Composer、Conan、Debian、Ivy、Maven、pacman、PyPI、RPM、sbt），`POST /availability`、`check_dependencies` 和 `oa check` 会把被策展规则隐藏的版本报告为 `held`，即使该软件包从未被获取过（此前是 `unknown`）。
- **`oa check --fetch` 与 "required by"。** `--fetch` 在检查前请求每个软件包的元数据，从而预热仓库的代理，所以全新的代理不再对所有东西都回答 `unknown`。表格会列出拉入了某个不可用依赖的锁定软件包（没有时显示 `-`），`--format json` 会加上 `required_by`。
- **`oa check` 读取 `pnpm-lock.yaml` 和 `yarn.lock`。** pnpm 7 及更高版本的 pnpm 锁文件，以及 Yarn 1 和 Yarn 2 及更高版本的 `yarn.lock`，会像 `package-lock.json` 一样针对 npm 仓库检查。`yarn.lock` 不标记开发依赖，所以对它拒绝 `--no-dev`。
- **`oa check` 读取 `poetry.lock`、`uv.lock` 和 `Cargo.lock`。** Python 锁文件针对 PyPI 仓库检查，`Cargo.lock` 针对 cargo 仓库检查；`--fetch` 请求每个软件包的简单 API 项目页或稀疏索引文件。对 `Cargo.lock` 以及由 Poetry 1.5 到 1.8 写出的 `poetry.lock` 拒绝 `--no-dev`，因为它们不标记开发依赖。
- **任意 PEP 440 拼写的 PyPI 版本。** `POST /availability`、`check_dependencies` 和 `oa check` 现在能找到锁文件以其规范形式（`1.0.0rc1`、`0.6rc11`）写出的版本，即便代理的文件是另一种拼写（`1.0.0-rc1`、`0.6c11`）——此前它们回答 `not_found`——并按文件所写的拼写用策展规则判定它，正如代理在提供这些文件时所做的。最短发布时长和托管仓库把上传归组为发布，现在也把同一版本的所有 PEP 440 拼写当作同一个发布（`1.0-1` 与 `1.0.post1`、`1.0alpha1` 与 `1.0a1`）。
- **`oa check` 读取 `Gemfile.lock` 和 `packages.lock.json`。** Bundler 锁文件针对 RubyGems 仓库检查（为多个平台锁定的 gem 算一个版本），NuGet 锁文件针对 NuGet 仓库检查；`--fetch` 请求每个软件包的 compact index 信息文件或 flat container 版本列表。两者都不标记开发依赖，所以对它们拒绝 `--no-dev`。RubyGems 和 NuGet 代理现在会从 `bundle install` 和 `dotnet restore` 所取的元数据回答：此前没有最短发布时长的 RubyGems 代理，以及 registration 被 nuget.org 分页的 NuGet 软件包，都会回答 `unknown`。
- **`oa check` 读取 `pylock.toml`。** `uv export` 和 `pip lock` 的 PEP 751 锁文件（`pylock.toml` 或 `pylock.<name>.toml`）针对 PyPI 仓库检查。它既不记录开发依赖（拒绝 `--no-dev`），通常也不记录哪个软件包依赖哪个：此时表格没有 REQUIRED BY 列，`--format json` 会加上 `dependency_graph`（此类文件为 `false`，其他所有锁文件为 `true`）。
- **`oa check` 不轻信锁文件。** `--fetch` 对软件包名做百分号转义，且不请求不是软件包名的名字（如 `..` 段、控制字符），这些会被计为未获取；表格会替换名称和原因里的控制字符与不可见格式字符；而这个 `oa` 不认识的某种状态（更新的服务端）会报错，而不是当作没有扣留通过。
- **路径前缀下的 pacman 客户端设置。** pacman 片段的私有仓库 `Server =` 行会保留公开 URL 的路径前缀（此前只由主机和 `/repos/NAME` 构建）。
- **版本号极大的 npm `latest`。** 当 npm 元数据选出最高版本时，某个超出 64 位数范围的版本部分不再与另一个这样的部分比较相等。
- **`lockfileVersion` 非数字的 `pnpm-lock.yaml`** 会作为无效锁文件被拒绝，而不是被当作版本 0 读取。

新增：`oa check` 支持 `pnpm-lock.yaml`、`yarn.lock`、`poetry.lock`、`uv.lock`、`pylock.toml`、`Cargo.lock`、`Gemfile.lock` 和 `packages.lock.json`，`--fetch` 用来预热代理，以及按任意 PEP 440 拼写匹配 PyPI 版本。

### 0.24.0

**必须做的事**

- 没有要求。迁移 `029` 用 `CREATE INDEX CONCURRENTLY` 添加索引 `idx_artifact_properties_key_value`，所以不会阻塞写入。

**变更。**

- **`oa upload` 到 raw。** 它发送每个文件的内容类型，而不是 `application/octet-stream`，所以这样上传的 PDF、图片或文本文件能在浏览器里显示。此前上传的文件保留其类型；重新上传即可改动。见 [CI](../integrations/ci.md#支持的格式)。
- **按属性搜索。** `GET /api/v1/search` 和 MCP 的 `search_artifacts` 工具能跨每个可读仓库按属性找制品：查询里用 `prop:KEY=VALUE`，或对带空格的值用可重复的 `prop` 参数；`q` 可以省略。文件和 docker 镜像标签都会匹配。见 [REST API](../integrations/api.md)。
- **属性搜索会给出 docker 标签的名字。** `GET /api/v1/repositories/{repo}/artifacts/search` 和 `oa props search` 会给出 docker 标签 id 的镜像名、标签和格式，就像它们此前对文件 id 所做的一样。见[属性](../repositories/properties.md#搜索结果)。
- **MCP `get_repository` 列出组合仓库的成员。** 对组合仓库，回答会按组合顺序加上 `members`，不含你无法读取的成员，这样助手就知道该向哪个仓库问 `check_availability`。见 [MCP 服务器](../integrations/mcp.md)。
- **一次检查多个软件包版本。** `POST /api/v1/repositories/{name}/availability` 和 MCP 工具 `check_dependencies` 在一次调用里回答最多 1000 个软件包版本，通过组合仓库也可以，按组合仓库提供它们的方式，带 `not_found` 和 `unknown` 状态。见[一次检查多个版本](../repositories/hosted-proxy-group.md#一次检查多个版本)。
- **`oa check`。** 在安装前针对仓库检查 `composer.lock`、`package-lock.json` 或 `npm-shrinkwrap.json` 的依赖，有被扣留或未找到的就以 1 退出。见 [CI](../integrations/ci.md#安装前检查依赖)。
- **客户端设置片段。** npm 和 pnpm 的令牌行现在限定到完整的仓库 URL，所以在服务端发布在路径前缀下时也能用（此前只限定到主机和 `/repos/NAME/`）。docker 片段用 `--password-stdin` 传递令牌，而不是 `-p`。
- **Composer 代理：最短发布时长扣留一个版本的所有 dist。** 被最短发布时长扣留的版本的 dist URL，无论携带什么引用都以 `403` 拒绝（代理未发布的引用此前回答 `404`）。在组合仓库里，这会阻止后一个成员提供前一个 Composer 代理扣留的版本。

新增：按属性搜索（`prop:KEY=VALUE`）、通过组合仓库做批量可用性检查，以及 `oa check` 支持 `composer.lock` 和 `package-lock.json`。

### 0.23.0

**必须做的事**

- 检查逐行读取 `oa props search` 文本输出的脚本：表格现在在 `ARTIFACT_ID` 之后多了一个 `NAME` 列。`--format json` 仍打印 id 列表。
- 在搜索查询里，以 `project:` 或 `project_role:` 开头的词现在是过滤器，而不是搜索文本。
- 在把凭据请求的任何非 2xx 回答都当作凭据错误的客户端里，对 `503` 重试：数据库无法回答期间，服务端现在返回带 `Retry-After` 的 `503 service_unavailable`，而不是 `401`（令牌查找）或 `500`（授权查找）。
- 没有其他要求。迁移 `028` 是纯增量的（`federation_units` 上可为空的列）。

**变更。**

- **联邦冲突。** `conflicts_total` 和 `openartifact_federation_conflicts_total` 现在只统计并发写入。日志条目带有它所替换状态的戳记（`base`），所以在收到另一成员的变更（被移动的 Docker 标签、npm dist-tag）之后覆盖某个单元的成员不再算冲突，而比某对等节点的并发变更更新的本地变更会在这条对等节点条目被跳过时计入。迁移 `028` 添加 base 列；既有的日志行没有 base。没有 base 的变更（升级前写入的，或来自较旧版本的对等节点）会和它所替换的本地变更一样被视为并发。两个成员都运行本版本后计数才精确。见[冲突](../operations/federation.md#冲突如何裁决)。
- **认证期间的数据库故障。** 解析令牌（Bearer、Basic 密码、MCP 端点）或评估权限时数据库查找失败，会回答 `503` 和 `{"error": ..., "code": "service_unavailable"}`，外加 `Retry-After: 5`。此前，令牌查找失败看起来像无效令牌（`401`），授权查找失败是 `500`。未知、已撤销或已过期的令牌仍是 `401`。联邦对等端点（`/federation/v1`）对等节点令牌也这么做：拉取方现在报告 `upstream_error (HTTP 503)` 并退避，此前它报告 `upstream_error (HTTP 500)`，或在仓库查找失败时报告 `unauthorized (HTTP 401)`。
- **属性搜索。** `GET /api/v1/repositories/{name}/artifacts/search` 还返回 `artifacts`：相同的 id，当它是该仓库的文件时，每个都带上它所指文件的名称、版本和格式。`artifact_ids` 不变。见[搜索结果](../repositories/properties.md#搜索结果)。
- **按项目搜索。** `GET /api/v1/search` 和 MCP 的 `search_artifacts` 工具按项目缩小范围：`project` 和 `project_role` 参数，或查询里的 `project:` 和 `project_role:`。`project_role=viewer` 列出别人与你共享的内容。两者都只是在调用者已经能读的范围内缩小；全局管理员算作每个项目的所有者。`400 query_too_broad` 会向持有项目角色的调用者建议 `project:<project>`。见 [REST API](../integrations/api.md)。

新增：搜索里的项目过滤器（`project:`、`project_role:`，以及软件包页面上的 **与我共享**）、属性搜索结果里的文件名，以及只报告并发写入的联邦冲突计数。

### 0.22.0

**必须做的事**

- 在读取 `GET /api/v1/repositories/{name}/license/scans` 的脚本里分页：它现在默认每页返回 50 条扫描（`page`、`per_page` 最多 100、`total`、`has_more`），而不是全部。Web UI 和 `oa license list` 已经分页。
- 如果你设置了 `mcp.httpPath`，请检查它：除非它以 `/` 开头、不是 `/`、不以 `/` 结尾，且不与 `/api`、`/repos`、`/v2`、`/federation` 或 `/.well-known` 重叠，否则服务端拒绝启动。
- 无法强制执行策展的格式的仓库（terraform、nix）现在在创建和更新时拒绝 `off` 以外的 `curation_mode`。
- 没有其他要求。迁移 `026` 和 `027` 是纯增量的：`026` 串行化每个制品最新扫描的选举，`027` 添加厂商 VEX feed 和 VEX 建议表以及 `vex.*` 审计动作（`027_vex_import_validate.no_tx.sql` 校验放宽后的审计约束而不锁写入）。

新增：[厂商 CSAF VEX 数据源](../security/vex-feeds.md)，以及联邦对等节点之间共享的 VEX 决策。

### 0.21.0

**必须做的事**

- 检查解析被策略（策展、隔离、许可证或漏洞阻止）拒绝的代理或组合仓库下载体的客户端：现在它是 `403`，带 JSON 体（`code: BLOCKED_BY_POLICY`）和 `X-OA-Block-Reason` 头。Docker 保留 OCI 的 `DENIED` 错误。
- 没有其他要求。迁移 `020` 到 `025` 是纯增量的：`020` 给 CI OIDC 信任策略添加密钥发现设置，`021` 添加 `honour_quay_expiry` 仓库设置和清单过期（`021_docker_quay_expiry_index.no_tx.sql` 构建其索引而不锁写入），`022` 添加证明表，`024` 添加捆绑包检查和 `bundle.check_reported` 审计动作，`025` 添加 Quay API 门面的表。没有迁移 `023`。

**变更。**

- **Konflux 与 Tekton。** 一个 Tekton catalog（`integrations/tekton/`）和 `ghcr.io/openartifact/oa-tekton` 镜像能从流水线发布、门禁和晋级，可选的 Quay 兼容 API（`quayApi.enabled`）让 Konflux image-controller 能预配仓库和机器人账号。见 [Konflux](../integrations/konflux.md)、[Tekton](../integrations/tekton.md) 和 [Konflux image-controller](../integrations/konflux-image-controller.md)。
- **CI OIDC。** 信任策略可以匿名、从静态密钥集、或用服务端的 Kubernetes 服务账号发现密钥，并匹配带点的 claim 路径。见 [CI](../integrations/ci.md#kubernetes-与-tekton-服务账号)。
- **证明。** 推送到镜像旁边的签名和 in-toto 证明会被校验并列出，仓库可以定义其证明信任，晋级可以要求来源证明（`422 PROVENANCE_REQUIRED`）。见[证明](../security/attestations.md)。
- **捆绑包检查。** CI 报告捆绑包上的具名检查（`oa bundle check report`）；带 `required_checks` 的阶段在它们通过前拒绝晋级（`422 CHECKS_REQUIRED`）。
- **扫描。** 存在附带的 SBOM 时，Docker 镜像从它扫描，`POST /api/v1/repositories/{name}/vuln/scans/import` 接受 SARIF 和 osv-scanner 结果，需要 `write` 权限。门禁端点现在只需要仓库上的 `read`。
- **Webhook。** 新事件 `scan.completed`、`vulnerability.found`、`quarantine.changed` 和 `bundle.check_updated`。
- **仓库。** Cosign 签名标签会跟随其镜像经过清理、垃圾回收和晋级，referrers API 按 `artifactType` 过滤，设置了 `honour_quay_expiry` 的仓库会在其 `quay.expires-after` 标签之后删除镜像。
- **Web UI。** 重新加载页面时不再在检查会话期间先瞬间显示导航再显示登录页，也不会给管理员显示锁定的管理员条目。
- **封闭构建。** RubyGems 回答 `/downloads/{file}`，Go 代理转发校验和数据库查找（`workers.proxyGoSumdbHosts`，默认 `sum.golang.org`）。

### 0.20.0

**必须执行的操作**

- 检查调用漏洞闸门的 CI 作业:对于尚未完成的扫描,它现在会返回 `pass:false`;在请求 `kev` 或 `epss_min` 而对应的漏洞利用信息源尚未加载时也是如此。参见[漏洞利用信号](../security/exploit-signals.md)。
- Conan 1 客户端不受影响,但向 Conan v1 的 delete 或 remove-files 路由发送 `POST` 的脚本必须带上 `Content-Type: application/json`。
- 其余无需操作。迁移 `019` 为暂存的 nix NAR 文件加上预留的配额,它是增量的。迁移 `015` 在不锁定写入的情况下构建索引(`CREATE INDEX CONCURRENTLY`),在大型 `proxy_cache` 或 `package_versions` 表上可能耗时较久。迁移 `016` 把同名的全局用户组合并到最早的那个(成员、项目授权和权限分配都迁移过去),然后让全局用户组名唯一。迁移 `017` 给 Docker 上传会话加上镜像;升级期间进行中的层推送会由客户端重新开始。迁移 `018` 给 SSO 提供方加上 `icon` 列(为空,所以登录页会自动选择图标),它是增量的。

**变更。**

- **Dex.** OIDC 提供方新增可选的 `oidc_config.dex_connector_id`,把提供方绑定到 Dex 服务器的某个连接器,并在登录时校验它。现有提供方保持不变,无需操作。参见 [Dex](../security/sso.md#dex)。
- **SSO 图标.** SSO 提供方新增可选的 `icon`,登录页展示厂商图标。提供方继续照常工作:除非你自行设置,图标由配置推导。公开提供方列表新增 `icon`,管理 API 新增 `icon`、`resolved_icon` 和 `callback_url`。管理表单也新增了厂商预设,对 Dex 还会生成一段 Dex 配置片段。参见[管理 UI](../security/sso.md#管理-ui预设图标与回调-url)。
- **用户组.** 用已存在的名称创建全局用户组会返回 `409`;SSO 自动开通在并发登录下不再创建重复项。
- **npm.** 发布带构建元数据的版本(`1.0.0+build`)会被拒绝并返回 `400`:npm 会去掉它,因此两个这样的版本会冲突。
- **Cargo.** 发布的 crate 名称若与已有 crate 只差 `-` 与 `_`,会被拒绝,与 crates.io 一致。
- **PyPI.** 上传的版本在 PEP 440 下等于已有发布(`1.0` 与 `1.0.0`)时,会并入那个发布,而不是再建一个。
- **Raw.** 向含空段、`.` 或 `..` 段的路径发 `PUT` 会返回 `400 invalid path`。
- **Webhook.** 投递还会带上 `X-Oa-Timestamp` 和 `X-Oa-Signature-V2`,后者是对时间戳、投递 id 和正文的 HMAC,接收方可据此拒绝重放。`X-Hub-Signature-256` 不变。参见 [Webhook](../operations/webhooks.md)。
- **登录**会在创建新会话之前删除浏览器已有的会话。
- **AI 分析**从存储的制品中取格式、名称和版本;请求里的这些字段被忽略。
- **许可证策略**在求值 SPDX 表达式时先算 `AND` 再算 `OR`,并遵守括号;逗号连接的列表要求每个许可证都被允许,已弃用的 `-with-…-exception` id 匹配其基础许可证,不是合法表达式的文本要求每个标识符都被允许。参见[许可证扫描与策略](../security/scanning.md#许可证扫描与策略)。
- **Docker 垃圾回收**不再在清单正文已从存储中缺失时释放 blob,并在 `manifests_missing_body` 中报告这类清单。
- **管理员用户编辑**只写入发送的字段,因此不再撤销并发的密码修改或停用。在 Web UI 中清空邮箱或全名现在生效。
- **仓库编辑**在把仓库移到另一个项目并修改其设置时,要么一起生效,要么都不生效。存储后端的类型或配置变更与其忙碌检查是一个事务。
- **关闭期间触发的清理**返回 `503`。
- **`oa` CLI.** 下载的文件以 `0600` 创建(被覆盖的文件保留其权限);Ctrl-C 取消请求并删除未完成的下载;通过明文 `http://` 用密码登录会打印警告;空白令牌被拒绝;保存的令牌只会发送给当初保存它的那台服务器。参见 [CLI](../integrations/cli.md)。
- **Helm、Conda、Ansible、Maven 和 OCI 仓库的组合仓库**不缓存在某个成员失败时生成的合并结果。
- **Docker 上传.** blob 上传会话属于启动它的那个镜像;通过另一个镜像继续该会话会返回 `404 BLOB_UPLOAD_UNKNOWN`。参见 [Docker](../formats/docker.md)。
- **每种格式只应答自身格式的仓库。** 共享的 `/repos/{name}` 路由和隔离的 `/repos/raw|maven|ivy|sbt/{name}` 路由现在对另一种格式的仓库返回 `404`,对所有托管格式都如此(以前只有 npm 和 Go 做检查)。把一种格式指向另一种格式的仓库的客户端,例如 `PUT /repos/raw/<pypi-repo>/...` 或把 `twine upload` 发进 npm 仓库,现在会得到 `404`;以前它会写入那个仓库的行。Helm 的 `index.yaml` 只列出 Helm chart,raw `PUT` 也绝不会覆盖另一种格式的文件。
- **Docker 的 `DELETE /v2/<name>/blobs/<digest>` 按镜像生效。** 它只从 URL 中的镜像移除该 blob。仓库对该 blob 的记录及其存储配额,只有在仓库中没有任何其他镜像链接它、且没有任何清单引用它时才释放;否则该 blob 会为其他镜像保留。同一镜像的活动清单所引用的 blob 会返回 `409 DENIED`(先删除清单);以前该删除会为仓库的所有镜像移除该 blob。参见 [Docker](../formats/docker.md#限制与行为)。
- **晋级**对 conda、ansible、NuGet、Helm、Maven、Ivy、sbt 和 npm 也会检查目标的许可证策略。在阻断策略下,许可证无法读取的软件包文件会以 `422 LICENSE_METADATA_UNREADABLE` 中止晋级。许可证扫描现在会读取 Helm chart(`artifacthub.io/license`)。参见[许可证](../security/licenses.md)。
- **许可证元数据.** Cargo crate 在 `[package]` 未声明许可证时改从 `[project]` 表读取,非字符串的 `license` 视为不可读,而不是视为干净。PyPI egg 和 Windows 安装程序按发布版本匹配版本规则和最短等待期。
- **管理员编辑**项目、Webhook、用户组、SSO 提供方、权限目标和晋级流水线时只写入发送的字段,因此不再撤销对其他字段的并发编辑。
- **存储.** 以 camelCase 发送的 GCS `hmacKey`/`hmacSecret` 会像 snake_case 名称一样被加密,并在 `GET /api/v1/admin/storage` 中隐藏。如果你是这样配置的,请重新保存该后端,让存储的值被加密。
- **机密扫描**不再在发现项的行提示中保留令牌尾部,能检测加密私钥和 PGP 私钥以及细粒度 GitHub 令牌,并限制一次扫描的合并发现项数量。
- **`/ready`** 把 S3 存储桶检查缓存 2 秒,超时 3 秒。耗尽 `server.shutdownTimeout` 的关闭现在会关闭剩余连接。
- **分层存储.** 冷层副本删除失败的 blob 删除会被重试,而不是把字节留在原地。
- **上传与删除竞争.** 在同一软件包的另一版本上传期间删除或清空某个版本,不再移除已上传的文件。
- **隔离.** 重新运行机密或漏洞扫描会保留已有的隔离;只有 release 端点才会解除它。漏洞闸门响应新增 `scan_status` 和 `failed_scanners`。
- **清理.** 发布捆绑包中镜像的 Docker 标签和清单会被清理策略和仓库垃圾回收保留。带 `null` 的清理策略 `PUT` 会清空 `keep_last_n`、`keep_since_days` 或 `keep_downloaded_since_days`。
- **已签名元数据.** 签名失败时,deb 和 rpm 元数据生成失败并保留上一份已签名的索引,而不是发布未签名版本。`InRelease` 与 `Release.gpg` 一样用签名子密钥签名;导入没有可用签名密钥的密钥会被拒绝。
- **管理员.** 预置的 `admin-all` 和 `anonymous-read` 权限目标不能重命名、修改或删除(`409`)。取消分配或停用最后一个启用的管理员会返回 `409`。
- **CSRF.** 带有浏览器缓存的 Basic 凭据、来自其他站点的状态变更请求,现在在每条路径上都被拒绝,而不只在 `/api/v1` 下。
- **配额.** raw `PUT` 在读取正文之前检查配额。暂存的 nix NAR 文件计入配额,在有大小限制的仓库上,没有长度的 NAR 上传会返回 `411`。
- **SSO.** 用已存在的 slug 创建提供方会返回 `409`。
- **Webhook.** 接收方响应正文不是合法 UTF-8 时,不再阻止投递结果被保存。
- **备份**不包含管理员服务账号和 OIDC 信任策略(参见[备份](../operations/backup.md#不包含的内容))。
- **服务端.** 未知子命令会打印用法并以错误退出,而不是启动服务端。
- **`oa` CLI.** shell 补全只把保存的令牌发送给当初保存它的那台服务器。`oa upload` 能匹配以 `./` 开头的 glob。

### 0.19.2

**必须执行的操作**

- 检查 `server.shutdownTimeout`(`SERVER_SHUTDOWN_TIMEOUT`)不是 `0`。它现在必须至少为 1,`0` 会在启动时被拒绝;以前它会让优雅关闭拿到一个已经过期的截止时间。
- 如果你在用 [MCP 服务端](../integrations/mcp.md)并配合 OIDC 访问令牌,请设置 `BASE_URL`。不设置的话,MCP 端点上的 OIDC 令牌不再被接受(API 令牌始终可用)。
- 升级前先做一次数据库备份,并保留到你确定不会回滚为止:新的机密以 `enc:v2:` 写入(见下),旧版本无法读取它们。

**变更。**

- **存储的机密使用 `enc:v2`。** 新增的和重新保存的机密用从 `OPENARTIFACT_SECRET_KEY` 经 HKDF-SHA256 派生的密钥加密,并以 `enc:v2:` 前缀写入。已有的 `enc:v1:` 值无需迁移即可继续读取,且每条记录下次保存时会改写为 `enc:v2:`。密钥本身不变;请使用高熵值(`openssl rand -base64 32`)。**回滚警告:** 更早的版本无法读取 `enc:v2:` 值。回滚之后,自升级以来写入或重新保存的每个机密(Webhook 机密、上游密码、SSO 客户端机密、AI 密钥、存储凭据、签名私钥和 SAML 私钥)都无法读取,直到你恢复升级前的数据库备份或重新录入。参见[存储的机密](../operations/storage.md)。
- **没有 `BASE_URL` 的 MCP.** `BASE_URL` 未设置时,受保护资源元数据、`WWW-Authenticate` 的 `resource_metadata` 质询和 OIDC audience 不再使用 `http://localhost:8080` 默认值。元数据资源从请求推导(`X-Forwarded-*` 只信任来自受信代理的)。
- **机密扫描发现项**展示的 `redacted_value` 只有 `****`;以前会保留前四个字符。升级前存储的发现项在制品被重新扫描之前保留旧值。
- **备份.** 列表按全量读取(以前会在 100,000 行处被静默截断),无法全量读取的表会让备份失败。存储后端和 OIDC 配置的机密会在任意嵌套深度被移除,包括名为 `creds`、`connStr` 和 `conn_str` 的键;不是 JSON 对象的配置行会让备份失败,而不是被丢弃。标签数达到 1,000,000 及以上的 Docker 仓库会让备份失败。恢复逐表流式读取并边读边插入,因此损坏的表可能让损坏点之前的记录已被插入。
- **Cron 调度**在天字段(月中的日或星期)中使用步进通配符(`*/2`)时,现在遵循 Vixie cron:该字段被视为通配符,因此 `0 0 */2 * 1` 在既是星期一又是奇数的日子运行,而不是两者任一。
- **Webhook 与配额.** 请求被取消后的投递状态写入和配额退还受超时约束,因此关闭不再等待卡住的数据库。
- **联邦.** 对等节点若发送不推进的日志页、游标之前的条目,或与所请求单元不同的条目,会被拒绝(`invalid_response`、`invalid_unit`),而不是循环或应用错误的单元。单元应用成功后其失败计数会重置。
- **SBOM 与许可证.** 净化后得到同一 SPDX id 的不同自由形式许可证名不再共享同一个提取出的许可证;空的 SPDX 3 justification 会被省略;以 `@` 结尾的制品 id 按无版本读取;与主体相同的依赖不再重复其 `bom-ref`;`WITH` 例外不再对照许可证允许和拒绝列表检查。
- **`oa import`** 拒绝源中路径含 `..`、空段或反斜杠的资产路径(记为失败),而不是把它们写入目标 URL,并把解压后的 npm tarball 扫描上限设为 1 GiB。
- **MCP 速率限制器**把其存储桶表保持在硬上限之内。

### 0.19.1

**必须执行的操作**

- 无需任何操作。迁移 `014` 在启动时运行,给 `release_bundles`、`release_bundle_items` 和 `promotion_pipelines` 加上日志触发器;它们的既有行会由下一次对账写入日志。

**变更。**

- **发布捆绑包能熬过 `openartifact rebuild`。** 捆绑包、其条目和晋级流水线现在都会记日志,因此从存储重建时会恢复它们,它们所固定的 blob 也不再被当作孤儿回收。参见[从存储重建](../operations/rebuild-from-storage.md)。
- **Blob 锁定.** 在其工作运行期间丢失的 blob 锁(例如会话被 `idle_in_transaction_session_timeout` 杀掉)现在会报告为错误而不是成功,锁事务也不再因该服务器设置超时。Docker 的 referrer 附加不再在槽锁内部加 blob 锁,这在并发附加下可能让服务端死锁。
- **孤儿 blob 回收**只统计它实际删除的 blob,且计划清理、回收站清空和仓库删除各自保留自己的扫描位置,因此没有窗口会被跳过。
- **回收站与分层.** 保留期清空在删除之前会重新检查条目是否仍已过期。仍有旧副本排队等待删除的存储层或后端不再能被删除。
- **针对超大上传和上游文档的加固。** RubyGems gemspec、Terraform 与 Ansible 归档、xz 字典和 zstd 窗口(Pacman、Nix、Debian、RPM),以及上游 Debian `Packages` 索引都有上限。超过大小上限的 RPM 上游文档现在会报错,而不是被静默截断。
- **RBAC.** 仓库名为空的请求(`/repos//…`、`/v2//…`)返回 `404`,百分号编码的仓库名段返回 `400`。
- **缓存.** 代理仓库提供的文件带有 `Cache-Control` 和 `Vary: Authorization`(只有对公开仓库的匿名读取才是 `public`)。损坏的缓存元数据渲染会返回 `500`,而不是空的 `200`。
- **错误响应.** 声明式 plan/export 失败和预签名分片上传错误不再包含上游或文件系统错误文本。
- **Web UI.** 软件包起始页在列表加载失败时显示错误并提供重试;数字和排序跟随所选语言;密钥和证明的下载不再被某些浏览器取消。

### 0.19.0

**必须执行的操作**

- 无需任何操作。迁移 `010` 到 `013` 在启动时运行(`010` 并发构建索引,因此在大型数据库上可能耗时较久);仓库列表会在首次启动后的几秒内填充完毕。
- 如果客户端或脚本从 Debian 仓库抓取 `Packages.xz`,或从 RPM 仓库抓取 `*.xml.xz` 文件,请改用 gzip 文件(`Packages.gz`、`*.xml.gz`)。托管和组合的 deb 与 rpm 仓库不再发布 `.xz` 索引;`Release` 和 `repomd.xml` 列出实际存在的文件,所以 apt、dnf 和 yum 无需改动。
- 升级期间进行中的 Docker 推送预计会以 `404 BLOB_UPLOAD_UNKNOWN` 失败;重试即可(见下)。
- 仓库列表的软件包数和安全计数预计会比变更滞后最多 `workers.repoStatsInterval`(15 s),软件包下载计数器最多滞后 5 s。
- 如果镜像或脚本从单独的二进制运行 `oa`,请注意镜像现在只提供一个二进制:`oa` 是指向服务端二进制的符号链接。

**变更。**

- **上传不再留下临时文件。** PyPI、Debian、RPM、NuGet、Alpine 和 Ansible 上传端点用一次流式读取把 multipart 正文读入单个 spool 文件。以前,大上传(PyPI、Debian 和 RPM 超过 32 MiB)会在临时目录留下一个原样大小的 `multipart-*` 文件,没有任何东西清理它,端点在内存中最多保留 128 MiB 的表单。现在超过大小上限的上传会被这些端点中的每一个以 `413` 应答。
- 任意长度的 Go 模块路径都能从托管 Go 仓库提供。路径在主机之后只有一段或两段的模块(`example.com`、`example.com/mod`),其 `@latest` 和 `@v/...` 文件以前会返回 `404 repository not found` 或另一种格式的文档。
- 托管 npm 仓库对 `GET /<package>/<version>` 和 `GET /@scope/<package>/<version>` 用版本文档应答,`latest` 或任何其他 dist-tag 代表其版本,与 npm registry 和 npm 代理一致。以前它们是 `404`。
- Docker blob 的 `GET` 支持单个 `Range` 头(超出 blob 末尾时返回带 `Content-Range` 的 `206` 或 `416`),因此中断的层拉取可以续传。
- 托管 raw 文件的 `GET` 和 `HEAD` 会发送强 `ETag`(文件的 sha256)和 `Last-Modified`,对 `If-None-Match` 和 `If-Modified-Since` 返回 `304`,并支持 `Range` 和 `If-Range`。
- **Deb、RPM、apk 和 pacman 组合仓库增量更新其 owner 表。** 以前一次重新生成会删除并重新插入每一行 `group_package_owners`(在那种规模的组合仓库上,每次上传产生 19 000 行死行);现在只写入发生变化的行。Deb 组合仓库还会在内存中保留托管成员渲染后的 `Packages` stanza(上限 256 MiB,重启后从数据库重建),并保留未变化索引的已存储 `Packages.gz`/`Packages.xz`,因此代理刷新、成员向另一个发行版上传或空通知之后的重新生成不会再次压缩它。升级时无需操作;发布出去的文件及其校验和与以前相同。
- cargo、nuget、apk、nix 和 terraform 软件包的下载计数器改为批量写入:一次下载计入内存,并在下一次刷新时写入(`DB_DOWNLOAD_COUNT_FLUSH_INTERVAL`,默认 5s),因此计数器最多滞后这么久,崩溃进程自上次刷新以来的计数会丢失。干净关闭会刷新。统计下载不再改变文件的 `updated_at`。参见[下载计数器](../operations/performance.md#下载计数器)。
- **Docker 分块推送让每层只移动一次。** blob 上传在 blob 存储中是一个不断增长的对象,而不是每个 `PATCH` 一个对象、再由最后的 `PUT` 读回并重写一遍。在 S3 上每个 `PATCH` 是一个 multipart 分片(不足 5 MiB 的剩余部分留在一个小尾对象里),在 Azure 上是一个 block,在文件系统上是一个被硬链接到位的文件。数据库保存运行中的 SHA-256 状态,因此 `PUT` 无需再次读取数据即可校验摘要,完成一层只需一次复制或重命名。迁移 013 给 `docker_uploads` 加上 `hash_state`、`stage_state`、`lease_token` 和 `lease_until`,并删除 `docker_upload_chunks`。
- 升级期间进行中的 Docker blob 上传会以 `404 BLOB_UPLOAD_UNKNOWN` 应答,客户端会重新开始该推送(`docker push` 自己会这样做)。若通过多个副本推送,请一起升级全部副本:旧版本的副本无法继续新版本启动的上传。
- 作用于某个 Docker 上传的请求会在其行上取一个短租约。针对同一上传的第二个请求,无论在哪个副本上,都会得到 `409 BLOB_UPLOAD_INVALID` 和当前的 `Range`,直到第一个请求完成或其租约到期(两分钟无生命迹象)。上传清理器会中止已过期会话的 multipart 上传,使其分片不再占用存储。
- **Web UI 启动更快。** 会话检查与语言目录和紧接着的第一个页面代码同时开始,而不是在应用挂载后一个接一个请求。仓库页只在打开时加载其 Members、Security、Trash 和 Settings 标签页,每种翻译语言是一个文件而不是一个加上 19 个小文件,并且预加载 Inter 字体。仪表盘把活动流与其他区块一起请求。
- **版本很多的软件包并行加载。** 软件包页和安全扫描抽屉以少量并发抓取长版本列表的各页,而不是一个接一个。
- **`GET /api/v1/system/info` 新增 `frontend_telemetry_enabled`。** Web UI 仅当它为 true 时才请求 `/api/v1/telemetry/frontend`,因此关闭前端遥测的服务端不再在每次页面加载时返回 `404`。
- **后台标签页停止轮询。** 浏览器标签页隐藏时,备份列表、Dependency-Track 推送状态和运行中的 AI 分析会跳过刷新。
- **仓库列表读取已存储的数字。** `GET /api/v1/repositories`(Web UI 落地页)以前每次请求都要统计软件包数、找出最新发布并累加每个制品的安全计数:在 77 000 个软件包和 114 000 个扫描作业的数据库上,每页 25 个仓库约 270 ms 数据库时间和 299 000 次缓冲区读;现在只需不到一毫秒和约 70 次缓冲区读。迁移 `011` 新增 `repo_stats`,每个仓库一行,并有后台工作进程(`workers.repoStatsInterval`、`OPENARTIFACT_REPO_STATS_INTERVAL`,默认 15 s)重算发生变化的仓库的行。响应结构不变。**软件包数、最新发布和安全计数现在比上传、删除、回收站、恢复和扫描滞后最多一个间隔时间**(大小和配额保持最新);从未计算过行的仓库会读作零,直到第一轮计算完成,该轮在启动时运行,因此刚升级的服务端其列表会在几秒到几分钟内填充完毕,取决于仓库数量。该工作进程还会重算所有超过一小时的行,以修复从数据库备份恢复时带回的偏差。无需配置任何东西,新表可重建,因此它们不被[恢复日志](../operations/disaster-recovery.md)记录。
- **扫描按制品和类型标记为最新。** `scan_jobs.is_latest`(迁移 `011`)标记每个制品和扫描类型最新的作业;由触发器维护,安全视图读取它,而不是逐行选出最新作业。某个仓库的汇总不再读取整个实例的所有漏洞结果。仓库列表现在只统计制品最新的机密扫描和许可证扫描,与发现项页面一致;以前第二套扫描器配置会重复计入其发现项。
- **上传只写一次。** 服务端在计算哈希的同时暂存上传并存储该文件:在 `filesystem` 存储上它被硬链接进 blob 根目录(spool 位于同一文件系统的 `<storage.path>/spool`),在 `s3`、`azure`、`gcs` 和 `oci` 上它从 spool 发送,不再复制和哈希一遍。每次上传的磁盘写入和哈希 CPU 减半或更多。`<storage.path>/spool` 目录是新增的;超过一小时的残留会在启动时删除。进行中上传占用的临时空间与以前相同(正文的一份副本),但在 `filesystem` 存储上它现在位于 blob 文件系统上;请确保它有空间容纳并发上传。
- **Deb 与 RPM 元数据只用 gzip。** 托管和组合的 deb 与 rpm 仓库构建 `Packages.gz` 和 `*.xml.gz`,不再生成或提供 `Packages.xz` 或 `*.xml.xz`(gzip 的 CPU 开销约是它的十倍,换来体积小 5 %)。`Release` 和 `repomd.xml` 精确列出已存储的文件。rpm 元数据和 `APKINDEX` 的 gzip 级别是 6,而不是 9。
- **单个二进制。** 容器镜像只提供一次服务端二进制;`oa` 是指向它的符号链接,按被调用时的名称选择角色。`oa` 的发布归档不变。
- **迁移 `010` 到 `013`。** `010` 索引(`CREATE INDEX CONCURRENTLY`),`011` `repo_stats` 和 `scan_jobs.is_latest`,`012` 每个事务标记一行一次的恢复日志,`013` Docker 上传状态。全部都是增量的,且对滚动升级安全,除了旧版本的副本无法继续新版本启动的 Docker 上传。
- **Maven 校验和。** 从现在起上传的 Maven 文件会记录其 SHA-256 和 SHA-1;`GET <file>.md5` 和 `GET <file>.sha512` 在被请求时对已存储文件计算哈希(之前上传的文件保留其记录值)。制品详情视图对新文件不显示 MD5。

### 0.18.0

**必须执行的操作**

- 如果脚本或 CI 作业用单破折号的长旗标调用 `oa`(`oa repo list -format json`、`oa repo delete r -confirm r`),请改成双破折号(`--format json`、`--confirm r`)。CLI 不再猜测:`-format` 会以 `did you mean --format?` 和退出码 1 失败,且不发送请求。单字母旗标只保留 `-h`、`-f`/`-R`(`apply`、`diff`)、`-o`(`apply`、`diff`、`export`、`audit export`)、`-r`(`--repo`)和 `-y`(`--yes`)。
- 如果脚本传入的参数比命令接受的更多(`oa repo show a b`),请删掉多余的:现在多余参数是用法错误(退出码 1),以前会被忽略。
- 如果脚本读取旗标或用法错误的文本,请匹配新措辞(`unknown flag: --x`、`Usage: oa repo show <name> (see ...)`);退出码不变。
- 如果脚本把 `--format` 放在 `repo create`、`sbom generate`、`vex get` 或 `audit export` 之后并指输出格式,请把它放到命令之前(`oa --format json repo create r --format npm`):在命令名之后 `--format` 是该命令自己的旗标。
- 如果脚本运行 `oa repo create NAME` 时没带 `--format`,请加上(`oa repo create NAME --format npm`):该命令不再发送请求,而是列出接受的格式。
- 仓库名和项目名必须以字母或数字开头。创建以 `_` 或 `-` 开头名称的脚本现在会失败(API 返回 `400`,`oa` 返回用法错误);已有名称继续可用。
- 如果脚本检查 `oa import` 因坏旗标或旗标值而返回的退出码,预期为 1,以前是 2。缺少 `--repo` 这类用法错误仍然退出 2。
- 可选:安装 shell 补全(`oa completion bash|zsh|fish|powershell`,参见 [CLI](../integrations/cli.md#shell-补全));`oa` 的发布归档现在包含这些脚本。

**新功能。**

- **Shell 补全。** `oa completion bash|zsh|fish|powershell` 打印命令、旗标、旗标值和文件名的补全脚本,并从服务端补全仓库、项目、用户、用户组、Webhook、存储、备份、GPG 密钥和令牌名称,以及清理策略、SBOM、扫描、VEX 决策、软件包和组合仓库及项目成员的 id(例如 `oa cleanup show REPO <Tab>`)(尽力而为,最多约两秒,服务端或令牌不可用时什么都不补)。`oa` 的发布归档在 `completions/` 中带有这些脚本。
- **`oa --version`**,与 `oa version` 并列。
- **旗标可放任意位置。** 每个命令的旗标可以放在参数之前或之后(`oa project create --display-name X p`、`oa upload repo f.bin --flat`);`--repo` 的 `-r` 和 `--yes` 的 `-y` 是新短形式。
- **新增六个 MCP 工具。** `check_availability` 解释某个软件包版本为何能或不能安装(最短等待期及解锁时间、策展规则、隔离、许可证策略、未找到)。`list_held_back_versions` 和 `list_proxy_versions` 列出代理软件包的上游版本。`get_licenses` 和 `get_sbom` 读取制品已存储的许可证扫描和 SBOM。`get_repository_activity` 读取仓库的近期事件。它们都是只读的,并遵循其所镜像的 REST 端点的权限:`get_licenses` 和 `get_sbom` 需要全局 `manage`,而 `cleanup`、`settings`、`curation` 和 `federation` 活动类别需要仓库管理员权限。现在当 REST API 新增一个 GET 能力却没有为 MCP 服务端做决定时,测试会失败。参见 [MCP 服务端](../integrations/mcp.md#可用性许可证sbom-与活动)。

**行为变更。**

- **`oa` 基于 cobra 和 pflag 构建**(GNU 旗标语法)。命令、子命令、别名、旗标、环境变量、配置文件、stdin 模式、提示、输出和退出码都不变(错误为 1,`oa diff` 为 0/2/1),除这里列出的以外。`--help` 和 `-h` 打印命令帮助,退出 0,不发请求;单独运行 `oa` 或没有子命令的命令组会把帮助打印到 stderr 并退出 1;未知子命令是 `unknown command "x" for "oa group"`,并给出建议。
- **长旗标需要两个破折号**(见上)。以 `-` 开头的名称、id 或路径参数会被拒绝并给出提示,除非它跟在单独的 `--` 之后。
- **强制执行参数个数。** 多余的位置参数会以 `Usage: oa COMMAND ARGS (see ...)` 失败且不发请求;`oa delta get` 没有目标、`oa import config` 没有 `openartifact` 也都是用法错误。
- **导入旗标错误退出 1。** `oa import ...` 上未知旗标或坏旗标值以 1 退出并显示旗标解析器的消息;以前退出 2。缺少 `--repo` 这类用法错误仍然退出 2。
- **`oa import` 源默认值。** `--source-url` 和 `--source-user` 在 `--help` 中不显示默认值;旗标缺失或为空时 `OA_IMPORT_SOURCE_URL` 和 `OA_IMPORT_SOURCE_USER` 仍然生效。
- **`oa auth login --server`** 仅在给定时生效;否则使用全局 `--server`、`OA_SERVER` 或已保存的服务器。
- **`oa repo create` 要求 `--format`** 并在缺失时列出接受的格式;CLI 不再发送以 `-` 开头的名称(参见[旗标](../integrations/cli.md#旗标))。

### 0.17.0

**必须执行的操作**

- 迁移 008(把 `huggingface` 格式加入允许的仓库格式)和 009(`docker_upload_chunks` 表)在启动时应用;没有配置变更。
- Docker 上传现在暂存到 blob 存储中,因此不再需要共享上传卷。使用 `oci` 存储后端时,`workers.dockerUploadDir` 仍必须由各副本共享(或只运行一个副本)。
- 如果你探测 `/healthz`、`/livez` 或 `/readyz`,它们现在是真正的探针(`/health` 和 `/ready` 的别名),可能在 Web UI 以前返回 `200` 的地方报告不健康。
- 如果脚本直接调用隔离端点,请在正文中发送 `quarantined` 字段:不带它的请求现在会以 `400` 失败。
- 用 `https://pypi.org` 创建或更新的 PyPI 代理会存储 `https://pypi.org/simple`。

**新功能。**

- **Hugging Face 代理和组合仓库。** 新增的 `huggingface` 格式为 `hf download`、`huggingface_hub` 和 `transformers` 镜像 Hugging Face Hub,按提交缓存每个文件并做校验和验证,并遵守最短等待期和软件包策展。它只以代理或组合形式存在:托管的 `huggingface` 仓库会被拒绝。参见 [Hugging Face](../formats/huggingface.md)。

**行为变更。**

- **隔离请求需要 `quarantined`。** `POST .../vuln|secrets|license/scans/{id}/quarantine` 在正文没有 `quarantined` 字段时返回 `400`,而不是把它当作解除隔离;解除未隔离的扫描也不再写入 `artifact.released` 审计事件。`oa vuln quarantine` 和 `oa secret quarantine` 现在会发送该字段(以前它们总是以 `400` 失败),并接受 `--release` 来解除隔离。
- **`oa artifact upload` 遵循仓库格式。** 它会查出仓库并像 `oa upload` 那样上传(raw、Maven、Ivy、sbt、deb、rpm、pacman、Ansible、Composer;`*.apk` 进 Alpine 仓库),而不是把每个非 deb 文件都发到 RPM 端点。其他格式会被拒绝并给出消息。
- **Docker 分块上传可跨副本工作。** 进行中的 blob 上传其分片现在存储在 blob 存储中,并列在新增的 `docker_upload_chunks` 表里,而不是接收 `PATCH` 的那个副本上的目录。`docker push` 或 `podman push` 的请求落到不同副本也能完成,以前这会以 `404 BLOB_UPLOAD_UNKNOWN`("upload data lost")或 `500` 失败。在 filesystem、S3 兼容和 Azure 后端上不需要共享卷。`oci` 存储后端无法保存分片,所以在那里 `workers.dockerUploadDir` 保持其角色,必须由各副本共享(或只运行一个副本)。完成上传的 `PUT` 现在会从 blob 存储读回分片,因此对 S3 后端仓库的推送会让每层经过服务端三次而不是一次。同一会话两个竞争的 `PATCH` 请求由数据库排序:输的一方得到 `409 BLOB_UPLOAD_INVALID`。旧副本在滚动升级期间打开却半途而废的上传会话无法完成:客户端得到 `404 BLOB_UPLOAD_UNKNOWN`,再次推送。参见 [Docker 推送行为](../formats/docker.md#推送行为)和[扩缩容](../operations/scaling.md#限制)。

**两副本部署上由测试活动发现的修复。**

- **npm 路由只应答 npm 仓库。** `GET /repos/{name}/{package}` 及其版本、tarball 和 dist-tag 形式对另一种格式的仓库返回 `404`,而不是 npm 文档。
- **策展规则读取数据库。** `GET /api/v1/repositories/{name}/curation-rules`(以及可用性解释)不再走 2 s 的鉴权缓存,因此在任何副本上写入后立即读取的列表都能看到该写入,`oa apply` 之后的 `oa diff` 也不显示虚假变更。代理请求上的强制执行仍使用缓存。
- **代理缓存跟随上游。** 修改代理仓库的 `upstream_url`、`upstream_username` 或 `upstream_password` 会丢弃其已缓存的上游响应(元数据和否定条目),因此旧上游的 404 或文档不会被提供给新上游。用 `https://pypi.org` 创建或更新的 PyPI 代理会存储 `https://pypi.org/simple`。参见[代理设置](../repositories/hosted-proxy-group.md)和 [PyPI](../formats/pypi.md#代理)。
- **探针别名。** `/healthz` 和 `/livez` 与 `/health` 应答一致,`/readyz` 与 `/ready` 一致;以前它们会以 `200` 返回 Web UI。参见[监控](../operations/monitoring.md)。
- **活动过滤器中的策展。** 仓库活动端点和标签页有 `curation` 类别(管理员),对应 `curation.rule_created`、`curation.rule_updated` 和 `curation.rule_deleted`。
- **可安装应用名。** Web manifest 的 `short_name` 在词边界处截断(`Zextras Artifact Hub` 显示为 `Zextras`),而不是截在词中间。参见[品牌](../operations/branding.md)。
- **冒烟脚本。** `scripts/smoke-formats.sh` 可用于 podman(包括 docker 格式),其 Terraform TLS 代理以自己的主机名转发到 https 服务器。

### 0.16.1

**你必须做什么**

- 如果某个 OIDC 信任策略使用 `http://` 签发者，或者其签发者的发现文档把 `jwks_uri` 指向 `http://`，且主机不是 `localhost`、`127.0.0.1` 或 `::1`，请把它改为 `https://`：新策略会被拒绝，这类签发者的令牌交换也会失败。
- 否则无需做任何事：缩短已存储扫描错误的迁移会在启动时应用，没有配置变更。

**安全修复。**

- **OIDC 签发者与 JWKS 使用 https。** 信任策略和交换校验器只对回环主机（`localhost`、`127.0.0.1`、`::1`）接受 `http` 签发者或 `jwks_uri`；其他所有主机都需要 `https`。见[无令牌 CI](../integrations/ci.md#免令牌-cioidc-令牌交换)。
- **Conan 1 策展。** 代理仓库的 Conan 1 路径（快照、下载地址、摘要和 `v1/files` 下载）与 Conan 2 路径一样受软件包策展管控。
- **已禁用的账号。** 一个回归测试锁定：已禁用账号的令牌不能认证任何内容。
- **联邦 API 描述。** 联邦端点需要全局的 manage 权限（管理员拥有它）；仅凭仓库范围的权限或项目角色还不够。API 参考和 OpenAPI 文档现在都这样说明，未使用的仓库管理员回退也已被移除。

**行为变更。**

- **扫描失败不再保留扫描器返回的原始错误。** 数据库迁移时，先前存储的失败漏洞扫描，其 `scan_error` 会被替换为 `scan failed`。见[扫描](../security/scanning.md#扫描器失败)。

**Web UI 与文档。**

- 快速开始、首个仓库指南、格式、仓库、运维、集成和安全页面已按任务优先重写（扫描器安装和 OSV 镜像拆为单独页面）；`make docs-check` 还会检查链接、锚点和索引；文档站的 `latest` 指向最新版本，`dev` 跟随 main。
- **命令面板与对比度。** 命令面板打开时会重置；侧边栏提示和上传区的对比度在两种主题下都有保障。
- **编辑器中的清理名称模式。** 清理策略编辑器现在有软件包名称模式字段（策略的 `name_pattern`，一个正则表达式），因此编辑带该字段的策略会保留它，而不是把它漏出请求，实时预览也会把它考虑在内。不是合法正则表达式的模式会在保存前被标记出来。
- **项目默认值的实时预览。** 项目清理默认值编辑器显示同样的实时预览，按该策略会覆盖的仓库汇总，由新的 `POST /api/v1/projects/{project}/cleanup-policies/dry-run` 支撑。见[清理](../repositories/cleanup-and-quotas.md#api)。
- **空托管仓库会给出引导。** 空托管仓库的 **软件包** 标签页会按该仓库的格式显示发布和使用命令（使用仓库自己的地址，与连接面板相同的代码片段）、创建访问令牌的链接（用令牌发布，绝不用账号密码），以及在 Web UI 能上传时显示 **上传包** 按钮。空组合仓库会说明它提供其成员的软件包。没有 API 或配置变更。
- **Go 发布片段。** 托管 Go 仓库的连接面板现在会显示 `curl -X PUT` 模块上传（记录在 [Go](../formats/go.md#发布) 中）。
- **证明、声明式配置、恢复和扫描门禁的管理员页面。**
  - 设置新增四个管理员页面：**证明**（签名密钥、公钥、校验命令、把证明附加到 docker 镜像）、**声明式配置**（粘贴或加载 YAML、审查变更列表、确认后应用、下载当前生效的配置）、**恢复**（恢复日志健康与重建命令）和 **扫描门禁**（KEV 与 EPSS 条件、每次扫描的门禁检查、阻止与解除）。
  - 它们由新的仅管理员可用的 `POST /api/v1/admin/declarative/diff`、`POST /api/v1/admin/declarative/apply` 和 `GET /api/v1/admin/declarative/export` 支撑，这些接口在服务端以你自己的凭据运行 `oa apply` 引擎；`env` 引用的机密来自请求，`file` 引用会被拒绝。
  - 见[声明式配置](../integrations/declarative.md#web-ui)。
- Web UI 可以把软件包上传到浏览器能发布的每种格式的托管仓库：raw、npm、pypi、maven、helm、rubygems、nuget、conda、composer、terraform、ansible 和 go，以及已有的 apk、deb、rpm 和 pacman（nix 保留其 `nix copy` 说明）。*上传* 按钮也会对拥有该仓库写权限的用户显示，而不只是管理员。Cargo、Conan、Docker、Ivy 和 sbt 没有上传按钮，因为它们的客户端会自行计算元数据或推送多个文件；见 [Web 上传](../formats/README.md#从-web-ui-上传)。服务端和 API 都没有变更。
- **代理软件包版本。**
  - `GET /api/v1/repositories/{name}/proxy-versions?package=` 列出缓存的上游元数据所提到的代理软件包的每个版本，每个都标为 `available` 或 `held`（附带原因），并给出它的发布时间以及它的文件是否已被缓存（`cached`，在 `cache_known` 时有意义）。
  - Web UI 的代理软件包页面用它：按最新优先列出各版本（分页、可筛选），带可用、已缓存和已扣留徽章，并为每个可安装的版本给出安装命令。
  - 和 `held-back-versions` 一样，它只读缓存，从不询问上游。
  - 没有迁移。

### 0.16.0

**你必须做什么**

- 迁移 `004` 到 `007` 在启动时应用，不改变现有安装的行为。无需为它们做任何操作。
- 如果你运行 `oa apply --prune-all` 并且管理用户或服务账号，请用 `--kind User` 或 `--kind ServiceAccount` 显式点名它们。

迁移 `004` 到 `007` 在启动时自动应用；它们都不改变现有安装的行为（新列默认关闭，新表初始为空）。`*_validate` 迁移和 `CONCURRENTLY` 索引构建不会长时间持锁。

- **迁移。**
  - `004_repository_min_age` 新增 `repositories.min_age_hours`（默认 `0`）。
  - `005_curation` 和 `005_curation_validate` 新增 `repositories.curation_mode`（默认 `off`）、`curation_rules` 表（属于恢复日志）以及 `curation.rule_*` 审计动作。
  - `006_audit_repository_activity` 把 `repository_id` 上的单列审计索引替换为 `(repository_id, created_at DESC, id)`（以 `CONCURRENTLY` 构建），`006_audit_cleanup_run` 新增 `cleanup.run_completed` 审计动作。
  - `007_service_accounts_oidc` 和 `007_service_accounts_oidc_validate` 新增 `service_account` 用户类型、`oidc_trust_policies` 表以及 `service_account.*`、`oidc_policy.*` 和 `auth.oidc_exchange*` 审计动作。
- **最小发布时长。** 代理仓库可以设置 `min_age_hours`，把上游发布时间不足该小时数的版本隐藏起来。见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)。
- **软件包策展。** 代理仓库可以用拒绝列表或允许列表规则，限制它提供哪些上游软件包和版本，通过 `curation_mode` 和 `/api/v1/repositories/{name}/curation-rules` 管理。`GET /api/v1/repositories/{name}/availability` 解释某个版本为什么提供或不提供，`GET /api/v1/repositories/{name}/held-back-versions?package=` 列出被最小发布时长或策展扣留的版本（涵盖门禁过滤的每种格式，只取自缓存元数据）。见[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。
- **服务账号与 CI OIDC 令牌交换。**
  - 服务账号是非人类主体，管理员在 `/api/v1/service-accounts` 下管理（**设置 > 服务账号**，或在 `oa apply` 中写作 `ServiceAccount`）；它们像用户一样持有角色并拥有令牌，但不能登录。
  - GitHub Actions 或 GitLab CI 任务可以通过无需认证、受速率限制的 `POST /api/v1/auth/oidc/exchange`，用它的 ID 令牌换取有效期最多一小时的部署令牌，由信任策略管控（`/api/v1/oidc-trust-policies`：签发者、受众、支持 glob 匹配的声明条件、服务账号、TTL）。
  - 在管理员创建策略之前，什么都不会改变。
  - 见[无令牌 CI](../integrations/ci.md#免令牌-cioidc-令牌交换)。
- **仓库活动。** 仓库的 **活动** 标签页列出上传、删除、回收站恢复和彻底清除、晋级、隔离、设置变更、清理运行和联邦事件。`GET /api/v1/repositories/{name}/activity` 对任何能读取该仓库的人可读：读者只看到制品事件，仓库管理员看到全部（[项目活动](../security/projects.md#项目活动)）。
- **清理预览。** 清理策略编辑器显示该策略会删除什么的实时预览（行数、大小、样本），由 `POST /api/v1/repositories/{name}/cleanup-policies/dry-run` 支撑；试运行结果新增 `bytes` 字段。见[清理](../repositories/cleanup-and-quotas.md#api)。

**Web UI。**

- **代理仓库。** 上游、缓存 TTL、继续提供陈旧副本的窗口、最小发布时长和封锁状态都可以编辑（仓库页面上的 **编辑代理设置**）；上游地址、用户名和密码字段从设置标签页移到了这里。还没有任何缓存的代理会显示它的客户端命令，以及第一个请求会从哪里获取。见[在 Web UI 中编辑代理设置](../repositories/hosted-proxy-group.md#在-web-ui-里编辑代理设置)。
- **可用性。** 软件包或版本页面解释某个版本为什么可用或不可用（带倒计时的最小发布时长、策展规则、隔离、许可证策略、被封禁的仓库）；代理软件包的版本标签页把被扣留的版本置灰显示。代理的软件包页面不再把缓存的上游元数据列为版本：它会打开最新下载的版本，或者说明没有任何版本被下载，并列出被扣留的版本。
- **命令面板。** 它可以运行操作（创建令牌、仓库或项目，打开仓库设置，复制它的安装命令，切换主题或语言，退出登录），并在“最近”下列出你运行过的操作；你不能运行的操作不再以锁定状态显示。见[命令面板](web-ui.md#命令面板)。
- **布局。** 提示框和菜单绘制在所有内容之上，并在屏幕边缘翻转；“有新版本可用”的提示是页头下方的一行；UI 遵循操作系统的减弱动态效果设置；开发服务器（版本 `dev`）不再注册 Service Worker。
- **翻译。** UI 已再次完整翻译为全部七种语言（清理预览、代理设置、策展、活动筛选和面板操作之前显示英文）。

**行为变更。**

- `bun run i18n:check` 现在会在任何翻译缺失时失败。这道严格门禁仅用于开发；它不影响正在运行的服务端。见[翻译 Web UI](../../development/translations.md)。
- 一次 deb 上传在一个事务中存储软件包行及其控制数据（Depends、Maintainer、Description 等）。以前，在并发上传运行时重新生成的 `Packages` 索引可能把该软件包列为残缺的段落，直到下一次重新生成。现有的软件包不受影响。
- `oa apply --prune-all` 会跳过 `User` 和 `ServiceAccount` 两种类型，除非你用 `--kind User` 或 `--kind ServiceAccount` 点名它们。见[声明式配置](../integrations/declarative.md)。

### 0.15.1

**你必须做什么**

- 无需任何操作。此版本就地替换 0.15.0，没有迁移。

没有迁移；就地替换 0.15.0。以下是模糊测试器发现的修复（#336）：

- **docker 仓库的分组软件包列表。** `GET /api/v1/repositories/{name}/packages?group=package`（Web UI 的软件包视图）在每个 docker 仓库上都返回 `500`；现在它能再次列出镜像。
- **带超大 `keep_since_days` 的清理策略。** 超过约 240 万天的值会让试运行返回 `500`，并让计划任务失败（`timestamp out of range`）；现在这样的值会按预期保留每个制品。已存储的策略无需改动。
- **带超大 `page` 的 `GET /api/v1/users`** 会返回 `500`；现在 `page` 像其他列表一样上限为 10000。
- **OpenAPI 修正。** `StorageBackend.kind` 和 `status` 列出服务端返回的值，`GET /api/v1/admin/storage/primary` 记录了它的响应，`PUT .../comps` 和 `DELETE .../packages/{id}` 的 `403`/`405` 应答（代理仓库和组合仓库是只读的）也已记录在案。

### 0.15.0

**你必须做的事**

- **从 0.14 升级:** 不能就地升级。请在一个空数据库上启动 0.15，用 `oa import openartifact` 复制数据，参见 [操作手册](../migration/openartifact.md#操作手册014-到-015)。
- 在 `docker/.env` 中设置 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY`（各用 `openssl rand -hex 32` 生成）。没有它们 Docker Compose 会拒绝启动。
- 如果脚本会驱动浏览器会话，在每个会改变状态的请求上发送 `X-CSRF-Token`，并在登录后读取新的 `oa_csrf` cookie。
- 如果你使用联邦，把每个成员升级到 0.15 并重新启用联邦。
- 如果你设置了 `OPENARTIFACT_OTLP_AUDIT=true`，又不希望每个审计事件都发送到采集器，请在升级前把它设为 `false`。如果你运行 `OPENARTIFACT_ROLE=web`，至少启动一个 `worker`。

> **破坏性变更：0.15 不能就地升级。** 软件包表被通用 schema 取代，0.x 的 99 个迁移被压缩成一个基线（`migrations/001_baseline.sql`）。在 0.14 数据库上启动的 0.15 服务端会拒绝启动（`database predates the 0.15 schema baseline`）。请按下文所述，用 `oa import openartifact` 把数据迁移到空的 0.15 数据库。设计：[格式插件](../design/format-plugins.md)。

> **同样是破坏性变更：compose、密钥、配置和 CSRF（#334）。** 在启动 0.15 之前：
> - 除非 `docker/.env` 中设置了 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY`（各用 `openssl rand -hex 32` 生成；要保持稳定），否则 `docker compose` 会拒绝启动。
> - 没有 `OPENARTIFACT_SECRET_KEY` 时不再生成证明签名密钥：在设置它之前，证明相关端点会返回 `409 secret_key_required`。
> - 无法解析的环境变量值或配置文件现在会导致启动失败，而不是被忽略。
> - 浏览器会话必须在每个会改变状态的请求上发送 `X-CSRF-Token`（包括 `/repos/**` 和 `/v2/**`）；驱动会话的脚本必须在登录后读取新的 `oa_csrf` cookie。
> - 新增的设置以及迁移 `002`/`003` 生效；详情见下面的列表。

**操作步骤。** 遵循 [操作手册：0.14 到 0.15](../migration/openartifact.md#操作手册014-到-015)：在 0.14 旁边部署 0.15，使用它自己的空数据库（可以共用同一个对象存储存储桶），用 `oa import config openartifact` 和 `oa apply` 复制配置，用 `oa import openartifact` 复制内容（先试运行；可用 `--state-file` 断点续传），验证，切换客户端和 DNS，停用 0.14。

- **无法滚动升级。** 0.14 和 0.15 不能共享数据库或联邦。停止向 0.14 发布（或运行两次导入，第二次会复制增量），运行最后一次导入，切换，然后停止 0.14。
- **耗时。** 每个托管制品都要通过该格式的正常上传流程重新发布，所以导入的速度与用客户端上传同样内容一样慢，而且它会同时从 0.14 下载。它按仓库运行且是幂等的；重新运行只复制缺失的部分。操作手册没有给出实测数字；对 `--dry-run` 和一个仓库计时以推算，并为繁忙的 0.14 规划两轮增量。
- **不会带过来**（见 [哪些内容无法迁移](../migration/openartifact.md#什么无法获取)）：密码、密码哈希、令牌和其他密钥、签名密钥（客户端必须信任新实例的密钥；Terraform 签名密钥必须在该仓库可被安装使用之前就存在于服务端上）、扫描结果、审计日志、会话、代理缓存（它们会按需重新填充）、存储后端和服务器配置、不是某个标签的引用者（referrer）的未打标签 docker manifest，以及只有 `.mod` 的 go 模块。
  - 代理仓库和组合仓库会由 `oa import config` 重建为空仓库。
- **ID 会变化。** 每一行都会得到新的 uuid；链接、扫描引用和来自 0.14 的 VEX 声明中的制品 ID 都无法解析。Conda 的 `repodata` ETag 以及每个缓存的 `ETag` 都会重新验证一次。
- **备份与重建。** 0.14 写出的备份归档会被拒绝（归档版本现在为 2.0），并指向 `oa import`；旧的组织条目无法恢复。恢复会分配由仓库 ID 和旧 ID 派生出的新软件包 ID。0.14 的恢复边车（magic 1）会被拒绝；只找到旧边车的重建会失败。请取一份新的备份，让日志在导入后重写它的边车。对于格式没有注册存储布局的非 docker 仓库，备份会失败。
- **联邦协议 2。** 0.14 的对等节点会被拒绝（"upgrade the peer to 0.15 or later"）。升级每个成员，然后重新启用联邦。启用联邦现在会在初次回填期间锁定软件包表以防写入，这会阻塞所有仓库的软件包写入者。
- **Conan 校验更严格。** 引用的名称、版本、用户和渠道中拒绝 `@` 和 `#`，文件名中也拒绝 `#`（它们界定修订键）。所列行的 `filename` 是完整引用；文件名在制品的属性中。

**行为变化**（HTTP 正文和顺序除此之外不变）：

- *重复与名称。* 发布已存在的版本时，npm、nuget、cargo、go、apk、pacman、deb、rpm 和 pypi 会返回重复错误（pypi 仍返回 409）。
  - Cargo crate 名称按小写名称去重，NuGet ID 不区分大小写：只有大小写不同的 ID 是同一个软件包。pypi 不再折叠项目名中的 `--`；发布元数据按版本划分。
  - 一个 conda build 是一个版本，每种扩展名一个文件。
  - rubygems 的空平台等同于 `ruby`。
  - 没有可用 zip 的 go 版本视为未找到。
  - Composer 的删除按文件 ID 删除。deb 和 rpm 的 `size_bytes` 为 0 时是 NULL。
  - ivy 文件名不再重复扩展名。
- *Packument ETag。* npm packument 的 ETag 是 `packages.updated_at`，在版本发布、弃用、标签变更、回收站、恢复和清除时更新。
- *列出。* 格式过滤器作用于软件包的格式；只列出已列出的存活文件；已存储软件包列表对每个（仓库、名称、版本）返回一行；组件视图只覆盖 deb 和 rpm。列表行是文件：npm 软件包按其 tarball 列出。
- *搜索。* ivy 和 sbt 名称是 `org:module` 和 `group:artifact`；路径是文件名。sha256 搜索是基于 blob 对所有存活文件的搜索；sha1 匹配 `sha1` 和 `shasum` 键，md5 匹配 `md5` 键；**sha512 和 npm `integrity` 不再可搜索**（没有索引）。结果会带上文件名（以前对 conan、conda 和 go 是空的）。
- *制品详情。* 以前是 `"0"` 的信息条目在缺失时被省略；go 依赖来自同级的 `go.mod` 文件；terraform 名称是 `modules/...` 或 `providers/...`；只有已列出的文件才能解析出制品 ID。
- *回收站与分层存储。* Terraform provider 列在回收站类型 `terraform_module` 下。分层存储 `path_glob` 匹配 `package_files.path`。按版本作用域的单位（go）的回收站列表大小是该版本之和。清除会释放主要文件的数量以及该单位所有文件的字节数。回收站类型需要注册格式。
- *清理。* `keep_since_days` 按文件的 `created_at` 计算时长；候选 ID 是已列出的文件 ID；`name_pattern` 匹配 `packages.name`（maven 是 `group:artifact`）；terraform provider 清理按平台排序。
- *配额。* go 模块的 zip 计为一个制品，其 `.mod` 计为零；配额条目按精确的大小和数量匹配。
- *晋级。* 只有一个晋级器。go 模块的 zip 和 `go.mod` 作为单独文件复制，因此不同的 `go.mod` 是冲突。deb 晋级可以新增 distribution、component 和 architecture 行。Maven 晋级不发送重新生成通知。npm `latest_version` 在复制后同步到 `latest` 标签。
- *插件层。* apk 现在有发布器（Webhook 事件）；rpm 陈旧钩子即使陈旧标记失败也会通知；gpg 密钥刷新会通知每个带陈旧钩子的 GPG 签名格式；docker GC 繁忙的情况不返回错误；审计软件包类型现在包括 nix。
- *Webhook 路径。* 联邦应用事件的路径是带键文件的仓库路径。

**0.15.0 中的其他变化。**

- **仓库软件包列表的键集分页（新增）。**
  - `GET /api/v1/repositories/{name}/packages`（按文件，最新在前）现在返回 `has_more`，在它为 true 期间还返回 `next_cursor`；把它作为 `cursor` 传入即可获取下一页而无需计数，因此响应没有 `total`，`page` 被忽略。
  - 偏移分页（`page`）不变，但它的 `total` 在 schema 中现在是可选的（不带游标的每个请求仍然存在）。
  - `cursor` 与 `group=package` 或 `sort=name` 一起传入时会以 `400` 被拒绝。
  - Web UI 按游标遍历。
  - 在一个有 120 万文件的仓库上，第 5000 页（limit 100）按偏移耗时约 175 ms（其中 135 ms 是分页查询，其余是计数），而按游标约 3 ms，测试环境是本地 Postgres 18。
- **无效的环境变量值现在会导致启动失败。** 环境变量中无法解析的整数、布尔值、时长或 `key=value` 列表（例如 `SERVER_PORT=80x`）以前会被忽略并给出警告；现在启动会失败，错误信息会指明变量名（绝不指明其值）。空的整数/布尔值/时长值仍视为未设置。显式留空的列表变量（`CORS_ORIGINS=`、`OPENARTIFACT_TRUSTED_PROXIES=`、……）现在会清空 YAML 中设置的列表，而不是保留它。
- **服务器限制。** 新增 `server.idleTimeout`（`SERVER_IDLE_TIMEOUT`，默认 120 s）和 `server.maxHeaderBytes`（`SERVER_MAX_HEADER_BYTES`，默认 1 MiB）。以前，空闲的 keep-alive 连接从不关闭。现在启动会拒绝负数或荒谬的 `server.*` 超时（超过 24 h）、`maxBodyBytes`、`rateLimitRps`，以及超出 1024..16 MiB 的 `maxHeaderBytes`（0 保留 Go 的默认值）。
- **`-healthcheck` 遵循 TLS 和 `server.host`。** 当设置了 `server.tlsEnabled` 时它探测 `https`，当 `server.host` 是具体地址时使用它（否则用 `127.0.0.1`）。证书会对照 `server.tlsCert` 命名的文件进行验证（探测信任该证书并检查它签发的名称），因此端口上换成别的证书会导致探测失败。

- **OCI 存储：`stagingPath` 现在是必需的，且 `ociInsecure` 会被强制执行。**
  - 使用 `type: oci` 时，除非 `storage.stagingPath`（`STORAGE_STAGING_PATH`）指向一个持久目录（在上传经服务器转发时，除非推导不出公共 URL，否则总是如此），否则启动会失败；旧的 `<tmp>/openartifact-staging` 默认值还存放着转发签名密钥，重启时会丢失。
  - 除非设置了 `ociInsecure`（`STORAGE_OCI_INSECURE`），否则 `http://` 仓库端点会被拒绝；TLS 验证绝不关闭。
  - 无法启动的转发（暂存目录不可写、密钥错误）现在会被记录，而不是静默禁用预签名上传。
- **新增 `storage.spoolPath`（`STORAGE_SPOOL_PATH`）。** `s3`、`azure` 和 `oci` 在验证每个 blob 时把它暂存到磁盘；请把它指向专用目录，而不是系统临时目录。崩溃遗留的、超过一小时的残留文件会在启动时清扫。未设置则保留系统临时目录（不清扫）。
- **文件系统存储的崩溃安全性。** `.meta` 边车在 blob 出现之前写入（当重复上传发现它缺失时会恢复）；分片目录中陈旧的 `blob-upload-*.tmp` 文件会在启动时清扫；重试的转发的分片在覆盖字节之前会先丢弃它的完成标记。
- **软件包客户端 URL 不再需要 `BASE_URL`。** 对已经设置了它的安装没有任何破坏：它仍是显式覆盖，每个 URL 都同以前一样，除了那些变为相对的（见下文）。不设置它时，URL 跟随请求：`Host`，或者当 TCP 对端在 `OPENARTIFACT_TRUSTED_PROXIES` 中时用 `X-Forwarded-Host`/`X-Forwarded-Proto`，因此一个实例可以在多个主机名下工作。客户端读取的文档中变化的：
  - **相对：** Helm `index.yaml` chart 的 `urls`（`charts/NAME-VERSION.tgz`）、PyPI simple 页面（HTML 和 JSON）以及 Terraform / OpenTofu provider 和模块下载链接（路径绝对，只保留 `BASE_URL` 的路径前缀）。Helm、pip、Terraform 和 OpenTofu 会对照它们获取的 URL 解析它们。如果工具读取 Helm `index.yaml` 时不把 `urls` 解析到仓库（某些 chart 索引器），它需要绝对 URL；本仓库不附带这样的工具。
  - **用请求来源替代 `BASE_URL`：** npm `dist.tarball`、Cargo `config.json` 和 `login_url`、NuGet、Conan 1.x、Composer `dist.url`、Ansible、旧的 PyPI `json/` API、MCP 下载 URL 以及文件系统和 OCI 上传转发 URL。Composer `packages.json` 的字段 `metadata-url`、`list` 和 `search` 是路径绝对的。
  - **仍然是 `BASE_URL`：** SSO 和 SAML 回调、Webhook 和事件链接、SBOM ID、MCP OAuth 元数据以及 CSRF 和 `Secure` cookie 的判定。`BASE_URL` 在配置参考中现在默认为空；这些功能仍会回退到 `http://localhost:8080` 并给出启动警告。
  - **在不设 `BASE_URL` 的反向代理后面，** 设置 `OPENARTIFACT_TRUSTED_PROXIES` 并在 `X-Forwarded-Host` 中转发带端口的公共主机；否则 URL 会指向后端地址。Docker Compose 现在会透传 `OPENARTIFACT_TRUSTED_PROXIES`。
  - **校验器：** npm packument 的 `ETag` 增加了来源后缀，Helm index 的 `ETag` 去掉了基础 URL，因此在升级后条件请求会重新验证一次。托管 Cargo 的 `config.json` 现在会发送 `ETag`（它因来源而异）。基于推导来源构建的响应会发送 `Vary: Host, X-Forwarded-Host, X-Forwarded-Proto`。
  - 详情和逐协议证据：[公共 URL](installation.md#公共-url-与-base_url)。
- **Docker Compose 现在要求 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY`。**
  - 只要 `docker/.env` 中有一个未设置，`docker compose` 就会拒绝启动（以前它会以明文存储的凭据和数据库生成的 HMAC 密钥启动）。
  - 现有安装只有在已经设置了这两者时才能继续工作；否则在升级前用 `openssl rand -hex 32` 各生成一个。
  - 之后保持密钥稳定。
  - `docker/.env.example` 不再附带 `POSTGRES_PASSWORD=CHANGE_ME`（它为空且仍然必需），并列出 `OPENARTIFACT_ROLE`。
  - 由 `scripts/smoke-stack.sh` 启动的栈的镜像标签现在是 `openartifact:<project>`。
- **发布工作流。** 只有在 CI 在其提交上成功后标签才会发布，`latest` 镜像标签只为最高的稳定版本移动，Trivy 门禁也会扫描 arm64 镜像。
- **新增 `server.role`（`OPENARTIFACT_ROLE`）：`all`（默认）、`web` 或 `worker`。**
  - 对不设置它的安装没有任何变化：`all` 照旧提供 HTTP 并运行每个后台 worker。
  - `web` 提供 HTTP 且不启动 worker 或调度器；`worker` 运行它们并且只提供 `/health`、`/ready` 和 `/metrics`（以及 `pprofEnabled` 开启时的分析器）。
  - `web` 进程通过 PostgreSQL 把元数据重新生成、Webhook 投递、漏洞扫描、Dependency-Track 推送和联邦同步交给 worker，所以**运行 `web` 的部署需要至少一个 `worker`**。
  - 迁移 `097` 新增 `worker_requests` 表（新表，无外键；旧副本会忽略它），因此滚动升级可行。
  - 参见 [扩缩容](../operations/scaling.md)；compose 示例新增了可选的 `openartifact-worker` 服务（profile `worker`），其镜像现在标记为 `openartifact:${OPENARTIFACT_VERSION:-dev}`。
- **精简服务端构建。** 用 `-tags noai` 和/或 `-tags nomcp` 构建服务端会把 AI 分析和/或 MCP 服务器排除在二进制之外（`make build-slim`，或 `docker build --build-arg GO_TAGS=grpcnotrace,noai,nomcp`）；这样的二进制在 `ai.enabled` 或 `mcp.enabled` 开启时拒绝启动，并对 AI 路由返回 `501 feature_unavailable`。官方二进制和镜像不变，两者都带。参见 [构建标签](../../development/README.md#build-tags)。无需操作。
- **`telemetry.otlp.audit`（`OPENARTIFACT_OTLP_AUDIT=true`）现在通过 OTLP 流式发送每个审计事件。** 到目前为止它只启动日志提供者（见 0.13.0："no records yet"）。已经设置它的安装在本次发布首次启动时就会把每个审计事件作为 `openartifact.audit` 日志事件发送到采集器，其中包含客户端地址和操作者标识（个人数据）。请在升级前设置 `OPENARTIFACT_OTLP_AUDIT=false` 以保留旧行为。参见 [通过 OTLP 流式发送](../operations/monitoring.md#通过-otlp-流式传输)。
- **审计条目的 `created_at` 现在是事件被记录的时间**，而不是数据库插入的时间，因此该行和 OTLP 事件共享它。当审计队列积压时，条目的提交可能略微偏离 `created_at` 顺序：轮询 `oa audit export --since` 的任务应让窗口重叠，并按 `id` 去重（见 [需要了解的行为](../operations/monitoring.md#把日志送往-siem)）。条目的 `details` 新增 `outcome`、`username`、`token_id`、`request_id` 和 `status`。无迁移。
- **OpenTelemetry 加固（仅在 `telemetry.otlp.enabled` 时；无设置、无迁移）。**
  - **日志记录在导出前会被脱敏。** 使用 `telemetry.otlp.logs` 时，导出属性中的 URL、错误文本和消息会去掉 userinfo、查询字符串和片段；请求路径会去掉下载票据；`query` 字段会被替换为 `[redacted]`。日志输出（stdout 或文件）不变。以前靠匹配这些值来脱敏的采集器规则现在会看到 `[redacted]` 或缩短后的 URL。
  - **匿名调用者不再强制采样。** 没有凭据的请求（没有 `Authorization`、`X-Api-Key` 或会话 cookie）无论其 `traceparent` 说什么都按 `sampleRatio` 采样；带凭据的请求仍遵循已采样或未采样的父级。`sampleRatio: 1` 时没有变化。
  - **前端遥测中继会校验它转发的内容。** 正文必须是该信号的有效 OTLP protobuf 导出（否则 `400`），最多 256 个 span 或日志记录，属性和字符串有界，且资源固定（`service.name=openartifact-web`）；每个用户限制为每秒 2 个请求，突发 20（`429`）。Web UI 保持在这些限制内。UI 不再导出 `ApiError` 的消息或堆栈，只导出其类型。参见 [前端遥测](../operations/monitoring.md#前端遥测实验性)。
  - **更多出站调用被跟踪：** 联邦对等节点，以及 blob 存储的 Azure、OCI 和 GCS compose 请求（客户端 span 只携带方法、主机和状态）。
  - **`X-Trace-Id`：** 客户端发送的值只有在是 32 个小写十六进制字符时才回显；其他任何值都会被生成的 ID 替换。

- **代理仓库和组合仓库共享一条流水线。** 行为相同，只有三处小差异。生成的或合并的代理/组合文档的 `ETag` 现在是其正文的完整 SHA-256（某些格式以前是 16 字节前缀），因此每个客户端在升级后会重新验证一次。缓存元数据行丢失了 blob 的代理现在会为每种格式重新获取它（helm 和 pypi 本来就会）。代理格式的错误响应现在携带 `Cache-Control: no-store`。无迁移、无配置变更。
- **数据库层拆分为每个域一个存储。** 仅内部：没有 schema 变更、没有新设置、没有行为变化。单个庞大的数据库接口及它的 mock 已移除：每个处理器、worker 和中间件现在都声明它需要的小接口。基于数据库包构建的 fork 和树外补丁必须跟进；参见 [架构](../../development/architecture.md)。
- **更多管理操作被审计，迁移 `002_audit_actions` 允许新的动作。**
  - 审计日志新增 `bundle.created`、`bundle.sealed`（有签名或无签名，带签名 GPG 密钥指纹）、`bundle.archived`、用于 `DELETE /api/v1/admin/tokens/{tokenId}` 的 `auth.token_revoked`、`backup.restore_started`、`cleanup.policy_changed`、`cleanup.run_started`、`license.policy_changed`、`dependency_track.config_changed`（API 密钥只报告为已替换、已清除或未变）以及七个 `federation.*` 事件；
    [监控](../operations/monitoring.md#审计日志) 列出了它们。
  - 该迁移只放宽 `audit_logs.chk_audit_action` 检查约束（第二个 `.no_tx.sql` 文件在不阻塞写入的情况下校验它）；升级时无需操作。
  - 回滚到先前版本也无需操作，但旧二进制不会记录这些事件。
- **无法生效的管理请求会在任何变化之前被拒绝。**
  - `PUT /api/v1/admin/groups/{id}/members` 是全有或全无：未知的用户 ID 返回 `400 validation_failed`，用户组保留其先前的成员（以前它会在失败前移除旧成员）。
  - 创建令牌时其 `scopes` 含有非 UUID 的 ID 会返回 `400 validation_failed`（以前是 `500`），`DELETE` 不存在的用户组或权限目标会返回 `404` 而不是 `204`（什么都不审计），`PATCH /api/v1/admin/users/{id}` 带 `"email": ""` 会清除邮箱，而不是存储空字符串。
  - 不带 `config` 的存储后端 `PATCH`（例如只有 `name`）现在可以工作并保留已存储的加密密钥；以前它会失败或丢失它们。
- **超过 1 MiB 的 JSON 请求体会返回 `413 request_entity_too_large`**，而不是 `400 invalid_json`。重试 `400` 的客户端应把 `413` 视为最终结果。
- **rpm 和 deb 上传在查找仓库时遇到数据库故障会报告 `500`**（以前是 `404 repository not found`），`DELETE` 一个 ID 不是 UUID 的 rpm 或 deb 软件包会返回 `404` 而不是数据库错误。失败或被替换的 npm 发布不再把暂存的正文留在 `$TMPDIR`，npm 发布并发槽只在请求正文读取后才占用，因此慢客户端不再占着一个。
- **组合仓库不再向成员索要压缩文档。** 托管成员会为接受它的客户端 gzip 压缩页面，而转发了 `Accept-Encoding` 的组合仓库会把压缩字节当作页面合并：带托管成员的 pypi 组合仓库对 `pip`（它接受 gzip）返回空项目页面，因此托管软件包的 `pip install` 失败并报 "no matching distribution"。现在改为向成员索要明文文档；无需操作。
- **CSRF 保护现在覆盖 `/repos/**` 和 `/v2/**` 上的浏览器会话，且令牌绑定到会话。**
  - 由 `oa_session` cookie（不是 Bearer/Basic 令牌）认证的会改变状态的请求在那两个路径上也必须发送 `X-CSRF-Token`，否则会得到 `403 csrf_protection`；Web UI 已经这样做了。
  - 包客户端和 CI 使用令牌，不受影响。
  - 令牌现在还从会话派生，因此来自另一个会话或由兄弟子域植入的 cookie 会被拒绝；Web UI 在下一次 API 读取时会拿到新的 `oa_csrf` cookie，驱动会话的脚本必须在登录后读取 `oa_csrf`，不要复用旧值（参见 [认证](../security/authentication.md#csrf)）。
  - 植入 cookie 的 `Secure` 标志和浏览器 Basic 请求的来源检查现在只信任来自 `OPENARTIFACT_TRUSTED_PROXIES` 的 `X-Forwarded-Proto`/`X-Forwarded-Host`：在没有把 `BASE_URL` 设为 `https://` 的 TLS 终止代理后面，把该代理加到那里。
  - 无迁移。
- **跨源重定向现在会丢弃除一个短允许列表之外的所有请求头**（`Accept*`、`User-Agent`、`Range` 以及条件性的 `If-*` 头），因此像 `X-Api-Key` 或 `Private-Token` 这样的自定义凭据头不再跟随代理上游、AI、SSO 或其他出站调用到另一个来源。会重放请求正文的跨源 `307`/`308` 会被拒绝。Dependency-Track 客户端拒绝任何到另一 scheme 或主机的重定向。同源重定向行为同以前一样。
- **没有 `OPENARTIFACT_SECRET_KEY` 时不再生成证明签名密钥。** 以前它以明文存储在数据库中。没有密钥时，公钥、info 和证明端点会返回 `409 secret_key_required`；已存储的密钥或密钥文件仍可工作。请在首次证明之前设置 `OPENARTIFACT_SECRET_KEY`。
- **在管理 API 中定义的存储后端会在连接时被检查，且 Azure `account` 必须是真实的账号名。**
  - 存储在数据库中的 S3、GCS、Azure 和 OCI 后端现在在建立连接时拒绝连接到回环、私有、链路本地或云元数据地址（保存后发生变化的 DNS 应答不再能通过）；私有地址只有在 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` 时才允许，这与保存时已有的要求一致。
  - Azure `account` 必须是 3-24 个小写字母和数字，Azure `endpoint` 会经过同样的出站检查。
  - 来自配置文件的存储主库不变。
  - GCS 和 Azure 的测试应答不再回显客户端错误。
- **无法解密的 AI API 密钥不再被发送，已存储的密钥只跟随它被保存时所针对的端点。**
  - `OPENARTIFACT_SECRET_KEY` 变更后，分析会失败直到重新输入密钥，而不是把密文当作 bearer 令牌发送。
  - `POST /api/v1/admin/ai/test` 换用另一个 provider 或 `base_url` 时需要它自己的 `api_key`（显式的空字符串测试无密钥端点），否则 `400 api_key_required`。
  - `PUT /api/v1/admin/ai/config` 适用同样的规则：在保留已存储密钥（省略或掩码的 `api_key`）的同时更改 provider 或 `base_url` 会返回 `400 api_key_required`；请重新发送密钥，或用 `""` 清除它。
- **联邦加固。**
  - 拉取不再信任对等节点提供的时钟、大小或单元的引用。
  - 新增 `federation.maxClockSkew`（`OPENARTIFACT_FEDERATION_MAX_CLOCK_SKEW`，默认 `5m`）：时间戳比本地时钟超前过多（或计数器不合理）的变更会被暂存为 `clock_skew`，等时钟赶上后再应用，而不是永久移动仓库的时钟。
  - 单元必须声明每个 blob 的大小（正数，只有空 blob 才可以是 `0`）；拉取受此约束，下载前会据此检查配额，`server.maxBodyBytes` 限制单个 blob（`blob_too_large`），记录的大小是实际收到的大小。
  - **实例中另一个仓库已持有的 blob 现在会从对等节点下载并验证**，而不是按摘要链接。
  - 对等节点和延迟单元的 `last_error` 现在是一个固定的原因（`unreachable`、`unauthorized (HTTP 401)`、……），而不是上游文本，且对 `PATCH .../peers/{id}` 使用不同的 `base_url` 现在会在同一请求中需要 `token`（否则 `400`）。
  - 无迁移。
  - 列出非空 blob 但大小为 `0`（大小从未记录过的 blob 行）的单元会被暂存为 `invalid_blob`。
- **隔离现在会阻止每种格式的下载，且会失败关闭。**
  - 从 UI、由许可证策略或由 OSV worker 设置的隔离会记录在软件包的 ID 下，而 PyPI、Cargo、NuGet、Conda、Alpine、Maven、Go、Conan、Raw、Ivy 和 sbt 的下载处理器没有查找该 ID，因此软件包仍可下载（Docker manifest 拉取和 `HEAD` 根本未被检查，受同样影响：它们现在会统计指向该 manifest 的每个标签的 ID）。
  - 联邦对等节点也会被拒绝按 ID 隔离的单元。
  - 本次发布之前隔离的软件包从首次启动起就会被阻止；无迁移。
  - 无法运行的隔离查找（没有接上检查器、数据库错误）现在返回 `500`，而不是提供该文件。
- **npm 和 Go 模块写入拒绝其他格式的仓库。** 发布、取消发布、dist-tag 变更（npm）和模块上传（Go）除非仓库格式是 `npm` / `go`，否则返回 `404`；以前，处理器会作用于调用者能写入的任何仓库。
- **发布捆绑包：谁可以签名、条目必须是什么，以及审计轨迹。**
  - 在封装时选择 `gpg_key_id` 需要全局 `manage` 权限或新的 `gpg.bundleSigners` 授权（`GPG_BUNDLE_SIGNERS`，`<key id or fingerprint>=<username>`，逗号分隔）；其他人得到 `403`。
  - 以前用某个密钥封装的 CI 任务需要一项授权。
  - 对于捆绑包，任何人都不再接受 `gpg.keyPath` 键（`config`）。
  - 添加条目会验证源仓库持有由 `artifact_path` 定位的、具有该 `sha256` 的制品，且 `format` 是仓库的格式，否则 `400`；所有者按用户 ID 决定；创建、封装（带签名指纹）和归档会写入 `bundle.created`、`bundle.sealed` 和 `bundle.archived` 审计事件。
- **某个用户名的失败登录计数不再会锁定账号。** 每个（用户名、IP）的限制不变；一旦某个用户名跨地址失败 100 次，只有来自过去 30 天内未以该用户登录过的地址的登录会被限制（在内存中维护，按进程），限制为每分钟 3 次尝试，因此攻击者无法从常用地址锁定所有者。
- **已存储密码哈希中的 Argon2id 参数是有界的**（内存至多 256 MiB，时间至多 10，并行度至多 16，salt 8-64 字节，key 16-64 字节）。超出界限的哈希（OpenArtifact 从不写入）会验证失败，而不是分配那么多内存或 panic。
- **错误详情留在日志中。** rpm/deb 上传表单错误和 rpm 签名失败会返回固定的消息；失败的备份任务的 `error_message` 和复制状态 `last_error` 按失败类别（blob 缺失、快照、超时、……）返回固定原因，而不是带路径、密钥和驱动文本的原始错误。已经失败的任务和操作保留它们的旧文本。唯一性违规按 PostgreSQL 错误码识别，而不是按文本。
- **SAML 中继状态会过期。** 签名的中继状态有效期为十分钟，并带有域分离的 MAC；升级前开始、升级后完成的 SAML 登录会失败一次，必须重新发起。
- **预签名下载声明安全的类型。** 签入预签名下载 URL 的 `Content-Type` 只为归档、软件包类型、JSON 和纯文本保留；上传者选择的任何其他类型（HTML、SVG、XML、脚本）都会变成 `application/octet-stream`，且响应始终是 `Content-Disposition: attachment`。
- **预签名上传由其创建者的用户 ID 完成**，而不是用户名。升级前开始且仍待处理的上传只能由管理员完成。
- **Webhook 投递携带 `X-OA-Delivery` 和 `X-OA-Event`。** `X-OA-Delivery` 是投递的 ID，在其重试间保持不变，因此接收方可以丢弃重复；`X-OA-Event` 是事件类型。签名不变（仍只是正文的 HMAC，新头不参与签名）。一个在 worker 批次中等待太久、以至于其 2 分钟认领无法覆盖该请求的投递现在会留给重试循环，而不是被发送，因此它不再被发送两次；投递仍保持至少一次。参见 [Webhook](../operations/webhooks.md#重试)。
- **二进制增量生成是有界的。** 当已有超过 8 个生成在等待 2 个槽之一，或超过 32 个调用者在等待同一个时，`GET /api/v1/repositories/{name}/packages/{id}/delta` 返回 `503` 并带 `Retry-After: 10`，放弃的调用者不再取消其他人共享的运行。未登录的调用者（公共仓库）对超过 8 MiB 的软件包得到 `413`（登录的调用者为 64 MiB）；已存储的增量以任何大小提供。参见 [API](../integrations/api.md)。
- **Maven 父级许可证在后台重新评估。**
  - 存储一个 pom 打包的 pom 不再在上传请求内重新扫描等待父级的 pom。
  - 扫描在上传应答之后运行，每个仓库一次，且无论上传了多少 pom 至多每 10 秒一次，因此一个从它之后存储的父级继承许可证的 pom，以及随之而来的、由阻止策略导致的隔离，最多可能晚约 10 秒才显示。
  - 重启会丢弃尚未运行的扫描；下一次父级上传（或该 pom 的按需许可证扫描）会把它捡起来。
- **通过一个服务端进程保存的 AI 设置现在会到达其他进程。** API 的副本和 `server.role: worker` 的进程每 30 秒读取已存储的 AI 设置并应用变更（关闭、模型、密钥轮换），而它们以前会保留启动时的设置直到重启。无需操作。参见 [AI 分析](../integrations/ai-analysis.md)。
- **`oa apply` 和 `oa export` 调用在 2 分钟后超时。** 停止应答的服务端以前会让它们永远挂起。

- **运行了多个扫描器的扫描现在按 id 或别名匹配，每个漏洞报告一个发现。**
  - OSV 报告 `GHSA-…` 并把 `CVE-…` 列为别名，而 `trivy` 和 `grype` 报告 `CVE-…`；两者以前被计两次，并抬高了每个严重性计数。
  - 它们现在是一个发现，保留第一个扫描器的 id、最高的严重性和 CVSS 分数，把其他 id 列为 `aliases`，并持有引用和 CWE 的并集。
  - 升级前存储的扫描计数不变；重新扫描即可看到合并后的结果。
  - `trivy` 的 CVSS 现在是该漏洞最高的 v3 分数（以前取决于 map 顺序），OSV 扫描器遵循 `next_page_token`（长于一页的公告列表以前在第一页后被截断；无穷的 token 或后续页失败会让扫描作为上游失败而失败），没有 v3 向量时会对 CVSS v2 向量评分。
  - **CVSS v4 向量不评分**：这样的记录从 `database_specific.severity` 或其数值分数（如果有）取严重性，否则保持 `UNKNOWN`。
- **OSV 镜像更贴近来源。**
  - 某个生态系统的导出中不再存在的公告会从镜像中删除，并重新匹配它影响的软件包，因此它的发现会关闭（空导出不会清除任何东西）。
  - 已存储的公告在你把它影响的生态系统加入 `osvMirror.ecosystems` 时会重新应用，因此新生态系统的软件包会在下一次导入时被匹配。
  - 解压后超过 `osvMirror.maxArchiveBytes` 32 倍以上的归档会中止导入，且当导出来自 Google Cloud Storage 时会验证其 `X-Goog-Hash` CRC32C（损坏的传输会像任何其他下载错误一样使导入失败，并保持已存储状态不变；OSV 不发布签名，所以这是完整性检查，不是认证）。
  - "osv mirror import finished" 日志行新增 `removed` 计数。
  - 无 schema 变更，无设置变更。
  - 参见 [本地 OSV 镜像](../security/osv-mirror.md)。
- **密钥扫描以线性时间运行，每段文本和每个元数据对象至多返回 1000 个发现。**
  - 超出上限的匹配会被丢弃（扫描器先尝试的规则优先），但仍会在所报告发现的 `line_hint` 中被掩码，服务端会记录 `secret scan findings truncated`。
  - 扫描耗时以前随匹配数的平方增长（实测：有 20000 个匹配的文本耗时 5 到 17 秒，现在 0.08 秒）。
  - 两个密钥相接或重叠处的 `line_hint` 现在对两者显示一个 `****`，而不是第二个、部分的掩码。
  - 参见 [密钥扫描](../security/scanning.md#机密扫描)。
- **SBOM Package URL：deb 和 rpm 主体获得命名空间，且 `:` 被转义。**
  - deb 或 rpm 的 CycloneDX 或 SPDX 文档的主体以前是 `pkg:deb/openssl@…`，任何漏洞报告都匹配不到它；现在它是 `pkg:deb/debian/openssl@…`（Ubuntu 软件包为 `ubuntu`，`.el9` 为 `pkg:rpm/redhat/…`，`.fc39` 为 `fedora`，或软件包文件所命名的厂商）。
  - 既没有厂商也没有发布标签的 rpm 保持没有命名空间。
  - purl 现在把 `:` 写成 `%3A`（`pkg:deb/ubuntu/zlib1g@1%3A1.2.11`），正如 OpenArtifact 的漏洞侧已经做的那样：**存储了旧 purl 的消费者在下一次导出后会把变化后的 purl 视为新组件**。
  - 参见 [SBOM](../security/sbom.md#文档包含的内容)。
- **许可证表达式现在也按 `/`、`;` 和 `|` 分割。**
  - `GPL-3.0/MIT`、`GPL-3.0;MIT` 和 `MIT|GPL-3.0` 以前是一个未知标识符，因此针对 `GPL-3.0` 的拒绝列表看不到它。
  - 现在会匹配每个标识符；允许列表需要这样一个字符串的**每个**标识符都被允许（没有说明哪个适用），因此 `MIT/Apache-2.0` 会被 `MIT` 和 `Apache-2.0` 的允许列表接纳，而被只有 `MIT` 的允许列表拒绝。
  - 因此现有策略可能在许可证字符串使用这些分隔符的制品上报告新的违规。
  - 参见 [许可证扫描与策略](../security/scanning.md#许可证扫描与策略)。
- **令牌 `last_used_at` 写入的内存节流是有界的。** 它以前为进程见过的每个令牌保留一个条目，从不丢弃；现在当它持有 10000 个条目时会清理早于一分钟间隔的条目，如果全都是近期的则驱逐其余条目到一半（提前被驱逐的令牌多花一次写入）。其他行为不变。

- **SSO 失败现在重定向到登录页。**
  - `GET /api/v1/auth/sso/{oidc,saml}/{slug}/login`、OIDC 的 `callback` 和 SAML 的 `acs` 以前对失败的登录返回 JSON 错误（`403 user_not_provisioned`、`400 saml_invalid` 等），浏览器会把它显示为原始文本。
  - 它们现在返回 `303` 到 `/login?sso_error=<code>`，页面显示翻译后的消息（代码：[登录失败](../security/sso.md#登录失败)）。
  - 不通过浏览器驱动这些端点的脚本或测试应读取 `Location` 头，而不是 JSON 正文。
  - 当 IdP 报告错误时，只有 `access_denied` 会透传；其他每个值都变成 `oidc_error`。
  - SAML 的 `metadata` 和 OIDC 的 `logout` 端点不变。
  - 登录页还会把用户来源的页面作为 `?redirect=` 传给 SSO 登录，因此深链接在 SSO 登录后仍保留。
- **`GET /api/v1/system/info` 报告 `ai_available`。** 在 `-tags noai` 构建中为 `false`；Web UI 随后会隐藏 AI 设置、搜索结果和健康行，并在 `/settings/ai` 上显示 "not part of this build"，而不是原始的 `501`。旧服务端上不存在，UI 把它视为可用。无需操作。
- **"session expired" 消息跟随用户的语言**，晚期以 `401` 失败的请求会在重定向到登录页时保留 `?next=`。密码和存储后端表单字段现在有供屏幕阅读器使用的标签。无需操作。
- **封装对话框只列出你可以用来签名的密钥。** `GET /api/v1/bundles/signing-keys`（任何登录用户）返回调用者可以作为 `gpg_key_id` 发送的已存储密钥：管理员是每个已存储密钥，其他人是 `gpg.bundleSigners` 授权所命名的密钥，绝不包含 `config` 密钥。Web UI 只提供这些，且在没有时提供签名选择器。被拒绝的 `gpg_key_id` 现在返回 `403` 并带错误码 `signer_forbidden`（以前是 `forbidden`）；按错误码匹配的客户端必须接受新的。无需操作。
- **发布捆绑包条目：添加和晋级时对 `artifact_path` 的一种解读。**
  - 随条目检查添加的验证和晋级引擎现在通过同一规则解析 `artifact_path`：已存储的路径、列表和搜索显示的文件名、仓库 URL 路径（用斜杠书写的 Ivy 或 sbt 组，`com/example/lib/1.0/lib-1.0.jar`，命名存储在 `com.example/...` 下的文件），以及它们各自去掉前导 `/` 或 `repos/<repository>/` 前缀后的形式。
  - 命名另一个仓库的路径（`repos/<other>/...`）不再被接受，条目路径命名多个同内容文件之一的晋级现在只复制那个文件（以前用 URL 路径添加的 Ivy 或 sbt 条目会复制全部）。
  - `oa bundle add --path` 对 Ivy 仓库恢复可用（它以前查找服务端不再产生的列表名称）。
  - 无迁移。
- **失败的元数据重新生成会被重试。** 在 web/worker 拆分中，因数据库或存储错误失败的重新生成以前会删除它的持久 worker 请求，使元数据陈旧直到下一次变更；该请求现在会保留，并在其 30 秒租约后再次被认领。关闭的 worker 会交回未完成请求的认领，因此另一个 worker 会立即接管。
- **恢复日志开关（`recovery.journal.enabled`）只由运行 worker 的进程应用**（`server.role` 为 `all` 或 `worker`）。`web` 进程不再写这个全局标志，因此不同值的 web pod 不会在每次重启时翻转它并排队一次完整重新同步。
- **组合仓库把写空响应的成员视为空的 `200`**，如 `net/http` 所做，而不是失败的成员（一个 Helm 组合仓库对探测文档为空的托管成员曾返回 502）。
- **降低启动时和登录洪峰下的内存。**
  - 无需配置。
  - 漏洞利用源（EPSS，约 40 万行）的首次导入通过一个复用的批次写入，而不是每批次分配，且仍只在 worker 运行的地方运行（`all`、`worker`）。
  - 内嵌的 Web UI 不再在每次启动时重新压缩：没有 `web/scripts/precompress.js` 的构建会在每个文件首次请求时 gzip 它，且文件从二进制流式提供，而不是保存在内存中。
  - 密码哈希（登录、密码修改）现在最多同时运行 `auth.argon2MaxConcurrent` 个（`OPENARTIFACT_ARGON2_MAX_CONCURRENT`；默认 CPU 数钳制到 2..4，因此每 CPU 至多 256 MiB 而不是 64 MiB）；在超过 4 个 CPU 的主机上，同时登录的洪峰现在会排队。
  - 提高该键可以调高它。

- **更便宜的审计列表和 deb 上传。**
  - 仅内部；无设置、无 schema 变更、无需操作。
  - 审计视图（`/api/v1/admin/audit` 以及项目和仓库活动流）不再为每一行重建软件包格式列表，这使命名每个条目主题的每页成本降低约 30 倍。
  - deb 上传不再重写它发布到的 distribution、component 和 architecture 行：它读取它们，只有某个名称的首次上传才插入。
  - 因此繁忙的 deb 仓库不再在每次上传时翻动这三张表（及其恢复日志行），并发上传也不再在某个 distribution 行上排队。
  - 现有 distribution、component 或 architecture 行的 `updated_at` 不再在每次上传时移动。
- **Helm `index.yaml` 渲染的内存减少约 60 倍。** 仅内部；无设置、无 schema 变更、无需操作。一个有一万个 chart 版本的仓库每次重建索引（每次上传或删除后，以及重启后的首次请求）以前分配约 710 MB，现在分配约 12 MB。文档与以前逐字节相同，除了 `generated` 时间戳，且 `ETag` 不变。
- **更快的软件包列表、搜索过滤器和仓库计数；两个新迁移。** 迁移 `003_perf_recovery_trigger` 和 `003_perf_indexes`（一个无事务文件；索引是 `CONCURRENTLY` 构建的，因此读写继续，但在非常大的 `package_files` 表上构建需要数分钟）。旧副本在滚动期间继续提供服务。
  - *索引。* 新增：`package_versions.version` 上的 trigram 索引（软件包列表的 `q` 过滤器），以及 `package_files` 和 `package_versions` 上的普通 `(repository_id)` 索引（删除仓库不再对两表逐行扫描）。删除：部分索引 `idx_package_versions_repo`，由普通索引取代。
  - *软件包列表（`GET /repositories/{name}/components`）。* `q` 仍是字面、不区分大小写的子串匹配，当匹配的版本很少时现在由 trigram 索引应答。仓库没有该格式的软件包时，`format` 过滤器会立即应答，而不是遍历列表。在一个有 117 万文件的仓库上，罕见的 `q` 从 5.6 秒降到 10 ms，无匹配的 `format` 过滤器从 4.9 秒降到 8 ms；匹配仓库大部分内容的 `q`（少于 3 个字符，或多于 2000 个版本）仍会遍历列表，且比以前慢约 20%。
  - *软件包汇总（`group=package`，仓库的软件包页面）和软件包计数。* 它们现在从版本读取，而不是对每个文件分组，且 `GET /repositories` 用有存活版本来计数软件包。
    - 在同一个仓库上，默认汇总从 5.6 秒降到 0.17 秒，`GET /repositories` 的软件包计数从 0.83 秒降到 0.12 秒。
    - 软件包的 `updated_at` 现在是其各版本 `updated_at` 和其最新版本文件中的最新者，因此下载旧版本（会更新该文件的行）不再移动它。
    - `q` 下软件包的 `version_count` 仍统计匹配的版本。
  - *恢复日志。* 下载不再把文件的行排入新的日志边车：只改变 `download_count` 和 `updated_at` 的更新会被跳过（`download_count` 本来就被排除在边车之外），因此繁忙的下载负载不再为每个下载的文件重写一行日志。
  - *搜索。* `GET /api/v1/search` 的 `400 query_too_broad` 应答现在还带 `max_results`（上限，10000）和 `narrow_by`（查询尚未使用的过滤器：`q` 中的 `name:`、`format:`、`repo:`、`flagged=true`），且其消息会指明它们。代码和状态不变。

### 0.14.0

**必须执行的操作**

- 先经由 0.12.x 升级到 0.13.x，再继续，不能直接升级。
- 只有在所有副本都运行 0.14 之后，才创建第一个 Nix、Ansible 或 Composer 仓库。
- 如果你设置了 `OTEL_LOGS_EXPORTER=otlp`，又不希望每一行日志都发送到 collector，请在升级前把它设为 `none`。
- 可选：利用信号数据源（CISA KEV、FIRST EPSS）默认开启，每天发起一次出站请求。设为 `OPENARTIFACT_EXPLOIT_ENABLED=false` 可关闭它们。

迁移 `091` 到 `096`，从 0.13.2 起全部滚动安全：`091` 删除 `storage_backends.is_default` 及其索引（没有任何 0.13.x 的 Pod 引用该列；**请先经由 0.12.x 升级到 0.13.x**，因为 0.12.x 的 Pod 仍会读取它）；`092`（Nix）、`095`（Ansible）和 `096`（Composer）用 `NOT VALID` 放宽 `chk_repo_format`，在一个单独的无事务文件中验证它，并新增表；`093`（利用信号）新增表、在
`vuln_results` 上新增两个仅元数据的列、一个只追加列的视图，以及一个并发构建的索引；`094`（OSV 镜像）新增四张表，并用 `NOT VALID` 扩展审计操作检查，另行验证。仍在 0.13.2 的副本在滚动发布期间继续提供服务；它们不认识新格式，所以只有在所有副本都升级之后，才创建第一个 Nix 或 Ansible 仓库。

要点：Nix 二进制缓存（托管、代理和组合）；Ansible 集合（托管、代理和组合）；Composer（PHP）软件包（托管）；带持续重新匹配已存储软件包的本地 OSV 镜像（默认关闭）；对发现项应用 CISA KEV 和 FIRST EPSS 优先级（默认开启，每天一次出站请求）；通过 OTLP 输出应用日志；许可证扫描现在会读取 RubyGems 和 Ivy 的许可证；为 BusyBox `wget` 记录了 apk 密钥下载；rpm-ostree、bootc 和 OSTree 客户端设置文档。

- **利用信号（CISA KEV 和 FIRST EPSS）。**
  - 迁移 `093` 是增量式的：新增表 `kev_entries`、`epss_scores` 和 `exploit_feeds`、`vuln_results` 上新增两列（`kev_count`、`max_epss`），以及一个并发构建的索引。
  - 滚动发布期间旧副本继续提供服务。
  - 新增配置键 `exploit.enabled`、`exploit.kevUrl`、`exploit.epssUrl`、`exploit.interval`、`exploit.epssThreshold`（`OPENARTIFACT_EXPLOIT_ENABLED`、`OPENARTIFACT_EXPLOIT_KEV_URL`、`OPENARTIFACT_EXPLOIT_EPSS_URL`、`OPENARTIFACT_EXPLOIT_INTERVAL`、`OPENARTIFACT_EXPLOIT_EPSS_THRESHOLD`；默认值为 `true`、CISA 的目录、`https://epss.empiricalsecurity.com/epss_scores-current.csv.gz`、`24h`、`0.1`；见[配置](configuration.md#利用信号exploit)）。
  - **默认情况下，服务端每天向 `cisa.gov` 和 `epss.empiricalsecurity.com` 发起一次出站 HTTPS 请求**：把它们加入出站允许列表，镜像那两个文件并设置地址，或者设置 `OPENARTIFACT_EXPLOIT_ENABLED=false`。
  - 首次导入完成时，已有发现项会立刻被标注（导入之后会重新计算已存储结果的聚合值）。
  - 升级前存储的结果在再次扫描之前，对非 CVE 的 id（例如 GHSA）没有别名。
  - 见[利用信号](../security/exploit-signals.md)。

- **Nix 代理和组合仓库。** `nix` 格式现在接受 `repo_type: proxy`（默认上游 `https://cache.nixos.org`；narinfo 和 `nix-cache-info` 会被缓存，NAR 只有在匹配 narinfo 的 `FileHash`/`FileSize` 之后才缓存）和 `repo_type: group`。组合仓库先询问托管成员，把自身签名追加到来自托管成员的 narinfo 上，而代理成员的 narinfo 原样通过；nix-key API 现在也适用于组合仓库。见 [Nix](../formats/nix.md#代理)。无迁移。

- **本地 OSV 镜像（默认关闭）。**
  - 迁移 `094` 新增四张表（`osv_advisories`、`osv_advisory_aliases`、`osv_affected`、`osv_mirror_state`）；它们保存派生数据，重新导入即可重建，旧副本会忽略它们。
  - 在你设置 `osvMirror.enabled: true`（`OPENARTIFACT_OSV_MIRROR_ENABLED=true`）之前，一切不变：之后后台工作进程会导入 OSV 公告导出，重新匹配已存储的软件包版本，并像手动 `osv` 扫描那样记录发现项。
  - 新增：`vulnerability.new` [Webhook 事件](../operations/webhooks.md)、`scan.vuln_resolved` [审计操作](../operations/monitoring.md#审计日志)、`openartifact_osv_mirror_*` 指标，以及 `GET /api/v1/vuln/osv-mirror`（管理员）。
  - OSV 数据按 CC-BY 4.0 许可，并在 Web UI 中标注出处。
  - 见[本地 OSV 镜像](../security/osv-mirror.md)。

- **`storage_backends.is_default` 列及其 `idx_storage_backends_default` 索引被删除。** 自 0.13.0（迁移 `087`）以来没有任何代码读写它们，所以 0.13.x 的副本在滚动发布期间继续提供服务。0.12.x 的 Pod 仍引用该列：**请先经由 0.12.x 升级到 0.13.x**，再升级到本版本。其余情况无需操作。

- **`telemetry.otlp.logs`（`OTEL_LOGS_EXPORTER=otlp`）现在会导出应用日志行。** 在这之前它只是启动了日志提供程序（见 0.13.0：“还没有记录”）。已经设置它的安装从本版本首次启动起，就把 `LOG_LEVEL` 及以上的每一行日志发送到 collector，并带上该行的字段（`path`、`remote_addr`、`request_id`、错误文本）。日志输出不变。升级前设置 `OTEL_LOGS_EXPORTER=none` 可保持旧行为。见[通过 OTLP 导出日志记录](../operations/monitoring.md#通过-otlp-导出日志记录)。

- **新格式：Nix（`nix`），托管。** `format: nix` 仓库是服务于 `HOST/repos/REPO` 的 Nix 二进制缓存；用 `nix copy --to` 发布。`.narinfo` 文件用一个按仓库生成的 ed25519 密钥签名（`GET`/`POST /api/v1/repositories/{name}/nix-key`，需要 `OPENARTIFACT_SECRET_KEY`）。代理和组合仓库见上一条。见 [Nix](../formats/nix.md)。

- **新格式：Ansible 集合（`ansible`），托管。**
  - `format: ansible` 仓库在 `HOST/repos/REPO/api/` 下向 `ansible-galaxy` 提供 Galaxy API v3：集合用 `ansible-galaxy collection publish`（或 `oa upload`）发布，用 `ansible-galaxy collection install` 安装；API 令牌可以作为 `Authorization: Token <TOKEN>` 发送。
  - 迁移 `095`（`ansible_collections`）在一个短事务中用 `NOT VALID` 放宽 `chk_repo_format`，在一个单独的 `*_validate.no_tx` 文件中验证它而不阻塞写入，并创建新表；不重写任何已有表。
  - 较旧的实例在迁移后的 schema 上继续运行，但不认识该格式，所以只有在所有副本都升级之后，才创建第一个 Ansible 仓库。
  - 代理和组合仓库见下一条。
  - 见 [Ansible 集合](../formats/ansible.md)。

- **Composer 代理和组合仓库。** `format: composer` 仓库现在可以是代理（默认上游 `https://repo.packagist.org`）或组合仓库。无迁移、无 schema 变更，所以滚动升级可行；已有托管仓库不受影响。上游凭据只发送到上游源站，绝不发送到下载 dist 的主机。见 [Composer](../formats/composer.md#代理)。
- **Ansible 代理和组合仓库。** `format: ansible` 仓库现在可以是代理（默认上游 `https://galaxy.ansible.com`）或组合仓库。无迁移、无 schema 变更，所以滚动升级可行；已有托管仓库不受影响。见 [Ansible](../formats/ansible.md#代理)。

- **新格式：Composer（`composer`），托管。**
  - `format: composer` 仓库是服务于 `HOST/repos/REPO` 的 Composer 仓库（`packages.json` 和 `p2/` 元数据）：把 dist zip 用 `PUT` 发送到 `HOST/repos/REPO/packages/upload/VENDOR/NAME/VERSION`（或 `oa upload`）即可发布软件包，用 `composer require` 安装。
  - 迁移 `096`（`composer_packages`）在一个短事务中用 `NOT VALID` 放宽 `chk_repo_format`，在一个单独的 `*_validate.no_tx` 文件中验证它而不阻塞写入，并创建新表；不重写任何已有表。
  - 较旧的实例在迁移后的 schema 上继续运行，但不认识该格式，所以只有在所有副本都升级之后，才创建第一个 Composer 仓库。
  - 代理和组合仓库稍后推出。
  - 见 [Composer](../formats/composer.md)。
- **隔离现在也覆盖 Docker blob 和更早签发的 Terraform 下载链接。**
  - 一个被隔离的 Docker 镜像（按它的清单、摘要或某个标签的行 id 隔离）以前只拒绝清单拉取；它的配置和层 blob 仍可按摘要获取。
  - 对被隔离镜像所引用的 blob 发起 `GET`/`HEAD` 现在应答 `403 ARTIFACT_QUARANTINED`（读不到隔离状态时应答 `500`），跨仓库挂载该 blob 以及晋级该 blob 也会被拒绝。
  - 只要被隔离镜像还持有它，与干净镜像共享的层对该镜像也会被拒绝。
  - Terraform/OpenTofu 的下载地址是有效期 15 分钟的签名票据；现在兑换时会重新检查隔离，所以隔离之前签发的链接会立即失效。
  - 无需操作。

### 0.13.2

**必须执行的操作**

- 无需操作。没有迁移。

无迁移。

- **新增可选的 `server.shutdownDelay`**（`SERVER_SHUTDOWN_DELAY`，秒，默认 `0`）修复 Kubernetes 滚动更新期间少量失败的请求。
  - 收到 `SIGTERM`/`SIGINT` 时，服务端现在先把 `/ready` 置为 `503`（`/health` 保持 `200`），关闭 HTTP keep-alive，并在该延迟内继续提供服务，好让 Service 在监听器关闭前把该 Pod 从端点中摘除；第二个信号会跳过该延迟。
  - 用默认值 `0` 时行为不变。
  - 如果你设置了它，请让 `terminationGracePeriodSeconds` 不低于 `shutdownDelay + shutdownTimeout` 再加约 20 秒。
  - 见[优雅关闭](../operations/monitoring.md#优雅关闭与滚动更新)。
- **新增指标统计因导出队列已满而丢弃的 OTLP 日志记录**：`openartifact_telemetry_log_records_dropped_total`，按埋点作用域分组。日志导出队列满时，现在会丢弃（并计入）最新的记录，而不是静默覆盖最旧的记录。只有通过 OTLP 导出日志或审计事件（`telemetry.otlp.logs` / `telemetry.otlp.audit`）时才相关；无需操作。

### 0.13.1

**必须执行的操作**

- 无需操作。没有迁移，也没有配置变更。

无迁移、无配置变更；从 0.13.0 滚动升级可行。维护版本：

- **Web UI 为 `apk` 和 `terraform` 仓库提供软件包删除**，并允许你在 `pacman` 和 `terraform` 仓库上激活 GPG 密钥；服务端早已支持这两者。漏洞生态下拉框现在遵循格式注册表的顺序。
- **包格式现在来自同一个注册表**，Web 端的格式列表由它生成。除 `only hosted ... repositories are signed` 错误消息按字母顺序列出签名格式之外，行为没有变化。
- 修复两个不稳定测试（联邦冲突计数器、一个未知 blob 夹具）；无产品变更。

### 0.13.0

**必须执行的操作**

- 从 0.10.x 或更早版本升级时，先经过 0.11 和 0.12。从 0.12.x 滚动升级可行。
- 只有在所有副本都运行 0.13 之后，才创建第一个 Terraform、apk 或 pacman 仓库。
- 如果你从 `/api/v1/openapi.json` 生成代码，请使用支持 OpenAPI 3.1 的生成器。
- 主存储不可达时，预期 `/health` 报告 `degraded`。它以前报告 `ok`。
- 不要把存储后端命名为 `replication` 或 `primary`；这两个名称是保留的。

迁移 `087` 到 `090`，全部滚动安全：**从 0.12.x 滚动升级可行**（0.12.x 的副本在迁移后的 schema 上继续提供服务）。从 0.10.x 或更早版本升级仍需要先完成下面 0.11/0.12 的步骤。`087` 删除未使用的预置 `local` 存储后端记录（一次带保护的 `DELETE`，无 schema 变更）。
`088`（Terraform）、`089`（apk）和 `090`（pacman）各自在一个短事务（10 s 的 `lock_timeout`）中用 `NOT VALID` 放宽 `chk_repo_format` 检查，在一个单独的 `*_validate.no_tx` 文件中验证它而不阻塞写入，并创建新表；不重写任何已有表。
仍为 0.12.x 的副本在被替换之前不认识新格式和新表，所以只有在滚动发布结束后，才创建第一个 Terraform、apk 或 pacman 仓库。

要点：新格式（Terraform 和 OpenTofu 注册表、Alpine apk、Arch Linux pacman）、RubyGems、Conda、sbt、Ivy 和 Conan 的代理与组合仓库、OpenAPI 文档升级到 3.1.1（代码生成器必须支持 3.1）、新增的 `workers.proxyUpstreamStallTimeout` 设置（`OPENARTIFACT_PROXY_UPSTREAM_STALL_TIMEOUT`）配合 HTTP/2 上游健康检查，以及 `/health` 报告真实的存储状态。

- **OpenAPI 文档现在是 OpenAPI 3.1.1**（以前是 3.0.3）。`nullable: true` 变成 `type: [T, "null"]`（对可为空的 `$ref` 则用带 `{"type": "null"}` 成员的 `anyOf`），schema 的 `example` 变成 `examples`、`exclusiveMinimum` 是数值，文件体用 `contentMediaType` 代替 `format: binary`，而 `info.license` 携带 SPDX `identifier` 而不是 `url`。从 `/api/v1/openapi.json` 或 `/api/v1/openapi.yaml` 生成代码的客户端需要支持 OpenAPI 3.1 的生成器。REST API 本身没有变化。
- **RubyGems 仓库可以是代理和组合仓库。**
  - 代理通过 compact index 镜像一个 gem 服务器（默认 `https://rubygems.org`），并在把 `.gem` 文件与 info 行的 SHA-256 比对之后缓存它们；组合仓库合并托管和代理成员，托管成员赢得它们持有的名称（见 `merge_proxy_versions`）。
  - 托管 RubyGems 仓库现在也提供 compact index（`/versions`、`/names`、`/info/<gem>`），所以 bundler 会使用它而不是旧的 spec 索引。
  - 限制：生成的（托管和组合）索引文件忽略 `Range`，托管 info 行省略 `ruby:` 和 `rubygems:` 要求，组合仓库不提供 `specs.4.8.gz`（`gem search -r` 需要单个成员），代理在其 TTL 到期时会重新抓取整个 `versions` 文件（对 rubygems.org 约 25 MB）。
- **新格式：Arch Linux（`pacman`），托管。**
  - `format: pacman` 仓库向 pacman 提供 `HOST/repos/REPO/os/<arch>/`：软件包用新端点 `PUT /repos/{name}/os/{arch}/{file}` 上传（`.pkg.tar.zst`/`.xz`/`.gz` 以及可选的 `.sig`），`.db`/`.files` 数据库会被生成，并用仓库的 GPG 密钥签名。
  - 也支持 `repo_type: proxy`（对 Arch 镜像根做路径镜像，默认上游 `https://geo.mirror.pkgbuild.com`）；组合仓库见下一条。
  - 迁移 `090`（`pacman_packages`）是增量且滚动安全的：它创建 `pacman_packages` 表，并放宽 `chk_repo_format` 以接受 `pacman`；较旧的实例在迁移后的 schema 上继续运行，但不认识该格式。
  - 回收站新增种类 `pacman`。
  - `pacman` 是 GPG 密钥管理的格式：该格式的托管仓库会与 deb 和 rpm 仓库一起出现在 GPG 密钥分配中，而未带 `.sig` 上传的软件包会由服务端用该密钥签名。
  - 见 [Arch Linux（pacman）](../formats/pacman.md)。
- **pacman 组合仓库。** `pacman` 格式现在接受 `repo_type: group`：组合仓库按架构合并托管 pacman 仓库与基于 Arch 镜像分区（`upstream_url`，例如 `https://geo.mirror.pkgbuild.com/extra`）的 pacman 代理的数据库，用服务端级密钥签名，并从拥有某个软件包的成员提供该软件包。客户端使用 `Server = HOST/repos/GROUP/os/$arch`；见 [pacman 组合仓库](../formats/pacman.md#组合)。托管 pacman 仓库现在也会把变更通知给组合仓库。
- **Conda 代理和组合仓库。**
  - conda 仓库现在可以是一个 channel 的代理（`upstream_url`，例如 `https://conda.anaconda.org/conda-forge`，必填），也可以是托管和代理成员的组合仓库。
  - 代理逐字节提供 `repodata.json`/`.zst`/`.bz2`、`current_repodata` 和 `channeldata.json`，只提供上游 repodata 列出并按它的摘要校验过的软件包；`repodata.jlap` 和分片 repodata 应答 `404`。
  - 组合仓库合并 `repodata.json` 和 `current_repodata.json`（普通和 `.zst`），托管成员赢得软件包名。
  - 见 [conda](../formats/conda.md#代理)。
  - 迁移 `none`；两个新查询（`ListCondaPackageNames`、`HasCondaPackageName`）读取已有表。
- **新格式：Alpine（apk）仓库（迁移 `089`）。** 格式为 `apk` 的托管仓库为 Alpine 3.6 及以上的 `apk` 提供 `.apk` 软件包和每个 `<branch>/<repo>/<arch>` 目录下已签名的 `APKINDEX.tar.gz`。客户端需要仓库公钥在 `/etc/apk/keys` 中；设置、上传和密钥处理见 [Alpine(apk)](../formats/apk.md)。
  - **迁移 `089`** 用 `apk` 放宽 `chk_repo_format` 检查（在短事务中以 `NOT VALID` 添加；`089_apk_validate.no_tx` 随后在不阻塞写入的情况下验证已有行），并创建 `apk_packages` 和 `apk_signing_keys` 表。不重写任何已有表。
  - **新端点。** `POST /api/v1/repositories/{name}/apks`（上传），以及 `GET`/`POST /api/v1/repositories/{name}/apk-key`（读取、轮换或导入索引签名密钥；需要全局 manage 权限）。两者都列在 [REST API 参考](../../reference/api/repositories.md)中。
  - **设置 `OPENARTIFACT_SECRET_KEY`。** RSA 签名密钥用它密封。没有它，索引以未签名方式提供，客户端需要 `--allow-untrusted`。
  - **不在备份中。** 签名密钥不属于备份或声明式导出：恢复或重建之后会生成新密钥，客户端必须安装它的公钥（[备份与重建](../formats/apk.md#备份与重建)）。
  - **降级**到不认识该格式的版本：先删除每个 `apk` 仓库，并从[回收站](../operations/trash.md#清除)中清除它；放宽后的约束和两张空表会留在数据库中，无害。
- **Alpine（apk）仓库可以是代理。**
  - `format: apk` 接受 `repo_type: proxy`，其 `upstream_url` 是镜像根（无默认值；例如 `https://dl-cdn.alpinelinux.org/alpine`）。
  - `APKINDEX.tar.gz` 带上游签名原样通过，并按仓库 TTL 缓存；`.apk` 一旦校验和与上游索引匹配就永久缓存，索引未列出的软件包应答 `404`，不匹配的应答 `502`。
  - 客户端继续使用它们已经信任的 Alpine 密钥，不安装来自 OpenArtifact 的任何密钥：见[代理仓库](../formats/apk.md#代理)。
  - 无迁移。
- **Alpine（apk）仓库可以是组合仓库。**
  - `format: apk` 接受基于托管和 apk 代理成员的 `repo_type: group`。
  - 组合仓库为每个 `<branch>/<repo>/<arch>` 目录发布一个 `APKINDEX.tar.gz`，按成员优先级顺序合并（除非 `merge_proxy_versions` 为 `true`，否则托管成员对软件包名胜出），并用组合仓库自己的密钥签名，客户端从 `HOST/repos/GROUP/public.key` 安装该公钥；软件包文件来自索引列出其条目的那个成员。
  - 它像托管 apk 仓库一样需要 `OPENARTIFACT_SECRET_KEY`。
  - 见[组合仓库](../formats/apk.md#组合)。
  - 无迁移。
- **Ivy 和 sbt 仓库可以是代理和组合仓库。** `format: ivy` 和 `format: sbt` 现在接受 `repo_type: proxy`（对 `upstream_url` 做路径镜像，无默认值；例如 `https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases`）和 `repo_type: group`。发布文件在缓存前会与上游发布的 `.sha256`/`.sha1`/`.md5` 比对；组合仓库按首次命中解析，并按组织/用户组和模块应用托管优先规则。无迁移；已有托管仓库不变。见 [Ivy 和 sbt](../formats/ivy-sbt.md#代理)。
- **Conan 代理和组合仓库。**
  - `conan` 格式现在接受 `repo_type` 的 `proxy` 和 `group`（默认上游 `https://center2.conan.io`）。
  - 代理缓存一个提供带修订版 Conan 2 API 的 Conan remote（recipe 和软件包修订版列表、文件列表和文件；`latest` 和列表按缓存 TTL，文件永久），并从中为 Conan 1 客户端提供服务；搜索直接通过。
  - 上游凭据（用户名和密码，或仅把令牌作为密码）加密存储。
  - 组合仓库在成员之间合并修订版和搜索，除非 `merge_proxy_versions` 为 `true`，否则托管成员对 recipe 名胜过代理成员。
  - 代理和组合仓库是只读的（`conan upload` 应答 `405`）。
  - 代理或组合仓库的 `ping` 只通告 `revisions`。
  - 无迁移，无需操作。
  - 见 [Conan 代理](../formats/conan.md#代理)。
- **`/health` 报告真实的存储状态。**
  - 公开的 `/health`（`/api/v1/system/info` 的 `status`、`/api/v1/admin/system/info` 的 `storage_status` 亦然）以前对存储总是报告 `ok`，或者只探测 S3 系存储，因为存储外层封装了指标层却没有暴露健康检查。
  - 每个封装层（指标、分层、复制、预签名重定向）现在把检查转发给主后端，所以文件系统目录、Azure 容器或 OCI 仓库丢失也会显示为 `degraded`（`"status":"error"`、`"message":"unavailable"`，无细节；原因会记入日志）。
  - 该探测缓存 10 秒，超时上限 3 秒，所以 `/health` 保持轻量。
  - 只读或已满的文件系统存储现在会在 `/health` 上报告 `error`；`/ready` 不变（只针对 S3 系存储），所以这样的 Pod 不会被移出轮转。
  - 见[监控](../operations/monitoring.md)。
  - **`replication` 是保留的存储后端名称**，与 `primary` 一样：`/api/v1/admin/storage/replication` 是复制状态端点，优先于 `/{name}`。
    - 创建记录或把记录重命名为 `replication`（或 `primary`）应答 `400`。
    - 没有迁移会触碰已有行：已经使用其中某个名称的记录仍留在列表中，按名称的 `PATCH` 和 `DELETE`（以及 `replication` 的 `POST .../{name}/test`）继续可用，但 `GET /api/v1/admin/storage/replication`（或 `primary`）会应答那个静态端点。
    - 想把它改回普通名称，请通过 API 重命名（CLI 和网页把该名称设为只读）：`curl -X PATCH -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"name": "archive"}' https://<server>/api/v1/admin/storage/replication`。
    - 没有其他东西按名称引用记录（分层用它的 id），所以重命名是安全的。
  - **存储后端页面在统计磁贴中计入主存储**，**全部测试** 会连同记录一起测试它。
- **存储后端页面显示真正的主存储。**
  - 每个安装以前都带一条预置记录 `local`（文件系统、`./storage`、标为默认），它从不描述服务端运行所在的存储（`STORAGE_*`，例如一个 S3 存储桶）：页面把它列为不可达、0 B，而真实存储不可见。
  - 迁移 `087` 在该记录仍与安装器写入的完全一致（名称 `local`、类型 `filesystem`、配置 `{"path": "./storage"}`）且没有任何分层、分层移动、排队删除或 blob 引用它时删除它；被重命名、重新指向或使用过的记录会保留。
  - 它是滚动安全的（0.12 的 Pod 只列出和测试记录；`is_default` 列及其索引会留到之后的版本才删除）。
  - `GET /api/v1/admin/storage` 新增只读的 `primary` 对象（类型、非机密位置、实时状态、用量），`GET /api/v1/admin/storage/primary` 返回它，`POST /api/v1/admin/storage/primary/test` 探测它；对 `primary` 的 `PATCH` 和 `DELETE` 应答 `405`。
  - 见[管理 API 中的主存储](../operations/storage.md#管理员-api-里的主存储)。
  - **`is_default` 被移除**：从存储后端 API、UI 和 `oa storage`（`--default` 和 DEFAULT 列已消失）。从来没有代码读取它：默认存储就是用 `STORAGE_*` 配置的那个。仍发送 `is_default` 的请求会被接受，该字段被忽略。被标为默认的保留记录现在可以像其他记录一样删除。名称 `primary` 保留给配置的存储；创建记录或把记录重命名为它会应答 `400`。
  - 文件系统存储在其目录存在、且能在其中创建并删除一个临时文件时报告健康。
- **如果签名密钥无法签名，服务端拒绝启动。** 配置的 `gpg.key_path` 若只含公钥、是没有 `gpg.passphrase` 的口令保护密钥，或者是已吊销或已过期的密钥，以前会启动，然后在第一个签名的 `InRelease` 请求上 panic。现在加载它会在启动时失败，并给出指明原因的错误。
- **恢复的 panic 用标准 JSON 错误体应答。** 处理程序 panic 以前产生正文为纯文本 `Internal Server Error` 的 `500`；现在像其他错误一样应答 `500`，正文为 `{"error":"internal server error","code":"internal_error"}`，并带 `Content-Type: application/json`。panic 文本仍只写入日志。
- OpenTelemetry 在 `telemetry.otlp` 下有各信号的开关：`traces`（`OTEL_TRACES_EXPORTER`）、`metrics`（`OTEL_METRICS_EXPORTER`，不变）、`logs`（`OTEL_LOGS_EXPORTER`）和 `audit`（`OPENARTIFACT_OTLP_AUDIT`）。
  - `enabled` 仍是总开关，`traces` 默认为 `true`，所以已有的 `enabled: true`（或 `OPENARTIFACT_OTLP_ENABLED=true`）保持链路追踪与以前完全一致；设置 `OTEL_TRACES_EXPORTER=none` 可以在没有链路追踪的情况下导出指标、日志或审计，这也会移除 HTTP 追踪中间件。
  - `enabled: true` 且所有信号都关闭会被接受，并在启动时记录一条警告。
  - `logs` 和 `audit` 在同一端点上启动一个 OTLP 日志提供程序（还没有记录）。
  - compose 文件有一个可选的 `otel-collector` profile，带一份基础 `otelcol-contrib` 配置，并把 `docker/.env` 中的 OpenTelemetry 变量传给服务端。
  - 见[监控](../operations/monitoring.md#opentelemetry)。
- **新格式：Terraform 和 OpenTofu 注册表（迁移 `088`）。** 格式为 `terraform` 的托管仓库是模块和 provider 的私有注册表：`terraform init` 和 `tofu init` 用 `credentials` 块从它安装，服务端用仓库当前激活的 GPG 密钥签名 provider 校验和。要求（HTTPS、带点的注册表主机名、`BASE_URL` 设为公开 HTTPS 地址）和发布 API 见 [Terraform 和 OpenTofu](../formats/terraform.md)。已有仓库不受影响。
  - **迁移 `088`** 用 `terraform` 放宽 `chk_repo_format` 检查（在短事务中以 `NOT VALID` 添加，所以锁下不会跑表扫描；`088_terraform_validate.no_tx` 随后在不阻塞写入的情况下验证已有行），并创建带索引和触发器的 `terraform_modules` 和 `terraform_providers` 表。
    - 不重写任何已有表，所以它是滚动安全的：仍运行旧版本的副本在迁移后的 schema 上继续提供其他所有格式的服务，在被替换之前不认识新表和该格式。
    - 只有在所有副本都运行新版本之后，才创建第一个 `terraform` 仓库。
  - **新增公开路由。** `GET /.well-known/terraform.json`（服务发现）和 `GET`/`HEAD /terraform/dl/<ticket>/<file>`（15 分钟的下载地址；客户端不在那里发送凭据）无需认证即可应答。如果反向代理只转发 `/repos/`、`/api/` 之类路径，也请转发这两条路径。各副本必须共享 `AUTH_HMAC_KEY`，因为票据用它派生的密钥签名。
  - **降级**到不认识该格式的版本：先删除每个 `terraform` 仓库，并从[回收站](../operations/trash.md#清除)中清除它。旧二进制不认识这些表和该格式，所以这类仓库会显示为没有内容，而每个 Terraform 客户端对它都会失败；放宽后的约束和两张空表会留在数据库中，无害。恢复升级前的备份与其他迁移一样（[上文](#数据库迁移)）。
- **Terraform 和 OpenTofu 代理和组合仓库。**
  - `terraform` 格式现在接受 `repo_type` 的 `proxy` 和 `group`（无迁移）。
  - 代理镜像 `registry.terraform.io`（默认的 `upstream_url`）或 `registry.opentofu.org`；它的**名称必须是上游命名空间**（`hashicorp` 提供 `HOST/hashicorp/random`）。
  - 上游托管在别处的 provider 和模块归档会在首次使用时通过服务端抓取，并通过已有的 15 分钟下载票据提供；provider zip 在存储前会与上游的 `shasum` 和 `SHA256SUMS` 比对，并保留上游的签名密钥。
  - 模块从 `github.com` 源（`git::https://github.com/ORG/REPO?ref=...`，公共注册表使用的形式，映射到 codeload tarball）和纯归档地址抓取，两者都支持 `//subdir` 选择器；它们被重新打包，去掉外层目录（符号链接、硬链接、路径穿越和超大归档会被拒绝并返回 `502`），并固定为首次副本的摘要，所以移动的分支或标签在缓存条目过期后应答 `502`。
  - 其他 go-getter 源（其他主机上的 `git::`、`s3::`、`hg::` 等）应答 `501`。
  - 组合仓库合并托管和代理成员，托管成员赢得它们持有的模块名或 provider 类型。
  - 见 [Terraform 和 OpenTofu](../formats/terraform.md#代理仓库)。
  - 代理仓库的下载票据与托管仓库一样，需要在每个副本上有相同的 `AUTH_HMAC_KEY`。

### 0.12.0

**必须执行的操作**

- 从 0.11.x 升级：无需操作。滚动升级可行。
- 从 0.10.x 升级：在启动 0.12 之前停止所有 Pod，或者先经过 0.11。

迁移 `086`。它在一个带 `10 s` `lock_timeout` 的事务中删除已存储的 `search_tsv` 列（`deb_packages`、`rpm_packages`、`maven_artifacts`、`npm_versions`）和 `rpm_repos.signing_key_id` / `signing_key_fingerprint` 及其索引。**滚动升级要求从 0.11.x 升级**：0.10.x 的 Pod 仍会查询这些列。从 0.10.x 直接升级必须先停止所有 Pod，或者先经过 0.11。

- **更小的二进制。**
  - `linux/amd64` 服务端从 55.0 MB 降到 44.0 MB（容器镜像缩小同样的量；压缩层：19.2 MB 到 17.0 MB），`resetpw` 从 19.8 MB 到 10.1 MB，`oa` 不变。
  - 两个原因：发布构建使用 `-tags grpcnotrace`，去掉了 gRPC 的 `net/trace` 调试页面（从未设置 `EnableTracing`，所以没有任何内容以不同方式提供或配置），而 Web UI 以 gzip 压缩只嵌入一次，而不是明文。
  - 没有配置或行为变化，包括 OTLP 的 `protocol: grpc` 和 `http`。
  - 如果你从源码构建服务端，请加上 `-tags grpcnotrace` 以获得相同大小（不加也能工作）；`make build` 会加。
  - 见[二进制大小](../../development/README.md#binary-size)。
- **托管成员为空时，Docker 组合仓库提供代理的镜像。**
  - 一个托管成员不持有该名称镜像的 Docker 组合仓库，除非 `merge_proxy_versions` 为 `true`，否则对代理成员的镜像应答 `MANIFEST_UNKNOWN`，因为托管 Docker 仓库对任何镜像的 `tags/list` 都应答 `200` 和一个空列表，而组合仓库把它读作"这个托管成员持有该镜像"。
  - 托管 Docker 仓库的 `GET /v2/<repo>/<image>/tags/list` 现在在镜像没有清单时应答 `404 NAME_UNKNOWN`（有清单但没有标签的镜像仍列为空），与其他仓库一致；组合仓库对这类镜像会落到代理成员。
  - 托管成员确实持有的镜像保持仅托管，除非设置了 `merge_proxy_versions`。
  - 读取从未推送过的镜像标签列表的脚本，必须预期 `404` 而不是 `{"tags":[]}`；`docker`、`skopeo` 和 `crane` 不受影响。
  - 无需操作。
- **对托管 Debian 或 RPM 仓库的 `/repos/REPO/upload` 请求以 `404` 和真实端点应答。** 那里的 `POST` 和 `PUT` 没有路由；它们以前会到达 conda 或 npm 处理程序，以不相干的 `filename required` 或 `invalid JSON` 失败。正文现在会指明 `POST /api/v1/repositories/REPO/debs`（deb）或 `/packages`（rpm）。其他格式和方法不变。一个测试（`cmd/server/upload_routes_test.go`）让[格式矩阵](../formats/README.md#格式矩阵)的 Upload 列与已注册路由保持一致。
- **基于仓库树代理的 RPM 组合仓库。**
  - 一个组合仓库的 RPM 代理成员在上游根没有 `repodata/repomd.xml`（一个镜像目录，子目录中有多个仓库），现在会像代理本身那样提供该成员的子路径（不合并），例如 `HOST/repos/GROUP/9/BaseOS/x86_64/os/repodata/repomd.xml` 及其下的软件包。
  - 组合仓库没有其他软件包可列出时，`HOST/repos/GROUP/repodata/repomd.xml` 会以 `404` 应答，并给出一条指明成员的提示，而不是空索引。
  - 已经发布空索引的组合仓库会继续提供该空索引，直到其中出现软件包。
  - 见 [Deb 和 RPM 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。
- **`annotate` 权限现在会被强制执行。**
  - 在此之前，权限目标可以列出 `annotate`，但它不授予任何权限。
  - 对制品属性的 `PUT` 和 `PATCH`，以及删除某个属性的 `DELETE`，现在只要在仓库上拥有 `annotate` 或 `write` 之一就能成功（读取它们仍需要 `read`）；`write` 的行为与以前完全一致。
  - `annotate` 不授权其他任何操作：不能上传、修改或删除软件包。
  - 因此，在某个目标上持有 `annotate` 而没有 `write` 的主体（预置的 `admin-all` 两者都有）现在可以编辑该目标匹配的仓库上的属性；升级前请检查这类目标。
  - 见 [RBAC](../security/rbac.md#一个请求需要哪个动作)。
- **基于大型代理的 deb 组合仓库生成元数据快得多。**
  - 为一个基于完整发行版归档代理（约 78,000 个软件包）的组合仓库生成合并的 `Release` 和 `Packages` 索引，现在会并发地读取解析上游索引并压缩合并后的索引，而且读取缓存的上游 `Packages.xz` 不再每次系统调用只读一个字节：在该大小的合成归档上，首次请求从约 10.3 秒降到约 3.8 秒。
  - 发布的文件与以前逐字节相同。
  - 一次生成现在会在那几秒内使用多个 CPU 核，并把解析后的索引保存在内存中（在该归档上峰值约 570 MB，以前约 285 MB）。
  - 无需操作。
- **Web UI 已翻译**成意大利语、德语、法语、西班牙语、巴西葡萄牙语、简体中文和日语。
  - 语言跟随浏览器（`navigator.languages`），直到用户在用户菜单或登录页的 **语言** 下选择其一；该选择只保存在该浏览器的本地存储中，服务端没有任何变化，也不需要任何设置。
  - 日期、数字和排序顺序跟随语言。
  - 没有翻译的内容显示为英文。
  - 见[语言](language.md)。
  - 无需操作；Web bundle 每种语言增加一个小的分块，只对使用该语言的用户下载。
- **新的覆盖率测试发现的修复。** 未显式给时间戳而创建的备份作业、许可证策略、存储后端和捆绑包条目，现在会得到当前时间而不是零值时间。在 Web UI 中，保存代理的设置要求上游地址，AI 设置页在其配置加载失败时禁用保存和测试，SBOM 标签页合并共享 `name@version` 的组件，并把没有日期的报告排在最后，上传进度和状态现在会到达上传列表。无需操作。

### 0.11.0

**你必须做什么**

- 不用做。旧的 Web UI 路由和 `/swagger` 会重定向到新位置,而且所有迁移都是滚动安全的。

迁移 `081` 到 `085`。全部滚动安全:新 Pod 迁移期间,0.10.0 的 Pod 继续提供服务。

- 首个管理员预置:新增的 `bootstrap.*` 设置(`OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE`、`OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD`、`OPENARTIFACT_BOOTSTRAP_FORCE_PASSWORD_CHANGE`、`OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_FILE`、`OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_TTL`、`OPENARTIFACT_BOOTSTRAP_GENERATED_PASSWORD_TTL`)让空实例可以用运维自选的管理员密码和一个管理员 API 令牌启动,而不是打印一个密码(见[首次登录](installation.md#首次登录))。
  - 在已有实例上它们会被忽略。
  - **仅对新实例的行为变更:** 生成的、打印出来的管理员密码在 24 小时后不能再用于登录(`bootstrap.generatedPasswordTtl`;`0` 保留旧的永不过期行为);请及时修改密码,或用 `cmd/resetpw` 重置。
  - 已有管理员不受影响。
  - 迁移 `083_password_expires_at.sql` 添加可空的 `auth_users.password_expires_at`(仅元数据的 `ADD COLUMN`,滚动安全:旧 Pod 从不读取它)。
  - 只有服务器完成迁移后,才能用包含此变更的版本运行 `cmd/resetpw`,因为它现在会清空该列。
- **联邦会恢复被中断的 blob 拉取。**
  - 对等端 `/federation/v1/blob` 端点现在提供 `Range: bytes=N-`(不可满足的范围返回 `206`、`416`,以及 `Accept-Ranges: bytes`);拉取的成员把每个 blob 下载到暂存目录里的分片文件中,连接中断后接着下,而不是从头再来;摘要仍然对整个 blob 校验。
  - 新增设置(全部可选):`federation.spoolDir`(`OPENARTIFACT_FEDERATION_SPOOL_DIR`,默认为操作系统临时目录下的一个目录;用持久卷以便重启后仍能续传,每个实例一个)、`federation.maxPartialBytes`(10 GiB)和 `federation.maxPartialAge`(24h);非正值在启动时被拒绝。
  - 新增指标 `openartifact_federation_resumed_total` 和 `openartifact_federation_partial_bytes`。
  - 没有迁移;滚动安全,因为忽略 `Range` 的旧对等端只是让传输从 0 重新开始。
  - 在声明的长度之前干净地结束 blob 正文的对等端,现在和超长的对等端一样被视为坏 blob(`digest_mismatch`)。
  - 升级时不用做任何事。
- 交互式 API 文档从 `/swagger/`(从 `unpkg.com` 加载的 Swagger UI)移到 `/api/reference` 上自托管的 [Scalar](../integrations/api.md#api-参考) 页面,不需要联网。
  - `/swagger` 和 `/swagger/` 以 `301` 指向新路径,所以已有链接继续可用。“Test request”现在为会话调用发送 CSRF 头。
  - OpenAPI 描述报告正在运行的服务器版本和 `AGPL-3.0-or-later` 许可证,它的 `cookieAuth` 方案给出真正的 `oa_session` cookie。
  - 设置 `api.docs.enabled: false`(`OPENARTIFACT_API_DOCS_ENABLED=false`)可关掉该页面和重定向(404);描述端点保留。
  - 匹配 `/swagger` 的反向代理或防火墙规则也需要放行 `/api/reference`。
- 迁移 `081_drop_dead_columns.sql` 和 `082_drop_redundant_indexes.no_tx.sql` 删除无人使用的 schema:`blobs.ref_count`、`release_bundles.source_query`、`scan_jobs.started_at`,以及 31 个重复了唯一约束或只是更宽索引前缀的 btree 索引(等存储的 `search_tsv` 列在后续版本中移除后,一共少 37 个索引)。
  - 插入更快了(10000 行 `npm_versions`:之前约 1.3 s,之后 0.9 s;应用全部变更后,表加索引从 8.0 MB 降到 4.4 MB)。
  - 升级滚动安全:0.10.0 的 Pod 从不读写被删的列,也从不指定索引名,所以新 Pod 迁移期间它们继续提供服务。
  - `081` 在一个事务里运行,`lock_timeout` 为 10 s;每个 `ALTER TABLE` 取一个短暂的 `ACCESS EXCLUSIVE` 锁且不重写表,超时则在下次启动时重试。
  - `082` 使用 `DROP INDEX CONCURRENTLY IF EXISTS`,不阻塞读和写。
  - `search_tsv` 列(`deb_packages`、`rpm_packages`、`maven_artifacts`、`npm_versions`)以及 `rpm_repos.signing_key_id` / `signing_key_fingerprint` 暂时留在 schema 里,因为 0.10.0 仍会 select 它们;此版本没有任何东西读取它们,它们会在再下一个版本被删除。
  - 如果你跑过某个应用了早期版本 `081` 的 `main` 构建(它还删掉了那些列),迁移器会报告它校验和漂移;用 `UPDATE schema_migrations SET checksum = '53091a3254773095ff0d335316ad503a4aceeb0828316ca9f008d7520245b6bc' WHERE version = '081_drop_dead_columns.sql';` 修复,或重置开发数据库。
- Ivy 和 sbt 路径里带 `.` 或 `..` 段或反斜杠的,现在在上传、下载和删除时都以 404 拒绝(以前它们会按这些字面坐标存储)。`oa import` 同样跳过这类源路径。客户端从不发布它们;无需操作。
- Web UI:撤销 API 令牌和删除软件包属性现在用应用内的对话框请求确认,而不是浏览器原生提示框;会话过期时下载 GPG 公钥会干净地登出。无需操作。
- **Web UI 重组为七个区域**(主页、仓库、软件包、项目、捆绑包、安全、设置);见 [Web UI](web-ui.md)。无需操作,但 URL 变了:
  - **旧路由会重定向**,查询字符串保留,所以书签和文档里的链接继续可用:`/stats` 到 `/`、`/search` 到 `/packages`、`/repos/new` 到 `/repos?new=1`、`/repos/NAME/{edit,settings,browse,graph,trash}` 到 `/repos/NAME` 的标签页、`/security/{vulns,licenses,secrets,ai-analysis}` 到 `/security?type=...`、`/admin` 和 `/admin/*` 到 `/settings` 和 `/settings/*`(`/admin/system` 是 `/settings/health`,`/admin/gpg` 是 `/settings/signing`,`/admin/storage` 是 `/settings/backends`),以及 `/admin/projects` 到 `/projects?scope=all`。
    - 制品链接 `/repos/NAME/packages/FORMAT/PACKAGE?version=V` 变为 `/repos/NAME/packages/PACKAGE/versions/V`。
    - 更新你发布的链接;完整映射见 [Web UI](web-ui.md#旧-url-去了哪里)。
  - **设置是实例和账号的中心。** 仓库设置(配额、清理策略、联邦、删除)在仓库的“设置”标签页上,项目设置在项目里。管理页面是分到七个分组里的设置区段。
  - **访问令牌是一张列表**,在**设置 > 访问令牌**里:个人、项目和联邦令牌,按类型筛选。项目令牌不再在项目标签页上管理;它们在这里创建和撤销(`/projects/{project}/tokens` 下的 API 路由不变)。
  - **项目只有一个入口。** 管理项目页面没了:每个项目,以及对管理员来说的整个列表,都在**项目**下面(`?scope=all`);谁可以创建项目由**设置 > 项目创建策略**决定。
  - **命令面板**(Ctrl+K,macOS 上是 Cmd+K)也能找到设置区段、项目、捆绑包和用户,并在**软件包**里查询校验和。
  - **安全对项目维护者可见。** `/security` 和 `GET /api/v1/security/findings` 会列出调用者是维护者或所有者的那些项目的仓库的发现项;全局管理员看到全部。开发者和查看者在那里得到 `403`,仓库和制品页面上的计数也是如此。`GET /api/v1/security/health` 仍然仅限管理员。
- 新 UI 背后的新 API 端点(全部记录在 [REST API](../integrations/api.md) 和生成的参考里):`GET /api/v1/security/findings`、`/security/findings/summary`、`/security/findings/export` 和 `/security/health`([安全发现项](../security/findings.md));`GET /api/v1/repositories/{name}/security/summary`(只有计数,需要仓库读取权限);`GET /api/v1/tokens`;`GET /api/v1/repositories/{name}/activity` 和 `GET /api/v1/repositories/{name}/usage`;`GET /api/v1/admin/quotas`。
  - 已有端点增加了参数或字段:`GET /api/v1/repositories` 为每一项返回 `stats`,并接受 `q`、`flagged`、`near_quota`、`unscanned` 和 `sort`;`GET /api/v1/repositories/{name}/packages?group=package` 以及每个版本的 `security` 和 `scanned_at`;`GET /api/v1/packages/recent?mine=`;`GET /api/v1/search` 支持 `group=package`、`flagged=true` 和 `checksum=`;审计条目带有 `actor_name` 和 `subject`。
  - 响应只增加字段,已有客户端继续可用。
- 回收站条目除了原有字段外,还带有 `expires_at`(条目被永久删除的时间)和 `deleted_by_name`(删除者的名字);`purge_at` 仍然持有与 `expires_at` 相同的值,所以 `oa trash list` 和脚本不受影响。优先用 `expires_at`。
- 现在每个格式处理器、代理、组合和上传路径都由同一条规则决定路径段可以是什么(非空、不是 `.` 或 `..`、不含 `/`、反斜杠和 NUL)。
  - 以前接受、现在以 404 拒绝的请求:名字是百分号编码的 `.` 或 `..` 的 deb、rpm 或 Helm 文件 URL;发行版为 `..` 或为空的 Debian 组合请求,或带空段、`.` 或 `..` 段或反斜杠的 RPM、Debian 组合软件包路径。
  - 带反斜杠的软件包路径或 CI 上传 `--target-path` 也会被拒绝。
  - 仅仅含有两个点的名字(`foo..bar`、`..hidden`)现在在以前被拒绝的地方被接受(RPM 头字段、Debian pool 路径)。
  - 客户端不会发送被拒绝的形态;无需操作。
- 通过 fuzzing OpenAPI 描述发现并修复的 API 健壮性问题。
  - 以前回答 `500` 的请求现在回答客户端错误:Webhook、清理策略、备份或管理员令牌路由中畸形的 id 回答 `404`;URL 或 JSON 正文里的 NUL 字节、声明式归属标记里的 NUL、用户组成员列表里未知的用户,以及超过 255 字节的清理策略名,回答 `400`。
  - 超出 32 位范围的 `keep_last_n` 和 `keep_since_days` 以 `400` 拒绝,而不是回绕成负数。
  - 备份、捆绑包、清理、许可证、SBOM、机密、漏洞和流水线阶段端点中的空列表现在回答 `[]` 而不是 `null`;测试 `null` 的客户端必须把空数组当作空。
  - 从 UI 隔离一个 npm 版本现在也会阻止原生 tarball 下载。
  - 无需操作。

### 0.10.0

**你必须做什么**

- 不用做。没有迁移。

没有迁移。

- 新增可选的白标品牌定制([品牌定制](../operations/branding.md)):`branding.*`(`OPENARTIFACT_BRANDING_*`)和设置 > 品牌定制可以设置产品名称、标识、favicon、强调色、登录消息、支持链接和源代码链接;未认证的 `GET /api/v1/branding` 和 `/manifest.webmanifest` 会提供它们。
  - 未配置任何东西时,UI 显示 OpenArtifact 品牌,现在带有新的标识组合、favicon、应用图标和自托管的 Inter 与 JetBrains Mono 字体(不请求字体 CDN)。
  - “Powered by OpenArtifact”这一行和源代码链接始终显示在关于对话框和登录页上。
  - `web/public/manifest.webmanifest` 不再是静态文件:由服务器生成,所以直接提供它的反向代理必须转发该路径。
  - 没有迁移;设置保存在 `system_settings` 里。
- S3 暂存晋级不再依赖后端强制执行 `If-Match` / `x-amz-copy-source-if-match`:OpenArtifact 现在还会比较读取或复制返回的 ETag,不一致就丢弃副本。这关闭了忽略条件读取的后端(例如 Garage 1.x)上校验后被覆盖的时间窗口。无需操作。
- 上传不再在对象存储 `PUT` 期间持有数据库连接和锁。字节先写入(内容寻址、幂等),随后每 blob 的锁只覆盖数据库行,并在重新确认对象仍存在之后才加锁。每个 Pod 的并发上传不再受连接池限制,大上传不再阻塞同一 blob 的其他上传或删除。配置无需变化。
- 新增可选的[审计日志保留期](../operations/audit-retention.md):`audit.retentionDays`(`OPENARTIFACT_AUDIT_RETENTION_DAYS`)以节奏平缓的小批量、一次一个副本,删除早于该天数的审计条目,并带有 `openartifact_audit_retention_*` 指标。默认 `0` 永久保留日志,所以除非你设置它,否则什么都不变;删除前不导出任何内容(用 `oa audit export`)。没有迁移。
- 软件包搜索不再随用户可读仓库集合的增大而变慢:规划一次查询在 2000 个可读仓库时约 11 ms,在 10000 个时约 50 ms,现在任意规模都约 1.5 ms(1000 个及以下仓库的集合没有变化)。结果、顺序和总数不变;没有迁移,升级时不用做任何事。
- **CI 命令和最小权限 CI 令牌。**
  - `oa` 新增 `upload`、`bundle create|add|seal|show` 和 `promote`([CI 集成](../integrations/ci.md))。
  - 为了让非管理员的 CI 令牌使用它们,制品属性路由现在需要对仓库的 `read`/`write`(以前需要全局 `manage`),发布捆绑包路由按捆绑包判定(创建者或管理员可以修改捆绑包;要看到它需要对每个源仓库的读权限;要晋级需要对目标仓库的写权限),而不再要求管理员。
  - 因此部署令牌可以访问这两组路由;`GET /api/v1/bundles`(列表)和 `/api/v1/pipelines` 仍然仅限管理员。
  - 管理员不受影响;权限目标无需改动。
  - `POST /api/v1/bundles` 在 `pipeline_id` 之外还接受 `pipeline` 名称,当阶段固定了仓库时,晋级的 `target_repo` 可以省略。
  - 见[发布捆绑包权限](../repositories/release-bundles.md#权限)。

### 0.9.0

**你必须做什么**

- 更新使用 `openartifact_http_requests_total` 的 `path` 标签的仪表盘和告警(例如 `path="/v2"` 变成 `path=~"/v2.*"`)。
- 调用 `DELETE /api/v1/users/{id}` 的脚本现在会硬删除账号。要保留它,请用带 `{"disabled": true}` 的 `PATCH`。
- 首次启动后,恢复日志回填期间预期会有额外的 blob 存储写入。设置 `OPENARTIFACT_RECOVERY_JOURNAL_ENABLED=false` 可关闭日志。
- 在 `read_only: true` 且 `/tmp` 上是 `tmpfs` 时,请按并发的大上传为该 tmpfs 留足空间,或把 `TMPDIR` 指向一个卷。

迁移 `067` 到 `071` 和 `080`。

- **指标标签变化**(更新仪表盘和告警,见[监控](../operations/monitoring.md#指标家族)):
  - `openartifact_http_requests_total` 和 `openartifact_http_request_duration_seconds`:兜底路由的 `path` 标签现在保留其 `/*`(`/repos/raw/{name}/*`、`/repos/maven/{name}/*`、`/repos/ivy/{name}/*`、`/repos/sbt/{name}/*`、`/repos/{name}/*`;以前是 `/repos/raw/{name}`,……),Web UI 兜底是 `/*`(以前是空字符串),而原本是单个 `/v2` 序列的 OCI registry 流量拆成了 `/v2/{name}/manifests/{reference}`、`/v2/{name}/blobs/{digest}`、
    `/v2/{name}/blobs/uploads`、`/v2/{name}/blobs/uploads/{uuid}`、`/v2/{name}/tags/list`、`/v2/{name}/referrers/{digest}` 和 `/v2/*`。匹配 `path="/v2"` 的查询必须改用 `path=~"/v2.*"`。
  - `openartifact_uploads_total{format,result}` 现在覆盖每个格式(以前缺 `helm`、`rubygems`、`docker`、`pypi`、`cargo`、`go`、`nuget`、`conda`、`conan`、`ivy`、`sbt` 和直接 `raw` 的 `PUT`;它只有 `deb`、`rpm`、`npm`、`maven` 和预签名 `raw` 完成)。`result` 只有 `success` 或 `error`:预签名 raw 上传不再发出 `rejected`、`failure` 和 `aborted`,中止也不计数。
  - 为两个数据库连接池(`pool="pgx"` 和 `pool="sql"`)新增 `openartifact_db_pool_*` 指标。
- 新增可选的 [blob 复制](../operations/replication.md):设置 `storage.replica`(环境变量 `OPENARTIFACT_STORAGE_REPLICA_*`)把每个 blob 的异步第二副本保存在另一个后端上,带读取回退、一次校验/修复遍历和 `openartifact_replication_*` 指标。
  - 迁移 `067` 添加 `blob_replication` 队列和 `blob_replication_state` 表;未配置副本时什么都不变。
  - 新增管理员端点 `GET /api/v1/admin/storage/replication` 和 `POST /api/v1/admin/storage/replication/verify`。
  - 名为 `replication` 的存储后端记录不再能通过 `GET /api/v1/admin/storage/replication` 访问(请用列表)。
- **灾难恢复行日志(迁移 068)。** 每一行软件包变更都由后台 worker 以小的 JSON sidecar blob 镜像到 blob 存储,所以 `openartifact rebuild` 可以从存储重新索引空数据库([从存储重建](../operations/rebuild-from-storage.md))。该日志**默认启用**(`recovery.journal.enabled`,`OPENARTIFACT_RECOVERY_JOURNAL_ENABLED=false` 关闭它)。
- 升级后的首次启动时,回填会为每一行现有软件包写入一个 sidecar。它有节奏控制(队列很长时会暂停),但在大型安装上预期会有一阵额外的 blob 存储写入;观察 `GET /api/v1/admin/recovery/status` 和 `openartifact_recovery_journal_backlog`。
- 该迁移添加 `recovery_*` 表,并在每个软件包表上加一个触发器(每变更一行有一次小插入)。迁移只向前;回滚二进制会留下触发器;它们会一直把小的行排进 `recovery_dirty`,直到带日志的二进制把它们清空。
- 新增子命令 `openartifact rebuild`(容器镜像里为 `/app/openartifact rebuild`)。
- 迁移 `069` 在 `recovery_sidecars` 上并发地建两个索引(所以不阻塞写入),复制校验遍历用它们来恢复丢失的主存储的 sidecar。
- 联邦仓库([联邦](../operations/federation.md)):迁移 `070` 添加 `federation_*` 表和 `repositories.federated` 列,`071` 在格式单元表上添加捕获触发器。仓库被联邦之前它们什么都不做。新增 `federation.*` 配置键(`OPENARTIFACT_FEDERATION_*`,默认关闭),`/api/v1/repositories/{name}/federation` 下的新管理员端点,以及 `/federation/v1` 下的新对等端点。升级时不用做任何事。
- 新增[灾难恢复运行手册](../operations/disaster-recovery.md)和 [PostgreSQL 时间点恢复指南](../operations/postgres-pitr.md)(CloudNativePG、Barman Cloud 插件、Helm chart)。仅文档。
- `DELETE /api/v1/users/{id}` 现在会硬删除账号。以前它只是禁用用户并保留该行。该用户的 API 令牌、会话、项目成员关系、用户组链接、权限分配和 SSO 链接都会被移除,而用同一外部 ID 的 SSO 登录会预置一个全新用户。对你自己的账号会被拒绝,对最后一个启用的管理员会以 `409` 拒绝。要保留账号,用 `PATCH /api/v1/users/{id}` 和 `{"disabled": true}` 禁用它;用户页面现在提供分开的禁用/启用和删除操作。
- 上传到 S3 后端:最大 16 MiB 的 blob 现在用一次 `PutObject` 存储,复用已经校验过的 sha256 作为签名负载哈希,而不再走传输管理器(它会把整个正文缓冲在内存里并再多哈希两次)。
  - 完整性保证不变(对象存储仍然拒绝不匹配的正文),每次上传的内存占用从 blob 大小降到常量,更大的 blob 仍然使用分片上传。
  - 暂存复制缓冲区对所有后端都池化。
  - 新增指标 `openartifact_blob_operation_duration_seconds` 和 blob 存储调用的 `storage.*` span;见[监控](../operations/monitoring.md)。
  - 升级时不用做任何事。
- 迁移 `080` 添加 `user.deleted` 审计动作;通过 `PATCH` 禁用用户现在会记录 `user.disabled`。
- **上传不再把整个正文缓冲在内存里。** sbt、Ivy、Conan、Conda、Helm、RubyGems、Go module 和 Cargo 上传边读边哈希;超过 1 MiB 的部分写入 `$TMPDIR` 里的临时文件(每个并发上传一个,请求结束时删除),再从那里解析和存储。
  - PyPI 和 NuGet 就地读取 multipart 部分,而不再复制一遍。
  - 每次上传的堆占用现在有界,而不是正文大小的 2-5 倍。
  - 大小限制、配额检查和响应不变。
  - 在 `read_only: true` 且 `tmpfs: /tmp`(随附的 compose 文件)时,暂存占用计入该 tmpfs;请按并发的大上传留足空间,或把 `TMPDIR` 指向一个卷。
  - blob 下载和上传也通过池化的缓冲区复制。
- 软件包搜索用更少的字符串操作对匹配项排序(每行只把名字小写一次,用 `=`/`starts_with` 比较,而不是最多四个 `ILIKE` 和两个正则表达式),这砍掉了宽泛 `/api/v1/search` 查询约五分之一的数据库 CPU。结果、顺序和总数不变;没有迁移,升级时不用做任何事。

### 0.8.1

**你必须做什么**

- 不用做。

迁移 `066`。

- 新增的 `oa apply`、`oa diff` 和 `oa export` 命令用 YAML 清单管理用户、用户组、项目、仓库、权限目标、SSO 提供商、Webhook、存储层级和层级策略;见[声明式配置](../integrations/declarative.md)。迁移 `066` 添加 `declarative_objects` 表,记录 `oa apply` 管理哪些对象(`--prune` 依赖的归属标记)。该表不属于备份:恢复之后,在下一次 `oa apply` 重新记录归属之前,`--prune` 什么都不删。
- 新增管理员端点 `GET`/`PUT`/`DELETE /api/v1/admin/declarative`(归属标记)和 `GET /api/v1/permission-targets/{id}/assignments`。
- 容器镜像现在在 `/usr/local/bin/oa` 提供 `oa` CLI,所以 Kubernetes Job 或 Argo CD 钩子可以从服务器镜像运行 `oa apply`。

### 0.8.0

**你必须做什么**

- 多租户 Entra ID 用户会得到新的外部 ID(`<tid>:<sub>`)。请备份并重新关联它们。
- 如果某个 OIDC 提供商依赖默认 scope 来接收用户组,请显式设置 `oidc_config.scopes`。
- 匹配旧 SSO 冲突错误码的脚本必须处理 `403 sso_login_denied`。
- 检查为以前从不运行的格式存储的清理策略的 `keep_*` 设置:它们会在下一个排期执行。
- 如果你用 `MCP_ENABLED=true`,请发送 API 令牌作为 bearer;会话 cookie 和 Basic 认证不再能用于 `/mcp`。

迁移 `054`、`056`–`059`、`061`、`063`、`064` 和 `065`。多租户 Entra 身份的外部 ID 变为 `<tid>:<sub>`(见 [SSO 变更](#ssooidc-和-saml变更))。

- 迁移 `064` 把每个托管 RPM 仓库的元数据标记为陈旧,好让 worker 在首次启动时重新生成(0.7.0 或更早创建的仓库在那之前 `primary.xml` 里保留 `<Location>`,dnf 无法从它们安装)。现在每次向 RPM 仓库上传也会把它标记为陈旧;以前,第一个之后上传的软件包在元数据里缺失。
- 清理策略现在在每个托管格式上运行(npm、maven、ivy、sbt、cargo、rubygems、conda、conan、raw 和 docker 加入 deb、rpm、helm、pypi、nuget 和 go)。为这些格式存储的策略以前每次运行都会失败,现在会在下一个排期执行:检查它们的 `keep_*` 设置,或用新增的 `POST /api/v1/repositories/{repo}/cleanup-policies/{id}/dry-run` 看看一次运行会删掉什么。每个格式的清理现在也会跳过已隔离的软件包。见[清理策略](../repositories/cleanup-and-quotas.md#支持的格式)。
- `DELETE /api/v1/repositories/{repo}/packages/{id}` 现在对每个托管格式都有效(以前除 deb 和 rpm 外都回答 `400 UNSUPPORTED_FORMAT`);Web UI 为所有这些格式提供软件包删除。当仓库保留回收站时,行会进入[回收站](../operations/trash.md)。
- SPDX 的 `documentNamespace` 和 OpenVEX 的 `@id` 现在在 `BASE_URL` 下铸出(为空时是 `urn:openartifact:...`),而不是 `openartifact.io`。已经存储的文档保留其标识符。
- 在清理 worker 无法处理的格式的仓库上创建或更新清理策略,现在回答 `400 UNSUPPORTED_FORMAT`;此类策略以前每次运行都会失败。
- `POST /api/v1/admin/storage/{name}/test` 对 `gcs` 和 `azure` 后端执行真正的存储桶或容器检查,而不是回答 `not_implemented`。
- SBOM 组件现在对 npm、pypi、maven、sbt、ivy、cargo、go、nuget、rubygems、helm、conda、deb、rpm 和 conan 从存储的软件包文件(清单和锁文件)读取,并与 `dependencies` 属性合并。升级后生成的 SBOM 比之前列出更多组件。`artifact_id` 也可以是软件包列表行 id。`POST …/sbom/generate` 对无法安全读取的软件包文件回答 `422 unsafe_artifact`。见 [SBOM 与 VEX](../security/sbom.md#从软件包文件读取的组件)。
- Web UI 可以记录、列出和删除 VEX 判定,并下载 OpenVEX / CycloneDX VEX 文档(安全 → 漏洞扫描)。
- `POST /api/v1/bundles/{name}/{version}/promote` 现在真的晋级:它把已封存捆绑包的每个条目复制到目标仓库并记录这次晋级,而不是回答 `501 not_implemented`。把 `501` 当作“功能不可用”的客户端必须处理 `200`,以及新增的 `409`/`403`/`507` 结果([发布捆绑包](../repositories/release-bundles.md#晋升捆绑包))。管理员可以传 `?force=true` 替换目标中的冲突内容。Webhook 和 SIEM 集成可以订阅新增的 `bundle.promoted` 事件。
- 迁移 `058` 添加三个表(增量式):两个用于 Dependency-Track 集成,一个用于把证明附加到 docker 镜像的按仓库开关。
- **签名 SBOM 和 VEX。** `GET …/sbom/{id}/download` 和 `GET …/vex` 接受 `?attest=true`(DSSE 信封,in-toto 证明)或 `?attest=bundle`(`cosign verify-blob-attestation` 可读的 Sigstore bundle)。密钥是 `attestation.keyPath`(`ATTESTATION_KEY_PATH`),未设置时是首次使用时生成、以加密形式存储在 `system_settings` 里的 ECDSA P-256 密钥;其公钥部分在 `/.well-known/openartifact/attestation-key.pem`。已有调用方什么都不变。见 [SBOM 与 VEX](../security/sbom.md#已签名的-sbom-与-vex-证明)。
- **SPDX 3.0.1** JSON-LD:`format` 为 `spdx3-json`。
- **Dependency-Track。** 一个由管理员配置的集成(全局,带按仓库覆盖)在上传时和每次扫描后推送 CycloneDX BOM,然后在 Dependency-Track 分析后推送 VEX 判定。它在配置之前是关闭的:默认情况下没有任何东西离开服务器。URL 要经过与其他出站请求相同的出站地址检查,所以私有地址上的 Dependency-Track 需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。见 [Dependency-Track](../security/dependency-track.md)。
- **作为 OCI referrer 的证明。** 托管 docker 仓库可以把镜像的签名 SBOM 和 VEX 作为 OCI referrer 附加到它上面(`POST …/sbom/{id}/attach`、`POST …/vex/attach`,或在 SBOM 生成和扫描后用 `PUT …/attestation-attach` 自动附加)。默认关闭。见[附加到 OCI 镜像](../security/sbom.md#附加到镜像托管-docker-仓库)。
- `oa dtrack`、`oa sbom download --attest` 和 `oa vex get --attest`。
- 迁移 `061` 让存储配额计数器变得精确:预留和删除会在新的 `quota_pending` 表里留下一个短生命周期的条目,软件包行触发器消费它,而重算统计行数加待处理条目,不再覆盖计数器,所以重新计数不再因在途操作而漂移。触发器给软件包插入和删除增加了一点开销;索引并发构建。见[配额](../repositories/cleanup-and-quotas.md#保持计数器正确)。
- `POST /api/v1/repositories/{name}/registry-gc` 和 docker GC worker 不再有 `501 not_implemented` 路径;它们在每次部署上运行。
- 分层存储现在会删掉一次写入在与迁移竞争时留在错误层级上的副本,预签名上传的完成也遵循 blob 的放置。见[存储分层](../operations/storage-tiering.md)。
- Grype 和 Trivy 对 deb 和 rpm 软件包的扫描现在使用从软件包推导出的发行版版本运行,或在未知时(对 Trivy 而言是 Fedora rpm)路由到 osv,而不是以 `unsupported_ecosystem` 失败。`scanner` 字段显示运行了什么。见[扫描](../security/scanning.md)。
- **`oa import` 覆盖每个托管格式。** 除 Maven、Debian、RPM 和 raw 外,它现在还从 Nexus 3 和 Artifactory 导入 npm、PyPI、Docker/OCI、Helm、NuGet、RubyGems、Cargo、Go、Conda、Conan(v2 布局)、Ivy 和 sbt,保留创建时间,带校验和验证和可续传的运行。见[从 Nexus 和 Artifactory 迁移](../migration/nexus-artifactory.md)。
- **`X-OA-Import-Created-At` 被每个托管上传遵循**(仅限 `manage` 主体),不只是 Maven、raw、Debian 和 RPM。备份恢复现在也保留这些行备份的 `created_at`,而不再盖上恢复时间。没有迁移。
- 没声明许可证的 Maven pom 现在从存储在同一仓库或它所属组合仓库中的 `<parent>` pom(包括代理成员已经缓存的 pom)继承许可证,用于上传许可证策略、许可证扫描和 SBOM。因此,阻断性策略可以拒绝父 pom 声明了被拒绝许可证的子项。已有的扫描结果不会被重写:请重新扫描该 pom。见 [Maven 父 pom](../security/licenses.md#maven-父-pom)。

#### Conan 1.x 客户端(迁移 `057`)

Conan 1.x 客户端现在可以使用 conan 仓库(见 [Conan](../formats/conan.md#conan-1x))。迁移 `057` 给 `conan_packages` 添加 `md5` 和 `sha1` 列,以及 `sha1` 上的一个索引(`CREATE INDEX CONCURRENTLY`);它还阻止 `updated_at` 触发器在只有摘要变化时触发,因为该列是修订时间。该迁移是增量式的,对滚动升级安全。

- 更早版本存储的文件没有摘要。Conan 1 客户端的文件列表在第一次读取时填入 MD5;SHA-1 也在那时记录。此后,或在再次上传之后,这些文件才参与 checksum deploy。
- ping 现在宣告 `revisions,checksum_deploy`。Conan 2 客户端开始在上传前发送带 `X-Checksum-Deploy: true` 的空 `PUT`,并在 `404` 时回退到普通上传;客户端无需改动。
- 把 `BASE_URL` 设为客户端使用的地址:Conan 1 的 `upload_urls` 和 `download_urls` 中的 URL 是绝对地址。

#### Docker 目录、回收站中的 blob、代理摘要淘汰(迁移 `063`)

- `GET /v2/_catalog` 现在存在:它列出调用者可以读取的 docker 镜像,用 `n`/`last` 分页。见 [Docker](../formats/docker.md#安装与使用)。
- 只有已进回收站的清单引用的层或配置 blob,现在按摘要回答 `404 BLOB_UNKNOWN`,直到引用它的清单被恢复。以前,镜像躺在回收站里时它仍然可以下载。
- Docker 代理仓库以前对按摘要寻址的清单和 blob 永久保留。现在它们在 `workers.proxyDockerDigestTtl`(默认 `720h`,环境变量 `OPENARTIFACT_PROXY_DOCKER_DIGEST_TTL`)没有拉取后被淘汰,一次拉取会续期;对已淘汰摘要的下一次拉取重新走上游。设为 `0` 保留旧行为。迁移 `063` 给已经缓存的条目从升级时刻起算默认 30 天,所以那段时间里没人拉取的内容会被代理缓存 worker 淘汰。

#### GPG 密钥管理(迁移 `054`)

迁移 `054`(GPG 密钥管理;增量式)创建 `gpg_keys` 和 `gpg_key_repositories`,并用 `gpg_key.*` 审计动作扩宽 `chk_audit_action` 约束(`NOT VALID`,随后由 `054_gpg_keys_validate.no_tx.sql` 校验)。滚动升级没问题。

- **GPG 密钥在运行时管理。** `/api/v1/admin/gpg/keys`、`oa gpg` 和**设置 > GPG 密钥**页面现在可用(以前是占位实现)。用 `gpg.keyPath` 配置的密钥照旧签名,并显示为一个只读的 `config` 条目;你激活的密钥优先于它。存储密钥需要 `OPENARTIFACT_SECRET_KEY`;没有它时页面会显示如何启用。
- **`gpg.autoGenerate` 现在可用。** 没有配置密钥、也没有存储密钥时,首次启动会生成一个 RSA-4096 密钥(全局、激活)并记录其指纹。它需要 `OPENARTIFACT_SECRET_KEY`;没有它时会记录一条警告且不生成任何东西。它以前是空操作,所以已有的 `GPG_AUTO_GENERATE=true` 会在升级时开始产出密钥。
- **APT 仓库提供 `public.key`。** `HOST/repos/REPO/public.key` 以前对 Debian 仓库返回 `404`;现在它返回签署该仓库的密钥,从下一次元数据重新生成起(或某个密钥被激活时)。
- **RPM `primary.xml` 在 `<location>` 下列出软件包**(以前写作 `<Location>`,dnf 无法从它下载)。已修复;迁移 `064` 把每个托管 RPM 仓库标记为待重新生成,所以升级后首次启动就会重写它们,无需新上传。(Debian 的 `public.key` 仍然在仓库下一次重新生成时出现:任何上传、删除或密钥变更。)
- **捆绑包可以用 GPG 签名封存**(`gpg_key_id`,以前是 `501`),用 `GET .../manifest` 和 `.../manifest.asc` 验证。
- **RPM 仓库可以给软件包签名。** 迁移 `054` 还添加 `repositories.sign_packages`(默认 `false`,所以升级时什么都不变)。在托管 RPM 仓库上启用后,它用仓库的签名密钥签署此后每一次上传,所以 dnf 在默认 `gpgcheck=1` 下可用;存储的是签名后的文件(新的 SHA-256),已有软件包不会重新签名,密钥轮换也不会碰它们([RPM](../formats/rpm.md#签名软件包sign_packages))。Debian 无需改动:apt 信任已签名的 `Release`。

- **Deb 和 RPM 组合仓库**现在可以创建。迁移 `059` 添加 `group_metadata_state` 和 `group_package_owners`(以及一个 `CREATE INDEX CONCURRENTLY`);它是增量式的,滚动升级没问题。这些格式的组合仓库在启动时为没有元数据的组合生成元数据,并在成员变化时生成;合并了什么、签名和访问控制见 [Deb 和 RPM 组合](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。

#### multipart 和通用预签名上传(迁移 `056`)

- 迁移 `056` 给 `presigned_uploads` 添加 `part_size` 和 `multipart_id`。它是增量式的;滚动升级没问题。
- **预签名 raw 上传在每个存储后端都可用**,大于 5 GiB(最多 5 TiB)的文件分片上传:`POST /api/v1/repositories/{name}/uploads` 接受 `multipart` 和 `part_size`,`.../uploads/{id}/parts` 给分片 URL 签名,`.../uploads/{id}/abort` 丢弃一次上传。`oa artifact upload --presigned` 在超过 5 GiB 时切换到 multipart(`--multipart`、`--part-size`、`--parallel`)。超过 5 GiB 又不带 `multipart` 的大小以 `400 invalid_size` 拒绝。见[预签名上传](../operations/storage.md#预签名上传)。
- Azure 获得用于上传以及(配合 `presignDownloads`)下载的 SAS URL,并新增 `azureEndpoint` / `OPENARTIFACT_AZURE_ENDPOINT`,用于 Azurite 或主权云。
- 文件系统和 OCI 存储通过 `PUT /upload-relay/{id}/{part}` 用短生命周期的 HMAC 签名 URL 自己提供上传。它由 `baseUrl` 构建,所以把 `BASE_URL` 设为客户端可达的地址;没有它时创建调用仍然回答 `501 presign_unsupported`。文件系统后端把暂存数据放在 `<path>/staging`(永不作为 blob 列出);OCI 在 `stagingPath` / `STORAGE_STAGING_PATH` 里暂存。
- `complete` 超时现在随对象大小伸缩(30 分钟加每 20 MiB 一秒,最多 6 小时),晋级超过 4 GiB 的 S3 对象使用范围式 `UploadPartCopy`。
- 在存储桶上加一条 `AbortIncompleteMultipartUpload` 生命周期规则(2 天)作为纵深防御;清理 worker 自己会中止被遗弃的 multipart 上传。

#### Web UI 里的发布捆绑包

- 新增管理员页面**发布捆绑包**(`/bundles`、`/bundles/{name}/{version}`):列出和筛选捆绑包、创建草稿、添加和移除条目、封存(可选用 GPG 密钥签署清单)、把已封存捆绑包晋级到下一个流水线阶段、归档、删除草稿,以及下载清单和签名。没有 API、schema 或配置变更。见[发布捆绑包](../repositories/release-bundles.md#web-ui)。
- MCP 服务器([MCP](../integrations/mcp.md)),现在基于官方 Go SDK(规范 2026-07-28,更早的修订会协商)。没有迁移。如果你用 `MCP_ENABLED=true`,要检查的变更:
  - 端点只接受 `Authorization: Bearer`。会话 cookie 和 Basic 认证不再能用于 `/mcp`;依赖它们的客户端必须发送 API 令牌作为 bearer。项目令牌以 403 拒绝。
  - 只读令牌现在可以使用读取工具:HTTP 闸门不再需要全局 `write`,每个工具检查调用者自己的权限(对仓库的 `read`、`trigger_ai_analysis` 需要 `write`、`get_vulnerabilities` 需要全局 `manage`)。
  - 带 `Origin` 头的请求必须匹配 `BASE_URL` 的 origin 或新增 `MCP_ALLOWED_ORIGINS` 里的某一项,否则得到 403。另一个 origin 上基于浏览器的 MCP 客户端必须加进去;CLI 和桌面 agent 不发送 `Origin`,不受影响。
  - 新增限制:请求正文 1 MiB(`MCP_MAX_BODY_BYTES`),每个主体每分钟 600 个请求(`MCP_RATE_LIMIT_PER_MINUTE`),每分钟 10 次 `trigger_ai_analysis` 调用(`MCP_AI_TRIGGER_PER_MINUTE`)。`0` 关闭这两个速率限制。
  - 当 `MCP-Protocol-Version` 是 `2025-06-18` 或更晚时,JSON-RPC 批量数组以 400 拒绝。工具拒绝未知参数(输入 schema 带 `additionalProperties: false`),参数错误现在是工具错误(`isError: true`)而不是 JSON-RPC 错误。
  - 在携带第三方文本的地方,结果获得 `content_trust` 和 `notice` 字段(以及结尾的 `NOTE:` 文本块),每个工具都有 `outputSchema` 和注解。`trigger_ai_analysis` 现在总是检查该制品存在于给定的仓库中。
  - 新增公共端点 `/.well-known/oauth-protected-resource` 和 `/.well-known/oauth-protected-resource<MCP_HTTP_PATH>`(RFC 9728),并且 `aud` 为 `<BASE_URL><MCP_HTTP_PATH>` 的 OIDC 访问令牌对已通过启用的 OIDC 提供商关联的用户被接受(需要 `BASE_URL`)。

#### SSO(OIDC 和 SAML)变更

SSO 变更(见 [sso.md](../security/sso.md));除了新的按会话 SSO 表之外没有其他迁移,该表会自动创建:

- **默认 OIDC scope** 现在是 `openid email profile`;默认不再请求 `groups`。依赖默认值的提供方必须显式设置 `oidc_config.scopes`(例如 `["openid","email","profile","groups"]`),否则它的 groups 声明就会消失。
- **用户组语义。** 只有当 IdP 确实发送了 groups 声明/属性时,`group_mapping` 才会替换 SSO 管理的成员关系。缺失声明(或未能解析的 Entra 超额)会保留成员关系并记录警告;存在但为空的声明会清除它们。SAML 需要配置 `groups_attribute`,且断言中要包含它。`permission_mapping` 保持只增不删。
- **错误码。** 身份冲突(邮箱已被另一个账号使用、身份已绑定到别处、邮箱有歧义)现在返回通用的 `403 sso_login_denied`,而不再是 `409 email_already_in_use`、`409 identity_conflict` 和 `500 email_link_ambiguous`;原因只写在服务端日志里。`user_not_provisioned` 和 `account_disabled`(403)不变。请更新匹配旧错误码的客户端或脚本。
- **登出。** `POST /api/v1/auth/logout` 和 `POST /api/v1/auth/sso/oidc/{slug}/logout` 要求同源请求。如果 OIDC 会话的 IdP 声明了 `end_session_endpoint`,响应是 `200 {"end_session_url": ...}`(Web UI 会跳转到那里),而不是 `204`。请在 IdP 上把 `BASE_URL/login` 注册为登出后重定向 URI。请求体里的提示或重定向会被忽略。
- **会话轮换。** 每次 SSO 登录都会吊销登录前的会话,并签发新的会话和 CSRF 令牌。
- **生成的密钥会被持久化。** 未设置 `AUTH_HMAC_KEY` 时会生成一次随机密钥并存入 `system_settings`(多个副本共享);未设置 `OPENARTIFACT_SAML_SP_CERT`/`_KEY` 时会生成一次自签名 SP 密钥对并加密存储。以前每次启动都会重新生成的 SAML SP 证书现在保持稳定;请在 IdP 上重新注册一次。未设置 `OPENARTIFACT_SECRET_KEY` 时存储的 SP 密钥未加密。多副本 SSO 不再需要手动处理密钥。
- **Entra 多租户。** 签发方 `https://login.microsoftonline.com/{common|organizations|consumers}/v2.0` 现在要求配置 `allowed_tenants`;它们的外部 ID 变为 `<tid>:<sub>`,因此已有的多租户身份将无法匹配(请先备份,再重新关联)。
- **新增 OIDC 选项:** `type`(`github`、`oauth2`;`github` 要求 `allowed_orgs`)、`hosted_domain`、`require_email_verified`(Google 始终强制校验 `email_verified`)、`graph_groups`/`graph_endpoint`、`authorization_url`、`token_url`、`userinfo_url`、`auth_base_url`、`api_base_url`。
- **SAML:** IdP 元数据每隔 `idp_metadata_refresh_seconds` 刷新一次(默认 3600;最多继续提供 24 小时的陈旧副本);静态的 `idp_metadata_xml` 从不刷新,因此轮换时要同时包含新旧签名证书。除非 `allow_idp_initiated` 为 `true`,否则 IdP 发起的登录保持关闭(它存在登录 CSRF 风险)。

### 0.7.0

**你必须做什么**

- 更新使用 HTTP 指标 `path` 标签的仪表盘:它现在存放的是路由模式。
- 在 `GET /api/v1/search` 的响应里读取 `packages`,而不再是 `results`。
- 按名称寻址容器(`openartifact`、`openartifact-postgres`)的脚本必须改用 `docker compose exec`。
- 从 Webhook 订阅中移除 `artifact.downloaded`;它从未被发出过,现在会被拒绝。
- 使用 `block` 许可证策略时,无法从文件读取许可证的上传会被拒绝。

迁移 `041`(扫描总览索引,`CREATE INDEX CONCURRENTLY`)、`051`(Webhook 载荷格式)、`052`(VEX 语句)和 `053`(许可证来源和未解析的许可证)。全部都是增量变更;从 0.6.0 滚动升级没有问题。迁移 `041` 的编号故意低于 `051`–`053`;迁移器会应用所有尚未记录的文件,无论其编号是多少。

#### 许可证策略读取软件包自身(迁移 `053`)

- 许可证现在来自上传的文件(wheel 的 `METADATA` / sdist 的 `PKG-INFO`,npm 的 `package.json`,Cargo 的 `Cargo.toml`,NuGet 的 `.nuspec`,Maven 的 `.pom`;RubyGems 早已如此)。上传表单字段只是回退,因此客户端不能再通过省略或伪造这些字段来绕过许可证策略。见[许可证](../security/licenses.md)。
- **在启用 `block` 策略时,无法从文件读取许可证的上传会被拒绝**,并返回 `422 LICENSE_METADATA_UNREADABLE`(例如 PyPI 的 `.egg`/`.exe`、损坏的归档、无法解析的 `.pom`)。重新扫描这类已存储的软件包会失败并返回 `422 unreadable_artifact`。没有 `block` 策略时,客户端声明的字段仍是回退值。
- 扫描结果新增 `license_source`(`artifact` 或 `client_declared`;已有的数据行读取为 `client_declared`)和 `unresolved_licenses`(像 `BSD` 这样无法映射到单个 SPDX id 的名称)。已有结果不会被重写:重新扫描即可刷新。

#### SBOM 与 VEX(迁移 `052`)

- SBOM 默认使用 CycloneDX 1.5(通过 `spec_version` 可选 1.4 和 1.6),包含 purl、哈希、SPDX 许可证表达式、依赖图和漏洞;SPDX 2.3 可作为 `spdx-json` 和 tag-value 使用。旧的 `format` / `spec_version` 取值仍然有效。
- 新增 VEX 文档(OpenVEX 0.2.0、CycloneDX VEX)和管理员记录的 `not_affected` 决定:`GET /api/v1/repositories/{name}/vex`、`GET`/`PUT …/vex/statements`、`DELETE …/vex/statements/{id}`;`oa vex`。决定会包含在备份中。见 [SBOM 与 VEX](../security/sbom.md)。

#### 导出

- 扫描导出:`GET …/vuln/scans/{id}/export`、`GET /api/v1/vuln/scans/export`、`GET …/secrets/scans/export` 和 `…/secrets/scans/{id}/export`,带 `format=sarif|csv|json`。机密导出从不包含匹配到的值。见[扫描](../security/scanning.md)。
- 审计导出:`GET /api/v1/admin/audit/export` 和 `GET /api/v1/projects/{p}/activity/export`(`jsonl` 或 `csv`),`oa audit export`。字段集合是只追加的契约。见[监控](../operations/monitoring.md)。
- 面向管理员的新跨仓库扫描总览:`GET /api/v1/vuln/scans` 和 `GET /api/v1/vuln/scans/summary`。

#### OpenTelemetry

- 可选的 OTLP 链路追踪(以及把 Prometheus 指标推送到 OTLP),**默认关闭**:设置 `OPENARTIFACT_OTLP_ENABLED=true` 加上标准的 `OTEL_EXPORTER_OTLP_*` 变量。入站的 `baggage` 绝不会转发给上游、Webhook 或 AI 提供方。服务端二进制文件大约增大 14 MB。见[监控](../operations/monitoring.md)。

#### Docker Compose 与 Web UI

- compose 文件不再设置 `container_name`;容器按 compose 项目命名(`docker-openartifact-1`,…)。按名称寻址 `openartifact` / `openartifact-postgres` 的脚本必须改用 `docker compose exec openartifact …`。发布的端口是 `OPENARTIFACT_PORT`(默认 `8080`)。
- Web UI 是可安装的应用(Web 清单和一个 Service Worker,只缓存带哈希的静态资源,绝不缓存 API 或仓库响应)。它需要 HTTPS(或 `localhost`);反向代理必须放行 `/sw.js` 和 `/manifest.webmanifest`,不要长时间缓存。见[安装](installation.md)。

#### Prometheus `path` 标签

- `openartifact_http_requests_total` 和 `openartifact_http_request_duration_seconds` 的 `path` 标签一直是 `unknown`(中间件看不到匹配到的路由)。它现在存放路由模式(`/api/v1/repositories/{name}`,已去掉末尾的 `/*`),对不匹配任何路由的请求则存放 `unmatched`。选择 `path="unknown"` 的仪表盘和告警必须更新;时间序列基数仍受路由表限制。

#### Trivy 与 Grype 扫描器配置

- **扫描行为。** `trivy` 和 `grype` 扫描不再自行下载漏洞数据库。一个后台任务在启动时以及每隔 `OPENARTIFACT_SCANNER_UPDATE_INTERVAL`(默认 `6h`)把它下载到 `OPENARTIFACT_SCANNER_CACHE_DIR`;数据库尚未就绪的扫描会立即失败并返回 `scanner_db_unavailable`。如果你已经在 `PATH` 上运行 `trivy` / `grype`,升级后预计会有数 GB 的出站下载(Trivy 约 1.6 GB,Grype 约 3.3 GB),或者设置 `OPENARTIFACT_SCANNER_OFFLINE=true` 并自行提供数据库。
- **扫描器环境。** `trivy` 和 `grype` 子进程不再继承服务端的整个环境(数据库密码、签名密钥之类不会带进去);它们会得到 `PATH`、`HOME`、临时目录、locale、代理和 CA 变量、`DOCKER_CONFIG` 以及任何 `TRIVY_*` / `GRYPE_*` 变量。如果此前的配置把其他变量透传给了扫描器,必须把它们重命名为 `TRIVY_*` / `GRYPE_*`;见[扫描](../security/scanner-setup.md#数据库与缓存目录)。Trivy 现在在暂存目录里刷新数据库,因此更新期间请预留第二份副本的空间。
- **错误。** 选择未安装的扫描器进行的扫描现在报告 `scanner is not available on the server (scanner_unavailable), setup guide: <url>`;前半部分不变,因此按旧前缀匹配依然有效。新增失败类型 `database_unavailable`。
- **API。** 新增管理员端点 `GET /api/v1/repositories/{name}/vuln/scanners`,报告每个扫描器的就绪状态;Web UI 会禁用未就绪的扫描器。
- **运行时安装。**
  - 新增按需开启的 `OPENARTIFACT_TRIVY_INSTALL=auto` / `OPENARTIFACT_GRYPE_INSTALL=auto`(默认 `none`):当二进制未配置、也不在 `PATH` 上时,服务端下载一个固定版本、经 sha256 校验的 Trivy / Grype 发布包到 `<cacheDir>/bin` 并执行它。
  - 归档来自 `OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL`(默认 `https://github.com`;一个提供 GitHub 发布路径的 https 镜像)。
  - `GET …/vuln/scanners` 新增 `install_state` 以及代码 `scanner_installing`、`scanner_install_failed`、`scanner_install_noexec`;新指标 `openartifact_scanner_install_attempts_total`。
  - 除非你设置它,否则没有任何变化。
  - 见[运行时下载](../security/scanner-setup.md#运行时下载install-auto)。
- **配置。** 新增 `scanners` 段(`cacheDir`、`updateInterval`、`offline`、`downloadBaseUrl`、`trivy.{path,install,dbRepository,javaDbRepository}`、`grype.{path,install,dbUrl}`),对应 `OPENARTIFACT_SCANNER_*`、`OPENARTIFACT_TRIVY_*` 和 `OPENARTIFACT_GRYPE_*` 环境变量覆盖;见[配置](configuration.md#漏洞扫描器scanners)。
- **Docker。** 新增构建参数 `SCANNERS`(默认 `none`,可选 `trivy`、`grype`、`all`),以及 compose 文件里的 `scanner_cache` 卷。镜像现在设置 `OPENARTIFACT_SCANNER_CACHE_DIR=/var/cache/openartifact/scanners`(属主为 uid 10001,声明为 `VOLUME`)和 `PATH`;默认镜像除此之外持有相同的文件。

#### 搜索排序、分组与命令面板

- **`GET /api/v1/search` 不再返回 `results` 键。** 它是 0.5.0 之前遗留的 `packages` 副本;请读取 `packages`。`oa search` 已更新,它自己的 `--format json` 输出仍保留 `results`。
- 结果按相关度排序,其次最新优先:先是精确的名称匹配,然后是以查询开头的名称,再是其他子串匹配,并以行 id 作为最后的排序依据,使分页稳定。仓库以相同方式排序,其次按名称。以前只按最新优先排序。
- 新增查询参数 `group=package`,每个软件包返回一条命中(它的最新版本),并在 `total` 中统计软件包数量。命令面板使用它。不使用它时,除了顺序之外没有任何变化。
- 迁移 `040` 在 `repositories.name` 上构建 trigram 索引(`CREATE INDEX CONCURRENTLY`,可重复运行,与迁移 `030` 有同样的 `pg_trgm` 要求)。它故意编号为 040,好让 035 到 039 留给并行准备的变更;迁移器只按文件名排序,所以这个空档无害。
- 用户可读的仓库集合按用户缓存 `DB_AUTH_CACHE_TTL_MS`,并由清除认证缓存的同一批写入操作丢弃,因此通过本实例所做的权限变更立即生效,通过另一个副本所做的则在 TTL 内生效;见[认证查询缓存](../operations/performance.md#认证查询缓存)。`0` 表示禁用。
- 创建仓库现在也会清除认证缓存,因此新仓库会立即出现在由权限推导出的列表里。
- Web UI:Ctrl+K 命令面板会区分查询过宽(“细化你的查询”)、请求失败(内联错误并带重试)和结果为空三种情况,取消已过期查询的请求,每个软件包只列一次,并把全部结果链接到 `/search?q=…`。标题栏的触发按钮是一个真正的按钮,在 Apple 平台显示 ⌘K,其他平台显示 Ctrl K。重复的“打开个人资料”命令已移除(“打开设置”打开的正是同一页面)。

#### Webhook 载荷格式(迁移 `051`)

- 新增按 Webhook 的 `payload_format`:`openartifact`(默认,正文不变)、`cloudevents`、`slack`、`teams` 或 `discord`;见 [Webhook](../operations/webhooks.md#负载格式)。已有的 Webhook 保持 `openartifact`,因此在选择格式之前没有任何变化。迁移 `051` 用 CHECK 约束添加该列(在小表上是只改元数据的变更)。
- **`artifact.downloaded` 不再是可接受的事件。** 它可以被订阅,但从未有任何代码发出过它;现在用它创建或更新 Webhook 会失败并返回 400,迁移 `051` 会把它从已有订阅中移除。只订阅了它的 Webhook 会没有任何事件,永不触发。审计日志也不记录下载;请使用下载指标。

### 0.6.0

**你必须做什么**

- **Recreate 升级:**在 0.6.0 启动前停止每一个 0.5.x 副本。
- 设置真正的数据库密码。服务端会拒绝 `CHANGE_ME` 占位符。
- 用项目 API 和 `oa project` 替换 `/api/v1/orgs*` 调用和 `oa org`。
- 检查组合仓库的合并视图:托管成员现在在软件包名称上胜过代理成员。
- 如果你使用共享的 `API_KEY`,请设置 `LEGACY_API_KEY_ENABLED=true`。

> **需要 Recreate 升级,并且先设置真正的数据库密码。** 在 0.6.0 启动前停止每一个 0.5.x 副本(Kubernetes:`strategy: Recreate`,或缩容到 0):迁移 `025` 会重命名旧二进制文件仍在查询的表。服务端不再接受示例里的 `CHANGE_ME` 数据库密码启动,并且 PostgreSQL 必须允许 `pg_trgm` 扩展。两者都在下文详述。

#### 安全加固与配置

迁移 `028`(delta 补丁 blob 索引)、`029` 和 `031`(审计动作)。可能破坏已有部署或客户端的变化:

- **配置。** 数据库密码仍是示例文件里的 `CHANGE_ME` 占位符时,服务端拒绝启动。使用 Docker Compose 时,请在 `docker/.env` 中设置真正的 `POSTGRES_PASSWORD`,**并且**在升级前在 PostgreSQL 中修改它(`ALTER USER ... PASSWORD ...`)。在 shell 中导出的 `POSTGRES_PASSWORD` 会覆盖 `docker/.env`。
- **配置。** 遗留的共享 `API_KEY` 默认关闭;设置 `LEGACY_API_KEY_ENABLED=true` 才能继续使用它(设置了 `API_KEY` 但被禁用时会记录警告)。`DB_MAX_OPEN_CONNS=1`(或负值)会被拒绝。发布构建会忽略 `OPENARTIFACT_DEV`。
- **配置。** 新增 `SERVER_MAX_BODY_BYTES` / `server.maxBodyBytes`(默认 16 GiB,`0` 表示禁用),限制每个请求体(`413`);PyPI 上传上限为 512 MiB,NuGet 为 100 MiB,Maven POM 为 4 MiB。Docker Compose 现在会透传 `OPENARTIFACT_SECRET_KEY` 和 `BASE_URL`。
- **登录。** `POST /api/v1/auth/login` 只接受同源的 JSON 请求体(表单提交已移除);登出必须同源。只要 `BASE_URL` 是 https,会话 cookie 就是 `Secure`。
- **SSO。** OIDC 签发方和 SAML 元数据 URL 必须是 https(仅在回环地址上允许 http)。没有 `email_verified` 的 SAML 断言视为未验证。SSO 用户名限制为 `[A-Za-z0-9_-]{3,64}`。
- **RBAC。** `npm unpublish`(`PUT .../-rev/...`)需要 `delete` 权限,而不是 `write`。delta 下载会检查两个组件的隔离状态。隔离同样适用于 raw `HEAD`、Go 模块和 Maven 校验和请求。
- **代理。** `X-Forwarded-For` 会遍历每一行头部;登录限流器按 /64 为 IPv6 客户端计数。
- **API。** 唯一约束冲突是 `409`(原为 `500`);未知或非 UUID 的 id 是 `404`/`400`。在接受机密的地方,以 `enc:` 开头的值会被拒绝(`400`)。`/health` 不再报告运行时长或主机名。
- **Docker。** 托管 Docker 端点在非 Docker 或非托管仓库上返回 `404`。重新上传已存在的 Go 模块版本,或有歧义的 RubyGems/Helm/PyPI 文件名,返回 `409`。
- **备份。** 归档现在携带权限目标与授权、用户组成员关系和配额上限;恢复是排他的(恢复运行期间返回 `409`)。0.5.x 的归档可在缺少这些内容的情况下恢复。
- **审计。** 对用户、用户组、权限目标、SSO 提供方的管理员变更,以及为其他用户签发的令牌,都会被审计(`user.*`、`group.*`、`permission_target.*`、`sso_provider.*`、`token.created_for_user`)。
- **`resetpw`。** 默认使用 `sslmode=require`。

#### 存储分层(迁移 `032`)

迁移 `032` 添加 `blobs.last_accessed_at` 和 `blobs.tier_changed_at`(可空,不重写数据),以及 `storage_tiers`、`storage_policies` 和 `storage_tier_moves` 表,并预置 `hot` 层,即配置的主存储。
`032_storage_tiers_indexes` 用 `CREATE INDEX CONCURRENTLY` 构建一个索引(可重复运行);迁移 `034_blobs_tier_promote_index` 用有序部分索引 `idx_blobs_tier_promote`(同样并发、可重复运行)替换它,以支撑读时晋级,并删除旧的 `idx_blobs_tier_reads`。只有在存在冷层时才会记录读取。
在你添加层和策略之前什么都不会移动:只有 `hot` 时迁移器不做事,每个 blob 保持原位置。下载时间在升级后才开始记录,因此基于空闲的策略会把较旧的 blob 视为“自创建起就空闲”。新设置:`tiering.*`([配置](configuration.md))。见[存储分层](../operations/storage-tiering.md)。

#### 一致性备份与延迟删除 blob(迁移 `035`)

迁移 `035` 添加 `blob_deletions` 和 `backup_leases` 表(不重写已有的表)。行为变化:

- `full` 备份从一个数据库快照读取全部记录,并从该快照的 `blobs` 表读取 blob,而不是列出存储,因此在 S3、GCS、Azure 和 OCI 上同样可用。备份运行期间会持有一个数据库事务和最多五个连接;请保持 `idle_in_transaction_session_timeout` 关闭,或把它设为长于你最长的备份。清单新增 `snapshot_at` 和 `blob_count`。
- 删除 blob 不再立刻移除其字节:它们会排队,在 `blobDeletion.grace`(默认 `24h`)之后、且没有正在运行的备份需要它们时,由清理器删除。因此磁盘和存储桶用量会在删除或清除后最多一天才下降。设置 `OPENARTIFACT_BLOB_DELETION_GRACE=0` 可在没有备份需要它们时立即移除字节。存储分层迁移留下的旧副本同理。
- 新设置:`backup.leaseTtl`、`blobDeletion.grace`、`blobDeletion.sweepInterval`、`blobDeletion.sweepBatch`([配置](configuration.md))。
- 滚动更新期间的混合版本:较旧的副本仍会立即删除字节,因此在所有副本都运行此版本之前,不要运行 `full` 备份。

#### 数据库索引与 `pg_trgm` 扩展

迁移 `030` 需要 PostgreSQL 的 `pg_trgm` 扩展(`CREATE EXTENSION IF NOT EXISTS pg_trgm`)。它自 PostgreSQL 13 起是可信扩展,因此数据库属主就能创建;官方 `postgres` 镜像以及把它拆分的发行版的 `postgresql-contrib` 包都会提供它。在托管服务上,请先把它加入允许列表,或在升级前以管理员身份运行 `CREATE EXTENSION pg_trgm`。没有它迁移会失败,服务端会在启动时退出。

变化如下:

- 事务部分创建扩展;无事务部分 `030_perf_indexes_build` 用 `CREATE INDEX CONCURRENTLY` 构建索引(读写继续;在非常大的数据库上 trigram 索引需要几分钟)。中途中断的构建会留下无效索引,下次启动时会删除并重建它。
- 新增:`deb_packages`、`rpm_packages` 和 `pypi_packages` 上的 `(repository_id, filename)` 索引(池和文件下载此前是顺序扫描)、针对以 `--` 存储的 PyPI 名称的部分表达式索引、软件包搜索背后的 16 个 trigram 索引,以及外键 `deb_packages.component_id`、`auth_user_groups.group_id` 和 `repository_group_members.member_repo_id` 的索引。
- 删除:重复索引 `idx_blobs_sha256`、`idx_proxy_cache_repository_key` 和 `idx_vuln_results_scan_job`,它们已被唯一或主索引覆盖。
- 代理缓存淘汰和保留期清理现在按批处理(每轮 2000 条过期缓存项、200 个软件包版本),因此一次长时间运行不再在超时时整体回滚。
- `GET /api/v1/search` 用一个查询作答(总数和分页一起)。行为不变:匹配超过 10000 行的查询仍是 `400 query_too_broad`。

#### 组合仓库隐藏托管软件包名称的代理版本

迁移 `029` 添加 `repositories.merge_proxy_versions`(`boolean NOT NULL DEFAULT false`)。

**已有组合仓库会采用新的默认值(托管成员优先),这会改变合并视图的内容。** 对于可读的托管成员所持有的软件包名称,代理成员在该名称下提供的版本、元数据条目和文件都会从组合仓库中消失(npm、pypi、go、cargo、nuget、maven、helm、docker;raw 不变)。没有托管成员持有的名称不受影响。
这堵上了一条依赖混淆路径:此前与内部软件包同名的公共软件包可以给组合仓库添加更高的版本。要为某个组合仓库恢复并集,管理员设置 `merge_proxy_versions=true`(`PATCH /api/v1/repository/{name}`,或该仓库的设置页面);见[托管成员在软件包名称上优先](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。

代理仓库:

- 在 `PATCH` 中修改代理的 `upstream_url` 来源(协议、主机、端口)或 `upstream_username`,会清除已存储的 `upstream_password`,除非同一请求发送新的 `upstream_password`。请把凭据的更新与这类修改放在一起。
- 任何改变协议或主机的重定向都会丢弃 `Authorization` 头部,出站地址阻止列表现在也覆盖 NAT64、6to4、Teredo 和保留的 IPv4 网段。
- 并发上游抓取是有界的(每台服务器同时 16 个),代理和组合仓库在内存中解析的上游文档(pypi、helm、nuget、cargo、OCI 标签列表)共享同一个并发闸门。
- 没有已发布摘要的 Maven、deb 和 rpm 文件不再到处“永久”缓存:`archetype-catalog.xml`、`pool/` 目录之外的 `.deb`/`.udeb` 以及 `Packages/` 目录之外的 `.rpm` 使用 `cache_ttl_seconds`,而针对软件包路径返回 HTML `200` 会以 `502` 拒绝。已缓存的文件在被淘汰前保持旧的过期时间。

#### 组织变为项目

**需要 Recreate 升级。** 在启动新版本前停止所有旧副本;不要使用滚动升级。迁移会重命名旧二进制文件仍在查询的表,因此新旧副本无法并行运行。

表结构:

- 表 `organizations` -> `projects`,`organization_members` -> `project_members`;列 `org_id` -> `project_id`(repositories、members、审计日志)。新表 `project_groups`(项目上的用户组授权)以及 `projects` 上的策略列。
- 这些对象的审计动作现在是 `project.*`。

已有成员的角色映射:`admin` -> `maintainer`,`member` -> 项目原有的 `member_role`(`read` -> `viewer`,`write` -> `developer`,`admin` -> `maintainer`)。`owner` 不变。凡是这提高了访问权限的地方(旧 `member_role` 为 `admin` 的普通成员变成 `maintainer`,后者还能删除)都是安全的,因为组织只能由全局管理员管理,成员资格本就由管理员创建。`member_role` 从 API 中移除。

项目令牌(迁移 `026`):`auth_users` 新增 `kind` 和 `project_id`,`auth_tokens` 新增 `project_id`、`created_by` 和 `project_role`。项目令牌不属于备份;恢复后请重新签发。

已有项目的默认值:仅托管仓库、全部格式、仓库名前缀 `<slug>-`、最多 50 个仓库、令牌 TTL 365 天。这些策略现在会被存储,并在后续版本中强制执行。

破坏性变更:

- **API。** `/api/v1/orgs*` 由 `/api/v1/projects*` 取代(包含成员和新增的 `groups` 路由);列表键是 `projects`。项目 API 不再仅限全局管理员:项目所有者和维护者管理自己的项目,见[项目](../security/projects.md)。
- **API。**
  - **动词变化:**更新项目是 `PATCH /api/v1/projects/{project}`,修改成员角色是 `PATCH /api/v1/projects/{project}/members/{user_id}`;这两条路由不再接受 `PUT`,因此按早期项目 API 编写的客户端(包括预发布构建)必须切换。
  - 添加成员除 `user_id` 外也接受 `username`;`PUT`/`DELETE …/groups/{group}` 接受用户组 id 或精确名称。
  - 不是项目成员的调用方在其路由上得到 `404`,与未知项目一致。
  - `GET /api/v1/projects` 按项目返回 `my_role` 和 `can_create`,新增设置 `projects.self_create`(`OPENARTIFACT_PROJECTS_SELF_CREATE`,默认关闭)让任何用户都能创建项目。
- **仓库。** 仓库响应以及 `POST`/`PATCH` 请求体中的 `org` 字段现在是 `project`。
- **CLI。** `oa org` 现在是 `oa project`(新增 `groups`、`add-group`、`rm-group`;`add-member --role` 接受 `viewer|developer|maintainer|owner`,默认 `viewer`;`add-member` 也接受 `--username`;新增 `update` 和 `set-role`,两者都发送 `PATCH`)。
- **审计日志。** `org_id` 列/字段是 `project_id`。

项目配额与清理默认值:

- **配额。** 项目可以带一个存储配额(`PUT /api/v1/projects/{project}/quota`,仅限全局管理员),覆盖其所有仓库的总量。上传必须同时满足仓库的上限和项目的上限(`507`),而高于项目上限的仓库上限会被拒绝(`400 validation_failed`)。只有在设置了项目上限时才维护计数器;reconcile 会修复漂移。项目默认无上限,因此在管理员设置上限之前没有任何变化。见[项目配额](../repositories/cleanup-and-quotas.md#项目配额)。
- **项目。** 转移仓库会把它的存储用量移到目标项目,当目标的配额装不下时以 `409 project_quota_exceeded` 失败(此前用量计数器不会被移动)。`GET /api/v1/projects/{project}/usage` 报告总量和按仓库的细分。
- **清理。** 项目可以定义默认清理策略(`/api/v1/projects/{project}/cleanup-policies`),应用到自身没有启用策略的托管仓库。见[项目默认清理策略](../repositories/cleanup-and-quotas.md#项目默认清理策略)。
- **Web UI。** 项目页面:为所有成员新增**用量**小节;**设置**增加项目配额(管理员可编辑)和清理默认值。

Web UI 与软件包列表:

- **API。** `GET /api/v1/repositories/{name}/packages` 接受 `q`(软件包名称或版本的不区分大小写子串,最多 200 个字符;raw 和代理缓存仓库只匹配名称)和 `sort`(`created`,默认,最新优先,或 `name`)。其他任何 `sort` 取值都返回 `400`。
- **Web UI。** 制品浏览器在服务端分页、搜索和排序,因此超过 2000 个软件包的仓库可以完整浏览(网格视图也分页)。
- **Web UI。** 软件包下载流式写入磁盘,不在浏览器中缓冲整个文件;被拒绝的下载(例如已隔离的制品)会显示错误消息,而不会替换页面。
- **Web UI。** 安全页面和导航只对管理员显示(扫描端点本就要求全局 `manage` 权限)。会话检查失败不再让应用白屏:它会带着提示打开登录页,并在下一次导航时重新检查。服务端无法结束会话时,登出会保持你的登录状态并显示错误。
- **Web UI。** 安装命令只在值包含 `A-Za-z0-9._@/+:=-` 之外的字符时才加引号。

旧版本写出的备份归档仍可恢复:旧的表名 `organizations` 和 `organization_members` 会被接受。

### 0.5.1

**你必须做什么**

- 无需任何操作。没有迁移。

没有迁移。修复了副本之间的启动死锁:等待迁移锁的副本可能与正在运行 `CREATE INDEX CONCURRENTLY` 迁移的副本相互死锁(`deadlock detected`、`SQLSTATE 40P01`)并退出。等待中的副本现在改为轮询该锁,而不是阻塞在它上面。

### 0.5.0

**升级前必须做的事**

- **重建式升级：** 在新版本启动前停止所有 0.5.0 之前的副本。
- 使用 0.1.4 或更早的 Helm chart 时，把 chart 升级到 0.2.0,或设置 `database.waitForDatabase=false`。
- 0.4.1 或更早版本上的 Go module 仓库会跨仓库泄漏 zip:请阅读安全说明，并重新上传那些无法修复的版本。
- 删除仓库的脚本必须发送 `?confirm=<name>`;`oa webhook create` 不再接受 `--secret`。
- 镜像里没有 shell。调试和自定义 CA 参见[操作无 shell 镜像](installation.md#操作无-shell-的镜像)。

> **升级多副本部署之前：** 在新版本启动前停止所有 0.5.0 之前的副本(Kubernetes:`strategy: Recreate`,或先缩容到 0)。迁移 `018`、`019` 和 `022` 会改动旧二进制写入的唯一索引和表，因此新旧副本无法并存运行。运行时镜像不再包含 shell:使用 0.1.4 或更早的 Helm chart 时，设置 `database.waitForDatabase=false`(服务端自己等待数据库),或升级到 chart 0.2.0。

> **安全：0.4.1 及更早版本的 Go module 仓库会跨仓库和项目泄漏 zip。** 到 0.4.1 为止，Go module 上传在写入每个 zip 的数据库行时都不带摘要，因此一个实例上所有 Go module 版本共用一条 blob 记录，它指向**第一个**被上传的 zip。所有项目、所有 Go 仓库中的每一次 `.zip` 下载都返回那一个 zip:能读取任意 Go 仓库的用户，就能读到该实例上任何位置发布的第一个模块的源码。**先升级，再检查你的 Go 仓库。**
>
> - 受影响范围：所有在 **0.4.1 或更早版本**上传版本的 Go 仓库。升级后上传的版本不受影响。
> - **故障关闭：** 新版本对任何 blob 没有合法 sha256 的 Go module zip 都返回 `404`,并记录 `refusing to serve go module zip ... re-upload the version or run the gomod repair`(仓库、模块、版本)。共享记录不再提供任何内容，即使下面的修复无法修复某一行也是如此。
> - **自动修复：** 每次启动时，一个后台任务(同一时刻只有一个副本运行，由数据库锁保证)会查找仍指向这类记录的 Go 版本(包括已进回收站的版本)。
>   - 如果不存在这样的版本，任务立即退出。
>   - 否则它会从 blob 存储中恢复每个真实的 zip(较晚上传的 zip 以其真实 sha256 存储，从未被删除),校验它(内容与自身的 sha256 一致、每个条目都在同一个 `<module>@<version>/` 前缀之下、其 `go.mod` 与存储的一致),并把版本重新链接到它。
>   - 随后从数据库中删除共享记录；它对应的对象永远不会被删除，因为它是某个真实模块的 zip。
>   - 如果一个版本匹配多个不同的已存储 zip(例如两个 fork 发布了相同的模块路径和版本),**不会**去猜：它保持无法提供。
> - **按需重跑：** `openartifact -repair-gomod` 运行一次修复并退出(与服务端相同的配置和环境；全部修复成功时为 `0`,仍有版本残留时为非零)。它会打印一份摘要，并列出每个无法修复的 `repository: module@version`;相同的行会在启动时以警告记录。
> - **重新上传无法修复的内容。** 那些版本继续返回 `404`;删除它们并再次 `PUT` 这个 zip([Go modules](../formats/go.md#发布))。在无法列出对象的存储后端(`oci`)上，只有共享记录自身的 zip 能被恢复，因此其他所有受影响的版本都必须重新上传。
> - **在 0.4.1 或更早版本上做的备份：** 其中的 Go module 记录不带 zip 摘要，因此恢复时会跳过那些版本(会记录日志，且恢复报告为不完整);请重新上传它们。迁移 `021` 增加了数据库检查(`blobs_sha256_hex`),使没有 64 位十六进制 sha256 的 blob 记录无法再被写入；它不会扫描已有的行，因此修复仍能替换它们。
> - 请把第一个模块的源码视为已泄漏给该实例上所有能读取任意 Go 仓库的用户，并轮换其中任何敏感内容。

迁移 `016` 在首次启动时自动运行(新增 `repositories.presign_downloads` 和 `presigned_uploads` 表)。默认行为不变：在你选择启用预签名 URL 之前，下载仍经由服务端流式传输([存储](../operations/storage.md#预签名-url))。

迁移 `017` 和 `018` 在首次启动时运行：`017` 为仓库表和每种格式的软件包表增加软删除列(`deleted_at`、`deleted_by`),并增加按仓库的 `trash_retention_days` 和 `immutable_releases` 设置；`018` 把这些表的唯一性约束改为针对存活行的部分唯一索引。两者都不重写表数据；锁相关的说明见下表。行为变化：

- **镜像基础。** 运行时镜像现在是无 shell 的加固基础镜像(`dhi.io/static`,Debian 13):没有 `sh`、`wget`、`nc` 或 `apk`。它仍以 uid/gid 10001 运行，二进制位于 `/app/openartifact`;健康检查是 `openartifact -healthcheck`(对 `127.0.0.1:<configured port>/health` 发起 `GET`,返回 200 时退出码为 0)。
- **调试和自定义 CA。** 参见[操作无 shell 镜像](installation.md#操作无-shell-的镜像)。
- **trivy / grype。** `trivy` 和 `grype` 漏洞扫描器后端需要这些静态二进制文件；参见[扫描器设置](../security/scanner-setup.md)(Docker 构建参数 `SCANNERS` 会打包它们),或使用默认的 `osv` 扫描器。
- **Helm chart。** `<= 0.1.4` 的 chart 会运行一个等待数据库的 init container,它需要来自本镜像的 `sh` 和 `nc`,在新镜像下会失败。请升级 chart,或设置 `database.waitForDatabase=false`:服务端现在自己等待，在 `DB_CONNECT_TIMEOUT`(`database.connectTimeout`,默认 `60s`,`0` 表示立即失败)期间以带上限的退避重试首次数据库连接。
- **数据库启动。** 新增 `DB_CONNECT_TIMEOUT` / `database.connectTimeout`:服务端在这段时间内重试首次数据库连接(每次等待都以 info 级别记录),而不是立刻退出。
- **安全(Go)。** 只有当 Go module zip 的 blob 具有真实 sha256 时才提供(`404` 否则),并且每次 blob upsert(所有格式)都会拒绝不是 64 个小写十六进制字符的 sha256。0.4.1 及更早版本发布的版本会在启动时自动修复，或用 `openartifact -repair-gomod` 修复；参见上面的安全说明。
- **配置。** `database.options` 和 `storage.options` 现在有环境变量覆盖项 `DB_OPTIONS` 和 `STORAGE_OPTIONS`(以逗号分隔的 `key=value` 对，合并覆盖 YAML);`STORAGE_TYPE` 已列在 `.env.example` 中。
- **安全(登录)。** 登录失败锁定现在按(用户名、客户端 IP)而不是按用户名，因此攻击者再也无法从其他地址把真实用户锁在外面。
- **Docker。** 推送配置或层 blob 未存储在仓库中的 manifest 现在会以 `400 MANIFEST_BLOB_UNKNOWN` 失败，而不是存储一个无法拉取的 manifest。
- **Docker。**
  - blob 可见性现在按镜像划分：一个镜像只能 `GET`/`HEAD`/`DELETE`、从之挂载或在 manifest 中引用那些推送到它、挂载进它或由它的某个 manifest 引用的 blob,因此限定到单个镜像的 RBAC `path_pattern` 再也无法触达同一仓库中其他镜像的层。
  - 迁移 `022` 新增 `docker_blob_images` 和 `docker_blobs.size_bytes`,并通过引用它们的 manifest 关联已有 blob;manifest 尚未建索引的镜像保留对仓库已有 blob 的访问，直到 registry GC 为它们建好索引。
  - 推送与仓库中同级镜像共享层的镜像时，客户端会重新发送这些层一次(或用 `from=` 挂载它们)。
  - blob 响应使用校验后的 size 和 `Content-Type: application/octet-stream`。
- **安全(存储)。** 每个 blob 存储(filesystem、S3/GCS、Azure、OCI)现在都会在校验对象可见之前，把拿到的 `sha256` 与流式传输的字节比对，并拒绝不匹配；已存在的对象永远不会被覆盖。Docker 上传会话是串行化的，因此与完成时的 `PUT` 竞争的 `PATCH` 再也无法改变已存储的字节。
- **Docker。** 共享的 `blobs` 行保留第一个写入者的 `media_type`,并纠正记录为 `0` 的 size;Go `.mod` 和 Cargo blob 记录其真实 size。manifest 推送会在 registry GC 锁下重新检查其 blob。
- **API。** `GET .../packages/{id}/delta` 现在也能找到 deb 源码包，并且不再扫描整个仓库。MCP `list_ai_analyses` 遵循 `license_concern`;MCP `search_artifacts` 和 REST 搜索用一次权限查询解析可读仓库。移除捆绑包条目与封存之间的竞争现在安全(已封存时返回 `409`)。OpenAPI 规范记录了 deb/rpm 上传、删除、comps 和 delta 路由，并更正了 schema。
- **配置。** 新增可选启用的键 `storage.presignDownloads`、`presignMinSize`、`presignEndpoint`、`presignUploadTtl`、`presignMaxPendingUploads`(默认每用户 20 个未完成上传，`0` = 不限制；环境变量 `STORAGE_PRESIGN_*`)。`presignTtl`(`STORAGE_S3_PRESIGN_TTL`)现在生效：它是预签名下载 URL 的有效期，被钳制在 1 分钟 - 1 小时之间。负的 `presignMinSize` 会导致启动失败。
- **下载。** 开启 `presignDownloads` 时(s3 和 gcs 后端),所有格式的 blob 下载都以 `307` 和一个预签名 URL 响应；元数据仍流式传输。按仓库覆盖项 `presign_downloads`(`true`、`false`、`null` 表示继承)在仓库 API 和仓库设置标签页中提供。
- **API。** 新增 `POST /api/v1/repositories/{name}/uploads` 和 `POST /api/v1/repositories/{name}/uploads/{id}/complete`,用于预签名的原始上传(s3 和 gcs 后端；其他后端返回 `501`)。RBAC 把它们视为仓库写入；只有创建者或管理员能完成上传，且 `complete` 是幂等的。
- **CLI。** `oa artifact upload --presigned` 把原始文件直接上传到对象存储；服务端随后读回它来校验 sha256。
- **指标。** 新增计数器 `openartifact_blob_downloads_total{mode,reason}`。
- **注意事项。** 当 `endpoint` 是客户端无法访问的集群内部地址时，请设置 `presignEndpoint`。客户端必须能直接访问对象存储主机。对象存储会用 `Content-Disposition: attachment; filename="..."` 响应。ivy 和 sbt 客户端不会跨 scheme 跟随重定向：除非存储使用相同 scheme,否则请在这些仓库上把 `presign_downloads` 设为 `false`。有 worker 会移除被放弃的预签名上传暂存对象；建议再加一条存储桶生命周期规则，让 `staging/` 前缀在 1-2 天后过期，作为纵深防御。
- **SSO(SAML)。** IdP 元数据 URL 经由出站地址检查获取(上限 1 MiB,超时 10 s)。位于私有或回环地址的元数据 URL 需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。
- **SSO(SAML)。** 超过 1000 个 XML 元素(大型用户组列表)的已签名响应或断言重新被接受；SAML 现在使用 crewjam/saml 的 `openartifact/saml` fork。
- **迁移锁。** `017` 在一个短事务中运行：对 `repositories` 和 17 张按格式的软件包表做仅改元数据的 `ADD COLUMN`,并把 `audit_logs` 的 action 约束以 `NOT VALID` 形式重建(不扫表；新 action 立即被接受)。无论表多大，它都只在那一个瞬间持有 `ACCESS EXCLUSIVE` 锁；若 10 s 内拿不到锁就放弃(回滚；下次启动重试),而不是让每个查询都排队在一个长事务(例如备份)之后。
- **迁移索引构建。**
  - `018` 不在事务中运行。
  - 对每张表，它用 `CREATE INDEX CONCURRENTLY` 构建存活行唯一索引和 `idx_<table>_deleted` 索引(读写继续；耗时与表大小成正比，空库上是瞬时的),然后删除旧的唯一约束(瞬间的 `ACCESS EXCLUSIVE` 锁，10 s 后放弃并在下次启动时重试)。
  - 每一步都强制唯一性。
  - 最后执行 `VALIDATE CONSTRAINT chk_audit_action`,它在 `SHARE UPDATE EXCLUSIVE` 下扫描 `audit_logs`,且不阻塞插入。
  - 服务端只有在迁移完成后才开始处理请求(其他副本等待迁移锁),因此在非常大的数据库上，请在滚动发布之前先运行 `./openartifact -migrate`([单独运行迁移](#与发布分开执行迁移))。
  - 被中断或失败的 `018` 可以安全重跑：被取消的构建留下的无效索引会被删除并重建，已完成的步骤会跳过。
  - 长事务(正在运行的 `pg_dump`)会拖延 `CREATE INDEX CONCURRENTLY`;请把升级安排在备份窗口之外。
- **滚动升级。** 在新版本迁移之前停止旧副本。一旦 `018` 删除了旧的唯一约束，旧版本的 upsert(不带 `WHERE deleted_at IS NULL` 谓词的 `ON CONFLICT (...)` 在 raw、maven、nuget、docker manifest 和 docker tag 上会以 SQLSTATE `42P10` 失败，并且旧二进制不会隐藏已进回收站的行。在 `017` 和 `018` 之间旧约束仍然有效，因此旧版本仍可工作。
- **删除。** 默认是软删除。删除制品、版本、标签或仓库会把它移入[回收站](../operations/trash.md)保留 7 天(`OPENARTIFACT_TRASH_RETENTION` / `trash.retentionDays`),而不是直接销毁；之后由后台清除任务移除它(`OPENARTIFACT_TRASH_PURGE_INTERVAL`,默认 `15m`)。设 `OPENARTIFACT_TRASH_RETENTION=0` 可恢复以前的立即删除行为，也可按仓库设置 `trash_retention_days`。
- **删除仓库。** `DELETE /api/v1/repository/{name}` 需要确认：`?confirm=<name>` 或 JSON 请求体 `{"confirm":"<name>"}`,否则返回 `400 confirmation_required`。CLI 使用 `oa repo delete <name> --confirm <name>`(在终端上会提示，非终端且没有 `--confirm` 时失败)。请更新删除仓库的脚本。
- **API。** 新增端点 `GET /api/v1/trash`、`GET /api/v1/repositories/{name}/trash`、恢复(`POST .../restore`)和清除(`DELETE /api/v1/trash/{kind}/{id}`);仓库的创建/更新/读取新增 `trash_retention_days` 和 `immutable_releases`。
- **不可变发布版本。** 新增按仓库的 `immutable_releases` 选项(默认关闭):删除或覆盖已发布的版本会返回 `409`,除非管理员传入 `?force=true`。清理策略永远不会移除这类仓库的已发布版本。
- **Webhook 和审计。** 新增事件 `artifact.restored`、`artifact.purged`、`repository.restored`、`repository.purged`。软删除也会触发 `artifact.deleted` 和 `repository.deleted`。请检查那些把 `*.deleted` 当作"字节已消失"的 Webhook 订阅。
- **配额。** 软删除的字节仍计入仓库配额(配额对账也会计入它们),直到该项被清除。
- **仓库名。** 回收站中仓库的名字仍被占用：用它创建仓库会返回 `409`,直到旧仓库被清除或恢复。
- **存储。** 进回收站的项的 blob 会被保留；只有清除 worker 运行时磁盘占用才会下降。[Docker GC](../formats/docker.md#垃圾回收)不会回收已进回收站的 manifest。
- **备份。** 回收站中的项不包含在备份里(备份只保存存活数据)。
- **仓库名。** 创建名为 `new`、`settings`、`trash`、`raw`、`maven`、`sbt` 或 `ivy`(不区分大小写)的仓库会返回 `400 validation_failed`:它们与 Web UI 路由和隔离的格式 URL 命名空间冲突。已存在的这些名字的仓库不受影响(参见[仓库](../repositories/hosted-proxy-group.md))。
- **Web UI。**
  - 深链接(刷新、书签、新标签页)现在对名称含 `/` 的软件包页面(scoped npm、docker、go modules)以及 `/repos/<name>/settings` 生效(打开仓库的配置标签页)。
  - 软件包的"属性"标签页显示已存储的属性。
  - 软件包页面和安全扫描选择器在服务端查找软件包，而不是最多加载 2000 行。
  - 行删除和批量删除按钮只在 deb 和 rpm 仓库中出现(这两个是服务端能按 id 删除的格式)。"清空回收站"会显示并提供该仓库的完整回收站条目数，不受类型筛选影响。
  - 不再使用的"通知"设置页已被移除。
- **API。** `GET /api/v1/repositories/{name}/packages` 在 `format` 之外还接受 `package_name`(精确匹配列出的名称)。
- **CLI。** `oa webhook create` 和 `oa webhook repo create` 不再接受 `--secret`(在 `ps` 中可见);请使用 `--secret-file FILE`(用 `-` 表示 stdin)或 `OA_WEBHOOK_SECRET`。`oa auth logout --revoke --username U --password-stdin` 也会吊销已保存的服务端令牌。损坏的 `config.json` 不再阻塞 `oa auth login`、`help` 和 `version`。`oa import` 会续传没有源 SHA-256 的资产(退回到 SHA-1,再退回到 size)。
- **CLI。** 新增 `oa trash list|restore|purge`;`oa repo create|update` 接受 `--trash-retention-days` 和 `--immutable-releases`。
- **安全(代理)。** `X-Forwarded-For` 从右向左读取，第一个不在 `trustedProxies` 中的跳点就是客户端 IP(以前：最左边的条目，客户端可以伪造)。速率限制、IP 允许列表、登录限流和审计现在看到真实客户端。`X-Real-IP` 只有在它自身不是受信任代理时才被采用。
- **安全(IP 允许列表)。** `ipAllowlist` 既接受裸 IP 也接受 CIDR,无法解析的条目现在会导致启动失败，而不是静默禁用允许列表。
- **安全(raw/制品下载)。** 所有 `/repos/...` 响应都带有 `Content-Security-Policy: sandbox; default-src 'none'`,HTML、SVG、XML 及其他会被主动渲染的类型以 `Content-Disposition: attachment` 提供(修复存储型 XSS)。浏览器会下载这类文件而不是渲染它们。
- **安全(用户)。** 非管理员再也无法修改自己的 `email`(`PATCH /api/v1/users/{id}` 返回 `403`);管理员仍可以。这堵住了预先占用受害者地址以便被 SSO `link_by_email` 关联的做法。
- **安全(CSRF)。** 携带 `Sec-Fetch-Site: cross-site/same-site` 或外部 `Origin` 的 Basic-token 请求现在和会话请求一样需要 CSRF 令牌。CLI 客户端不受影响。
- **会话。** 会话和 CSRF cookie 的 `Max-Age` 是会话的绝对有效期(30 天)而不是 24 小时的空闲窗口，因此对活跃用户的滑动过期能正常工作。
- **审计。** `PATCH` 请求像 POST/PUT/DELETE 一样被审计。
- **SSO。** 用户名已存在的新 SSO 用户会得到一个带后缀的用户名(`alice-1a2b3c`),而不是永久性的 500。OIDC discovery、JWKS 和令牌请求现在都经过出站地址检查；位于私有地址的 IdP 需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。`POST /api/v1/admin/sso-providers/{slug}/test` 返回固定的失败消息(详情在服务端日志中)。
- **SSRF。** 云元数据地址 `168.63.129.16` 和 `100.100.100.200`,以及 `0.0.0.0/8`,始终被阻止，即使设置了 `ALLOW_PRIVATE_UPSTREAMS`。
- **Webhook。** 已禁用 Webhook 的排队中与重试中的投递会被丢弃(标记为 `failed`)而不是发送；`webhook.test` 不受影响。
- **缓存。** Delta 下载(`.../packages/{id}/delta`)是 `Cache-Control: private, no-cache`,除非是对公开仓库的匿名读取。
- **Docker 登录。** `GET /v2/`(`docker login` 背后的 registry ping)现在对任何已认证用户都成功，包括权限只限定到具体仓库的用户(以前是 `403`)。对匿名调用方仍为 `401`。(AUTH-2)
- **Docker 标签。** `GET /v2/<name>/tags/list` 支持分页：`n`(默认 100,最多 1000)和 `last`,还有更多标签时带 `Link: <...>; rel="next"` 响应头。跟随 `Link` 的客户端(docker、skopeo、crane)看不到变化；直接读取原始 JSON 的脚本现在每次调用最多得到 100 个标签。非法的 `n` 返回 `400 PAGINATION_NUMBER_INVALID`。(FMTA-2)
- **Docker 上传。** 超过 4 MiB 的 manifest `PUT` 请求体以 `413 SIZE_INVALID` 拒绝。分块 `PATCH`/`PUT` 现在会根据记录的 offset 校验暂存文件，而不是追加到游离的字节上。(FMTA-13、FMTA-11)
- **Docker 上传清扫。** 被放弃的 blob 上传会话及其暂存文件在 `workers.dockerUploadTtl`(`OPENARTIFACT_DOCKER_UPLOAD_TTL`,默认 `24h`,`0` 表示禁用)之后被移除；暂存目录为 `workers.dockerUploadDir`(`OPENARTIFACT_DOCKER_UPLOAD_DIR`,默认 `/tmp/openartifact/docker-uploads`)。(FMTA-12)
- **npm。** `npm deprecate` 现在可用：只更改已有版本上 `deprecated` 的发布请求会更新已存储的版本(空消息表示取消废弃)。dist-tag 变更会立即刷新 packument 的 ETag,超过 1 KiB 的 dist-tag `PUT` 请求体被拒绝。(FMTA-3、FMTA-4、FMTA-13)
- **npm。** 在 npm 仓库中，名为 `charts`、`index.yaml`、`config.json` 或 `public.key` 的软件包重新可访问(它们以前被 helm、cargo、rpm 和 deb 路由遮蔽)。(FMTA-14)
- **Maven。** `foo-1.0-SNAPSHOT.<ext>` 和 `foo-1.0-SNAPSHOT-<classifier>.<ext>` 解析到该确切文件的最新构建(以前可能返回错误的 classifier 或扩展名)。`HEAD` 现在的响应与 `GET` 一致：snapshot 名称、元数据、校验和、隔离状态和真实的 `Content-Length`。(FMTA-5、FMTA-6)
- **PyPI。** 软件包名使用完整的 PEP 503 规范化(连续的 `-_.` 折叠为一个 `-`);名称为空、版本为空，或文件名不属于所声明的名称和版本的上传返回 `400`。文件按文件名解析，多个软件包共用同一个文件名时删除返回 `409`。旧版本存储的含连续 `-` 的行仍可访问。(FMTA-7、FMTA-8、FMTA-9)
- **Raw。** 列出目录(`GET /repos/<repo>/dir/`)只返回 `dir/` 下的路径，不再返回 `dir-old/` 这样的同级路径。(FMTA-10)
- **存储(Azure)。** blob 上传会为发送的每个 `x-ms-*` 头签名：元数据(例如 `repo_id`、`content-type`)不再导致 `403 AuthenticationFailed`,元数据名会被规范化为 Azure 标识符(`content-type` 变成 `content_type`),空 blob 也能上传。Azure 上的代理缓存和 rpm/deb 元数据现在可用。(STOR-2)
- **存储(filesystem)。** 启动时会移除存储目录中因上传崩溃而留下的、超过 1 小时的 `blob-upload-*.tmp` 文件。(STOR-11)
- **代理仓库。** 一个代理仓库最多保留 10 000 条存活的负(404)缓存条目；更多缺失路径不做负缓存(每次都重新从上游获取)。(STOR-10)
- **运维。** 认证缓存(`DB_AUTH_CACHE_TTL_MS`)可能在其他副本上继续提供已进回收站的仓库，持续到 TTL 为止；已在[回收站](../operations/trash.md#多个副本与认证缓存)中记录。
- **上传。** Helm chart 和 npm tarball 扫描在解压数据达到 1 GiB 后停止。(FMTA-13)
- **备份。** S3 和 Azure 存储的 `full` 备份现在包含 blob(以前 S3 列表返回的是对象键，所以归档里没有任何内容);OCI 后端无法枚举 blob,因此在它上面做 `full` 备份现在会显式失败。Go module 仓库和组合仓库的成员现在也包含在备份中，恢复时会重新生成 rpm、deb 和 maven 元数据。表导出或归档写入失败现在会让备份任务失败，而不是产出一个不完整的归档。
- **存储。** Azure 和 OCI blob 后端不再在 30 s 后切断传输(大型 blob);dial、TLS 和响应头超时仍然生效。孤儿 blob 扫描改为分窗口且基于游标。被重新生成替换掉的，或因仓库被删除或清除而遗留的 Maven `maven-metadata.xml` blob 现在会被释放。
- **清理策略。** 移除了 rpm 或 deb 软件包的一次策略运行现在会刷新该仓库的 repodata 或 `dists/` 索引；后台 worker 在某一轮中出现 panic 后不再停止，而是继续运行。
- **代理缓存。** 以关闭连接界定结尾的上游响应(没有 `Content-Length`,也不是分块传输)若对应不可变文件，则用仓库的 TTL 缓存，而不是永久缓存。
- **预签名上传。** 未完成上传上限(`presignMaxPendingUploads`)现在被原子地强制执行；完成一个已过期的上传不再会在另一次 complete 仍在校验它时删除其暂存对象(改为返回 `409`)。
- **组合仓库与列表。** 优先级相同的组合仓库成员以稳定顺序解析；更新仓库连同它的 `member_repos` 是一个事务。仓库、捆绑包和策略列表都有稳定的平局排序依据。
- **配置。** 新增 `workers.webhookDeliveryRetentionDays`(`OPENARTIFACT_WEBHOOK_DELIVERY_RETENTION_DAYS`,默认 30,`0` 表示全部保留):早于该时间的已结束 Webhook 投递每小时清理一次。迁移 `020` 新增 `webhook_deliveries` 索引(并发构建)。
- **Cargo。** 下载已撤回的版本现在返回 `200` 和 `.crate`,而不是 `410`:撤回只在索引中设置 `"yanked": true`,因此锁定该版本的 lockfile 仍能继续构建([Cargo](../formats/cargo.md#yank-与-unyank))。
- **Cargo。** crate 名称按不区分大小写匹配(索引、下载、撤回、取消撤回),因为 cargo 在 URL 中把它们转成小写。发布一个与已有 crate 仅大小写不同的名称返回 `409`。
- **Cargo。** `GET /api/v1/crates` 每个 crate 返回一个条目(最高的未撤回稳定 `max_version`,求和的 `downloads`),`meta.total` 统计匹配的 crate 数，而不是返回的条目数。
- **Cargo。** 私有仓库的 `config.json` 带有 `"auth-required": true`,并且现在也在 `/index/config.json` 提供，那是 cargo 查找它的位置。以前，`cargo` 无法从 sparse index URL 读取它。
- **Cargo。** 发布会校验 `name`(字母、数字、`-`、`_`,最多 64 个字符，不以数字或 `-` 开头)和 `vers`(完整的 SemVer 2.0,最多 100 个字符),不合法返回 `400`;已存在的版本返回 `409`(以前是 `500`),在读取 crate 正文之前就判定。声明的 crate 长度不再被预先分配。
- **Go modules。** `@v/list` 和 `@latest` 按 SemVer 优先级而不是字符串排序版本(`v1.10.0` 高于 `v1.9.0`);`@latest` 是最高的正式版，只有在没有正式版时才退回最高的预发布版([Go modules](../formats/go.md#版本排序))。
- **Go modules。** URL 中的版本像模块路径一样做大小写解码(`!r!c` = `RC`),上传和每次 GET 都如此；版本以明文形式存储和列出。早先以编码形式存储的行(版本含大写字母)在重新上传之前无法访问。
- **Go modules。** 上传要求版本是规范形式(`vMAJOR.MINOR.PATCH[-pre][+incompatible]`),zip 中的模块 `go.mod` 位于 `<module>@<version>/go.mod`(与 `go mod` 和 `golang.org/x/mod/zip` 产出的一致),且 `module` 行等于 URL 中的模块路径，否则返回 `400`。`go.mod` 位于缩短前缀下，或 module 行写了其他模块的 zip 不再被接受。
- **Go modules。** 每个模块版本现在保留自己的 zip。本版本之前的上传在存储 zip 的 blob 时不带其摘要，所以一个实例上所有 zip 都解析到第一个上传的 zip,`go get` 其他任何版本都会以 `unexpected file` 失败。这些版本无法从已存储的行修复：请重新上传它们(删除旧版本，或使用新的版本号)。
- **GPG 签名。**
  - `Release.gpg`(Debian)和 `repodata/repomd.xml.asc`(RPM)以前被 armored 了两次，因此 `gpgv`、`gpg --verify` 和 dnf `repo_gpgcheck=1` 会拒绝它们(apt 只能通过 `InRelease` 工作);现在它们是标准的 ASCII-armored 分离签名。
  - 迁移 `019` 会标记每个 RPM 仓库在启动时重新生成，这会重写 `repomd.xml.asc`;Debian 仓库会在其索引下次重新生成时(任何上传或删除)得到有效的 `Release.gpg`。
  - `repo_gpgcheck=0` 和 `[trusted=yes]` 这两个变通做法可以去掉([RPM](../formats/rpm.md#签名)、[Debian](../formats/debian.md#签名))。
- **RPM。** `primary.xml` 现在携带每个软件包真实的已安装大小和归档大小(以前是 `0`);早先存储的软件包会在启动时重新生成期间从存储重新读取，这也会纠正 `installed_size` 和 `archive_size` 列。
- **RPM 上传。** 头部有上限：超过 65535 个索引条目或依赖列表超过 100000 个条目返回 `400 invalid rpm package`,文件列表超过 100000 个文件或 16 MiB 路径字符串则被截断存储(`filelists.xml` 列出前缀),而不是耗尽内存([RPM](../formats/rpm.md#发布))。
- **RubyGems push。** `metadata.gz` 是嵌套超过 64 层的 Marshal 流的 gem 不再让服务端崩溃(致命的栈溢出);它被当作无法解析的元数据处理([RubyGems](../formats/rubygems.md#推送校验))。
- **Debian 元数据。** 重新生成只在每个 blob 的锁下重新检查没有任何仓库的元数据和没有任何软件包引用被取代的索引 blob 之后才删除它，并重新存储被并发重新生成删除的任何 blob,因此多个仓库共享的相同索引不再变成没有对象的行(`apt update` 返回 HTTP 500)。
- **NuGet restore。** `GET /v3/package/<id>/index.json`(PackageBaseAddress 版本列表)现在被提供，某个版本的 `.nuspec` 可在 `/v3/package/<id>/<version>/<id>.nuspec` 下载。以前，`dotnet restore` 无法从该 feed 解析任何软件包([NuGet](../formats/nuget.md#服务索引))。
- **NuGet 版本。** 版本以 NuGet 规范化的小写形式存储、列出和匹配(`1.0.0.0` 和 `1.0` 都是 `1.0.0`,`2.0-Beta+abc` 是 `2.0.0-beta`);URL 接受任意写法。版本号非法的 nuspec 返回 `400 invalid package`。迁移 `019` 重写已存储的版本。如果某个存活行的规范化形式已被同一软件包的另一存活版本占用，它保留旧写法(多个规范化后相同的版本中除最旧的那个之外也如此),并且在规范化 URL 上不可访问：请删除它或再次推送([NuGet](../formats/nuget.md#版本))。
- **NuGet push。** 推送已存在的 id 和版本返回 `409`(以前是 `201`,同时已存储的软件包保留旧内容，新 blob 留在存储中无人引用);`dotnet nuget push --skip-duplicate` 会跳过它。请先删除该版本再重新发布。
- **NuGet registration。** registration 页携带 `@id`、`lower` 和 `upper`,条目携带 `@id` 和 `catalogEntry.@id`、`catalogEntry.listed` 和 `published`;版本按 SemVer 而不是按上传时间排序；新增叶子路由 `GET /v3/registration/<id>/<version>.json`。
- **NuGet 搜索。** `/v3/query` 每个软件包返回一个条目，带 `versions` 数组(`@id`、`version`、`downloads`)、最新的稳定版(否则是最高的预发布版)作为 `version`,以及求和的 `totalDownloads`;`totalHits`、`skip` 和 `take` 统计软件包，不统计版本。条目中不再有 `packageUrl` 字段。自动补全每个 id 只列一次。
- **Conda 名称。** 名称含 `-` 的软件包(`scikit-learn-1.0-py39_0.tar.bz2`)在上传、下载和删除时从右侧解析(build = 最后一段，version = 它前面那段，name = 其余部分);以前在前两个连字符处切分，存储为名称 `scikit`、版本 `learn`。迁移 `019` 重新切分以那种方式存储的行，因此它们以真实名称出现，并以 repodata 一直列出的文件名下载([Conda](../formats/conda.md#发布))。
- **Conda `.conda`。** `.conda` 文件列在 `packages.conda` 下，并以自己的名称提供(以前在 `packages` 下被标为 `.tar.bz2`,conda 无法解包);同一个 build 的 `.tar.bz2` 和 `.conda` 可以同时上传。在 `019` 之前存储的行全是 `.tar.bz2`,包括以 `.conda` 名称上传的文件：请删除并重新上传它们。上传已存在的文件返回 `409`(以前是 `500`)。
- **Conda repodata。** 条目携带 `build_number`、`subdir`、`md5`、`timestamp`、真实的 `depends`,以及当软件包声明时在 `info/index.json` 中读到的 `constrains`、`license`、`license_family`、`noarch`、`arch`、`platform`、`features` 和 `track_features`。在 `019` 之前存储的软件包保持空的 `depends`、build number `0`,且没有 `md5` 或 `timestamp`,直到重新上传，因此 conda 无法解析它们的依赖([Conda](../formats/conda.md#repodatajson))。
- **Conda 上传。** 为许可证策略读取 `info/index.json` 是有上限的：解压后的归档最多 256 MiB,且最多 100000 个归档条目，因此解压炸弹无法耗尽 CPU 或内存。索引超出该范围，或无法读取的软件包，会被接受但不带许可证、依赖和时间戳。
- **迁移 `019`(nuget、conda)。**
  - 一个短事务：对 `conda_packages` 做仅改元数据的 `ADD COLUMN`(`extension`、`build_number`、`md5`、`timestamp_ms`、`index_extra`),对 `nuget_packages.version` 和名称带连字符的 `conda_packages` 行做有界 `UPDATE`,以及一个 `NOT VALID` 的 extension 检查。
  - 无事务部分 `019_formats_b_indexes` 先用 `CREATE INDEX CONCURRENTLY` 构建 `conda_packages` 新的存活行唯一索引(现在包含 `extension`),再删除 `conda_packages_live_coords_key`,然后校验该检查。
  - 旧版本对 `conda_packages` 的 `ON CONFLICT` upsert 在 `019` 之后会失败：请先停止旧副本。
- **Conan 上传。** 一个 recipe revision 和一个 package revision 的每个文件都以自己的名称存储(`conanfile.py`、`conan_export.tgz`、`conan_sources.tgz`、`conanmanifest.txt`、`conan_package.tgz`、`conaninfo.txt` 等)。以前，recipe 的第二个文件会撞上唯一约束，`conan upload` 以 `500` 失败。下载以真实大小提供 URL 中指定的文件，文件列表报告真实大小，URL 中的 recipe 和 package revision 被遵循，而不是被折叠为 revision `0`([Conan](../formats/conan.md))。
- **Conan 协议。** 新增端点：`GET /v1/ping` 和 `/v2/ping`(`X-Conan-Server-Capabilities: revisions`)、`users/authenticate` 和 `users/check_credentials`、recipe 和 package 的 `.../latest` 和 `.../revisions`、文件 URL 上的 `HEAD`,以及针对一个 recipe、一个 recipe revision、一个 revision 的 packages 和一个 package revision 的 `DELETE` 形式(全部返回 `200`)。一旦某个 revision 的 `conanmanifest.txt` 已存储，它就会被列出，而 package 上传需要其 recipe revision 已发布(否则返回 `404`)。
- **Conan 覆盖。** 再次上传相同字节是幂等的 `201`;不同字节会替换文件。开启 `immutable_releases` 时，对已有文件的不同上传和任何删除都返回 `409`(每个 Conan 版本都是发布)。
- **Conan 数据。** 迁移 `019` 为 `conan_packages` 新增 `package_id`、`package_revision` 和 `filename`。更早版本存储的软件包没有文件名，不会提供给 Conan 客户端：请用 `conan upload "*" -r REPO --confirm` 重新上传它们。它们仍留在 UI 列表中，可用 `DELETE /v2/conans/<name>/<version>/<user>/<channel>` 移除。UI 列表和搜索每个 recipe revision 显示一个条目，开启回收站时，每个被删除的文件都是独立的回收站条目。
- **迁移 `019`(conan)。** 在短事务内对 `conan_packages` 做仅改元数据的 `ADD COLUMN`(常量默认值，不重写)。无事务部分先用 `CREATE INDEX CONCURRENTLY` 构建新的按文件存活行唯一索引，再删除 `conan_packages_live_coords_key`，因此唯一性始终成立。旧版本在新 schema 上仍像以前一样工作(它的行得到空文件名)。
- **ivy 和 sbt 探测。** 对文件的 `HEAD` 会得到响应(状态、`Content-Length`,无正文);以前是 `405`,因此那些在获取前先用 `HEAD` 探测的解析器无法看到该文件。
- **ivy 和 sbt 发布。** 发布已存在的文件会替换它(相同字节：幂等的 `201`),而不是以 `500` 失败。开启 `immutable_releases` 时，对发布版本的不同上传返回 `409`;`-SNAPSHOT` 版本保持可变。
- **ivy 和 sbt 布局。** 带多段 group 的 Maven 风格路径(`com/example/lib/1.0/lib-1.0.jar`)存储为 group `com.example`、module `lib`、version `1.0`(以前切分为 org `com`、module `example`、revision `lib`,因此不可变发布检查看到的是错误的版本)。带点号的第一个段(`com.example/...`)是同一个 group。早先按错误切分坐标发布的文件仍可在其 URL 上提供和删除；请重新发布它们以移动到正确的坐标([Ivy 和 sbt](../formats/ivy-sbt.md#路径与布局))。
- **PyPI。** `/pypi/<pkg>/json` 中的 `info.version` 是按 PEP 440 排序的最高版本，而不是按字符串排序(`10.0.0` 高于 `9.0.0`)。
- **Raw。** 对 `immutable_releases` 仓库同一路径的并发首次上传：失败者现在得到 `409`,而不是静默覆盖。
- **Cargo。** 私有仓库的 `401` 携带 `WWW-Authenticate: Cargo login_url="<baseUrl>/login"`,因此 cargo 会为索引和下载发送其令牌。
- **RubyGems。** `gem yank --platform` 只撤回该平台；查询为空或为 `*` 的 `/api/v1/search` 列出所有 gem(上限 1000)。
- **Debian。** pool 下载接受百分号编码的文件名(`libstdc%2b%2b6_...deb`)。
- **RPM。** `primary.xml` 的 `<time file=>` 是上传时间(`build=` 仍是 RPM 构建时间),`<location href>` 是百分号编码的。对已存储的 N-V-R.A 上传另一个 epoch(相同文件名)会以 `409` 拒绝。

刻意没有 `OPENARTIFACT_REPO_DELETE_DELAY`:回收站窗口就是删除延迟。

### 0.4.1

**升级前必须做的事**

- 如果你的 AI 端点位于私有或回环地址(例如本地 Ollama),请设置 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。

安全修复；没有迁移。行为变化：

- **AI 分析。** 位于私有或回环地址的端点(例如本地 Ollama)需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。
- **Cargo 发布。** 声明的元数据超过 1 MiB 或 crate 超过 128 MiB 以 413 拒绝。
- **SSO。** 登录重定向只接受同源的相对路径；OIDC state 和会话 cookie 在 TLS 或 https 基础 URL 下是 `Secure`。
- **组合仓库。** 成员内容以 `X-Content-Type-Options: nosniff` 提供，默认 `application/octet-stream`。

### 0.4.0

**你必须做的事**

- 升级前检查已配置的 Webhook：现在投递会真正发生。
- 更新那些写入组合仓库（现在返回 `405`）或使用了 `oa user create --admin` 和 `oa license delete`（已移除）的脚本。

首次启动时会运行迁移 `008`–`015`（RPM 仓库会重新生成一次元数据；首次 Docker GC 运行会回填清单引用）。行为变更：

- **Webhook。** 现在投递会真正发生（此前会静默失败）。升级前请检查已配置的 Webhook。
- **搜索 API。** `repositories` 现在是 `{name, format, description}`，按仓库名匹配；无版本的软件包仍留在 `packages` 中。
- **RPM 上传 API。** 响应字段为 snake_case 并包含 `id`。
- **组合仓库。** 写入返回 405（此前会写入第一个托管成员）。除 maven、deb、rpm 和 raw 之外的格式，其代理仓库和组合仓库在创建时会被拒绝。
- **Docker。** 镜像名可以包含 `/`；第一段路径是仓库，其余是镜像。未打标签的清单会在 24 小时后被垃圾回收（`OPENARTIFACT_DOCKER_GC_GRACE_PERIOD`）。
- **许可证。** `block` 策略会被强制执行：上传带有被拒绝的许可证会返回 403，事后检测到的许可证会隔离该制品。
- **扫描。** 扫描器失败会报告为 `failed`/`partial`，不再报告为干净的 `completed`。
- **组织。** 组织成员资格授予对组织仓库的访问权限（后来重命名为项目）。
- **审计 API。** 键集分页（`cursor`、`has_more`）；`total` 可能是估算值（`total_exact`）。
- **CLI。** `oa search --format json` 输出 `{repositories, results}`；`storage create/update` 接受 `--config-file`；`user create --admin` 和 `license delete` 已移除。
- **启动。** 失败会以状态码 1 退出（此前为 0）。
- **Web UI（回收站）。** 仓库的回收站页面不再仅限管理员：拥有仓库范围 `delete` 权限的用户可以打开它并恢复项目，拥有仓库 `manage` 权限的用户可以使用 `Empty trash`（API 早已强制执行这两点）。全局回收站页面和“清除”操作仍仅限管理员。
- **API。** `GET /api/v1/repository/{name}` 现在返回 `permissions`（`write`、`delete`、`manage`：调用方在仓库范围内的有效权限）；列表响应不返回。
- **Web UI。** 配额标签页：只配置了 `max_artifact_count` 配额的仓库会显示为已配置，并显示数量用量。共享的按钮、开关和确认对话框组件（焦点陷阱、Escape）取代了手写版本；表单控件和开关轨道使用更明显的边框（3:1 对比度）；颜色和字号来自主题令牌。

## 旧版本按格式存储的数据

有些格式改变了存储数据的方式。本节列出当仓库由更早的版本填充时该怎么做。格式页面只描述当前行为。

### Conan

- **0.13 或更早版本存储的数据。** 旧版本在修订版 `0` 下为每个 recipe 保留一条记录，无法提供 Conan 客户端上传的每一个文件。请重新上传这些 recipe：`conan upload "*" -r REPO --confirm`。
- **0.5.0 之前。** recipe 的第二个文件会失败并返回 `500`。自 0.5.0 起，每个 recipe 和每个包可以有多个文件。无需任何操作。

### Conda

- **软件包名拆分错误。** 旧版本会在前两个连字符处拆分上传的文件名，因此 `scikit-learn-1.0-py39_0.tar.bz2` 被存为名称 `scikit`、版本 `learn`。当前版本从右侧拆分。如果你仍看到这类记录，请删除并重新上传这些软件包。
- **缺少 repodata 字段。** 在读取 `info/index.json` 之前存储的软件包，其 `depends` 为空、构建号为 `0`、没有 `md5` 或 `timestamp`，并且即使是以 `.conda` 文件上传的，也会被列为 `.tar.bz2`。请删除并重新上传它们，以获得完整的 repodata 条目。

### Debian

在 0.5.0 之前，`Release.gpg` 被 ASCII 装甲了两次，只有 `InRelease` 可用。现在是标准的分离签名，会在下次重新生成仓库索引时重写。在旧仓库中触发一次上传或删除即可刷新它。

### Docker

- **按镜像建立的 Blob 链接。** 在按镜像链接出现之前就存在的 blob，对其清单引用了它们的镜像仍然可见。尚无任何清单引用的 blob，在其仓库中的某个镜像认领它之前，对所有镜像可见。无需任何操作。
- **垃圾回收索引。** 在仓库垃圾回收功能存在之前推送、或从备份恢复的清单，会在首次运行时建立索引，这会把每个清单正文读取一次。旧的未被引用的层会在一个宽限期后变为可回收。

### Go

- **大小写编码的版本。** 以 `v1.0.0-!r!c1` 上传的大写版本，存储时带着 `!`。它现在已无法访问。请用同一 URL 重新上传；服务端会存储解码后的 `v1.0.0-RC1`。
- **存储后端 `oci`。** 0.4.1 的共享 zip 修复通过列出 blob 存储来查找游离的 zip，而 OCI 规范无法按仓库做到这一点。在 `oci` 上只能恢复共享记录的 zip。请重新上传其他受影响的版本。参见 [0.5.0](#050)。

### Ivy 和 sbt

早期版本在多段 group 下发布的文件，被存储到拆分错误的坐标下（组织 `com`、模块 `example` 等等）。它们仍能通过旧 URL 的 `GET` 和 `HEAD` 提供，并可通过 `DELETE` 删除。请重新发布这些文件，以在正确的坐标下创建记录，然后删除旧记录。

### RPM

`primary.xml` 现在会列出每个软件包的安装后大小和归档大小。早期版本上传的软件包，会在其仓库的元数据首次重新生成时从存储中重新读取。升级后首次启动时，服务端会把仓库标记为待重新生成，因此无需重新上传。
