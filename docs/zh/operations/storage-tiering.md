<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 57c69c898ec8f8f486d2ad7c168a61b141fd08e9be37c9a8be4de1766d542648 -->

# 存储层级与生命周期策略

> 简体中文 · [English](../../operations/storage-tiering.md)

用存储层级把冷 blob 放在更便宜的存储上。一个层级是一个存储后端的名字。生命周期策略决定哪些 blob 存放在哪个层级,例如"30 天没有下载后移到 HDD 层级",或"90 天后把发布版本放到 S3"。后台迁移器在层级之间搬移 blob。

客户端看不到任何差别。无论字节放在哪个层级,下载、上传和删除的行为都与之前完全一样。

## 设置冷层级

你需要一个管理员令牌。下面的步骤注册第二个后端、把它变成一个层级、添加一条策略、预览并运行迁移器。

```sh
# register a second filesystem backend and make it a tier
curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -X POST "$OA/api/v1/admin/storage" \
  -d '{"name":"hdd","kind":"filesystem","config":{"path":"/var/lib/artifacts-cold"}}'
curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -X POST "$OA/api/v1/admin/tiering/tiers" -d '{"name":"cold","backend":"hdd","rank":100}'

# policy: after 30 days without a download, move to cold
curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -X POST "$OA/api/v1/admin/tiering/policies" \
  -d '{"name":"cooldown","target_tier":"cold","min_idle_seconds":2592000}'

# preview what would move
curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -X POST "$OA/api/v1/admin/tiering/dry-run" -d '{}'

# run the mover now instead of waiting for the next pass
curl -sS -H "Authorization: Bearer $TOKEN" -X POST "$OA/api/v1/admin/tiering/run"
```

你也可以在[管理 UI](#管理-ui)里做同样的事。在你添加一个 `hot` 之外的层级并启用至少一条策略之前,不会有任何迁移。没有冷层级时,迁移器什么也不做,读取走普通的单存储路径。

## 概念

| 术语 | 含义 |
|---|---|
| 主存储 | 由 `STORAGE_BACKEND` 配置的 blob 存储([存储](storage.md))。所有新上传都落在它上面。 |
| 存储后端 | 在**设置 > 存储后端**里注册的附加后端(`/api/v1/admin/storage`,见[存储后端](storage.md#设置))。文件系统、兼容 S3 的以及其他种类都可用。 |
| 层级 | 映射到一个已注册后端的命名条目。一个后端只能作为一个层级一次。 |
| `hot` | 始终存在、且就是主存储的层级。不能删除它。 |
| 分布 | blob 的字节在哪里。数据库是唯一的权威。 |
| 策略 | 一条规则:"匹配这些条件的 blob 属于这个层级"。 |

## 策略

一条策略表示"匹配所有这些条件的 blob 属于 `target_tier`"。服务端按 `position`、再按创建时间评估策略。**第一个**匹配的已启用策略起决定作用。

- 已经位于其策略目标层级上的 blob 永远不会被改动。
- 不匹配任何策略的 blob 留在原地。
- 没有隐式的移回热层级的操作。需要时用[读取时提升](#读取时提升)。

| 字段 | 含义 |
|---|---|
| `name` | 唯一。显示在日志、计划和日志行里。 |
| `enabled` | 迁移器和模拟会忽略已禁用的策略。 |
| `position` | 评估顺序,数值最小者优先。 |
| `target_tier` | 匹配的 blob 要迁移到的层级名。必填。 |
| `from_tier` | 可选。只有当前位于该层级上的 blob 才匹配。留空表示任何其他层级。 |
| `min_age_seconds` | blob 的年龄(`now - created_at`)至少为这么多秒。 |
| `min_idle_seconds` | 距上次记录到的下载至少为这么多秒。从未被下载过的 blob 从创建时间算起。 |
| `min_size_bytes`, `max_size_bytes` | blob 大小的界限,含端点。要求 `min <= max`。 |
| `repo_glob` | 仓库名的 glob。 |
| `exclude_repo_glob` | 要保护的仓库名 glob。只要匹配的仓库引用了某个 blob,此策略就不会移动它。 |
| `repo_types` | `hosted` 和 `proxy` 的列表。只有来自这些类型仓库的引用才匹配。为空表示任意类型。 |
| `formats` | 包格式(`docker`, `maven`, `npm`, ...)。匹配其中之一即可。 |
| `path_glob` | 对仓库内制品路径的 glob: Docker 是镜像名,Maven 是仓库路径,npm 是软件包名。 |

一条策略至少需要一个条件。只有目标层级、没有条件的策略会迁移每一个 blob。

blob 会去重,所以一个 blob 可能被多个仓库和格式引用。只要**任意**一个引用同时满足仓库、类型、格式和路径条件,就算匹配。年龄和空闲作用于 blob 本身。

`exclude_repo_glob` 优先于匹配: 只要**任意**一个引用来自匹配的仓库,此策略就不动这个 blob。这包括软件包文件、Docker 数据和代理缓存,也包括发布包条目、生成的元数据、增量包、SBOM 和待处理的 Nix 上传,回收站中的仓库同样算在内。不带该排除项的后续策略仍可以移动这个 blob。

Glob 语法:

- `*` 匹配除 `/` 之外的任意一串字符。
- `**` 匹配包括 `/` 在内的任何内容。开头的 `**/` 也可以匹配完全没有前缀的情况。
- `?` 匹配除 `/` 之外的一个字符。
- 其他一切,包括多字节字符,都按字面处理。
- 一个 glob 最多 256 个字符。

例如,"90 天后把发布版本移到 S3 层级":

```json
{
  "name": "releases-to-s3",
  "target_tier": "archive",
  "min_age_seconds": 7776000,
  "repo_glob": "*-releases",
  "formats": ["maven"]
}
```

示例,"从上游注册表缓存的文件空闲 60 天后迁走,我们自己的软件包留在热层"。它也适用于以后新增的代理仓库,并且永远不会移动某个被排除的仓库同时持有的 blob:

```json
{
  "name": "cold-upstream-cache",
  "target_tier": "cold",
  "min_idle_seconds": 5184000,
  "repo_types": ["proxy"],
  "exclude_repo_glob": "internal-*"
}
```

仅用 `repo_types` 无法保护托管仓库和代理仓库共享的 blob: 代理引用会匹配。请用 `exclude_repo_glob` 指定要保护的仓库。

### 模拟

`POST /api/v1/admin/tiering/dry-run` 显示一轮会迁移哪些内容。它针对当前 blob 评估已保存的策略,或者一条你尚未保存的草稿策略。报告包含:

- blob 数量和字节数;
- 按路径(`from` 层级、`to` 层级)和按策略的合计;
- 最多 200 个 blob 的样本。

模拟只读取。它不改变任何分布、任何日志条目、任何对象。它使用与迁移器相同的匹配代码,并排除已经有迁移在途的 blob。每次请求最多扫描 200 000 个 blob。当 `truncated` 为 true 时,这些合计是下限。

## 限流

| 控制项 | 默认值 | 效果 |
|---|---|---|
| `tiering.maxBytesPerSecond` | 64 MiB/s | 进程内每次复制和回读共享同一个速率限制器。无论同时迁移多少个 blob,迁移器的总带宽都保持在限值以下。`0` 取消限制。 |
| `tiering.concurrency` | 2 | 同时复制的 blob 数量。 |
| `tiering.batch` | 200 | 一轮最多迁移的 blob 数量。每个服务端副本的扫描位置会在轮次之间延续,所以大量积压会分几轮逐步清空。 |
| `tiering.interval` | 5 分钟 | 计划轮次之间的暂停时间。`0` 停用计划,`POST /api/v1/admin/tiering/run` 仍然可用。 |

一轮的时长上限为两小时,并会响应关闭信号。被中断的一轮会留下日志条目,由下一轮完成。

## 配置

设置在 YAML 文件或环境变量里的 `tiering:` 下([配置](../getting-started/configuration.md))。层级和策略是数据,通过 API 管理。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_TIERING_ENABLED` | `tiering.enabled` | `true` | 运行后台迁移器。关闭时不迁移任何内容,读取仍可从每个层级工作,`POST /run` 返回 `409`。 |
| `OPENARTIFACT_TIERING_INTERVAL` | `tiering.interval` | `5m` | 轮次之间的暂停时间。`0` 停用计划。 |
| `OPENARTIFACT_TIERING_BATCH` | `tiering.batch` | `200` | 每轮最多迁移的 blob 数量(至少 1)。 |
| `OPENARTIFACT_TIERING_CONCURRENCY` | `tiering.concurrency` | `2` | 并行迁移数(至少 1)。 |
| `OPENARTIFACT_TIERING_MAX_BYTES_PER_SECOND` | `tiering.maxBytesPerSecond` | `67108864` | 共享的复制带宽上限。`0` 表示不限制。 |
| `OPENARTIFACT_TIERING_VERIFY_READBACK` | `tiering.verifyReadback` | `true` | 迁移完成前从目标层级重新对每次复制做哈希。 |
| `OPENARTIFACT_TIERING_ACCESS_FLUSH_INTERVAL` | `tiering.accessFlushInterval` | `30s` | 记录到的下载多久写入一次。 |
| `OPENARTIFACT_TIERING_REFRESH_INTERVAL` | `tiering.refreshInterval` | `30s` | 每个服务端副本多久从数据库重新加载层级和后端。 |

启用 `tiering.enabled` 时,迁移器在整个轮次(最长两小时)期间占用一个连接池中的数据库连接,每个 blob 锁事务还需要另外两个。把 `database.maxOpenConns` 设为 `0`(驱动默认值)或至少 `4`。服务端在启动时会拒绝更小的值。

### 多个服务端副本

每个服务端副本都必须能访问每个层级的后端。无法打开某个层级的副本会把它标记为不可用,层级列表会显示这一点。该副本会回退到其他层级。迁移器只在它能打开的层级之间搬移。打开失败的后端(例如尚未就位的挂载)会在每次刷新时重试,并自行恢复。

### 每个层级都需要自己的存储

两个解析到同一位置的层级会让复制变成空操作,而清理步骤会删掉唯一的一份副本。因此,与主存储或另一个层级指向同一位置的层级会被标记为不可用。层级列表显示 `available: false`,服务端只记录一次原因。

服务端比较每种后端的规范位置:

- **filesystem:** 解析符号链接、`.` 和 `..` 之后的真实路径。路径相等、一个路径位于另一个层级的目录内、一个目录包含另一个层级的目录,以及两个路径是同一个 inode,都算冲突。
- **兼容 S3(S3、Garage、SeaweedFS):** 端点加存储桶。协议(scheme)、大小写和末尾斜杠都忽略。
- **GCS:** 存储桶。
- **Azure:** 账户加容器。
- **OCI:** 端点加仓库。

同一个存储桶内的不同前缀不会被区分,所以要使用不同的存储桶。检查在后端被打开之前运行,所以不会在指向同一位置的路径下创建目录。迁移器在记录一次迁移之前会再次检查。

## 读取、读取时提升与访问跟踪

### 透明读取

所有 blob 访问都经过一个包装主存储的分层存储。一次读取按以下顺序尝试这些地方:

1. 最近一次找到该 blob 的层级,取自一分钟的内存缓存。
2. 数据库报告的分布。
3. 主存储,然后是其余层级。

没有该 blob 或发生故障的层级,会把读取交给下一个层级。因此,主存储宕机时,冷层级上的 blob 仍然可读,而且读取它无需等待主存储。例外是迁移后的第一分钟: 不久前读取过该 blob 的服务端副本仍会先询问主存储,因此如果主存储挂起(而不是拒绝连接),这次读取可能延迟或失败。层级不是副本: 如果 blob 所在的唯一层级宕机,就无法读取它。

当没有任何层级能提供该 blob 时,返回途中遇到的第一个故障: 查询分布时的数据库故障、本服务端无法打开的层级,或后端错误。因此,损坏的层级会返回 `500` 或 `503`,永远不会返回 `404`。存在性检查遵循同样的规则。

上传新的 blob 仍然需要主存储。

在下载开始时完成的一次迁移对客户端不可见。源副本只在分布改变之后才被删除。在清理前刚好打开了源文件的下载在文件系统层级上能继续读取,因为已打开的文件在删除后依然存活。在对象存储层级上,输掉这次竞争的下载会像任何被中断的传输一样失败,重试即可成功。

### 写入与删除

新的 blob 写入主存储。对已有记录的 blob 重新上传会写入该记录所指定的层级,因此永远不会产生第二份副本。见[与迁移竞争的写入](#与迁移竞争的写入)。已删除的 blob 不再有记录:如果在其数据被清除之前重新上传,它会写入主存储,留在其他层级上的副本会排队等待删除。

删除保持其通常语义: blob 只通过[去重与删除](storage.md#去重与删除)中描述的、受锁保护且带引用计数的路径被移除。这会删除每个层级上的每一份副本。删除一个 blob 会立即移除它的记录,并把每个拥有副本的层级的字节排队等待[延迟删除](#旧副本的延迟删除)。如果 blob 的分布指向本服务端无法解析的层级,删除会失败并保留记录,这样字节永远不会成为孤儿。延迟删除会询问每一个可能持有这些字节的层级: 当其中一个失败时,删除会保持排队并重试,而不是被报告为已完成。列表和存在性检查会查看所有层级。

### 读取时提升

在冷层级上设置 `promote_on_read`,让迁移器在 blob 被下载后把它拉回主层级。

- 在每一轮中,开启提升的层级上,上次记录到的下载晚于上次分布变更的 blob 会成为提升候选。它们通过相同的[日志化协议](#一次迁移如何工作)移到主层级(原因 `promote-on-read`)。
- 如果某条已启用的策略会立即把它送回去,该候选就不会被提升。因此"30 天未下载"策略与读取时提升搭配使用时不会形成循环。
- 提升在后台的下一轮中进行。触发它的那次读取由冷层级提供。

### 访问跟踪

基于空闲的策略和提升都需要知道 blob 上次被下载的时间。

- **何时启用。** 只有在主层级之外至少存在一个层级时,跟踪才会运行。只有一个存储时不记录任何内容,所以普通安装不付出任何代价。
- **历史。** 跟踪在你添加第一个冷层级时开始。在那之后某个 blob 被读取之前,空闲策略把它视为自创建起就一直空闲。
- **什么算数。** 只有发往原生仓库协议(`/repos/...` 和 `/v2/...`)的 `GET` 和 `HEAD` 请求。API 调用、复制以及迁移器自身的读取都不算。
- **成本。** 跟踪器在内存中批量收集下载,每 `tiering.accessFlushInterval`(30 秒)写入一次。只有当记录的时间超过一小时时,它才推进 blob 的上次访问时间,所以一个热 blob 每小时最多产生一次数据库写入。
- **迁移后的首次读取。** 当记录到的访问不晚于上次分布变更时,服务端也会记录一次读取,所以这次读取永远不会丢失。
- **崩溃。** 崩溃最多丢失尚未写盘的若干秒访问时间。之后 blob 会显得略空闲一些。

## 一次迁移如何工作

一次迁移先复制字节,最后才改变分布。在每一时刻,blob 都有一个权威的分布,且其字节都可读。在任何时刻崩溃都只会留下一个有效的分布,不会丢失任何东西。下一轮会自行完成或回滚这次迁移。

blob 始终保持按内容寻址。blob id 就是它的 sha256,每个层级上的每一份副本都带有 `{"sha256": "<hex>"}` 元数据,所以任何持有副本的人都能校验它。

每次迁移拥有一个日志条目,以 blob 的 sha256 为键。一个 blob 最多只有一个在途迁移,即使跨服务端副本也是如此。该条目记录源后端和目标后端、原因(策略名或 `promote-on-read`)、大小、状态(`copying` 或 `flipped`)、尝试次数和最后一次错误。这是迁移器保存的唯一状态。

| 步骤 | 发生什么 | 之后的分布 |
|---|---|---|
| 1 认领 | 以状态 `copying` 创建日志条目。如果该 blob 已有条目,迁移器就使用已有的那个。 | 源 |
| 2 复制 | 源字节经限流器流向目标后端,途中计算哈希。哈希不匹配(源损坏)会删除目标对象并使迁移失败。如果目标已持有大小正确的对象(一次续传的迁移),则跳过复制。 | 源 |
| 3 校验 | 目标对象必须以记录的大小存在。开启 `tiering.verifyReadback`(默认开启)时,还会回读它,并把它的 sha256 与 blob id 比较。错误的副本会被删除,以便重试时重新写入。 | 源 |
| 4 切换 | 在上传者和删除者使用的每个 blob 锁之下,服务端重新检查目标副本仍以正确的大小存在。然后它把分布改为目标,但仅当分布仍是本次迁移的源时,并把条目标记为 `flipped`。这一切都在一个数据库事务里完成。 | **目标** |
| 5 清理 | 在 blob 锁之下,如果分布仍是目标,服务端把源副本排队等待[延迟删除](#旧副本的延迟删除)。对于任何既非源也非目标的层级上的副本([游离副本](#与迁移竞争的写入))也做同样处理。如果分布已改变或 blob 已不存在,它就不动源副本。 | 目标 |
| 完成 | 删除日志条目。 | 目标 |

切换是唯一改变 blob 所在位置的步骤。它之前的步骤只是增加一份未被引用的副本。它之后的步骤只是移除一份已被取代的副本。

### 服务端在迁移中途停止时会怎样

blob 始终可读,因为读取者会先尝试分布所在的层级,再尝试其他层级([读取](#透明读取))。

| 服务端在何时停止 | 分布 | 下一轮 |
|---|---|---|
| 切换之前(认领、复制或校验之后) | 源 | 继续: 必要时复制、校验、切换 |
| 切换之后(清理期间或之后) | 目标 | 再次把源副本排队等待删除(重复执行是安全的)并完成 |

数据库永远不会指向缺失的副本,因为切换在持有与删除者互斥的锁时检查了目标副本。

其他竞争按同一条规则解决: 数据库里的分布说了算。

- **blob 在复制过程中被删除。** 切换报告 blob 已不存在。目标对象被移除(除非分布就是目标),条目被丢弃。
- **复制期间分布发生变化**(另一个服务端副本,或手动更改)。切换以 `placement changed` 拒绝,未使用的目标副本被移除,条目被丢弃。
- **目标后端不可达或已满。** 迁移失败,尝试计数增加,源保持权威。
- **某个条目的方向错误**(它的源既不等于分布也不等于目标)。迁移器以同样的方式放弃它。

每一轮会在条目还有剩余尝试次数时重试它(连续 5 次)。之后每小时重试一次。`GET /api/v1/admin/tiering/status` 列出待处理的条目,`openartifact_storage_tier_moves_pending` 统计它们的数量。

### 并发

- **整个集群只有一轮。** 第二个服务端副本的轮次会被跳过,而不是排队。
- **同时迁移 `tiering.concurrency` 个 blob。** 同一个 blob 不可能有两个迁移,因为第二次认领会返回第一个条目。
- **删除和切换是有序的。** 切换、旧副本移除和 blob 删除都持有每个 blob 锁。因此删除要么在切换之前完成,切换随后报告 blob 已不存在;要么在切换之后完成,此时会把每个层级的副本排队等待删除。

### 与迁移竞争的写入

写入者先存储字节。然后它们取得每个 blob 锁,检查对象仍然存在(如果删除移除了它,就再次存储),并创建记录。该锁只覆盖数据库操作。

有些写入者在记录周围根本不加锁: 生成的 deb 和 rpm 元数据,以及备份恢复。一次写入读取 blob 的分布,然后开始流式写入它的字节。期间迁移可能切换了 blob,于是字节落在 blob 刚刚离开的层级上。

因此,这一保证不依赖于谁持有锁。分层存储在每一次经由它的写入上强制执行它:

- **写入,然后校验。** 每次写入之后,以及在提升一次[预签名上传](storage.md#预签名上传)之后,存储会重新读取分布。假设 blob 有记录,而该记录现在指向与已写入层级不同的层级。存储随后把刚落盘的副本排队等待在该层级的后端上删除,使用与第 5 步相同的删除队列。排队不需要锁。清扫器在删除副本之前会在 blob 锁之下重新检查分布,如果分布再次指向该层级,就保留这些字节。没有记录的 blob 是一次新上传,它的记录创建在主存储上,所以不会有游离副本。如果存储无法重新读取分布或无法把副本排队,写入就失败。它永远不会留下无人负责的副本。
- **预签名上传遵循分布。** 暂存区位于主存储上。完成一次对位于冷层级上的 blob 的上传时,永远不会把字节复制回主存储。已经持有该 blob 的层级不需要任何东西,因为按内容寻址使字节完全相同。丢失副本的层级会收到流式写入的暂存字节,仍然以校验过的暂存版本为前提。
- **迁移会清理自己身后的痕迹。** 第 5 步把除目标和源之外的每个层级上的副本排队,从而清退游离副本。当时不可达的层级会被跳过并给出警告,所以一个不可达的层级不会拖住与它无关的迁移。

因此,任何不等于 blob 分布的副本,要么正在被迁移(已记入日志),要么已排队等待删除。一旦[清扫器](storage.md#延迟删除-blob)在 `blobDeletion.grace` 之后运行过,blob 的字节就只在其分布所在的层级上。已排队的游离副本永远不会被读取,因为分布指向别处,而删除 blob 会移除它。

服务端副本绝不在不了解自己层级的情况下接受写入。首次层级加载失败时,服务端不会启动。在一次加载成功之前,`/ready` 返回 `503`(`storage tiers not loaded`),并且在连续三个 `tiering.refreshInterval` 都没有成功重载时再次如此。

有一种少见的情况不在保证范围内。通过另一个服务端副本创建的层级会在 `tiering.refreshInterval`(默认 30 秒)内被感知。由尚不知道该层级的副本存储的 blob 会直接进入主存储,不做检查。

### 旧副本的延迟删除

第 5 步不删除源副本。它在删除队列中为它排入一个条目,范围限定在源后端或主存储上。

[blob 删除清扫器](storage.md#延迟删除-blob)在 `blobDeletion.grace` 之后删除该条目,此时不再有正在运行的[备份](backup.md#无锁一致性)可能还需要它。只有当 blob 的分布不再是该后端时它才删除,所以被移回该后端的 blob 会保留自己的字节。对象缺失算作已移除。

在那之前,源层级会持有两份字节。请据此规划你要抽空的层级容量,或者调低 `blobDeletion.grace`。

唯一仍然立即删除的副本,是迁移器自己写入、随后不得不放弃的目标副本,原因是切换被拒绝或 blob 消失了。没有任何备份可能见过它。

## 管理 API

所有端点都位于 `/api/v1/admin/tiering` 下,需要管理员(`manage`)权限。JSON 使用 snake_case。错误使用标准的 `{"error", "code"}` 形式。模式(schema)见 [`openapi.json`](../../../internal/api/openapi.json) 和 [REST API](../integrations/api.md)。

| 方法和路径 | 用途 |
|---|---|
| `GET /tiers` | 带分布统计的层级: 每个层级的 `blob_count` 和 `total_bytes`、`available`(本服务端无法打开该层级后端时为 false)、`promote_on_read` 和 `rank`。 |
| `POST /tiers` | 创建层级: `{"name", "backend", "rank", "promote_on_read"}`。`backend` 是一个已注册的存储后端名。 |
| `PATCH /tiers/{name}` | 更改 `rank` 和 `promote_on_read`。主层级不能提升。 |
| `DELETE /tiers/{name}` | 删除一个层级。 |
| `GET /policies`, `POST /policies` | 列出和创建策略。 |
| `GET`, `PUT`, `DELETE /policies/{id}` | 读取、替换和删除一条策略。替换是完整替换: 省略的条件会被清空。 |
| `POST /dry-run` | 请求体为 `{"policy": {...}, "sample_limit": 20}`,两者都可选。不带 `policy` 时模拟已保存的策略。响应包含 `scanned`、`truncated`、`would_move {count, bytes}`、`routes`、`policies` 和 `sample`。 |
| `POST /run` | 请求迁移器立即启动一轮: `202 {"started": true}`。 |
| `GET /status` | `enabled`、`running`、`interval_seconds`、上一轮(`moved`、`promoted`、`recovered`、`failed`、`skipped`、`bytes`、`scanned`、`aborted`)以及待处理的日志条目。 |

错误情况:

- 后端未知或名称不合法(1-64 个字符: 字母、数字、`.`、`_`、`-`)时,`POST /tiers` 返回 `400 validation_failed`。当名称或后端已经是某个层级时,返回 `409 conflict`。
- 对 `hot` 调用 `DELETE /tiers/{name}` 返回 `400 cannot_delete_primary`。当该层级上有 blob、有策略以它为名或有一次迁移涉及它时,返回 `409 conflict`。检查和删除在同一个事务里运行。
- 配置中禁用了迁移器时,`POST /run` 返回 `409`。无法取得集群锁的一轮(因为另一个服务端副本正在运行一轮)会被跳过。

### 变更层级所用的存储后端

- 对属于某个层级、持有 blob,或是在途迁移的源或目标的后端,`DELETE /api/v1/admin/storage/{name}` 返回 `409 conflict`。当其后端上有一份已退役的副本仍在排队等待删除(`blobDeletion` 的宽限期)时,它也会拒绝该后端(以及对其层级的 `DELETE`);等队列排空后再删除它。
- 当 `PATCH /api/v1/admin/storage/{name}` 会改变某个持有 blob、服务于某个层级或被迁移引用的后端的 `kind` 或 `config` 时,它返回 `409 conflict`。重命名仍然允许。

## 管理 UI

**设置 > 存储层级**(`/settings/tiers`,位于设置中心的"存储"分组下)有四个部分:

- **分布。** 每个层级一行,显示其后端、可用性、blob 数量和字节数,以及读取时提升开关。你在这里添加和删除层级。
- **策略。** 创建、编辑、启用或停用、删除策略。条件用平实的语言描述: 年龄和空闲以天为单位,大小带单位。
- **模拟。** 对所有已保存的策略运行模拟,或者在保存之前对你正在编辑的策略运行。它显示数量、字节数、路径合计和 blob 样本。
- **迁移器。** 状态、上一轮、待处理的迁移,以及一个"立即运行"按钮。

## 指标

标签是层级名和固定的结果字符串,所以基数受层级数量限制。

| 指标 | 类型 | 标签 | 说明 |
|---|---|---|---|
| `openartifact_storage_tier_blobs` | gauge | `tier` | 放置在该层级上的 blob 数量。 |
| `openartifact_storage_tier_bytes` | gauge | `tier` | 放置在该层级上的字节数。 |
| `openartifact_storage_tier_reads_total` | counter | `tier` | 该层级提供的 blob 读取次数。 |
| `openartifact_storage_tier_moves_total` | counter | `from`, `to`, `result` | `result` 是 `moved`、`skipped` 或 `failed`。 |
| `openartifact_storage_tier_moved_bytes_total` | counter | `from`, `to` | 已迁移的字节数。 |
| `openartifact_storage_tier_moves_pending` | gauge | | 等待恢复的日志条目。 |

`openartifact_storage_tier_moves_pending` 应回到 0。一直高于 0 的值意味着某次迁移持续失败。服务端日志中会有一条带错误的 `storage tier move failed` 警告,日志条目里保存着最新的错误。

用量 gauge 来自一个缓存的全表聚合。服务端在迁移或提升了 blob 的一轮之后、某个层级出现时重新计算它,其他情况下最多每 30 分钟一次,所以空闲的安装不会在每一轮都扫描 blob 表。序列原地更新,并在其层级被删除时移除。没有冷层级时不发布任何用量 gauge。

gauge 和待处理迁移 gauge 由运行某一轮的服务端副本发布。抓取每个副本并取最新值,例如用 `max by (tier)`,而不是求和。

## 限制

- **任意引用匹配。** 一个去重后的 blob,只要它的任意一个引用匹配,仓库、类型、格式或路径条件就算匹配。要让共享的 blob 保持原位,请使用 `exclude_repo_glob`。
- **实时统计。** 层级列表在你打开它时计算统计。在非常大的安装上,这意味着扫描 blob 表。
- **访问跟踪只覆盖原生协议下载**,分辨率为一小时。仅通过管理 API 或预签名 URL 读取的 blob 不算作已访问。
- **从冷后端预签名下载。** 直接发往冷后端的预签名和重定向下载,只有当该后端支持预签名时才可用。否则服务端会流式传输对象。
- **迁移一次一个 blob。** 大 blob 会在限流允许的范围内一直占用其复制名额。迁移许多大 blob 时,请同时调高 `tiering.concurrency` 和 `tiering.maxBytesPerSecond`。
- **备份与迁移。** 完整备份读取其数据库快照的 blob 记录,并通过分层存储获取每个 blob。备份运行期间被迁移的 blob 从它当时所在的位置读取,其旧副本在备份结束之前不会被移除。你不需要在备份前后暂停迁移器。
- **旧副本会存活到删除宽限期结束。** 在清扫器移除它们之前,被迁移 blob 的旧副本仍然占用源后端([详情](#旧副本的延迟删除))。
- **`POST /run` 落在一个服务端副本上。** 当另一个副本已经在运行一轮时,它会被跳过。计划轮次照常继续。
- **层级变更最多需要 `tiering.refreshInterval`** 才能到达其他服务端副本。
