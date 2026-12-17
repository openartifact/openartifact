<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 225fb6806acb435c92a64069d8fb8968f087e58c24d2c8618e2749b3c7b21c4f -->

# 设计：联邦仓库

> 简体中文 · [English](../../design/federation.md)

> **开发者内部设计记录。** 本页记录联邦为什么以现在的方式工作。它不是运维指南；运维指南见[联邦](../operations/federation.md)。

状态：已实现（issue [#33](https://github.com/openartifact/openartifact/issues/33)）。下面列出的格式的托管仓库支持联邦，包括拉取复制、最后写入者胜出的冲突处理、删除记录、重新同步与重建、对等节点令牌、健康视图、指标和可续传的 blob 传输。仍未完成的部分列在[后续工作](#未来工作)下面；凡是实际行为与最初提案不同的地方，下文都会说明。

已交付：

- [复制](#复制)、[安全](#安全)、[格式](#格式)、[可观测性](#可观测性)和[配置](#配置)里的全部内容，格式指表格里列出的那些，还包括仓库设置选项卡里的 Web UI 联邦分区和管理员 API。
- 可续传的 blob 拉取，见[可续传的 blob 传输](#可续传的-blob-传输)。
- 用两个真实服务端实例做的集成测试，以及在 CI 中用三个实例联邦成三角形（Docker、npm 和 raw）的集成测试，并带有故障注入代理，在传输中途切断一个 64 MiB 的 blob，见[测试计划](#测试计划)。

仍未完成：[受支持列表](#格式)之外的每一种格式（`internal/repotype` 中 `Federation: true` 的条目）；推送辅助的唤醒与定时的反熵；为 Debian/RPM 指定一个签名成员；逐成员的只读模式；原生入站 mTLS；边缘分发（先做法务审查）。

**联邦仓库**是一组*成员*仓库，每个 OpenArtifact 实例一个，它们会收敛到相同的内容。任何成员都接受写入；变更双向流动。目标是在网络分区和整个成员丢失时仍能存续的多站点复制，不需要协调者，也没有单点故障。

## 目标与非目标

目标：

- 在两个或更多实例之间对托管仓库做对称的点对点复制。
- 在多个成员上并发写入之后、以及任意长度的分区之后，仍能收敛。
- 至少一次投递、幂等应用、带退避的重试、按游标追赶。
- 确定性的冲突解决，不需要操作员，也不需要协调。
- 可见性：延迟、积压、每个对等节点的最近错误；手动与完整的重新同步；重建丢失的成员。
- 实例之间用带作用域的令牌做认证（可选的额外传输保护），每次出站调用都遵守 SSRF 规则，RBAC 无法经由联邦端点绕过。

非目标：

- 成员之间的同步复制或写后读。复制是异步的，最终一致。
- 可变引用上的强一致性。同一个标签的并发移动会收敛到一个胜者；另一次写入被丢弃并计为一次冲突。
- 复制代理缓存、组合仓库、用户、权限、仓库设置、扫描结果或配额。每个成员保留自己的那份。
- 边缘节点 / 签名发布捆绑包的分发，见[法务约束](#法务约束)。
- 受支持列表之外格式的联邦，见[格式](#格式)。

## 法务约束

JFrog 持有 US 12,505,255 B2，它覆盖把发布捆绑包安全分发到边缘节点、并在传输前做校验和握手。因此本设计刻意采用**变更日志的对称对等仓库同步**：

- 每个成员都是平等、可写的对等节点。没有边缘节点，没有向它们发布的中心枢纽，也没有任何*发布捆绑包*对象被签名、打包或分发。
- 传输由接收方按需驱动（拉取），以内容单元为单位，而不是在事先协商校验和之后把捆绑包推送到某个节点。blob 的 sha256 在接收**之后**、提交**之前**校验（内容寻址），而不是作为授权传输的传输前握手来交换。

在任何人加入边缘 / 捆绑包分发模式（签名的捆绑包、边缘节点、传输前校验和握手、把发布捆绑包晋级到远程站点）之前，建议先做法务审查。现有的[发布捆绑包](../repositories/release-bundles.md)功能只局限于单个实例，联邦不会扩展它。

## 模型

```text
  instance A                              instance B
  repo "libs" (federated)                 repo "libs-b" (federated)
  ┌────────────────────┐   B pulls A's    ┌────────────────────┐
  │ artifacts          │ ◄─────log+blobs──│ artifacts          │
  │ unit log (feed)    │                  │ unit log (feed)    │
  │                    │──log+blobs─────► │                    │
  └────────────────────┘   A pulls B's    └────────────────────┘
```

- 成员是带 `federated = true` 标志的普通**托管**仓库。它由常规的格式处理器提供服务；客户端看不出差别。代理仓库和组合仓库不能联邦（代理缓存不是权威内容；组合仓库是只读视图）。`internal/repotype` 新增 `FederationSupported(format)`，创建仓库时会拒绝为不支持的格式或非托管类型设置 `federated`。
- 每个成员都有一份**对等节点**列表。对等节点是本成员从中拉取的另一个成员（URL、一个出站令牌、可选的 CA 固定 / 客户端证书）。当双方互相列出对方时，复制是对称的；单向镜像不过是一个有对等节点、而对方没有入站令牌的成员。
- 成员的仓库名可以因实例而异；格式必须匹配（在握手中检查）。
- 拓扑是任意的：全网状、链式或星形都会收敛，因为每个成员在对等节点的数据流里提供其*全部*状态（包括从其他成员收到的状态），而且应用是幂等的（见[环路预防](#环路预防)）。

### 内容单元

复制以**单元**为单位工作：仓库状态中作为整体被创建、替换或删除的最小片段。单元有一个格式特有的*单元键*，以及一个编解码器（Codec），它知道如何从表中读取该单元、如何写回表中（见[格式](#格式)）。除 docker 之外的每种格式都在通用软件包表上共用**一个通用编解码器**，由该格式的 `storage.Federation` 描述符参数化；docker 在它自己的专用表上使用自己的编解码器。

| 种类 | 它是什么 | 单元键示例 |
|---|---|---|
| `artifact` | 一个内容寻址对象加上它的元数据行 | cargo `name@version`；docker 清单 `m:<image>@sha256:…`；go `module@version`；helm `name@version`；maven `repo_path`；npm `@scope/name@1.2.3`；nuget `id@version`；pypi `name/version/filename`；raw `path` |
| `ref` | 指向另一个单元的可变指针 | npm 分发标签 `name#tag`；docker 标签 `t:<image>:<tag>` |

blob 是内容寻址的（sha256）且不可变，所以它们永不冲突。一切可能冲突的东西都是单元的*行*（某个路径或标签指向哪个 blob，加上它的元数据）。

## 事件日志

每个成员为每个仓库保留一份**日志**。它*按单元键压缩*：每个单元一行，保存该单元的最近一次变更，因此日志的大小以单元数量为界（加上近期的删除记录），而不是以写入次数为界，并且这同一个结构就是全量重新同步所用的完整状态。某个单元较晚的事件会取代较早的那些；中间状态（一个标签被移动五次）不会被重放，只重放最后一次。投递是*由变更数据流驱动的状态传输*：数据流告诉接收方哪些单元变了，接收方去取该单元的当前状态。

事件类型（`event` 列，仅作说明并用于指标）：

| 事件 | 触发时机 |
|---|---|
| `artifact_added` | 插入一条存活的 `artifact` 行，或从回收站恢复 |
| `artifact_deleted` | 一条存活的 `artifact` 行被软删除（放入回收站）或硬删除；该单元成为删除记录 |
| `ref_moved` | 插入、改指或删除了一条 `ref` 行 |
| `metadata_changed` | 一条现有的 `artifact` 行其被复制的列发生变化，而 blob 没变（npm 弃用、cargo yank……） |

### 表结构

这些表属于 0.15 的表结构基线（`migrations/001_baseline.sql`）。

```sql
-- the identity of this instance, generated once
federation_instance (singleton bool PK, instance_id uuid)

repositories.federated boolean NOT NULL DEFAULT false

-- one row per federated repo: the log head and the hybrid logical clock
federation_repos (
  repo_id uuid PK -> repositories ON DELETE CASCADE,
  log_id uuid,                 -- changes if the log is ever reset (cursor reset on peers)
  head_seq bigint,             -- last allocated sequence number
  hlc_wall bigint, hlc_counter int,
  created_at timestamptz)

-- the compacted log AND the state
federation_units (
  repo_id uuid -> federation_repos ON DELETE CASCADE,
  unit_key text,
  kind text,                   -- artifact | ref
  event text,                  -- see above
  seq bigint,                  -- position in the feed; reassigned on every change
  hlc_wall bigint, hlc_counter int, origin uuid,   -- the stamp of the winning write
  base_wall bigint, base_counter int, base_origin uuid,  -- the stamp of the state this change replaced where it was made; NULL = none
  tombstone boolean,
  content_ref text,            -- sha256 of the primary blob, or the ref target
  changed_at timestamptz,
  PRIMARY KEY (repo_id, unit_key));
INDEX (repo_id, seq)

federation_peers (id, repo_id, name, base_url, token_enc, ca_pem, client_cert_enc, client_key_enc,
  enabled, remote_instance_id, remote_log_id, cursor_seq, remote_head_seq,
  last_pull_at, last_success_at, last_error, last_error_at, consecutive_failures, next_attempt_at,
  oldest_pending_at, applied_total, conflicts_total, resync_requested, created_at, updated_at)

federation_deferred (peer_id, unit_key, reason, attempts, next_attempt_at, first_failed_at)

federation_peer_tokens (id, repo_id, name, token_hash, created_at, last_used_at, last_seen_cursor, revoked_at)
```

### 捕获：与变更写在同一事务里

事件由**行触发器**（`AFTER INSERT OR UPDATE OR DELETE`）捕获，作用在 `package_files`、`package_tags` 和 `package_versions` 上（只对更新触发，以便看到版本进入或离开回收站），以及 docker 表 `docker_manifests` 和 `docker_tags` 上。

- 触发器函数是通用的。它们从行的 `unit_key` 列读取单元键，该列由格式的存储在发布时写入，因此新增一种格式不需要新的触发器。
- 触发器在改变该行的语句所属的事务内触发。变更及其日志条目一起提交或回滚，对**每一条**代码路径都成立：上传处理器、API、回收站删除与恢复、清理策略、声明式应用和 docker 垃圾回收器。
- 没有哪个处理器需要记得发出事件，崩溃也不会留下没有事件的变更。在数据库调用之后用 Go 层的发射器，或 Webhook 发布器，都不是事务性的，还得配一个修复任务。

每个触发器首先检查该行所属仓库是否有 `federation_repos` 行（一次主键查找，对每个仓库的每次行变更都会执行；对未联邦的仓库，开销就是这次查找）。如果有，并且这次变更是被复制的状态：

- 只触及易变列（`updated_at`、`download_count`、`last_downloaded_at`、生成的搜索列、扫描状态）的更新会被忽略（触发器会把该行去掉易变列后再比较）。
- 插入一条存活的行，或 `deleted_at` 从有值变为 `NULL` → `artifact_added`（引用则是 `ref_moved`）。
- `deleted_at` 从 `NULL` 变为有值，或对一条存活的行做硬 `DELETE` → 删除记录（`artifact_deleted`）。
- 对已在回收站中的行做硬 `DELETE`（保留期清除）→ 忽略：删除记录已经存在。
- 删除整个仓库永远不会发出单元删除：仓库删除是软删除，而清除会级联带走 `federation_repos`。成员删掉自己的仓库是一次成员关系变更，不是删除制品，绝不能让其他成员的数据被删除。对等节点只会看到该成员的数据流消失（`404`），并被报告为对等节点错误。

触发器用下面的赋值 upsert 单元行：

- `seq`：`UPDATE federation_repos SET head_seq = head_seq + 1 … RETURNING head_seq`。行锁一直持有到事务结束，因此序号按**提交顺序**分配：看到 seq *n* 的读取者已经看到 *n* 以下的每一个 seq。
  - 代价：对同一个联邦仓库的并发写入者会在各自事务期间于该行上串行化。上传是短促的自动提交事务，但往联邦仓库里做大量并行灌入拿到的并行度会比普通仓库低。
  - 一个多语句事务若以不同顺序触及同一仓库的单元，会像任何行锁环路一样死锁。Postgres 会中止其中一个，客户端重试。
- **戳记**（混合逻辑时钟值，见[冲突](#冲突)）。

对已有仓库启用联邦会在一个事务里跑回填（它在执行期间对 `package_files`、`package_versions` 以及 npm 的 `package_tags` 加 `SHARE` 锁，因此**所有**仓库和格式的软件包写入者都要等它）：它创建 `federation_repos` 行，并为每条存活的行创建一个单元，用该行的 `updated_at` 打戳。关闭联邦会删除 `federation_repos` 行（单元和对等节点级联删除）；触发器重新变成空操作。其他成员不受影响。

## 复制

### 拉取，而非推送

每个成员按游标从它的对等节点**拉取**。推送（由源站把每次变更投递到每个对等节点）被否决，原因是：

- 分区或缓慢的对等节点会要求源站在日志之外，额外维护按对等节点的出站队列、重试和死信处理；
- 接收方的位置就是接收方的状态：有了游标，任何一方宕机、重启、还原或重建都不会丢东西；
- 只需可入站可达就够（处于 NAT 或防火墙之后的成员也能拉取）；
- 接收方可以调整应用节奏（带宽、磁盘、配额）。

代价是延迟最多一个轮询间隔（默认 30 s）。一条 `If-None-Match` 式的快速路径（当 `head_seq` 等于游标时，数据流返回 `304`/空）让空闲轮询只花一次轻量请求。

### 协议

**协议 2（0.15）。** 通用软件包表改变了每个单元的 `data` 负载（见下文）以及单元键列，所以 0.15 说的是协议 2，不兼容协议 1。

- `/info` 报告 `protocol: 2`，拉取方拒绝任何其他值。0.14 与 0.15 的混合联邦不可能。
- 升级每个成员（停止、导入、切换；见[升级](../getting-started/upgrading.md#0150)）并重新启用联邦。单元会从导入的内容重建。单元键不变。
- 被应用单元的 `artifact.uploaded` 和 `artifact.deleted` Webhook，其路径是带键文件所属仓库的路径。

所有端点都在 `/federation/v1/` 下，并用绑定到某一个仓库的**对等节点令牌**认证（见[安全](#安全)）；因此仓库由令牌隐含，绝不出现在 URL 中。

| 端点 | 用途 |
|---|---|
| `GET /federation/v1/info` | 握手：`{protocol, instance_id, log_id, head_seq, repo: {name, format}}`。`protocol` 为 **2**；报告其他值的对等节点会被拒绝（协议 1 的对等节点：“upgrade the peer to 0.15 or later”） |
| `GET /federation/v1/log?after=<seq>&limit=<n>` | 数据流：`seq > after` 的单元，按 seq 顺序：`{log_id, head_seq, entries: [{seq, unit_key, kind, event, tombstone, stamp, base?, content_ref, changed_at}], has_more}` |
| `GET /federation/v1/unit?key=<unit_key>` | 单元的*当前*状态：`{unit_key, stamp, base?, tombstone, data, blobs: [{sha256, size}], deps: [unit_key]}` |
| `GET /federation/v1/blob?unit=<unit_key>&sha256=<hex>` | 流式传输该单元的一个 blob。只有列在该单元 `blobs` 中的 blob 会被提供 |

**可选的 `GET /federation/v1/vex`。** `federation_repos.vex_publish` 打开的仓库，会回答一份仅包含其 `local` VEX 决策的 OpenVEX 0.2.0 文档。来源为 `csaf` 或 `peer` 的声明永不发布，因此决策不会在成员之间来回弹。没有 `vex_publish` 时，它回答 `404 FEDERATION_NOT_FOUND`。该端点是附加的，协议版本仍为 2：较旧的对等节点回答 `404`，拉取方会把它记进 `federation_peers.vex_error`，不会让拉取失败。拉取方只在对等节点的 `vex_trust` 不是 `ignore` 时询问，时机是在一次成功拉取之后，且最多每小时一次（`vex_synced_at`）。收到的决策按 purl 与拉取方已扫描的制品匹配，并存为 `vex_suggestions`；开启 `apply` 时，在没有其他来源声明的地方，它们也会写入 `vex_statements`（来源 `peer`）。只有操作员接受才会替换已有声明。操作员视图：[共享 VEX 决策](../operations/federation.md#共享-vex-决策)。

`/blob` 支持单次 `Range: bytes=N-`（或 `bytes=N-M`）请求：`206` 带 `Content-Range`；其他情况（起点在末尾或之后、后缀或多个区间、单位不是 `bytes`）返回 `416` 配 `Content-Range: bytes */size`；每个回答都带 `Accept-Ranges: bytes`。blob 从 BlobStore 按偏移流式读出，因此续传不会重读前缀。下面的成员关系检查在任何区间被查看之前运行。

`data` 是该单元编解码器的 JSON：该行被复制的列，其中本地 id 和 blob id 换成了 sha256 值。对通用编解码器，它是 `{package, version, files[], tag}`：

- 软件包身份（`name`、`name_key`、`attrs`）；
- 版本（`version`、`version_key`、`metadata`、`created_at`）；
- 该单元的每个存活文件：path、filename、blob 的 sha256、size、role、listed、arch、part、`attrs`、`checksums`、`keyed`、`created_at`，以及该格式各副表的行，含除 `id` 外的每一列；
- 对 `ref` 单元，是标签。

永不复制：id、仓库 id、回收站状态、本地时间戳、`download_count`、`last_downloaded_at`，以及描述符的 `LocalPackageAttrs`（npm 的 `latest_version` 和 `packument_stale`，在应用后本地重算）。服务端永远不会提供不属于令牌所属仓库某个存活单元的 blob，因此该令牌无法用来读取其他仓库或任意存储键。

### 拉取循环（每个对等节点）

1. 在固定连接上取一把按对等节点的咨询锁（同一个实例有多个副本时：一次只有一个在拉取）。
2. `GET /info`。如果 `log_id` 与存储的 `remote_log_id` 不同，或 `head_seq` 低于我们的游标（对等节点被重建或还原），就把游标重置为 0：随后是一次全量合并。`format` 不匹配属于配置错误。
3. `GET /log?after=cursor`，分批进行。
4. 对每个条目按顺序：把条目的戳记与本地单元的戳记比较。
   - 本地戳记 ≥ 条目戳记：无事可做（幂等；我们自己变更的*回声*看起来也是这样）。
   - 否则取回 `GET /unit?key=` 并应用它（见下文）。取回的状态可能比条目更新（其间该单元又变了）；应用最新的状态是正确的。
   - 应用成功后，把游标推进到该条目的 `seq`（按条目或按批持久化）。
5. 只要 `has_more` 就重复；然后睡过一个轮询间隔。

### 应用

应用是**每个单元一个本地数据库事务**，由定义该单元的同一套编解码器代码路径执行：

1. 把本地缺失的 blob（`blobs` 行*和*存储中的对象都算）边哈希边取进一个暂存文件。sha256 必须与单元声明的哈希匹配，否则该单元失败。
   - `storage.CommitBlobs` 在取任何锁之前 `Put` 已暂存的 blob，并带上必需的 `sha256` 元数据。
   - 随后只为数据库操作取按 blob 的锁。在锁下会再次检查该单元的每个 blob 是否存在。
   - 一个被并发删除移走、已暂存的 blob，会从它的暂存文件重新存入。一个此前已在本地、此后消失的 blob 会让该单元以 `storage.ErrBlobGone` 失败；该单元作为 `blob_gone` 被推迟，并按自己的退避重试。
   - 因此并发的 `SafeDeleteBlob` 不可能在引用它的行存在之前删掉一个 blob，而对象存储的 `PUT` 也从不占住锁位。
2. 先应用 `deps`（分发标签需要它的版本，docker 标签需要它的清单，OCI 索引需要它的子清单；这类单元按键从同一个对等节点取回并递归应用）。
3. 在一个事务里，设置 `SET LOCAL oa.federation_apply = 'on'`（它让捕获触发器立即返回）：确保 `blobs` 行存在，写入或软删除单元行，并用**远端戳记**和本地新的 `seq` 写入该单元的日志行（这样本成员自己的数据流现在也包含该单元，其他对等节点可以从这里拉取它），同时把远端戳记观察到本地时钟里。
4. 提交之后：预留/释放配额（`internal/quota`；超过配额会让该单元失败），用 `storage.SafeDeleteBlob` 释放被替换的 blob，通知 `RegenQueue` 消费者（Maven 元数据、npm packument），并发布 `artifact.uploaded` / `artifact.deleted` Webhook，使扫描、SBOM 和 AI 分析看到新内容的方式与本地上传完全一致。

配额按文件预留。由于应用复用通用表，现有的读取路径、列表、搜索和回收站处理被复制的内容时都不需要特例。从对等节点应用的单元与本地上传无法区分，唯一的差别是它之后若被一次复制的删除丢进回收站，其 `deleted_by` 为 `federation:<peer name>`。

### 至少一次与幂等

游标只在单元被应用并提交之后推进。提交与更新游标之间发生崩溃会重新投递该条目；戳记比较让第二次应用成为空操作。重新投递、重复投递以及跨批次乱序都无害，因为应用是*对某个状态按戳记排序的 upsert*，永远不是自增。

### 失败、重试、退避

- 一次失败的拉取（网络、`5xx`、令牌被拒）会记录 `last_error`（分类后的原因，如 `unreachable` 或 `unauthorized (HTTP 401)`，绝不是对等节点的文本；原因会记入日志）、`last_error_at`，递增 `consecutive_failures`，并设置 `next_attempt_at = now + min(maxBackoff, 5 s · 2^n) ± 20 % jitter`。工作进程在此时间之前跳过该对等节点。第一次成功会重置计数器。退避永不放弃：宕机一周的对等节点每 `maxBackoff`（默认 15 min）重试一次，恢复后即追赶上。
- 一个无法应用的**单元**（在源站被隔离、超过配额、源站上 blob 缺失、校验错误）绝不能阻塞数据流的其余部分。3 次立即尝试之后，该条目连同原因停在 `federation_deferred` 中，游标继续前进，该单元在每一轮里按自己的指数退避（上限 1 h）重试。被推迟的单元会连同原因和尝试次数列在健康视图里。手动重新同步会立即重试它们。
- blob 传输使用按次传输的空闲超时，而不是总超时，因此慢链路上的超大 blob 仍能完成。

### 可续传的 blob 传输

blob 会下载到暂存目录（`federation.spoolDir`）中一个按 sha256 命名的**部分文件**，绝不直接写入存储。如果连接中断或拉取被打断，部分文件会保留，下一次尝试向对等节点请求 `Range: bytes=<size of the partial>-`：

- 在一次拉取内，中断的响应体会立即重试，采用指数退避（500 ms 起，翻倍至最多 8 s）。连续四次毫无进展的尝试会让该单元的此次拉取以传输错误结束（随后对等节点照常退避）；任何一次有进展的尝试都会重置计数，因此仍在推进的不稳定链路依然能传完一个大 blob（每次拉取最多 32 次尝试）。部分文件会保留，所以之后的一次拉取，或者当暂存目录位于持久卷上时的一次重启，会从它继续。
- sha256 总是对完整字节计算：续传时先对已有的部分文件重新哈希（不信任上次运行的任何东西），随后对新到达的字节边收边哈希。只有完整摘要等于单元声明哈希的 blob 才会被存储。不匹配会删除部分文件并把该单元作为 `digest_mismatch` 推迟；响应体干净地结束在声明大小之前、或超出声明大小的，同样处理。
- 忽略 `Range` 的对等节点（回答 `200`）会让传输从字节 0 重新开始；`206` 的 `Content-Range` 若不从请求的偏移开始则是错误；对非空部分文件返回 `416`（blob 变了或部分文件已损坏）会从 0 重新开始。
- 暂存目录总共最多保留 `federation.maxPartialBytes`（最先淘汰最旧的写入），并丢弃超过 `federation.maxPartialAge` 未写入的部分文件。清扫在启动后的第一轮以及每 10 分钟运行一次。
- 指标：`openartifact_federation_resumed_total{repo,peer}` 统计续传次数，`openartifact_federation_partial_bytes` 是暂存目录的大小。

续传始终由接收方驱动：对等节点事先不会得知、也不会授权一次传输；接收方请求的是一个它已取回的单元所列出的 blob 的字节，与首次尝试完全一样，并在收到后校验摘要（见[法务约束](#法务约束)）。

### 冲突

冲突只存在于单元行上；blob 永不冲突。

**规则：每个单元最后写入者胜出，按混合逻辑时钟排序；并列时按源实例 id 打破。** 对单元的每次写入都带一个戳记 `(wall, counter, origin)`：

- `wall`：写入实例数据库时钟的 unix 微秒，永不低于该实例为这个仓库见过的任何戳记。
- `counter`：逻辑计数器，在 `wall` 不前进时递增（同一微秒内的多次写入，或本地时钟落后于从对等节点收到的戳记）。
- `origin`：写入者的实例 id。

戳记按 `(wall, counter, origin)` 全序（origin 按其 uuid 的 16 个字节比较）。成员应用一个远端戳记时，会把自己仓库的时钟抬高到至少那个值，因此之后任何本地写入都排在该成员见过的所有内容之后：因果上更晚的写入总是胜出；只有真正并发的写入才由时间再按 origin 决定，并且在每个成员上结果相同。因此所有成员无需互相通话就能算出同一个胜者。

为什么不用其他方案：

- **每个引用声明一个主节点。** 它需要按引用的配置，会让每一次非主写入在主节点不可达时要么不可能（破坏写入可用性，而这正是联邦的理由）、要么只能猜测后续再调和，还需要一套故障转移方案。LWW 不需要配置，并让所有成员在分区期间都可写。
- **向量时钟 / 版本向量。** 它们能*检测*并发但不能解决它；仍需要一个确定性的打破并列规则，而有了它结果就等于 LWW。它们每个单元的开销是 O（成员数），还需要一份成员关系登记表。对“保留两个状态中较新的那个”而言，它们只增加存储和复杂度，却换不来更好的结果。冲突反而可以廉价地检测（见下文）。
- **两个写入者都保留。** 对路径或标签而言，按定义不可能。

属性与限制，直说如下：

- 实例之间的时钟偏移可能让一次物理上更早的写入胜出。HLC 限制了损害，因为学到某个遥远未来戳记的成员不会再继续发出更低的戳记，但并未消除它。请保持实例时钟同步（NTP）。
  - 仓库的时钟只向前走，因此戳记在应用前会被校验。墙上时间比本地时钟超前超过 `federation.maxClockSkew`（默认 5 分钟）、墙上时间为负、或计数器超出 `0..2^24` 的，会把该单元推迟（`clock_skew`），而不是移动时钟。本地时钟追上之后重试即会应用它。
  - 该检查在引擎里（`validateStamp`），不在 `federation_apply_unit` 里，因此不需要迁移。
- 两次并发写入中的一次会被丢弃。输掉的写入**不会**被静默丢弃。每个日志状态都记录它的 **base**：它所替换状态在做出该变更的成员上的已知戳记（`federation_record` 从已有的行读取它；被复制的状态保留它来自那个成员的 base，因此中继不会改变它；当没有前一个状态、该行早于 base 列、或对等节点较旧时为 `NULL`）。一次变更若其 base 为 `b`，说明它替换了一个它见过的状态，所以当且仅当一次变更的 base 早于另一个状态 `s` 时，该变更与 `s` *并发*。当本地状态是在本成员上写入、且与对方不同（删除记录对存活内容，或不同的 `content_ref`）时，计为一次冲突（对等节点的 `conflicts_total`、一条告警和 `openartifact_federation_conflicts_total`），并且：
  - 传入状态更新并替换了它，且传入的 base 缺失或早于本地戳记（写入者没见过我们的变更）；或
  - 传入状态更旧而被跳过，且本地 base 缺失或早于传入的戳记（我们写入时没见过对等节点的变更）。

  顺序覆盖（较新状态的 base 等于或晚于另一个状态）不是冲突，戳记相等或状态没有差异的也不是。发送不带 base 的对等节点按缺失 base 计。跳过规则在单向镜像里也会计数，那种情况下较新的一侧永远收不到那次较旧的写入。被取代的 blob 由常规引用计数释放（若取代是软替换，它会留在该成员的回收站里）。base 列不需要协议版本提升：较旧的成员会忽略多出来的 `base` 字段，也从不发送它。
- “不可变发布”仓库：同一版本在两个成员上以不同内容并发发布，恰好就是一次冲突。联邦用同一条规则让它收敛，而不是让成员永久分歧；`immutable_releases` 继续防止本地覆盖尝试，但由该规则判定的一次被复制的覆盖会被应用并记为冲突。

### 删除与删除记录

删除是一个事件，不是缺席。单元行保留并带 `tombstone = true`、它自己的戳记和一个新的 `seq`，这样：

- 在删除期间处于分区的对等节点，会从数据流学到这次删除；
- 同一单元较早的一次并发上传（更低戳记）不会把它复活，而较晚的一次上传（更高戳记）会正确地重新创建它。

一次复制的删除在该仓库里的应用方式与本地删除相同：按该仓库的保留期软删除进回收站（`deleted_by = federation:<peer>`），保留期为 0 时则硬删除，然后 `SafeDeleteBlob`。在一个成员上做回收站*恢复*，对其他成员就是 `artifact_added`。回收站*清除*不发出任何东西。

删除记录在 `federation.tombstoneRetention`（默认 30 天）之后由一个周期性任务回收。离线时间超过这个期限、随后才重新同步的成员，学不到已被回收的那些删除；它仍持有该制品，而下一次同步会在其他成员上把它*复活*。这是删除记录过期的标准取舍。请把保留期设为你打算扛住的最长分区时间；健康视图会显示每个对等节点落后了多久。

### 环路预防

- 捕获触发器在应用事务内被禁用（`oa.federation_apply`），因此应用一次远端变更绝不会产生一次带新戳记的*新的本地*写入。
- 应用时用**源站的**戳记写入该单元。该单元会出现在本成员的数据流里（这样第三个成员可以从这里拉取它），而它来自的那个成员会看到一个戳记与自己相等、于是什么也不做的条目。环路在一次仅元数据的往返后终止，没有 blob 移动。
- 对某个单元，若它已达到或超过条目的戳记且其 blob 都在，拉取不会去取它的 blob。

### 重新同步与重建

- **重新同步**（手动按钮/API，或在 `log_id` 变化时自动）：把该对等节点的游标重置为 0，并对它的数据流做一遍完整的扫描。它是一次合并，幂等，随时可安全运行：已最新的单元只花一次比较；比较相等的单元，它还会核实 blob 在本地存储中存在，并重新取回缺失的；它会重试每一个被推迟的单元。它绝不因为对等节点缺少某个本地单元就把它删掉（对等节点可能只是还没有它，而且表达删除的是删除记录，不是缺席）。
- **重建已删除的成员**：在替代实例上用 `federated` 创建仓库，把幸存成员加为对等节点，在幸存者上为它签发一个令牌，然后启动拉取。
  - 新成员有新的 `instance_id` 和 `log_id`。它的游标从 0 开始，数据流包含每个单元和删除记录，新成员最终得到完整内容。
  - 幸存者看到替代成员上的 `log_id` 变了，就为它重置游标；此时还没有东西可导入。
  - **从备份恢复**的成员保留其 `log_id`，但它的序列可能落后于对等节点已经走过的位置。恢复后请在每个对等节点上运行*重新同步*；在此之前，健康视图会把 `head_seq < cursor` 显示为错误。

## 安全

### 认证：带作用域的对等节点令牌

对等节点令牌是单独的凭据类型，*不是* API 令牌：

- 格式为 `oafed_<43 base64url chars>`（256 位）。只存储它的 SHA-256（`federation_peer_tokens.token_hash`）；明文在创建时显示一次。
- 它绑定到**某一个仓库**，只授予该仓库上面那些 `/federation/v1/*` 只读端点。它无法触及 REST API、任何格式端点或任何其他仓库；用户/API 令牌、会话以及旧式密钥在 `/federation/v1/*` 上都会被拒绝。联邦路由挂载在 RBAC 中间件链之外，带有自己的认证中间件：它们要求这个专用的*对等作用域*，任何用户、用户组或权限目标都无法获得它。
- 令牌可以由管理员（`manage`）通过 REST API 吊销和列出（名称、创建时间、上次使用、最后看到的游标）；每次签发和吊销都有审计。
- 成员用来与对等节点通话的**出站**令牌存在 `federation_peers.token_enc` 中，用 `internal/crypto`（`OPENARTIFACT_SECRET_KEY`）加密，API 永不返回。

### 传输与 mTLS

- 对等节点必须使用 `https` URL；只有在允许私有地址时才接受明文 `http`（`OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`，用于开发和封闭网络）。
- 对等节点条目可以带一个用于私有 PKI 的**要固定的 CA 包**（`ca_pem`），以及一个可选的、出示给对等节点的**客户端证书和密钥**（`client_cert_enc`、`client_key_enc`，加密存储）。入站 mTLS 由对等节点实例前面的反向代理终止（OpenArtifact 的常见部署）；由代理决定哪些客户端证书可以到达 `/federation/`。它后面仍然要求令牌，所以 mTLS 是纵深防御，不是替代品。服务端原生的入站客户端证书验证不属于 v1。

### SSRF

对等节点 URL 是用户提供的出站目标。它们在写入时用 `netutil.ValidateOutboundURLContext` 校验，每个请求都通过 `internal/netutil` 的 SSRF 安全客户端发出（地址在拨号时检查，因此 DNS 重绑定和重定向到私有地址会被阻止；重定向不携带凭据跟随）。私有和回环目标需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`，与 Webhook 和代理一样。

### RBAC

- 配置对等节点、签发令牌、重新同步和健康视图都是 `/api/v1/repositories/{name}/federation/...` 路由：RBAC 中间件把 `/api/v1/*` 映射到 `manage`，所以只有该仓库的管理员（全局 `manage`，或仓库范围的 manage / 项目所有者）能使用它们。
- 联邦绝不授予访问制品的读或写路径：复制在实例之间移动数据，而客户端对每个成员的访问仍由该成员自己的 RBAC 管辖。
- 应用路径以系统身份行动，而不是以用户身份：它不受该仓库写入权限目标的约束，但受配额约束，而被 `blocked` 的仓库会拒绝它。

## 格式

受支持的格式，是那些状态为*不可变 blob 加上简单、行状的可变引用*、并且其提供的元数据要么在读取时派生、要么由 `RegenQueue` 重新生成的格式：

| 格式 | 单元 | 应用后派生的元数据 |
|---|---|---|
| cargo | crate `name@version`（yank 是一个列） | 稀疏索引在读取时渲染 |
| docker / OCI | 清单（含配置和层）、标签（`ref`） | 无（从行提供） |
| go | 模块 `module@version`（zip + mod） | `@v/list` 在读取时渲染 |
| helm | chart `name@version` | `index.yaml` 在读取时渲染 |
| maven | 每个文件一个单元（`repo_path`） | `maven-metadata.xml`：Maven 重新生成队列 |
| npm | 版本（tarball + 清单）、分发标签（`ref`） | packument：npm 重新生成队列 |
| nuget | 软件包 `id@version` | registration 在读取时渲染 |
| pypi | 文件 `name/version/filename` | 简单索引在读取时渲染 |
| raw | `path` → blob | 无 |

受支持列表就是 `internal/repotype` 中 `Federation: true` 的那组格式：cargo、docker、go、helm、maven、npm、nuget、pypi 和 raw。其他每种格式都被排除，原因如下：

- **Conan、Conda、RubyGems**：Conda 的 `repodata` 和 RubyGems 的序列化规格是整体重新生成的；Conan 的 recipe/软件包修订版与校验和构成一张带有自身并发模型的图。它们各自需要自己的单元设计和测试。
- **Debian 和 RPM**：仓库元数据是*签名*的，按发行版/组件用实例自己的 GPG 密钥生成，与组合仓库状态合并，并与按仓库的重新生成绑定；复制软件包容易，但在成员之间复制或重算一致的签名索引本身就是一套设计（哪个成员签名、密钥分发、`InRelease` 新鲜度）。
- **Ivy 和 sbt**：像 maven 那样的路径文件；推迟只是因为要让第一版测试矩阵保持小，不是技术原因。
- **Terraform/OpenTofu**：模块版本和按平台的 provider zip 是普通的、内容寻址的行，但 provider 的 `SHA256SUMS` 签名是每次请求用仓库的签名密钥算出来的，因此需要决定由哪个成员签名。尚未设计。
- **Ansible、apk、Composer、Nix 和 Pacman**：它们的单元和派生元数据尚未为联邦做过设计或测试。
- **代理仓库和组合仓库**：不是权威内容。

## 与其他功能的交互

- **RegenQueue**：应用绝不在行内重新生成；它调用上传处理器所用的同一批 `NotifyStale` 入口，因此并发的应用会合并（每个键一次运行中加一次待运行）。重新生成的元数据（`repository_metadata`、生成的索引）**永不复制**；每个成员从单元自己渲染，这也是成员在*内容*上一致、但元数据文件不一定逐字节一致的原因。
- **隔离**：隔离是本地状态（扫描结果按成员各自独立）。当前在源站被隔离的单元**不会被提供**（单元和 blob 端点返回 `423`），在接收方则被推迟，直到解除隔离。被应用的单元由接收方按自己的策略通过 `artifact.uploaded` 事件扫描。接收方的隔离不会被反向传播。
- **回收站与不可变发布**：见[删除](#删除与删除记录)和[冲突](#冲突)。被丢进回收站的单元就是一条删除记录。
- **配额**：应用像上传一样预留配额；超过配额会按原因 `quota` 把该单元停在 `federation_deferred` 中。
- **存储分层、预签名下载、备份**：不受影响；被复制的 blob 就是普通的 blob。联邦表属于数据库备份的一部分。

## 可观测性

在 API 和仓库设置页中,按对等节点展示:`enabled`、`last_success_at`、`last_error` / `last_error_at`、`consecutive_failures`、`cursor_seq` 与 `remote_head_seq` 的对比(**积压**,以单元计)、**滞后**(最旧未应用条目的存续时长,追平时为 0;由 `oldest_pending_at` 得出)、`deferred` 单元及其原因、`conflicts_total`、`applied_total`。

Prometheus 指标(标签 `repo`、`peer`):`openartifact_federation_lag_seconds`、`openartifact_federation_backlog_units`、`openartifact_federation_applied_total{result}`、`openartifact_federation_conflicts_total`、`openartifact_federation_pull_errors_total`、`openartifact_federation_last_success_timestamp_seconds`、`openartifact_federation_resumed_total`、`openartifact_federation_partial_bytes`。

## 配置

| YAML 键 | 环境变量 | 默认值 |
|---|---|---|
| `federation.enabled` | `OPENARTIFACT_FEDERATION_ENABLED` | `false`(只有为 true 时才存在 `/federation/` 路由和拉取工作进程;为 false 时既不能创建仓库,也不能把仓库标记为 `federated`) |
| `federation.pollInterval` | `OPENARTIFACT_FEDERATION_POLL_INTERVAL` | `30s` |
| `federation.batchSize` | `OPENARTIFACT_FEDERATION_BATCH_SIZE` | 每个 feed 请求 `200` 条目 |
| `federation.maxBackoff` | `OPENARTIFACT_FEDERATION_MAX_BACKOFF` | `15m` |
| `federation.requestTimeout` | `OPENARTIFACT_FEDERATION_REQUEST_TIMEOUT` | `30s`(API 调用) |
| `federation.tombstoneRetention` | `OPENARTIFACT_FEDERATION_TOMBSTONE_RETENTION` | `720h` |
| `federation.spoolDir` | `OPENARTIFACT_FEDERATION_SPOOL_DIR` | 空:操作系统临时目录下的一个目录(要跨重启恢复就使用持久卷;每个实例一个目录) |
| `federation.maxPartialBytes` | `OPENARTIFACT_FEDERATION_MAX_PARTIAL_BYTES` | `10737418240`(10 GiB) |
| `federation.maxPartialAge` | `OPENARTIFACT_FEDERATION_MAX_PARTIAL_AGE` | `24h` |
| `federation.maxClockSkew` | `OPENARTIFACT_FEDERATION_MAX_CLOCK_SKEW` | `5m` |

## 测试计划

单元测试:stamp 的排序与时钟接收规则;退避时间表;编解码器往返;令牌哈希与作用域检查。

集成测试(Postgres,一个进程内运行两个真实服务端实例,配两个数据库和两个 blob 存储):

1. 在两个成员上并发上传不同制品,最终收敛为两者的并集。
2. 分区:停掉对等节点的服务端;两边都写入;再把它恢复;双方都从各自的游标追平;分区期间能观察到滞后和 `last_error`,分区结束后清除。
3. 在双方并发移动同一个标签,两边解析出同一个胜者,落败方计为一次冲突。
4. 删除会传播;一次更早的并发重新上传不会让它复活。
5. 一个被删除的成员通过全量重同步从零重建,并持有每个单元和每个 blob。
6. 联邦端点拒绝用户令牌、其他仓库的对等令牌和匿名调用方;SSRF 默认拒绝回环对等节点。

7. 一次在传输中途被截断的 blob 传输会以 `Range` 请求续传:单元测试覆盖 Range 的解析与响应、被截断的响应体、忽略 `Range` 的对等节点以及摘要不匹配;集成测试检查在发起 range 之前先做成员资格校验。

在 CI 里,集成任务还会启动三个真实服务端二进制,每个各带一个数据库和文件系统存储,把 Docker、npm 和 Raw 仓库组成三角形联邦,并断言:每个节点上发布的内容都能到达其他节点;一次删除以墓碑形式收敛,并且在重同步后仍然有效;分区期间在三个节点上写入同一个键,最终在每个节点上都解析为最后写入者;以及一个 64 MiB 的 blob,其传输被代理在传输中途中断两次,仍能完整到达,`openartifact_federation_resumed_total` 大于 0,且链路上传输的数据不到该 blob 大小的两倍。

实现这些功能的 PR 里记录了一次冒烟测试,使用两个真实的服务端二进制和真实客户端。

## 未来工作

尚未实现:被排除格式的联邦;推送辅助唤醒(某个对等节点在自身 head 移动时通知另一个,在把拉取作为事实来源的前提下降低延迟);定时的反熵;带指定签名成员的 Debian/RPM;按成员配置的只读模式;原生入站 mTLS;仅在完成上述法律审查后才提供的边缘分发。
