<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: a1692572e50343e1d0bf08f8da62e26a880640afb3262412f1a0009f720dcdf8 -->

# 备份与恢复

> 简体中文 · [English](../../operations/backup.md)

把数据库记录,以及可选的 blob,导出成一个 `.tar.gz` 归档,再把这个归档恢复到某个实例。它适合
定期快照、在存储后端之间迁移,以及重建实例。

一切都仅限管理员(否则返回 403),可从 UI(**设置 > 备份和恢复**,`/settings/backup`)、
`oa` CLI 和 REST API 使用。没有内置调度器,也没有保留策略:备份按需运行,归档一直留在备份
目录里,直到你删除它们。

备份是一次快照。要获得分钟级的恢复点,以及数据库、blob 存储或单个仓库丢失时该怎么办,见
[灾难恢复](disaster-recovery.md)和 [PostgreSQL 时间点恢复](postgres-pitr.md)。

## 制作备份

```sh
oa backup create --type full            # records and all blobs
oa backup create --type metadata-only   # records only
oa backup list
oa backup show <ID>
oa backup download <ID> backup.tar.gz
```

用 curl 做同样的事:

```sh
curl -X POST HOST/api/v1/admin/backup \
  -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
  -d '{"type":"full"}'
# 202 {"id":"<ID>","status":"pending","type":"full","created_at":"..."}

curl -H "Authorization: Bearer <TOKEN>" -o backup.tar.gz HOST/api/v1/admin/backup/<ID>/download
```

作业在后台运行(上限 24 小时)。轮询它,直到 `status` 变为 `completed`。其他取值是 `pending`、
`running` 和 `failed`;失败的作业会填上 `error_message`。下载归档并把它存到主机之外。CLI 见
[CLI](../integrations/cli.md)。

两种类型:

- `full`:记录和所有 blob。blob 通过配置的存储读取(跨[存储层级](storage-tiering.md)),所以
  它在每种后端上都可用,包括 S3、GCS、Azure 和 OCI。
- `metadata-only`:仅记录。恢复要求 blob 已经在目标存储里。

没有增量备份。其他任何 `type`(包括 `incremental`)都会以 400 被拒绝。

| 路由 | 用途 |
|---|---|
| `POST /api/v1/admin/backup` | 启动一个作业;`type` 必须是 `full` 或 `metadata-only`,否则 400 |
| `GET /api/v1/admin/backup` | 最近 100 个作业,格式为 `{"backups":[...]}` |
| `GET /api/v1/admin/backup/{id}` | 单个作业:`id`、`status`、`type`、`size_bytes`、`created_at`、`updated_at`、`started_at`、`completed_at`、`error_message` |
| `GET /api/v1/admin/backup/{id}/download` | 归档(`application/gzip`);作业为 `completed` 之前返回 400 |
| `POST /api/v1/admin/restore` | 上传一个归档,见[恢复](#恢复) |

### 定时备份

从外部调度器调用创建路由,并把归档复制到主机之外。一条 cron 项:

```sh
0 2 * * * curl -fsS -X POST HOST/api/v1/admin/backup -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" -d '{"type":"full"}'
```

使用管理员用户拥有的令牌([认证](../security/authentication.md))。备份目录里旧的
`backup_*.tar.gz` 文件由你自己清理。没有删除路由,作业行会一直留在列表里。

## 恢复

为了得到干净的结果,请恢复到一个空实例。用相同的 `OPENARTIFACT_SECRET_KEY` 和你要的 blob
后端启动目标实例([存储](storage.md)),然后上传归档:

```sh
oa backup restore backup.tar.gz
```

用 curl 做同样的事:

```sh
curl -X POST HOST/api/v1/admin/restore \
  -H "Authorization: Bearer <TOKEN>" \
  -F file=@backup.tar.gz
# 202 {"message":"restore started","filename":"backup.tar.gz"}
```

UI 的恢复对话框做同样的事,并要求输入一句确认短语。清单的 `version` 必须是 `2.0`。

响应只确认上传。恢复在后台运行(上限 24 小时),结果在服务端日志里:
`restore completed successfully`、`restore completed with failures`(带计数),或 `restore failed`。

新实例的操作步骤:

1. 按上文所述启动目标实例。
2. 上传归档,盯住日志直到它结束。
3. 登录并重建归档里没有的内容(见[不包含的内容](#不包含的内容))。重新输入 Webhook 密钥、
   单点登录客户端密钥、单点登录 `client_key` 私钥和存储凭据。
4. 启用不用客户端密钥的 SSO 提供商。`client_auth` 为 `private_key_jwt` 或 `federated` 的提供商恢复后是停用的,
   因为目标实例的签名密钥或工作负载身份与源实例不同。对每个提供商:
   - 带自己 `client_key` 的 `private_key_jwt`:重新输入私钥及其证书。如果只输入私钥,OpenArtifact 会为它创建新证书;
     请注册保存后该提供商显示的 `client_certificate`。
   - 没有 `client_key` 的 `private_key_jwt`:注册该提供商显示的 `client_certificate`。它是新实例所生成密钥的证书。
   - `federated`:确认该身份提供商确实是你想把本服务器令牌发给的对象。`federated_source: file` 时,把令牌挂载到同一个
     `federated_token_file` 路径,并让服务器能读取它。`aws_sts` 时,给服务器一个可以申请该令牌的角色。见
     [客户端身份验证](../security/sso.md#客户端身份验证)。
5. 导入签署过发布捆绑包的 GPG 密钥。在某个捆绑包的密钥出现在服务器上之前,它的清单会用新的仓库 ID
   渲染,签名无法对其校验通过。
6. 检查仓库、每种格式下载一次,并核对 blob 数量。

### 恢复会做什么

- **记录**走普通的创建路径。仓库、用户、Debian 发行版和组件、流水线、捆绑包、项目和 npm
  软件包的 ID 会重新生成,指向它们的行会被重新映射。
- **已存在的仓库名**会带一条警告被跳过,并计为失败。被跳过仓库下的行也一并跳过。
- **保留的仓库名**(会遮蔽 UI 页面或内部路由的名字)会带一条警告被跳过,就像 API 创建会被
  拒绝一样。
- **已存在的用户名**保留已有的账号。全新服务端的引导 `admin` 用户就是这种情况。它按 info
  级别记录,不算失败。该用户被归档的授权、用户组成员关系、令牌和项目成员关系也随之跳过。
- **其他任何被跳过的父行下的行**都作为失败跳过。表里的 JSON `null` 元素会被忽略。
- **blob** 会按其条目名里的 SHA-256 校验,然后写入配置的 blob 存储。大于 64 GiB 的 blob 条目
  会被拒绝。
- **软件包行**会被计数,并与清单里的 `table_counts` 比较。不一致会记入日志并计为失败,恢复因此以
  不完整结束。
- **组合仓库**会取回它们的成员,并重新映射到新的仓库 ID。
- **托管 deb、maven 和 rpm 仓库生成的元数据**(`dists/`、`maven-metadata.xml`、repodata)
  连同其他 blob 一起归档。恢复还会把它的重新生成排入队列,所以恢复后立即就能提供,稍后也会
  刷新。
- **权限目标**保留它们的名字。已经存在的目标(内置的 `admin-all` 和 `anonymous-read`)会
  保持原样,归档里的分配会挂到它上面。分配和用户组成员关系会重新映射到新的用户、用户组和
  目标 ID。
- **SSO 管理的成员关系**不会恢复。下次 SSO 登录会推导出来。
- **存储配额**:限制(大小、制品数量、警告阈值)按仓库恢复,用量计数器则从恢复的软件包重新
  统计。见[配额](../repositories/cleanup-and-quotas.md#保持计数器正确)。
- **隔离**随其制品转到新的 ID。制品不在恢复数据中的隔离会作为警告记录,并计为失败。代理仓库的缓存
  不归档;缓存文件上的隔离保留在它的缓存路径下,并在该文件再次被获取时生效。
- **已签名的发布捆绑包**保留签名,只要清单仍与捆绑包的条目相符(见操作步骤第 5 步),就按签名时的原样
  提供。旧版本制作的归档不含已签名的清单:其中的捆绑包恢复为未签名,并带一条警告。
- 带 API 密钥的 **Dependency-Track** 设置(全局或按仓库)恢复后是停用的。输入密钥并启用它们。如果服务器已持有同一 Dependency-Track URL 的全局密钥,该密钥会保留,只需启用集成即可。
- **本服务器已持有的凭据**(存储或环境变量中的 AI 密钥、全局 Dependency-Track 密钥)绝不会与归档中的另一个
  端点配对。如果 AI 端点不同,服务器保留自己的提供方和 base URL,AI 保持停用。Dependency-Track URL 相同时,归档的设置连同已存储的密钥一起生效。URL 不同的全局配置不会恢复;带自己 URL 的仓库覆盖配置恢复后是停用的,且不带该 URL。已存储但尚未投入使用的 AI 密钥(保存过 AI 设置,但从未启用或停用过 AI),只有当恢复既更改了保存它时的端点、又同时保存了 AI 启用/停用设置时才会被清除。保留 AI 端点、清除密钥、不恢复全局配置以及恢复覆盖配置时去掉其 URL,都会记录警告;同一 Dependency-Track URL 下保留已存储的密钥则不记录。
- **VEX 订阅源**在下一次同步时从头重新读取。
- **更新的版本写入的未知条目**会被忽略。
- **版本低于 2.0 的归档**,包括带 `organizations` 和 `organization_members` 的,会被拒绝,
  并提示改用 `oa import`。见[升级](../getting-started/upgrading.md#0150)。

同一时间只运行一次恢复,恢复期间不能运行备份。第二次上传会得到 `409`,恢复期间启动的备份作业
最终为 `failed`。

上传限制为 10 GiB(超过返回 413),并且在恢复开始前暂存为系统临时目录里的一个
`restore_*.tar.gz` 文件。

## 归档里有什么

| 条目 | 内容 |
|---|---|
| `<table>.jsonl` | 每张表一个 JSON 数组(尽管扩展名如此,它不是 JSON Lines) |
| `blobs/<sha256>` | 每个已存储 blob 一个条目,仅 `full` 备份 |
| `manifest.json` | 最后写入:`version`(`2.0`)、`created_at`、`type`、`table_counts`,对于 `full` 备份还有 `snapshot_at` 和 `blob_count` |

`snapshot_at` 是取数据库快照的时间点。`blob_count` 是快照列出的 blob 数量。

导出的表:

- **全局**:仓库、仓库的组合成员(保留成员顺序)、用户、用户组、令牌、SSO 提供方、存储后端
  记录、晋级流水线、发布捆绑包及其条目和晋级、项目(含其策略设置)、成员和用户组授权、
  Webhook、权限目标及其分配([RBAC](../security/rbac.md))、用户-用户组成员关系,以及存储
  配额限制。仓库保留它的项目、`trash_retention_days` 和 `immutable_releases`。
- **按格式**:Alpine(apk 软件包)、Cargo、Conan、Conda、Debian 发行版、组件和架构及 deb
  软件包;Docker(blob、manifest、标签)、Go 模块、Helm、Ivy、Maven、npm(软件包、版本、
  dist-tags)、NuGet、PyPI、raw、rpm、RubyGems、sbt 和 Terraform(模块和 provider)的记录。
- **按仓库**:清理策略、策展规则、证明的信任和附加设置、Dependency-Track 设置、SBOM、VEX 决策、
  许可证、密钥和漏洞扫描结果、AI 分析。
- **策略和服务器设置**:许可证策略、存储层级和分层策略、发布捆绑包检查、VEX 订阅源,以及 AI(不含
  API 密钥)、项目自助创建、品牌和 Dependency-Track(不含 API 密钥)的服务器设置。

列表按每页 1000 行读取,所以没有哪张表会被单条查询截断。

### 不包含的内容

- 制品属性、会话、审计日志、Webhook 投递历史、GPG 密钥(及其仓库分配)、Alpine、Nix 和 XBPS 签名
  密钥,以及 AI 提供方的 API 密钥。恢复后重新创建它们。
- 联邦对等端、它们的令牌和联邦状态,以及从对等端收到的 VEX 建议。重新设置联邦。
- Quay API 门面的仓库、机器人账号和团队。image-controller 会重新创建它们。
- 声明式配置的归属记录。重新运行 `oa apply`。
- 代理缓存,它会按需重新填充。
- 服务器推导或重新获取的数据:生成的索引、镜像的证明索引(恢复后它是空的:对每个镜像用 `POST /api/v1/repositories/{name}/attestations/reverify?subject=sha256:<DIGEST>&image=<IMAGE>` 重建,见[证明](../security/attestations.md#修改信任后重新校验))、
  漏洞、EPSS 和 KEV 订阅源、导入的 VEX 订阅源声明、依赖图、统计数据和下载时间。
- 作业队列和进行中的工作:扫描作业、待处理的上传、复制和层级迁移、Dependency-Track 推送状态。
- 项目令牌及其服务账号。重新铸造它们。
- 管理员服务账号,连同它们的令牌、权限分配和项目成员关系。重新创建它们。
- OIDC 信任策略(工作负载身份联邦)。重新创建它们。
- [回收站数据](trash.md):回收站里的仓库和软件包行。导出把它们当作不存在,所以回收站里的
  仓库连同其内容一起被跳过。制作备份之前,把你仍需要的任何东西从回收站恢复出来。blob 存储
  按原样导出,所以被回收的软件包的字节在被彻底清除之前仍然在归档里。
- 托管的 GPG 私钥。API 无法导出它们。自己保存一份已导入密钥的副本,或者生成一把新的并重新
  分发它的公钥。数据库转储(`pg_dump`)会带上它们,用 `OPENARTIFACT_SECRET_KEY` 封存,届时
  你也必须一并恢复。

### 归档里的机密

- `users` 和 `tokens` 带有密码哈希和 API 令牌哈希。把归档当作敏感数据,加密存放。
- Webhook 签名密钥被移除,所以恢复的 Webhook 没有密钥。重新设置它们。见 [Webhook](webhooks.md)。
- SSO OIDC 的 `client_secret`、`client_key` 和存储后端凭据键(任何含 secret、key、password 或 token 的)
  会被丢掉。重新输入它们。
- OpenArtifact 为 OIDC `private_key_jwt` 生成的密钥对同样不在归档里:新实例会创建自己的密钥对。使用
  `private_key_jwt` 或 `federated` 的提供商恢复后是停用的;启用之前要检查什么,见[恢复步骤](#恢复)。
- 持有私钥的服务器设置(会话签名、SAML、OIDC 客户端断言和证明密钥)以及 AI 和 Dependency-Track 的
  API 密钥不导出。
- 代理仓库的上游密码不导出,只导出地址和用户名。恢复后重新设置它。确实带上了已存储值的归档
  会在恢复时保留它;这时在目标实例上用同一个 `OPENARTIFACT_SECRET_KEY`(见
  [存储](storage.md#存储的密钥))。

### 备份失败时

任何被导出表的读取失败都会让作业失败,而不是产出一个有静默缺口的归档;`error_message` 会指出
是哪张表。下列情况也会让作业失败:

- 存储里缺少某个 blob;
- 某个 blob 的字节与其 sha256 不符;
- 归档持有的 blob 比快照列出的(`blob_count`)少。

生成的元数据(maven 的 `maven-metadata.xml`、rpm 的 `repodata`、deb 的 `dists/`)没有
`blobs` 行,所以不计入 `blob_count`;恢复时会重新生成它。blob 按 sha256 排序分页读取,所以
内存占用不随 blob 数量增长。作业被标记为 `completed` 之前,归档会先刷出并关闭。写入失败会把
作业标记为 `failed`,并删除那个不完整的文件。

## 设置

| 环境变量 | YAML 键 | 默认值 |
|---|---|---|
| `OPENARTIFACT_BACKUP_DIR` | `backup.backupDir` | `/var/lib/openartifact/backups` |
| `OPENARTIFACT_BACKUP_LEASE_TTL` | `backup.leaseTtl` | `5m` |

`leaseTtl` 必须为正数。它只在崩溃之后才有意义:死掉的备份的租约在这段时间后过期,被推迟的
blob 删除才能继续。正在运行的备份每隔该周期的三分之一续一次[租约](#无锁一致性)。

目录以 `0755` 模式创建。归档以 `0600` 写成 `backup_<jobID>.tar.gz`,先写 `.tmp` 文件再改名。

在备份目录挂载一个持久卷或绑定挂载,否则备份会随容器一起消失。compose 文件在
`/var/lib/openartifact/backups` 使用命名卷 `backups_data`,`make docker-run` 则在那里挂载
`openartifact_backups`。

compose 服务以只读根文件系统和挂载在 `/tmp` 上的 `tmpfs` 运行。恢复上传及其 blob 暂存都落在
`/tmp`,所以一次大恢复可能耗尽这个 tmpfs。大归档要把它调大。compose 凭据在
[`docker/.env.example`](../../../docker/.env.example)。

## 无锁一致性

一次备份从同一个 PostgreSQL 快照读取所有记录,所以各张表彼此一致。清单的 `snapshot_at` 是归档
对应的时间点。上传、删除和层级迁移在此期间照常运行。快照之后发生的任何事都不在归档里。

快照列出的 blob 在备份读取它们时仍必须存在,所以物理删除 blob 会被推迟:

- 一次备份用它的快照注册一份**租约**,运行期间续约,结束时移除,无论成功还是失败。崩溃的备份
  会留下它的租约,在 `backup.leaseTtl` 后过期。
- 删除一个 blob(引用它的最后一个软件包被移除、一次清理或彻底清除)会立刻移除它的数据库行,
  但只是把字节排队。一次[层级迁移](storage-tiering.md#旧副本的延迟删除)留下的旧副本也一样。
- blob 删除清扫器在[宽限期](storage.md#延迟删除-blob)后删除排队的字节,而且只有在
  没有任何存活租约的快照还可能列出该 blob 时才删除。它在每个副本上运行。这期间重新上传的
  blob 会保留它的字节。

一次备份在整个持续期间持有一个数据库事务,最多使用五个连接:一个来自连接池用于快照,最多四个
专用连接,不计入连接池上限,加入同一个快照。

让 `idle_in_transaction_session_timeout` 保持关闭(PostgreSQL 默认值),或者设得比最长的备份
还长。否则服务端会终止快照,作业随之失败。长时间备份也会像任何长事务一样拖住 PostgreSQL 的
vacuum 地平线。

## 限制

- 已删除软件包的 blob 字节会在存储里保留[删除宽限期](storage.md#延迟删除-blob)(默认
  24 小时),所以存储释放得比删除晚。
- 恢复不会把归档的 blob 数量与 `blob_count` 比对。每个 blob 都按其 sha256 校验。
- `oa backup create --help` 列出 `--type full|metadata-only`。

另见:数据库丢失且没有可用备份时的[从存储重建](rebuild-from-storage.md),以及 blob 存储在第
二个后端上的副本[blob 复制](replication.md)。
