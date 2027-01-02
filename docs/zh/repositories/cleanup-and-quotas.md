<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 82602880a1063a61356249140158b5cf6788b678fd71343c5d871e1a978fcdff -->

# 清理策略与存储配额

> 简体中文 · [English](../../repositories/cleanup-and-quotas.md)

用清理策略按计划删除旧的软件包版本,用配额限制仓库或项目可存储的容量。

- 清理策略默认把旧版本移到[回收站](../operations/trash.md)。
- 存储配额限制单个仓库以及整个[项目](../security/projects.md)的大小和制品数量。
- 管理员,以及仓库所属项目的维护者和所有者,通过 `/api/v1/repositories/{repo}/...` 按仓库设置这两者。
- 项目通过 `/api/v1/projects/{project}/...` 添加[默认清理策略](#项目默认清理策略)和[项目配额](#项目配额)。

## 清理策略

后台工作进程每分钟检查一次哪些已启用的策略到期(自上次运行以来其 cron 计划已经触发;若从未运行过,则以创建时间为准),然后执行它们。即使有多个服务端副本,同一个策略也不会同时运行两次,一次运行 30 分钟后超时。运行使用它开始时的策略,所以在那之前刚刚禁用或修改的策略会得到遵守。被服务端关闭打断的运行不会被记录:已启用且到期的策略会在重启后再次运行,其他策略需要重新手动启动。同一个工作进程还每 15 分钟回收一次无人引用的 blob。

### 支持的格式

策略可在**所有托管格式**上运行:ansible、apk、cargo、composer、conan、conda、deb、docker、go、helm、ivy、maven、nix、npm、nuget、pacman、pub、pypi、raw、rpm、rubygems、sbt 和 terraform。代理仓库和组合仓库永远不会被触碰(代理缓存有自己的过期机制)。为这个集合之外的格式创建或更新策略会返回 `400 UNSUPPORTED_FORMAT`。"version" 指什么,以及一次运行除了删除行之外还做什么,取决于格式:

| 格式 | 参与排序和移除的内容 | 运行之后 |
|---|---|---|
| apk | 同一 branch、仓库和架构目录内,按软件包计的版本。 | 该目录的 `APKINDEX.tar.gz` 会被重新生成。 |
| cargo | 按 crate 计的版本。清理会**删除**版本(若想隐藏版本而不删除它,请改为 [yank](../formats/cargo.md))。 | 稀疏索引实时计算。 |
| conan | 按软件包计的配方(recipe)版本(`version@user/channel`);一个版本的所有修订一起计算。 | 实时计算。 |
| conda | 按软件包和平台计的构建(`version-build_string`);同一个构建的 `.tar.bz2` 和 `.conda` 文件一起计算。 | `repodata.json` 实时计算。 |
| ansible、composer、deb、go、helm、nix、nuget、pacman、pub、pypi、rpm | 按软件包计的版本(见下文)。 | deb、rpm 和 pacman 索引会被重新生成。 |
| docker | 按镜像计的**标签**,以最后更新时间计算年龄(重新打标签算作活动)。Cosign 签名、证明和 SBOM 标签(`sha256-<hex>.sig`、`.att`、`.sbom`、`.src`)永远不参与排序或匹配;它们随所属镜像一起处理,见[签名与清理策略](../formats/docker.md#签名证明与清理策略)。 | 当标签被永久删除时,[仓库垃圾回收](#docker-仓库垃圾回收)会回收它们留下的、已无人引用的 manifest 和层(受其宽限期约束)。移到回收站的标签会保留其 manifest,直到清除。 |
| ivy、sbt | 按 `organisation:module` 计的修订(sbt:按 group、artifact 和 Scala 版本)。 | 索引实时计算。 |
| maven | 按 `groupId:artifactId` 对 release 排序;每个 `-SNAPSHOT` 版本的带时间戳构建在彼此之间排序。**快照的最新构建永远保留**,所以 `-SNAPSHOT` 始终能解析。一个版本的所有文件(jar、pom、校验和、classifier)算作一个版本。 | 该制品(及其快照版本)的 `maven-metadata.xml` 会被重新生成。 |
| npm | 按软件包计的版本。**dist-tag** 指向的版本(`latest`、`next` 等)永远不会被移除,所以不会有标签悬空。 | 失去最后一个版本的软件包会被删除;其余的会获得新的 packument 校验器,并重新计算 `latest`。 |
| raw | 文件与**其所在目录**的其他文件一起排序,最新的在前(raw 文件没有版本;`name_pattern` 匹配整个路径,它限制的是移除哪些文件,而不是文件如何排序)。 | 无 |
| rubygems | 按 gem 和平台计的版本。 | spec 和紧凑索引实时计算。 |
| terraform | 按模块(name 和 system)和 provider 类型计的版本;一个 provider 版本的所有平台一起计算。 | 无需重新生成:仓库响应实时计算。 |

### 策略字段

| 字段 | 类型 | 含义 |
|---|---|---|
| `name` | string | 必填。 |
| `enabled` | bool | 只有为 `true` 时才会按计划运行。创建时默认为 `false`;手动运行会忽略它。 |
| `keep_last_n` | int ≥ 1 | 保留每个软件包最新的 N 个版本。 |
| `keep_since_days` | int ≥ 1 | 保留最近 N 天内创建的所有内容。年龄取自该行的 `created_at`(导入的制品则用保留的原始创建时间;见 [Nexus/Artifactory 迁移](../migration/nexus-artifactory.md))。 |
| `keep_downloaded_since_days` | int ≥ 1 | 保留任一文件在最近 N 天内被下载过的版本。仅适用于[记录下载](#保留有下载的版本)的格式;其他格式返回 `400`。 |
| `name_pattern` | regex | 可选,Go 正则表达式,以非锚定方式匹配软件包名;只有匹配的软件包会被删除。为空则匹配全部。 |
| `schedule_cron` | string | 5 字段 cron(`minute hour day-of-month month day-of-week`),或 `@hourly`、`@daily`/`@midnight`、`@weekly`、`@monthly`、`@yearly`/`@annually`。按 **UTC** 计算。默认(空)`0 2 * * *`。存储的计划若无法解析,则回退为 24 小时间隔。 |
| `last_run_at`、`last_run_deleted`、`last_run_error` | 只读 | 上次运行的结果。某个版本无法移除时,其他版本照常处理:此时已移除的数量和 `last_run_error`(有多少选中的行留了下来,以及大致原因)都会被设置。`last_run_error` 从不包含数据库或存储错误;它们在服务端日志里。Web UI 在**上次运行**列中显示这些字段。 |

`keep_last_n`、`keep_since_days`、`keep_downloaded_since_days` 至少要设置一个;零或负值会被拒绝(它们会选中所有内容)。违反时返回 `400 validation_failed`。

### 保留有下载的版本

apk、cargo、conda、docker、gitlfs、maven、npm、nix、nuget、pypi 和 terraform 仓库接受 `keep_downloaded_since_days`。其他格式的 API 返回 `400 UNSUPPORTED_FORMAT` 并指明格式,`oa apply` 同样如此。

- 版本中**任一**文件在期限内被下载过,整个版本就会保留:只读取过 POM 的 Maven 版本,其 jar 也会保留。
- Docker 标签在以下任一被拉取时保留:该标签、它指向的摘要,或该摘要下的某个平台清单。清单的 `GET` 计数,`HEAD` 不计数,因此守护进程本地已有的镜像再次 `docker pull` 不计数。
- 经组仓库的下载记在提供该文件的托管成员上。
- 没有下载记录的版本,以下列时间中最晚者作为最后使用时间:其创建时间(Docker 标签为最后一次移动时间)、其内容到达本服务器的时间、服务器开始记录该格式下载的时间。因此以旧创建时间导入或复制来的制品,自到达起保留整个期限。升级时已存储的内容视为在升级时到达,因此在过去一个完整期限之前,策略不会仅因缺少下载记录而选中任何版本。
- 下载记录分批写入([下载计数器](../operations/performance.md#下载计数器)),因此在下载后几秒内运行的策略可能看不到它。滚动升级期间,仍运行旧版本的副本所提供的下载不会被记录。
- 下载时间不包含在备份中。[备份恢复](../operations/backup.md)和[从存储重建](../operations/rebuild-from-storage.md)会重新开始记录,因此这类策略在此之后要再等一个完整期限。恢复数据库转储后,服务器无法得知转储之后的下载已丢失:请在一个期限内停用这类策略,或执行 `UPDATE download_tracking SET started_at = now()`。

### 哪些内容会被删除

- 当某个版本既不在其软件包最新的 `keep_last_n` 个版本之内,**又**早于 `keep_since_days`,**且**在 `keep_downloaded_since_days` 天内未被下载时,它会被删除(未设置的判据不提供任何保护)。只要任一判据保护它,它就会被保留;`name_pattern` 随后再缩小选择范围。
- 版本按软件包分组排序:rpm 按名称和架构,deb 按名称、架构和发行版,其他情况按名称(go 用模块路径,nuget 用软件包 id)。因此较新的 `arm64` 构建永远不会挤掉唯一的 `amd64` 构建。共享同一个版本的文件(例如 PyPI 的 sdist 和 wheel)算作一个版本。
- 被选中的版本走与 API 删除相同的路径。在默认的[回收站](../operations/trash.md)保留期下,它们会被**移入回收站**(打上 `deleted_at` 时间戳;审计条目写的是 `moved to trash`):它们像任何被删除的项目一样从仓库中消失,可以恢复,并在清除工作进程移除之前保留自己的 blob。当仓库的 `trash_retention_days` 为 `0` 时,该行会立即删除,每个 blob 只有在没有其他行仍引用它时才会从存储中移除(blob 跨仓库去重)。
- 启用 `immutable_releases` 的仓库永远不会因策略丢失已发布的版本:release 版本会被跳过(见[不可变发布](../operations/trash.md#不可变发布));只有预发布和快照才符合条件。
- 若某个软件包的 blob 被[发布捆绑包](release-bundles.md)条目引用,则会跳过并保留。
- **已隔离**的软件包(被扫描隔离)会被跳过并保留:清理永远不会移除发现项的证据。被隔离的 Docker 镜像保留它的标签,registry 垃圾回收和过期也保留它的清单。
- 每个被永久删除的行还会在运行结束时通过一次更新,把它占用的用量(其 blob 的大小和一个制品)归还给仓库的计数器。移入回收站的行会继续计入,直到被清除(见[回收站与配额](#回收站与配额))。如果在选中与删除之间被 API 删除移除,该行会被跳过,因此不会有任何东西被释放两次。Go 模块把它自己的 zip 和 `go.mod` 作为一个制品一起释放。
- [试运行](#api)会列出一次运行将要移除的内容,应用上述所有保护,但什么都不移除。策略列表中有一个预览按钮(眼睛图标)可以显示它,适用于仓库策略和项目默认策略(按仓库列出)。策略编辑器(仓库的和项目默认的——按覆盖的仓库合计)在你编辑时也会显示实时预览(数量、大小、部分行样本);它永远不会删除任何东西。编辑器有一个软件包名称模式的字段(`name_pattern`)。

### API

策略路由需要全局管理员,或者在仓库所属项目中拥有维护者或所有者角色。项目策略路由需要项目所有者或管理员。

| 方法与路径 | 用途 |
|---|---|
| `GET /api/v1/repositories/{repo}/cleanup-policies` | 列出(`{"policies": [...]}`)。 |
| `POST /api/v1/repositories/{repo}/cleanup-policies` | 创建;`201`。 |
| `GET /api/v1/repositories/{repo}/cleanup-policies/{id}` | 读取单个。 |
| `PUT /api/v1/repositories/{repo}/cleanup-policies/{id}` | 部分更新:只更改发送的字段(未设置的判据无法清除)。结果必须通过校验,但禁用策略始终允许。 |
| `DELETE /api/v1/repositories/{repo}/cleanup-policies/{id}` | 删除;`204`。 |
| `POST /api/v1/repositories/{repo}/cleanup-policies/{id}/run` | 立即启动一次异步运行;`202`。若已在运行则 `409`,若存储的策略无效则 `400`。 |
| `POST /api/v1/repositories/{repo}/cleanup-policies/{id}/dry-run` | 立即评估策略,返回 `200` 和 `{repository, format, dry_run, rows, bytes, items:[{id,name,version}], truncated}`:一次运行将要移除(或移入回收站)的行,最多列出 500 条,以及 `bytes`,即它们引用的 blob 的大小(被两行共享的 blob 计两次;docker 标签计 0)。不会更改任何内容。由多个文件组成的版本按每个文件一行计算。 |
| `POST /api/v1/repositories/{repo}/cleanup-policies/dry-run` | 对未保存的策略同样如此:请求体是创建时接受的新策略(name 可选),以同样方式校验(`400 validation_failed`),回答同上。不会存储任何内容。策略编辑器用它来做实时预览。 |
| `POST /api/v1/projects/{project}/cleanup-policies/{id}/dry-run` | 对项目默认策略同样如此(所有者和管理员):`200` 和 `{dry_run, rows, repositories:[<repository dry run>]}`,每个会被该策略覆盖的仓库一条记录 |
| `POST /api/v1/projects/{project}/cleanup-policies/dry-run` | 对未保存的项目默认策略同样如此:请求体是创建时接受的新策略(name 可选),以同样方式校验(`400 validation_failed`),回答与已存储的相同(`{dry_run, rows, repositories:[...]}`)。不会存储任何内容。项目策略编辑器用它来做实时预览。 |

```sh
curl -X POST HOST/api/v1/repositories/REPO/cleanup-policies \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"keep-10","enabled":true,"keep_last_n":10,"keep_since_days":30,
       "name_pattern":"^snapshot-","schedule_cron":"0 3 * * 0"}'

curl -X POST HOST/api/v1/repositories/REPO/cleanup-policies/<ID>/run \
  -H "Authorization: Bearer <TOKEN>"
```

### 项目默认清理策略

[项目](../security/projects.md)可以定义覆盖其所有仓库的默认清理策略,这样保留规则就不必复制到每个仓库。它们拥有与上面仓库策略相同的字段、校验和计划(`name`、`enabled`、`keep_last_n`、`keep_since_days`、`keep_downloaded_since_days`、`name_pattern`、`schedule_cron`);响应中带有 `project_id` 和空的 `repo_id`。

默认策略适用于项目中每个**没有自己启用的策略**的在用**托管**仓库。仓库自己启用的策略会覆盖默认值:它替换默认值,而不是叠加。禁用或删除仓库的策略后,该仓库会重新回退到默认值。代理仓库和组合仓库永远不会被触碰。一次运行会按每个被覆盖仓库自己的格式规则应用策略,某个仓库失败不会阻止其他仓库。

带 `keep_downloaded_since_days` 的默认策略会**跳过**格式不记录下载的仓库:任何判据都不会在那里应用。试运行以 `skipped_reason: "downloads_not_recorded"` 列出这些仓库,实际运行则在策略的 `last_run_error` 中写明。要清理这类仓库,请为它单独设置不含该判据的策略。

| 方法与路径 | 谁 | 用途 |
|---|---|---|
| `GET /api/v1/projects/{project}/cleanup-policies` | 任意项目成员 | 列出(`{"policies": [...]}`)。 |
| `POST /api/v1/projects/{project}/cleanup-policies` | 项目所有者、管理员 | 创建;`201`。 |
| `PUT /api/v1/projects/{project}/cleanup-policies/{id}` | 项目所有者、管理员 | 部分更新。 |
| `DELETE /api/v1/projects/{project}/cleanup-policies/{id}` | 项目所有者、管理员 | 删除;`204`。 |

```sh
curl -X POST HOST/api/v1/projects/PROJECT/cleanup-policies \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"keep-10","enabled":true,"keep_last_n":10}'
```

在 Web UI 中,它们位于项目的 **设置** 标签页(`/projects/NAME?tab=settings`)的**默认清理策略**下,旁边有一条说明:仓库自己启用的策略会覆盖它们。

## Docker 仓库垃圾回收

删除一个 Docker 标签(包括移到[回收站](../operations/trash.md)的标签)会把它的 manifest,以及只有该 manifest 用到的层,留在存储中。一个独立的工作进程会回收它们:它删除超过宽限期的未打标签 manifest(保留已打标签索引的子项以及 subject/referrer 对),之后这些 blob 记录不再被任何 manifest 引用,在没有其他仓库使用它们时释放存储。

| 设置 | 环境变量 | 默认值 |
|---|---|---|
| `workers.dockerGcInterval` | `OPENARTIFACT_DOCKER_GC_INTERVAL` | `1h`(`0` 禁用该计划) |
| `workers.dockerGcGracePeriod` | `OPENARTIFACT_DOCKER_GC_GRACE_PERIOD` | `24h` |

全局管理员可以按需运行它并支持试运行：在仓库**设置**标签页的**垃圾回收**中、用 `oa repo gc NAME [--dry-run]`，或通过 `POST /api/v1/repositories/{repo}/registry-gc`(请求体 `{"dry_run": bool, "grace_period_seconds": int}`,两者都可选;运行进行中返回 `409`,非 Docker 仓库返回 `400`)。保留哪些内容、安全保证以及请求和响应格式见 [Docker / OCI:垃圾回收](../formats/docker.md#垃圾回收)。

选择启用 [`quay.expires-after`](../formats/docker.md#quay-镜像过期) 的仓库,其已过期的镜像也会被这个工作进程删除,不受宽限期限制;响应在 `manifests_expired` 中统计它们。

Docker 推送会记入仓库配额(见[计入配额的内容](#计入配额的内容)),所以仓库垃圾回收会归还它删除的 blob 和 manifest 所占的字节。

## 存储配额

每个仓库都有一个可选配额:最大总大小和最大制品数量。`0` 表示无限制,这是新仓库的默认值。配额按仓库设置;项目还可以额外限制其所有仓库的总量(见[项目配额](#项目配额))。

### 强制执行

上传时,服务端会针对仓库的计数器(`current_size_bytes`、`current_artifact_count`)原子地预留该制品的大小和一个制品槽位;只要任一上限会被超出,上传就会被拒绝,且不存储任何内容。之后上传失败或制品被删除时,预留会被释放。

拒绝时返回 `507 Insufficient Storage`:

```json
{"error":"repository storage quota exceeded (bytes of trashed items count until purged; see the repository trash)","code":"quota_exceeded"}
```

用量是对仓库中所有软件包求和,每个软件包的 blob 大小加上每个软件包一个制品。当软件包通过格式或上传 API 被**永久**删除时(保留期为 `0`,或[回收站](#回收站与配额)清除工作进程移除它时),当上传被替换时(Maven 快照覆盖),以及当[清理策略](#清理策略)永久删除它时,用量会被归还。被多个软件包共享的 blob(blob 会去重)按每个软件包计一次,与上传预留它的方式一致。回收站中的仓库在被清除之前一直保留其计数器,清除时一并移除。

### 计入配额的内容

所有**托管**格式的上传路径都会执行配额。计量单位是一行存储记录及其 blob 的大小:

| 格式 | 计入方式 |
|---|---|
| Alpine (apk) | 每个 `.apk` 文件算一个制品,携带其文件大小。 |
| Ansible、Cargo、Composer、Conda、deb、Helm、Ivy、Maven、Nix、npm、NuGet、pacman、Pub、PyPI、raw、rpm、RubyGems、sbt | 每个文件/版本行算一个制品,携带其文件大小。替换 Conan 文件、Maven 快照或 raw 文件会释放之前的内容。 |
| Conan | 每个存储的文件算一个制品(配方文件和软件包文件各自计数)。 |
| Docker | 仓库持有的每个 blob(层或配置)的字节数,**不**占制品槽位,加上每个 manifest 再算一个制品并携带 manifest 的大小。因此一个有多个层的镜像就是一个制品,而同一仓库中多个镜像共享的层,或再次推送或挂载进来的层,只计一次。从其他仓库挂载过来的 blob 计入目标仓库。标签免费。 |
| Go | 每个模块版本算一个制品,大小为它的 zip 加上 `go.mod`。 |
| Terraform | 每个模块版本算一个制品,每个 provider 平台也算一个(每个 zip 都计数,携带各自的大小)。 |

Docker 字节在 blob 上传完成时(或挂载创建了仓库的 blob 记录时)以及 manifest 首次存储时预留;从未完成的上传会话不预留任何东西。它们在 manifest 被彻底删除时(保留期 `0`,或[回收站](#回收站与配额)清除)、通过 blob API 删除 blob 时,以及[仓库垃圾回收](#docker-仓库垃圾回收)移除未打标签的 manifest 和无引用的 blob 时释放。移入回收站的 manifest 与其他所有格式一样,保留其用量。

Nix NAR 从上传起计入其字节数,narinfo 到达时再计入一个制品。24 小时内没有收到 narinfo 的 NAR 会被移除,其字节数随之释放。

不计量的:**代理**仓库(其缓存的上游内容只是缓存,由它自己的策略驱逐)和**组合**仓库(它们不持有任何内容)。只有托管仓库有计数器。代理缓存的大小仍会显示:仓库列表和用量视图把已缓存的文件作为该仓库的大小报告,与配额用量分开。被 yank 的 RubyGems 版本或 Cargo crate 会继续计数:yank 隐藏了它,但文件会一直存储,直到仓库被删除。通过[预签名上传](../operations/storage.md#预签名上传)上传的 raw 文件在上传完成时计数,也就是在字节到达存储桶之后;超配额完成会被拒绝(`507`),不记录任何内容,并让该上传保持待处理状态直到过期。

### 回收站与配额

软删除的字节会一直计入配额,直到被清除:把软件包移入回收站不会释放其预留,所以只要保留期大于 0,靠删除来腾出空间就行不通。对账也会统计回收站中的行。清除工作进程(或管理员手动清除)在行最终被删除时释放用量;恢复软件包不需要新的预留。要立即释放配额,可以清空仓库回收站(`DELETE /api/v1/repositories/{name}/trash`,需要仓库 `manage` 或管理员;`oa trash purge --repo NAME --all`),从回收站清除单个项目(`DELETE /api/v1/trash/{kind}/{id}`,管理员),或把仓库的 `trash_retention_days` 设为 `0`。详情:[回收站](../operations/trash.md#配额)。

### 保持计数器正确

计数器以 `synchronous_commit=off` 增量更新(见[性能](../operations/performance.md#存储配额)),所以 PostgreSQL 崩溃可能丢失最后几百毫秒的改动,而备份不包含配额行。因此用量会被**对账**:从软件包行本身重新计算(包括回收站中的行),并覆盖写回计数器,上限不动。

- 清理工作进程在服务端启动后的第一次 tick 对每个仓库对账,之后每 6 小时一次。发现漂移的一轮会记录 `corrected drifted quota usage counters` 并带上仓库数量。有多个副本时,同一时间只有一个在重新计数。
- 从[备份](../operations/backup.md)恢复会在完成时对账,因为被恢复的软件包没有对任何配额做过预留。
- 管理员可以用 `POST /api/v1/repositories/{repo}/quota/reconcile` 按需对某个仓库对账。响应就是配额,与 `GET` 相同,带有重新计算后的 `current_size_bytes` 和 `current_artifact_count`。没有配额行的仓库会获得一个无限制的配额。

重新计数是在表的一个快照上执行的单条语句,在上传和删除进行的同时也保持精确。预留与计数器改动在同一事务中记录到 `quota_pending` 表,软件包行的插入在该行自己的事务中消费它(一个数据库触发器);被删除的行以同样方式留下一条记录,直到它的用量被归还。对账统计行数**加上**仍然待处理的记录,并且只把差额应用到计数器,因此那一刻正在进行中的上传或删除,或重新计数运行期间产生的预留,既不会丢失也不会被重复计算。伙伴始终没有出现的记录(崩溃的上传)在一小时后停止计数(没有归还配额的删除:两分钟),这是上传在重新计数把它当作已放弃之前能持续的最长时间。

### API

| 方法与路径 | 认证 | 用途 |
|---|---|---|
| `GET /api/v1/repositories/{repo}/quota` | 仓库的 `read` 权限 | 上限和当前用量。 |
| `GET /api/v1/repositories/{repo}/usage` | 管理员、项目维护者 | 软件包数、版本数、已存储字节、最新发布时间和配额,合并为一个对象(无限制时没有 `limit_bytes`)。 |
| `GET /api/v1/admin/quotas` | 管理员 | 一次请求返回每个仓库和项目的上限与实时用量(`scope`、`limited`、`q`、`page`、`limit`)。 |
| `PUT /api/v1/repositories/{repo}/quota` | 管理员 | 设置 `max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`(部分更新:未设置的字段保持不变)。负数上限和超出 0-100 的阈值会返回 `400 validation_failed`。 |
| `DELETE /api/v1/repositories/{repo}/quota` | 管理员 | 把两个上限都重置为无限制(`204`);用量计数器保留。 |
| `POST /api/v1/repositories/{repo}/quota/reconcile` | 管理员 | 从软件包行重新计算用量计数器(见[上文](#保持计数器正确));返回配额。上限不变。 |

```sh
curl -X PUT HOST/api/v1/repositories/REPO/quota \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"max_size_bytes":10737418240,"max_artifact_count":5000}'
```

响应字段:`id`、`repository_id`、`max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`(默认 80)、`current_size_bytes`、`current_artifact_count`、`usage_percent`(相对于大小上限;无限制时为 0)、`is_exceeded`(任一当前值达到其上限后为 true)、`created_at`、`updated_at`。

`warn_threshold_percent` 会被存储并返回;服务端不对它采取任何动作。Web UI 用它来给[项目配额](#项目配额)的用量条着色。

## 项目配额

配额有两个层级。每个仓库保留自己的上限(见上文),而[项目](../security/projects.md)可以在它拥有的所有仓库之和上设置一个**总上限**:`max_size_bytes` 和 `max_artifact_count`,`0` 表示无限制(默认值),再加上一个 `warn_threshold_percent`(默认 80)。

在 Web 界面打开仓库或项目的配额编辑器时,大小字段保留精确的字节上限;它可能使用较小的单位或小数,而不会对现有上限取整。

- **上传:** 上传必须同时满足仓库的上限**和**项目的上限。服务端针对两个计数器预留该制品;只要任一会被超出,上传就会被拒绝并返回 `507 Insufficient Storage`(`quota_exceeded`),且不存储任何内容。释放(删除、清除、清理、上传失败)会把用量归还给两者。
- **上限的先后:** 只有全局管理员可以设置项目总上限。仓库上限必须小于或等于项目上限:用更大的值调用 `PUT /api/v1/repositories/{repo}/quota` 会返回 `400 validation_failed`(`max_size_bytes must not exceed the project limit (...)`)。`0` 始终被接受;此时由项目总上限约束仓库。
- **计数器:** 项目计数器**仅在设置了项目上限时**维护。设置上限会在同一事务中从各仓库的当前用量初始化它们;清除上限(所有上限为 `0`)会把它们归零。没有上限时,用量端点仍然报告各仓库自身计数器之和。
- **对账:** 漂移由修复仓库计数器的同一个[对账](#保持计数器正确)修复:定期清理工作进程的运行、备份恢复后的运行,以及 `POST /api/v1/repositories/{repo}/quota/reconcile`,都会把每个设有上限的项目的计数器从各仓库的计数器重写。
- **不计量:** 与仓库配额一样,代理仓库和组合仓库不计量。它们在用量视图中以 `quota_enforced: false` 列出;代理仓库自身的 `size_bytes` 是其缓存的大小。项目的 `size_bytes` 不包含这些缓存,`cache_size_bytes` 是它们的总和;Web 界面显示的项目大小是两者之和。以多个键存放的同一文件在一个缓存里只计一次,但仅限于单个代理仓库内:被两个代理仓库缓存的文件在两者中都计入,因此项目的 `cache_size_bytes` 可能大于其缓存实际占用的磁盘空间。
- **转移:** 把[仓库移动](../security/projects.md#仓库自助服务)到另一个项目会带着它的用量一起移动(从来源的计数器减去,加到目标的计数器上)。如果目标的总上限容不下它,转移会失败并返回 `409 project_quota_exceeded`,且不做任何更改。

| 方法与路径 | 谁 | 用途 |
|---|---|---|
| `GET /api/v1/projects/{project}/usage` | 任意项目成员 | 总计(`size_bytes`、`cache_size_bytes`、`artifact_count`)、项目 `quota`,以及 `repositories` 中每个在用仓库一条记录(`name`、`format`、`repo_type`、`size_bytes`、`artifact_count`、`max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`、`quota_enforced`),由大到小排列。 |
| `GET /api/v1/projects/{project}/quota` | 任意项目成员 | 总上限和实时用量:`max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`、`current_size_bytes`、`current_artifact_count`、`usage_percent`、`enforced`(已设置上限)、`updated_at`。 |
| `PUT /api/v1/projects/{project}/quota` | **仅全局管理员**(所有者会得到 `403`) | 设置 `max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`;省略的字段保留其值。负数上限和超出 0-100 的阈值会返回 `400 validation_failed`。 |

```sh
curl -X PUT HOST/api/v1/projects/PROJECT/quota \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"max_size_bytes":107374182400,"max_artifact_count":0,"warn_threshold_percent":85}'
```

### 在 Web UI 中

仓库自己的上限和清理策略位于仓库的 **设置** 标签页(`/repos/NAME?tab=settings`,**配额**和**清理策略**两个小节);管理员在 **设置 > 配额**(`/settings/quotas`)中看到每个仓库和项目的上限与用量,在 **设置 > 清理策略**(`/settings/cleanup`)中看到清理策略。每个成员都能看到项目的**用量**标签页:已存储大小和制品数量、以用量条形式显示的项目配额(达到警告阈值时变琥珀色,达到上限时变红色),以及一张列出每个仓库大小、制品数量和上限的表格(代理仓库和组合仓库的行显示"不计量")。同一个标签页还会显示项目配额:全局管理员在那里编辑它,所有者和维护者只读查看。
