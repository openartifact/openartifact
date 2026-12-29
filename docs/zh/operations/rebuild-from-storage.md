<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 6e818fc48a6ae1344bc2df8a8608373c963607bff51f8ba019fc9f492c4c8e32 -->

# 从存储重建

> 简体中文 · [English](../../operations/rebuild-from-storage.md)

如果数据库丢失且没有可用的备份,blob 存储里仍然保有每个软件包的字节。行日志让*索引*也能恢复:它把每条软件包行镜像成一个小 JSON **边车记录**(sidecar)blob,放在按内容寻址的软件包 blob 旁边,`openartifact rebuild` 再从这些边车记录重建空数据库里的行。

这是最后的手段,不能替代[备份](backup.md):用户、权限、令牌、审计日志和配置不是软件包数据,也不在边车记录里(见[不会恢复的内容](#不会恢复的内容))。

## 工作原理

1. **触发器标记行。** 基础 schema 给每张记入日志的表加一个 `AFTER INSERT OR UPDATE OR DELETE` 触发器:仓库、blob、软件包及其版本/文件/标签、有额外表的格式的额外表、Docker manifest 和标签、制品属性、策展规则,以及带条目和晋级流水线的[发布捆绑包](../repositories/release-bundles.md)。触发器只把行键记进一张变更行列表;它不读写 blob 存储。
2. **工作进程写出边车记录。** 一次只有一个副本领取脏键,在 `TIME ZONE 'UTC'` 下加载行映像,并把它写成一个 JSON blob。边车记录就是一个普通的按内容寻址的 blob(它的 id 是其字节的 sha256),其存储元数据带 `oakind=sidecar` 和 `oatable=<table>`(元数据名只能用小写字母,因为 S3 会把它们转成小写,而 Azure 要求它们是标识符)。自上一个边车记录以来映像没变的行(哈希相同)会被跳过,所以计数器和 `last_*` 更新不占用任何存储。
3. **被取代的边车记录会被删除**,在新记录写好后。服务端跟踪每条行当前是哪个 blob,而一个待处理标记让写入与记录之间的崩溃不泄漏任何东西。边车记录没有 `blobs` 行,所以直接用 blob 存储删除它们,绝不走延迟的 blob 删除。
4. **一次对账做补写。** 日志首次启用时(之后每 `reconcileInterval` 一次),一次键集分页的扫描会标记没有边车记录的行,以及行已不存在的跟踪行。积压很大时它会暂停,所以升级大型安装会把补写摊在一段时间里,而不是淹没存储。
5. **`openartifact rebuild` 把它们读回来。** 它列出 blob 存储,挑出元数据标记其为边车记录的对象,逐一校验(大小上限、sha256 等于 blob id、表已知、键与行匹配),每行保留最新的一个,按外键顺序插入这些行,校验每行引用的 blob 字节存在,然后重新计算存储用量并重新生成格式元数据。

边车记录和其他 blob 一样走同一套 blob 存储栈,所以它们随其他一切一起分层存储并复制。

<a id="signatures"></a>

### 签名

设置了 `OPENARTIFACT_SECRET_KEY` 时,写出的每个边车记录都用由它派生的密钥签名。请把该密钥和备份一起保存:重建需要它来认出丢失了存储元数据的边车记录。

没有有效签名时,`--deep` 无法区分边车记录和他人上传的文件,因此会跳过该对象,将其列为未验证,并以状态 `2` 退出。这适用于未设置密钥、用其他密钥或由不支持签名的版本写出的边车记录。元数据仍将其标记为边车记录的对象照常恢复。

边车记录在下次写入时签名。要为所有现有记录签名,请先以 `recovery.journal.enabled: false` 启动一次服务端,再改回 `true`:随之而来的重新同步会重写每个未签名的边车记录。

## 配置

| YAML | 环境变量 | 默认值 | 含义 |
|---|---|---|---|
| `recovery.journal.enabled` | `OPENARTIFACT_RECOVERY_JOURNAL_ENABLED` | `true` | 写出边车记录。关闭会停掉工作进程并让触发器变成空操作;重新启用会排队一次完整重新同步。 |
| `recovery.journal.interval` | `OPENARTIFACT_RECOVERY_JOURNAL_INTERVAL` | `10s` | 两趟之间的停顿。这就是日志滞后,也就是一次重建的恢复点目标。 |
| `recovery.journal.batch` | `OPENARTIFACT_RECOVERY_JOURNAL_BATCH` | `400` | 每一步领取的脏键数。 |
| `recovery.journal.concurrency` | `OPENARTIFACT_RECOVERY_JOURNAL_CONCURRENCY` | `32` | 并行的边车记录写入数。 |
| `recovery.journal.reconcileInterval` | `OPENARTIFACT_RECOVERY_JOURNAL_RECONCILE_INTERVAL` | `24h` | 完整一致性扫描多久重新开始一次。 |

## 开销

- **数据库:** 每条变更的软件包行在写事务内对 `recovery_dirty` 做一次很小的 `INSERT ... ON CONFLICT DO NOTHING`。实测数字在引入该日志的那个 pull request 里。
- **存储:** 每条软件包行一个 0.5-3 KiB 的边车记录(有数百个版本的 npm 软件包更大),每个不同的行映像写一次。按请求计费的对象存储,每次行变更大致会多看到一次 PUT 和一次 DELETE。
- **一次重建的内存:** 每个列出的对象约 32 字节,每个有效边车记录约 200 字节。一千万个对象需要几百 MiB。`--concurrency` 只改变同时运行的存储读取数;对高延迟的对象存储可以调高它。

## 监控

`GET /api/v1/admin/recovery/status`(仅管理员)返回日志状态:`enabled`、`backlog`(等待边车记录的行数,上限 `backlog_cap`)、`oldest_dirty_age_seconds`(当前滞后)、`retrying_rows`、`sidecars_tracked`、`last_error`、`last_drain_at`、`last_reconcile_at`、`tables_reconciled`/`tables_total` 和 `schema_version`。

同样的状态显示在**设置 > 存储 > 恢复**(仅管理员)下:日志健康状况(正常、追赶中、故障或已关闭)、等待的行数和最久的等待、最近的错误,以及离线重建命令。重建本身在命令行上运行,服务端不保留它的历史,所以该页面没有"最近一次重建"。

指标(见[监控](monitoring.md)):

| 指标 | 含义 |
|---|---|
| `openartifact_recovery_journal_backlog` | 等待其边车记录的行数 |
| `openartifact_recovery_oldest_dirty_age_seconds` | 最久等待行的年龄 |
| `openartifact_recovery_sidecars_written_total` | 已写入的边车记录数 |
| `openartifact_recovery_sidecars_deleted_total` | 已删除的被取代或孤立的边车记录数 |
| `openartifact_recovery_failures_total` | 失败的行写入(按退避重试,5 秒起最多 15 分钟) |
| `openartifact_recovery_reconcile_marked_total` | 由对账排队的行数 |

对积压不再下降、或最久等待远超 `interval` 的情况告警。

## 每种格式需要边车记录里的什么

软件包字节就是按内容寻址的 blob;数据库额外提供的是从名称到这些 blob 的映射。有几种格式能部分从字节本身重新推导,但没有一种能完全推导(仓库名和类型、发布时间、撤回发布标记、属性、标签、上游数据等等都是数据库状态),所以软件包行被整行记入日志,并从它们的边车记录恢复:一个软件包、一个版本和一个文件是三行(`packages`、`package_versions`、`package_files`),再加上 dist-tag(`package_tags`),以及有附属表的格式的附属表行(`deb_files`、`rpm_files`、`pacman_files`、`maven_files`、`conan_files`)。格式的存储描述符(`SideTable.Exclude`)列出日志略过的大块附属表列。

| 格式 | 仅凭 blob 就能推导 | 只在边车记录里 |
|---|---|---|
| apk | 名称、版本、架构、依赖(`.PKGINFO`) | 分支、仓库和架构目录、上传时间;签名密钥不随软件包存储(见 [apk](../formats/apk.md#备份与重建)) |
| cargo, conan, conda, helm, nuget, pypi, rubygems | 从归档中得到的名称和版本 | 上传时的文件名、撤回/取消列出状态、requires-python 之类的索引数据 |
| deb, rpm | 名称、版本、架构、依赖(control 文件 / RPM 头) | 仓库、发行版/组件、上传时间、签名状态 |
| docker / OCI | manifest 内容(一个 blob) | 标签、manifest 到 blob 的引用、镜像属于哪个仓库 |
| go | 从 zip 得到的模块路径和版本 | `.mod` blob 链接、发布时间 |
| ivy, maven, sbt | 从路径得到的坐标 | 路径、classifier、上传时记录的校验和、快照状态 |
| npm | 名称、版本、清单(压缩包里的 `package.json`) | dist-tag、弃用、发布时间、packument 排序 |
| raw | 没有(路径是数据库的一列) | 路径、仓库 |
| terraform | 没有可靠的信息(模块归档不带名称,提供商 zip 带类型和版本,但不带平台) | 模块名和系统、提供商类型、版本、平台、协议版本、归档扩展名 |

## 操作步骤

1. **停掉所有**指向已丢失数据库的**服务端实例**;重建不能与活跃的日志并发运行。
2. **准备一个空数据库**并把配置指向它。blob 存储配置与之前相同(`storage.*`)。除非 `MIGRATE_ON_START=false`,重建会自行应用迁移。
3. **演练。** 不向任何表写入:

   ```sh
   /app/openartifact rebuild --dry-run
   ```

   (在无 shell 的镜像里二进制是 `/app/openartifact`;其他地方是 `openartifact-server rebuild` 或你自己构建的二进制。)演练仍会应用迁移,因为它需要 schema 来判断哪些行存在。
4. **正式运行**,保留报告:

   ```sh
   /app/openartifact rebuild --report /tmp/rebuild-report.json
   ```

5. **检查报告和退出状态**(见下),然后启动服务端。它会在启动时重新生成组合仓库的合并元数据。因为用户表是空的,服务端首次启动时还会创建引导管理员(从日志里读它的密码);用 `oa apply` 创建其他用户,或从数据库备份恢复用户表。
6. **验证:** `GET /api/v1/repositories`,通过客户端下载几个软件包,并查看 `GET /api/v1/admin/recovery/status`(日志会接管恢复出来的行,并把每个边车记录重写一次)。

重建是**仅合并且幂等的**:它永不更新或删除已有的行,所以运行两次、或在部分填充的数据库上运行都是安全的。已经存在的行(例如 system 项目)保持原样,并被重新记入日志。

### 旗标

| 旗标 | 含义 |
|---|---|
| `--config <file>` | YAML 配置(默认 `$OPENARTIFACT_CONFIG`);环境变量覆盖按服务端的方式生效 |
| `--dry-run` | 只分类和报告 |
| `--concurrency N` | 并行的存储读取数(默认 8) |
| `--deep` | 还读取那些后端元数据丢了边车标记的对象的前几个字节(例如用会丢掉用户元数据的工具复制之后)。代价是每个未标记对象一次区间读取 |
| `--accept-unsigned` | 配合 `--deep`,还恢复没有有效签名且未被标记的边车记录。任何能上传文件的人都能写出这样的对象,因此只在没有不受信任的用户拥有写权限时使用,并先检查演练结果。同一行的可信边车记录仍然优先,未验证的对象绝不会被清理 |
| `--prune-superseded` | 删除某行较旧的边车记录,保留较新的一个。演练中绝不删除 |
| `--report <file>` | 把 JSON 报告写入文件 |
| `--json` | 把 JSON 报告打印到 stdout(日志和文本摘要走 stderr) |

### 报告与退出状态

报告列出扫描的对象数、有效 / 无效 / 不支持 / 被取代的边车记录数、每张表的 `found`、`inserted`、`already_present`、`unrecoverable` 和 `failed` 计数、恢复出来的仓库、未引用的 blob、每个问题项、运行过的后置步骤,以及不会恢复的内容的固定列表。

| 退出状态 | 含义 |
|---|---|
| `0` | 找到的全部都已恢复 |
| `1` | 有失败:边车记录无效、数据库拒绝的行,或运行本身失败 |
| `2` | 已完成,但有些行无法恢复:某行引用的 blob 字节不在存储里、其父行没有边车记录,或唯一约束冲突;或 `--deep` 跳过了未验证的对象 |

引用缺失 blob 的行*不会*被插入;它们列在 `missing_blobs` 和 `unrecoverable` 下。

## 限制

- **主存储也丢了:** 如果主 blob 存储也丢了,把副本变成主存储(见[复制](replication.md))并从中重建。
- **列出:** 重建会列出它读取的那个存储。OCI 仓库后端无法列出,会被明确报错拒绝。使用分层存储时,只能看到你指向的那个存储的对象,所以只存在于冷层级的 blob 会被报告为缺失;请用持有它们的层级配置来重建。
- **RPO 就是日志滞后。** 灾难前不到 `interval`(加上排队时间)所做的变更还没有边车记录;留意 `oldest_dirty_age_seconds`。这个窗口内的删除同样看不到,所以旧的边车记录可能让已删除的行复活。
- **被取代的边车记录与删除。** 已删除行的边车记录会被工作进程移除,但一个熬过了崩溃、或写到了一个此后被切断的副本上的边车记录,可能把已删除的行带回来。如果这很重要,用 `--prune-superseded` 运行一次并检查报告;回收站条目(软删除)会以回收站的形式回来,因为删除标记是行的一部分。
- **生成的元数据**(Debian 索引、Maven metadata、npm packument、RPM 索引)由重建的工作进程那一趟重新生成,在大型仓库上要花些时间;组合仓库在下次服务端启动时重新生成。如果某个索引无法写入,报告会把它列为失败(`regenerate metadata`),退出状态为 `1`;软件包已恢复。请排除原因后再次运行重建:每次运行都会为存储中找到的所有仓库生成元数据。
- **组合仓库的部署目标**不记入日志(一行指向另一个仓库的仓库行无法按独立分块重新插入):重建出来的组合仓库在你重新设置 `deploy_target` 之前是只读的(`oa repo update <group> --deploy-target <member>`)。
- **Docker 标签**即使它们指向的 manifest 无法恢复也会恢复(它的 blob 缺失);在 `missing_blobs` 里检查 manifest 并删除悬空标签。
- **数据库的时间点恢复**是另一套机制;能做数据库恢复时就优先用它,因为它还保留用户和设置。可以在恢复后的数据库之上运行重建,补上恢复缺失的行(仅合并)。

## 不会恢复的内容

用户、角色、权限、令牌和会话(用 `oa apply` 重新应用,或恢复数据库备份);审计日志、Webhook、清理和许可证策略以及其他配置;发布捆绑包的晋级历史(`bundle_promotions`;捆绑包本身、它的条目、它的阶段和它的流水线会恢复,条目会保持 blob 被钉住以免被清理);捆绑包和流水线的用户列(创建者、封存者、归档者、添加者),它们恢复后为空;派生和瞬态状态(生成的元数据、软件包 delta、代理缓存条目、SBOM 结果、暂存的 Nix NAR、docker 上传会话),它们会被重新生成或重新上传,而只有这些状态引用过的 blob 会变成孤儿,由 blob 清理收集;上游仓库密码;下载计数和最近使用时间戳;签名密钥分配(密钥本身是机密,从未进入存储);只存在于重建没有读取的层级或存储上的 blob。
