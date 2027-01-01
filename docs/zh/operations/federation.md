<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 1cc4f719c401a5e14021392bac3482bc7af282bf185305a587cb0f584655add3 -->

# 联邦:在实例之间复制仓库

> 简体中文 · [English](../../operations/federation.md)

联邦让一个托管仓库在两个或更多 OpenArtifact 实例上保持一致。当站点之间的链路中断却仍须继续工作时,就用它。任何成员都接受写入,改动双向流动。

每个实例持有联邦集合中的一个*成员*仓库。没有协调者,复制能挺过网络分区以及整个成员丢失。

联邦**是**:

- 在两个或更多实例之间对托管仓库做点对点复制。
- 拉取式:每个成员读取对等节点的变更日志,拉取自己缺少的内容。防火墙后的成员无需被访问到就能拉取。
- 不限定拓扑:两两、链状、星形和全互联网格都能收敛。
- 异步且最终一致:一个改动最多在一个轮询间隔加传输时间之后出现在其他成员上。

联邦**不是**:

- 边缘节点或发布捆绑包分发。每个成员都是平等、可写的对等节点,没有任何东西被签名、打包或推送到节点。这是有意为之,见[设计文档](../design/federation.md#法务约束)中的法律说明。
- 代理仓库缓存、组合仓库、用户、权限、仓库设置、扫描结果或配额的复制。每个成员各管各的。
- 同步复制或读己之写复制。

完整理由见[设计文档](../design/federation.md)。

## 搭建两个实例

实例 A 是 `https://a.example.com`,仓库为 `libs`。实例 B 是 `https://b.example.com`,仓库为 `libs-b`。两个仓库都是托管仓库且格式相同。各实例的仓库名可以不同。

`TOKEN_A` 和 `TOKEN_B` 是各实例的管理员 API 令牌。需要全局 `manage` 权限(见[安全](#安全))。

1. 在**每个**实例上设置 `federation.enabled: true`(或 `OPENARTIFACT_FEDERATION_ENABLED=true`)并重启。这会启动拉取工作进程并挂载 `/federation/v1` 对等节点端点。见[配置](../getting-started/configuration.md#联邦federation)。
2. 在每个实例上设置 `OPENARTIFACT_SECRET_KEY`,因为出站令牌以加密形式存储。实例之间必须通过 `https` 互相访问。
3. 在两侧为仓库启用联邦:

   ```bash
   curl -sS -X PUT "https://a.example.com/api/v1/repositories/libs/federation" \
     -H "Authorization: Bearer $TOKEN_A" -H 'Content-Type: application/json' \
     -d '{"enabled": true}'
   curl -sS -X PUT "https://b.example.com/api/v1/repositories/libs-b/federation" \
     -H "Authorization: Bearer $TOKEN_B" -H 'Content-Type: application/json' \
     -d '{"enabled": true}'
   ```

4. 在 A 上为 B 创建一个入站对等节点令牌。响应中会一次性给出明文 `oafed_...` 令牌,现在就把它保存下来:

   ```bash
   curl -sS -X POST "https://a.example.com/api/v1/repositories/libs/federation/tokens" \
     -H "Authorization: Bearer $TOKEN_A" -H 'Content-Type: application/json' \
     -d '{"name": "b-site"}'
   ```

5. 在 B 上把 A 添加为对等节点,使用 A 的基础地址和第 4 步的令牌:

   ```bash
   curl -sS -X POST "https://b.example.com/api/v1/repositories/libs-b/federation/peers" \
     -H "Authorization: Bearer $TOKEN_B" -H 'Content-Type: application/json' \
     -d '{"name": "site-a", "base_url": "https://a.example.com", "token": "oafed_..."}'
   ```

6. 要做双向复制,反向再重复一次:在 B 上创建令牌(`POST .../libs-b/federation/tokens`),再把 B 添加为 A 的对等节点(`POST .../libs/federation/peers`,`base_url` 为 `https://b.example.com`)。

只做第 1 到 5 步时,B 单向镜像 A。B 拉取,A 从不从 B 拉取。B 自己的上传会进入 B 的日志,但没人读取它。

在任一侧检查进度和健康状态:

```bash
curl -sS "https://b.example.com/api/v1/repositories/libs-b/federation" \
  -H "Authorization: Bearer $TOKEN_B"
```

状态中列出每个对等节点的游标、积压、延迟、上次成功、上次错误、连续失败次数和延迟单元。向 A 上传一个制品。它会在约一个轮询间隔内出现在 B 上,双向复制时反过来也成立。

同样的数据也在 UI 里:

- **仓库设置标签页**(`/repos/NAME?tab=settings`)的**联邦**小节:启用或停用联邦,创建和吊销令牌,添加、编辑、暂停和移除对等节点,按 **Resync** 并查看延迟单元。令牌明文只显示一次。
- **设置 > 联邦**(`/settings/federation`):服务端状态,以及每个联邦仓库及其对等节点的运行情况。

你也可以一开始就创建联邦仓库:`POST /api/v1/repositories`,带 `"federated": true`。这只对受支持格式的托管仓库有效,且只在 `federation.enabled` 打开时有效。在已有内容的仓库上启用联邦会把每个现有条目记入日志,所以第一次拉取会传输整个仓库。

## 支持的格式

| 格式 | 复制单元 |
|---|---|
| Cargo | crate 版本(含 yank 状态) |
| Docker / OCI | manifest(含配置和层)、tag |
| Go | 模块版本 |
| Helm | chart 版本 |
| Maven | 每个文件 |
| npm | 版本、dist-tag |
| NuGet | 软件包版本 |
| PyPI | 文件 |
| raw | 文件路径 |

不在此表中的格式都不受支持,代理仓库和组合仓库也一样(它们的内容不是权威内容)。只有托管仓库能组成联邦。

- **Conan、Conda、RubyGems**:它们的索引或修订版本图是整体重新生成的,需要各自设计复制单元。
- **Debian 和 RPM**:它们的元数据用实例自己的密钥签名,要让各成员的签名索引保持一致需要另行设计。
- **Ivy 和 sbt**:不是技术限制。它们只是没有纳入第一轮测试矩阵。
- **Terraform/OpenTofu**:尚未设计。模块和 provider 平台都不复制。

派生元数据(Helm `index.yaml`、Maven `maven-metadata.xml`、npm packument、NuGet 和 PyPI 索引)从不复制。每个成员都从复制过来的单元重新生成它,所以各成员持有的内容相同,但元数据文件不一定逐字节一致。各成员仓库的格式必须相同。

## 冲突与删除

一个*单元*是一个被复制的条目:一个软件包版本、一个文件路径、一个 tag。单元记录标明该单元指向哪个 blob,以及它的元数据。blob 按内容寻址,因此从不冲突。*冲突*是指两个成员在任一方看到另一方的改动之前,改动了同一个单元。

*墓碑*是变更日志中一条删除的记录。它告诉其他成员也删除该单元。

### 冲突如何裁决

- **按单元,最新写入获胜。** 每次写入都带一个时间戳,取自做出该写入的实例的数据库时钟,并以实例 id 作为并列时的裁决。每个成员各自比较时间戳,无需互相通信就能选出同一个胜者。
- **看到另一改动之后做出的写入,总是胜过它。** 只有真正并发的写入才按时间裁决,其次按实例 id。
- **tag 移动是确定性的。** 两个成员同时移动同一个 npm dist-tag 或 Docker tag,会在所有成员上收敛到同一个目标。落败的写入被丢弃。
- **冲突会被计数。** 冲突是指两个成员以不同结果改动同一个单元,且双方都没看到对方的改动。每个改动都记录它所替换状态的时间戳(其*基准*)。当一个来自对等节点的改动替换了本地改动,或因为存在更新的本地改动而被跳过时,只有当更新的那次写入的基准早于另一个状态,才算冲突。顺序覆盖——成员在收到另一个成员的改动之后才改动单元——不算冲突,因此从另一个站点移动 Docker tag 或 npm dist-tag 不会被计数。对等节点的冲突计数器和 `openartifact_federation_conflicts_total` 会增加,并记录一条警告。较旧版本的成员不发送基准时间戳;来自这类成员的改动若替换了本地改动,会被计为冲突。
- **不可变发布遵循同样的规则。** 两个成员并发发布内容不同的同一版本算冲突,即使 `immutable_releases` 打开,它仍按最新写入规则收敛。该设置依然会阻止本地的覆盖尝试。

### 时钟偏移

时钟偏移可能让物理上更早的写入获胜,所以要让实例时钟与 NTP 保持同步。

时间戳比接收方时钟超前 `federation.maxClockSkew`(默认 5 分钟)以上的改动不会被应用。计数器不合理的改动也一样。它会被搁置为 `clock_skew`,等接收方时钟追上后由后续重试应用。没有这个上限,一个遥远未来的时间戳会让任何成员之后的所有改动都输给它。

### 删除

- **删除以墓碑的形式到达其他成员。** 每个成员把它当作普通删除来应用:按仓库的保留期移入[回收站](trash.md),保留期为 `0` 时永久删除。`deleted_by` 为 `federation:<peer name>`。
- **更早的并发上传不会让单元复活。** 墓碑胜过发生在删除之前的写入。
- **从回收站恢复**,对其他成员来说就是**一次新的上传**。
- **回收站清空不复制。**
- **删除成员仓库不会删除其他成员上的内容。** 它们会把该对等节点报告为失败(`404`)。

### 墓碑保留期

墓碑在 `federation.tombstoneRetention`(默认 30 天)之后被移除。离线更久的成员无法得知被回收的删除。它仍持有该制品,下一次同步会把它在其他成员上重新创建出来。请把保留期设得长于你希望能挺过的最长分区时长。

## 容错

- **分区。** 对等节点位置是接收方保存的一个游标。当链路或任一侧实例恢复时,拉取从游标处继续并追赶上来,不论中断多久(在墓碑保留期内)。
- **退避。** 失败的对等节点(网络、`5xx`、令牌被拒)会以指数退避重试,从 5 秒起直到 `federation.maxBackoff`,带抖动,且永不放弃。第一次成功就重置。
- **有害单元。** 无法应用的单元(在源端被隔离、超出配额、源端缺少 blob、源端尚未建立索引的 Docker manifest、校验错误)不会阻塞数据流。已知当前无法应用的单元(被隔离、配额、缺少 blob、尚未建立索引)会立即连同原因搁置为*延迟*;因未知原因失败的单元在 3 次拉取失败后搁置为 `apply_failed`。游标继续前进,该单元以自己的退避重试(上限 1 小时)。用 `GET .../peers/{id}/deferred` 或在 UI 中列出它们。
- **不丢事件。** 游标只在单元提交之后前进;崩溃会重放该条目,时间戳比较会让它成为空操作。
- **大 blob。** blob 传输使用空闲超时,所以慢速链路上的大文件也能完成。中途被切断的传输会[续传](#续传中断的传输),而不是重新开始。
- **一个实例的多个副本。** 同一时刻只有一个副本从给定对等节点拉取。

## 续传中断的传输

blob 会以*部分文件*的形式下载到暂存目录,文件名取自该 blob 的 sha256。连接中断时,部分文件保留下来。重试时用 `Range: bytes=<partial size>-` 向对等节点请求剩余部分并追加;一个在 9 GiB 处被切断的 10 GiB 镜像层只需再多花 1 GiB,而不是 10 GiB。

- **重试。** 中断的响应体会立即重试,退避从 500 毫秒到 8 秒。连续五次没有传输任何字节的尝试之后,该单元在本次拉取中停止,对等节点照常退避(见[容错](#容错));部分文件被保留,下次拉取会续传它。有进展的尝试不计入这个上限。
- **校验。** sha256 会针对整个 blob 计算,包括已保留的前缀(每次续传都会重新读取并计算哈希,所以损坏的部分文件无法蒙混过关)。只有摘要与单元声明相符的 blob 才会被存储。不匹配会删除部分文件,并把该单元搁置为 `digest_mismatch`。
- **声明大小。** 单元必须声明每个 blob 的大小:正数,只有空 blob 才能是 `0`。下载会受此约束(响应体绝不会读超过它;更短或更长的响应体都算 `digest_mismatch`),配额会在拉取任何内容之前按它检查,为 blob 记录的大小就是收到并计算哈希的字节数。大于 `server.maxBodyBytes` 的 blob 会被搁置为 `blob_too_large`。
- **摘要不能证明归属。** 已经为实例的另一个仓库(比如一个私有仓库)存储的 blob,不会因为对等节点给出了它的摘要就被关联到联邦仓库:它会从对等节点下载并校验,所以对等节点必须真的有这些字节。只有该仓库自己已经引用的 blob 才会不下载直接复用。
- **无法续传的对等节点。** 对范围请求返回 `200` 的对等节点(较旧版本,或剥掉 `Range` 的代理)会从 0 重新开始传输。对部分文件返回 `416`(blob 已替换,大小不再匹配)的对等节点同样从 0 重新开始。
- **上限。** `federation.maxPartialBytes`(默认 10 GiB)限制暂存目录;超出时先删除最早写入的部分文件,正在下载的除外。`federation.maxPartialAge`(默认 24 小时)删除超过该时长未写入的部分文件。两者在启动时以及每 10 分钟运行一次。
- **位置。** `federation.spoolDir`(`OPENARTIFACT_FEDERATION_SPOOL_DIR`)。留空则使用操作系统临时目录下的一个目录,容器重启后就没了;把它指向持久卷就能跨重启续传。给每个实例各自一个目录:共用同一个目录的实例会互相清理对方的文件。它还需要留出空间,容纳在途的最大 blob 加上你允许的部分文件。
- **没有任何推送。** 续传仍然是接收方请求一个它已拉取的单元所列的 blob 的字节;对等节点用与完整下载相同的单元归属检查来授权每个范围请求。

关注 `openartifact_federation_resumed_total`(每个仓库和对等节点的续传次数)和 `openartifact_federation_partial_bytes`(暂存目录的大小)。部分文件大小持续增长却没有续传,说明部分文件在为永远无法完成的单元不断堆积;检查延迟列表。

## 重新同步、重建与恢复

- **重新同步**:**Resync** 按钮或 `POST .../peers/{id}/resync` 会把游标重置为 0 并合并对等节点的全部状态:已是最新的单元只花一次比较,缺失的 blob 会重新拉取。它绝不会因为对等节点缺少某个东西就删除它。仍然无法应用的单元会回到延迟列表。任何时候都安全。日志被重置的对等节点会被检测到并自动重新同步。
- **重建丢失的成员**:在替代实例上创建仓库,启用联邦,用在幸存成员上签发的令牌把它添加为对等节点,新成员就会拉取全部内容。应当从新成员拉取的幸存成员需要一个由它签发的令牌:编辑对等节点条目(`PATCH .../peers/{id}`,`token`)或添加一个新对等节点。重建的成员有新的日志 id,所以幸存成员会检测到并自动重新同步。
- **从备份恢复**:恢复后的成员可能落在其各对等节点已经越过的位置之后。在恢复成员的所有对等节点上按 **Resync**(在此之前状态会报错,因为对等节点的头部低于游标)。另见[备份](backup.md)。

## 共享 VEX 决策

各成员可以共享[VEX 决策](../security/sbom.md#vex),这样一个站点做出的评估能到达其他站点。两侧都默认关闭共享。发布方成员按仓库选择加入,每个接收方成员按对等节点选择它对这些决策的信任程度。

1. 在发布方成员上,为联邦仓库打开 `vex_publish`:

   ```bash
   curl -sS -X PUT "https://a.example.com/api/v1/repositories/libs/federation" \
     -H "Authorization: Bearer $TOKEN_A" -H 'Content-Type: application/json' \
     -d '{"enabled": true, "vex_publish": true}'
   ```

2. 在接收方成员上,为该对等节点设置 `vex_trust`:

   ```bash
   curl -sS -X PATCH "https://b.example.com/api/v1/repositories/libs-b/federation/peers/<PEER_ID>" \
     -H "Authorization: Bearer $TOKEN_B" -H 'Content-Type: application/json' \
     -d '{"vex_trust": "suggest"}'
   ```

添加对等节点时也可以给出 `vex_trust`。在 UI 中,这两个设置都在仓库设置标签页的**联邦**小节里。

| `vex_trust` | 效果 |
|---|---|
| `ignore` | 默认;不拉取任何内容 |
| `suggest` | 对等节点的决策变为建议,由管理员接受或忽略 |
| `apply` | 制品没有来自其他来源的决策时,对等节点的决策立即记录;其余仍作为建议 |

### 共享什么

- 只有记录在发布方成员自身的决策会被发布。它从[厂商 feed](../security/vex-feeds.md)导入或从另一个对等节点接管的声明不会,所以决策绝不会回声反弹。
- 决策适用于接收方成员中 package URL 相同的制品,且仅当该制品有漏洞扫描时。
- 没有 `vex_publish` 的仓库会用 `404` 应答 VEX 请求。接收方把它记入 `vex_error` 并继续。

### 何时拉取决策

接收方在一次成功拉取之后拉取对等节点的决策,最多每小时一次。上次拉取的时间就是该对等节点的 `vex_synced_at`。拉取失败会设置 `vex_error`,但绝不会让拉取本身失败。和 `last_error` 一样,它是一段简短原因,细节在服务端日志里。

### 审阅建议

对等节点绝不会悄悄覆盖本成员的决策。会替换本地决策、厂商声明或另一个对等节点决策的决策,会一直作为建议保留,直到管理员处理它。

```bash
curl -sS "https://b.example.com/api/v1/repositories/libs-b/vex/suggestions?state=pending" \
  -H "Authorization: Bearer $TOKEN_B"
curl -sS -X POST "https://b.example.com/api/v1/repositories/libs-b/vex/suggestions/<ID>/accept" \
  -H "Authorization: Bearer $TOKEN_B"
curl -sS -X POST "https://b.example.com/api/v1/repositories/libs-b/vex/suggestions/<ID>/dismiss" \
  -H "Authorization: Bearer $TOKEN_B"
```

- `state` 可以是 `pending`(默认)、`accepted`、`dismissed` 或 `all`。
- 一条建议会显示对等节点的状态、理由和声明,它来自哪个对等节点,以及它将要替换的本地决策(`local_status`、`local_source_kind`)。
- **接受**会以来源 `peer` 记录该决策,并替换制品原有的任何决策。它以记录下来的声明作答。
- **忽略**保留当前决策。该建议会一直保持已忽略,直到对等节点改变它的决策。
- 决策在对等节点上发生变化的建议会回到 `pending`。对等节点不再发布的建议会被移除。
- 把对等节点切换为 `ignore` 会移除它的建议。
- 接受和忽略需要该仓库的管理员。它们会以 `vex.suggestion_accepted` 和 `vex.suggestion_dismissed` 记入审计日志。

建议也会列在 UI 中,带接受和忽略操作。

## 监控

指标都带 `repo` 和 `peer` 标签(例外:`_applied_total` 还带 `result`;`openartifact_federation_partial_bytes` 表示暂存目录中部分文件的字节大小,不带标签):

| 指标 | 含义 |
|---|---|
| `openartifact_federation_lag_seconds` | 尚未从对等节点应用的最旧改动的年龄 |
| `openartifact_federation_backlog_units` | 对等节点上已知但尚未应用的单元数 |
| `openartifact_federation_applied_total{result}` | 已应用的单元数,按结果分 |
| `openartifact_federation_conflicts_total` | 由最后写入获胜裁决的并发写入数 |
| `openartifact_federation_pull_errors_total` | 失败的拉取尝试数 |
| `openartifact_federation_last_success_timestamp_seconds` | 上次成功拉取的 Unix 时间 |
| `openartifact_federation_resumed_total` | 中断后通过 `Range` 请求继续的 blob 传输数 |

示例告警规则:

```yaml
groups:
  - name: openartifact-federation
    rules:
      - alert: FederationLagHigh
        expr: openartifact_federation_lag_seconds > 900
        for: 10m
        labels: {severity: warning}
        annotations:
          summary: "{{ $labels.repo }} is {{ $value | humanizeDuration }} behind {{ $labels.peer }}"
      - alert: FederationPeerDown
        expr: time() - openartifact_federation_last_success_timestamp_seconds > 3600
        for: 5m
        labels: {severity: critical}
        annotations:
          summary: "No successful pull of {{ $labels.repo }} from {{ $labels.peer }} for an hour"
      - alert: FederationPullErrors
        expr: increase(openartifact_federation_pull_errors_total[15m]) > 5
        labels: {severity: warning}
      - alert: FederationBacklogGrowing
        expr: openartifact_federation_backlog_units > 1000 and deriv(openartifact_federation_backlog_units[30m]) > 0
        for: 30m
        labels: {severity: warning}
```

把延迟告警设在低于 `federation.tombstoneRetention` 的位置;落后更久的对等节点有让已删除制品复活的风险。健康字段(延迟、积压、上次成功、上次错误、连续失败次数、延迟计数、远端头部与游标)在 `GET .../federation` 和仓库设置标签页的联邦小节里。通用指标设置见[监控](monitoring.md)。

## 安全

- **对等节点令牌**(`oafed_...`)是绑定到**一个仓库**的独立凭据。只存储它们的哈希;明文在创建时显示一次。它们授予对该仓库 `/federation/v1` 端点的读访问,别的什么都没有:不能访问 REST API、不能访问格式端点、不能访问其他仓库。用户令牌、会话和旧版密钥在那里都会被拒绝。令牌可以列出(名称、创建时间、上次使用、上次游标)和吊销;签发和吊销会出现在请求审计日志中。
- **出站令牌**(你添加对等节点时给出的令牌)用 `OPENARTIFACT_SECRET_KEY` 加密存储,API 从不返回。令牌会被发送到对等节点的 URL,所以用 `PATCH` 修改 `base_url` 时必须在同一个请求里带上令牌(否则返回 `400 validation_failed`);存储的令牌会被替换,绝不会沿用到新 URL。
- **错误会被归类,而不是原样拷贝。** 对等节点和延迟单元的 `last_error` 是一组固定原因中的一个,对等节点给出 HTTP 状态时还会带上,例如 `unreachable`、`timeout`、`tls`、`unauthorized (HTTP 401)`、`not_found (HTTP 404)`、`rate_limited (HTTP 429)`、`upstream_error (HTTP 502)`、`protocol_mismatch`、`blocked_address`、`invalid_config`、`invalid_response`、`invalid_unit`、`blob_rejected`、`clock_skew`、`quota_exceeded`、`not_ready`、`internal_error`。对等节点、网络栈或数据库的文本不会被存储或返回;完整原因在服务端日志里(`federation: pull failed`、`federation: unit set aside`)。
- **传输。** 对等节点 URL 必须是 `https`。纯 `http` 以及私有或回环地址只有在 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` 时才被接受(封闭网络、开发环境)。出站调用使用 SSRF 安全客户端:地址在建立连接时检查,指向私有地址的重定向会被拒绝。
- **CA 固定和客户端证书。** 对等节点条目可以携带一个为该对等节点信任的 CA 包(私有 PKI),以及向它出示的客户端证书和密钥;两者都加密存储。入站 mTLS 由对等节点前面的反向代理终止;让它限制谁能访问 `/federation/`。令牌仍然是必需的,所以 mTLS 是纵深防御。
- **RBAC。** 管理对等节点和令牌、重新同步以及健康视图需要全局 `manage` 权限(管理员);联邦路由不会下放给项目所有者。用 `federated: true` 创建仓库同样仅限管理员。联邦绝不会授予对某个成员上制品的读写访问;客户端访问仍然受该成员自身权限的约束。
- **隔离**是本地行为。在源端被隔离的单元不会被提供(`423`),并在接收方上保持延迟直到被解除隔离;复制过来的内容由接收方按自己的策略扫描。

## 审计与 Webhook

从对等节点应用的改动会像本地改动一样,在接收方成员上触发正常的 `artifact.uploaded` / `artifact.deleted` Webhook;对于删除,来源在 `deleted_by` 中可见(`federation:<peer name>`)。对等节点、令牌以及启用/停用操作都是管理 API 调用;它们和其他管理改动一样,由通用的请求审计条目记录(`http.request`,带路由和操作者)。

## 实例标识

每个实例在数据库首次迁移时生成一个 id,报告自身 id 等于正在拉取它的那个实例 id 的对等节点会被拒绝。因此,作为第二个成员使用的数据库副本(克隆,或与原库并排启动的恢复库)无法与它的来源组成对等。请改为空建一个替代成员,让它来拉取。

## 限制

- 不支持 Conan、Conda、Debian、Ivy、RPM、RubyGems、sbt 或 Terraform;代理仓库和组合仓库不能组成联邦。
- 只有最终一致性;复制延迟约为一个轮询间隔。
- 续传需要暂存目录能留存下来:使用默认设置(在操作系统临时目录下)时,部分文件活不过一次容器重启。
- 配额在两侧各自生效。超出接收方配额的单元会被延迟,而不是强行写入。已进回收站的字节和本地删除一样继续计数。
- 应用过来的删除遵循接收方的[回收站](trash.md)设置。
- 处于 `blocked` 的仓库拒绝应用;作为源端时,它既不提供 feed 也不提供文件(`403`,`REPOSITORY_BLOCKED`)。
- 在写事务持续期间,每个联邦仓库同一时刻只有一个写入者(序列号按提交顺序分配)。上传很短,但向联邦仓库大量并行写入会比普通仓库慢。
- 在仓库上停用联邦会丢弃它的日志和对等节点;其他成员不受影响。

## 管理 API

全部位于 `/api/v1/repositories/{name}/federation` 之下,权限为 `manage`。

| 方法和路径 | 用途 |
|---|---|
| `GET /` | 状态:启用标志、令牌、带健康状态的对等节点 |
| `PUT /` | 启用或停用:`{"enabled": true}`;可选 `vex_publish` |
| `POST /peers` | 添加对等节点(名称、基础地址、出站令牌、可选 CA 固定和客户端证书) |
| `PATCH /peers/{id}` | 编辑或暂停对等节点 |
| `DELETE /peers/{id}` | 移除对等节点 |
| `POST /peers/{id}/resync` | 重置游标并合并对等节点的全部状态 |
| `GET /peers/{id}/deferred` | 带原因和尝试次数的延迟单元 |
| `POST /tokens` | 创建入站对等节点令牌(明文只返回一次) |
| `DELETE /tokens/{id}` | 吊销入站对等节点令牌 |

## 对等节点协议

在实例之间使用,用 `Authorization: Bearer oafed_...` 认证。仓库由令牌隐含确定。

| 端点 | 用途 |
|---|---|
| `GET /federation/v1/info` | 握手:协议、实例 id、日志 id、头部序列号、仓库名和格式 |
| `GET /federation/v1/log?after=&limit=` | 变更数据流:序列号之后发生变化的单元 |
| `GET /federation/v1/unit?key=` | 某个单元的当前状态 |
| `GET /federation/v1/blob?unit=&sha256=` | 该单元的一个 blob;支持 `Range: bytes=N-`(`206`,范围无法满足或不支持时返回 `416`) |
| `GET /federation/v1/vex` | 打开 [`vex_publish`](#共享-vex-决策) 时,以 OpenVEX 文档形式给出该仓库自己的 VEX 决策;否则 `404` |

## 排错

| 现象 | 可能原因和修复 |
|---|---|
| 对等节点端点返回 `404` | 该实例上 `federation.enabled` 未打开,或该仓库在那里未启用联邦 |
| 对等节点返回 `401` | 令牌被吊销、输错,或是为另一个仓库签发的;创建新令牌并更新对等节点 |
| 对等节点 URL 被拒 | 不是 `https`,或是私有地址却没有 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` |
| TLS 错误 | 私有 CA:把它固定在对等节点的 CA 包里;如果代理要求 mTLS,检查客户端证书 |
| 格式不匹配错误 | 两个仓库格式不同;联邦要求格式相同 |
| 延迟增长,`consecutive_failures` 上升 | 对等节点不可达或报错;读 `last_error`([安全](#安全)下列出的原因之一;细节在服务端日志里)。它会重试到 `maxBackoff`,并在恢复后追赶 |
| 延迟单元 | 打开延迟列表看原因:在源端被隔离(在源端解除隔离)、超出配额(提高配额)、源端缺少 blob、`not_ready`(源端从备份恢复的 Docker manifest:在那里运行一次[镜像仓库垃圾回收](../formats/docker.md#垃圾回收)后单元就会应用)、`apply_failed`(反复出现的未知失败:读服务端日志,`federation: unit set aside`)、`clock_skew`(对等节点时钟超前:修复它的 NTP,本地时钟追上或提高 `federation.maxClockSkew` 后单元就会应用)、`blob_too_large` 或 `invalid_blob`(对等节点声明的大小超过 `server.maxBodyBytes` 或无效);然后 Resync |
| 报错 "head below cursor",或对等节点日志被重置 | 对等节点从备份恢复或被重建;按 Resync |
| 已删除的制品又回来了 | 执行删除的成员的墓碑在另一个成员同步之前就过期了;再次删除并提高 `tombstoneRetention` |
| 两个成员对某个 tag 不一致 | 并发的移动仍在收敛,或时钟偏移;检查 `conflicts_total` 和 NTP |
| 索引文件逐字节不同 | 符合预期:元数据由每个成员各自重新生成 |
| 联邦仓库上的上传很慢 | 写入者在日志头部串行化;见[限制](#限制) |
