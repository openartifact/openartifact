<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: d4dc49a142e38d0fd14ab1787029e1f26c87d1ecce67793aa7783a90bc38d7ed -->

# Blob 复制

> 简体中文 · [English](../../operations/replication.md)

Blob 复制把每个 blob 的第二份副本保存在一个**副本后端**上（另一个存储桶、提供方或目录），并在主存储无法应答时从它提供读取。用它来应对存储桶被删除、磁盘故障或区域中断。

复制不是[备份](backup.md)。删除也会被复制，而且不覆盖数据库。

## 启用复制

设置 `storage.replica.type` 以及 `storage.replica` 下的常规后端键。没有 `storage.replica.type` 时，复制处于关闭状态，什么都不会改变。

文件系统复制到第二个目录或挂载点：

```yaml
storage:
  type: filesystem
  path: /var/lib/artifacts
  replica:
    type: filesystem
    path: /mnt/replica/artifacts
```

S3 复制到另一个区域、账户或提供方下的另一个存储桶：

```yaml
storage:
  type: s3
  bucket: openartifact-eu-west-1
  region: eu-west-1
  replica:
    type: s3
    bucket: openartifact-eu-central-1
    region: eu-central-1
    accessKey: CHANGE_ME
    secretKey: CHANGE_ME
    readFallback: error
    verifyInterval: 12h
```

本地部署的主存储、以 Garage 集群为副本，用环境变量配置：

```sh
OPENARTIFACT_STORAGE_REPLICA_TYPE=s3
OPENARTIFACT_STORAGE_REPLICA_ENDPOINT=http://garage:3900
OPENARTIFACT_STORAGE_REPLICA_BUCKET=openartifact-replica
OPENARTIFACT_STORAGE_REPLICA_REGION=garage
OPENARTIFACT_STORAGE_REPLICA_ACCESS_KEY=CHANGE_ME
OPENARTIFACT_STORAGE_REPLICA_SECRET_KEY=CHANGE_ME
OPENARTIFACT_STORAGE_REPLICA_FORCE_PATH_STYLE=true
```

在已经保存有 blob 的服务端上启用复制不需要迁移步骤。第一次[校验轮次](#校验与修复)会找出副本缺失的每个 blob，并把它的复制任务排队。除非 `verifyInterval` 为 `0`，它会自动启动。在积压清空的过程中观察 `openartifact_replication_backlog`。

### 设置

`storage.replica` 配置块接受与主 `storage:` 块相同的后端键（见[存储设置](storage.md#设置)），外加下面的键。每个键都有 `OPENARTIFACT_STORAGE_REPLICA_*` 环境变量覆盖。[配置参考](../getting-started/configuration.md#blob-复制storagereplica)列出了全部键。

| YAML 键（在 `storage.replica` 下） | 默认值 | 含义 |
|---|---|---|
| `readFallback` | `notfound` | 读取何时转向副本：`notfound`、`error` 或 `off`（见[读取](#读取与读取回退)） |
| `interval` | `5s` | 队列轮次之间的停顿 |
| `batch` | `100` | 每轮领取的操作数 |
| `concurrency` | `4` | 同时复制的 blob 数 |
| `verifyInterval` | `24h` | 完整[校验轮次](#校验与修复)之间的停顿；`0` 表示只在管理员请求时运行一次 |
| `verifyDeep` | `false` | 校验轮次中对两份副本都做哈希，而不是只比较大小（开销大） |
| `maxBackoff` | `1h` | 失败操作的最长重试延迟 |

上传把工作排入队列后也会立即启动一轮。

### 服务端启动时强制执行的规则

- 副本的位置不能与主存储相同：同一个目录、嵌套目录，或同一端点上的同一个存储桶。同一存储上的副本不算副本。
- 指向副本位置的[存储层级](storage-tiering.md)会被标记为不可用并记录日志，而不是被打开。
- 显式设置的 `database.maxOpenConns` 必须至少为 `2 * concurrency + 2`。一个正在被复制或校验的 blob 会为它的锁持有一个连接，还需要另一个连接来执行查询。

### 凭据

副本的凭据与主存储的凭据存放方式相同，放在 YAML 或环境变量里（见[凭据](storage.md#凭据)）。API 从不返回它们。请给副本一个只能在副本位置读写和删除的凭据。

## 复制如何工作

复制是**异步**的。只要主存储处理完上传或删除，操作就算成功。该操作被记录在数据库里一个持久的队列中，由后台工作进程把它应用到副本上。

- **滞后。** 恢复点目标（RPO）就是复制滞后：主存储丢失时已排队但尚未复制的 blob。它通常只有几秒。`openartifact_replication_oldest_pending_age_seconds` 显示它。
- **每个 blob 一个条目。** 队列为每个 sha256 保存最新的操作。排在复制之后的删除会替换它。
- **服务端的多个副本。** 每个服务端副本都会处理队列，且绝不会把同一个 blob 复制两次。如果工作进程崩溃，它的条目会在 15 分钟后回到队列。
- **重试。** 失败的尝试按指数退避重试：5 秒起、逐次翻倍、上限为 `maxBackoff`，并带抖动。条目保留它的尝试次数和最后一次错误，状态里的 `failing` 统计需要处理的数量。什么都不会被丢弃。
- **完整性。** 服务端在把字节流式写入副本时对它们做哈希，并把结果与 blob 的 sha256 比较。不匹配的对象会被移除，该次尝试失败。
- **对删除的防护。** 复制的运行与上传、删除使用相同的每 blob 锁，所以它无法让一个在此期间已被删除的 blob 复活。

## 读取与读取回退

读取走主存储，如果你有[层级](storage-tiering.md)就经过它们。当主存储无法应答时，`readFallback` 决定是否由副本应答：

| 模式 | 副本在这些情况下应答 |
|---|---|
| `notfound`（默认） | 主存储说该 blob 不存在：对象丢失、磁盘丢失、被换成空存储桶 |
| `error` | 主存储说“未找到”或失败（超时、拒绝访问、后端宕机），因此读取能挺过主存储中断 |
| `off` | 从不 |

回退覆盖下载、大小与存在性检查、元数据读取以及元数据工作进程的内部读取。`openartifact_replication_fallback_reads_total{call}` 统计每次回退读取。

- 服务端绝不会从副本提供一个已排队等待删除的 blob。
- 由副本提供的 blob 会被**修复**：服务端在后台把它复制回主存储，每个 blob 最多每分钟一次，在 blob 锁下进行并校验哈希。读取一个丢失 blob 的客户端也会把它治好。
- 写入始终只写主存储。客户端请求永远不会写入副本。
- 即使副本已经有相同的内容，上传的内容仍会存储到主存储。
- 开启[预签名下载](storage.md#预签名-url)时，服务端先检查主存储是否仍持有该 blob，这会多花一次 `HEAD`。只有副本持有的 blob 会经过服务端流式传输，而不是被重定向。

## 删除

删除一个软件包会把它的 blob 排入[延迟删除](storage.md#延迟删除-blob)清扫器。清扫器在 `blobDeletion.grace`（默认 24 小时）之后、且不再有备份需要它时移除这些字节。

有了副本，清扫器会移除主存储上的副本，并把副本上的移除像复制一样排队。因此副本上的副本会在同样的宽限期之后消失，绝不会早于删除。

在移除一份副本之前，工作进程会在 blob 锁下检查该 blob 是否仍未被引用。在此期间被再次上传的 blob 会被保留，它的删除会变成一次复制。

由于副本跟随删除，它只是第二份副本，不是备份。要让已删除的数据可恢复，请使用[备份](backup.md)，或在副本存储桶上使用对象版本控制和生命周期规则。

## 校验与修复

排队的操作只描述复制开启期间所做的改动。一次**校验轮次**会比较整个存储并修复两个方向上的差异。它一次只在一个服务端副本上运行，重启后会从停止的地方继续。

一次校验轮次有三种启动方式：

- 按计划（`verifyInterval`）；
- 首次启用复制时自动启动；
- 通过 `POST /api/v1/admin/storage/replication/verify` 请求。

对于两侧各自列出的每个 blob，校验轮次会比较主存储与副本。它比较大小，或者开启 `verifyDeep` 时比较两份副本的 sha256。

| 发现 | 修复 |
|---|---|
| 在主存储上、副本上缺失 | 排入一次复制 |
| 在副本上、主存储上缺失，且数据库引用了它 | 恢复到主存储，校验哈希，在 blob 锁下进行 |
| 只在副本上，且没有任何引用 | 计入 `unreferenced` 并保持原样，因为清扫器负责删除 |
| 大小或内容不同 | 哈希与 sha256 键匹配的那份副本覆盖另一份；若两份都不匹配，该 blob 计入 `errors` 并记录为损坏 |
| 被数据库引用，但两侧都没有 | 报告为 `lost` |
| 存在一条已排队的删除 | 跳过 |

当一个 blob 记录、一条生成的仓库元数据记录、一条软件包记录或一份当前[灾难恢复边车记录](rebuild-from-storage.md#工作原理)指向该 blob 时，它就算作被引用。因此，丢失的主存储的边车记录会随软件包一起回来。

### 校验的开销与限制

- 每个 blob 在每一侧花一次大小查询，并发上限为 `concurrency`。
- `verifyDeep` 会从两个后端完整读取每个 blob。在大型存储上和云端出流量上要少用。
- 校验用存储自身的列表功能列出主存储。OCI 后端无法列出，所以校验改为遍历数据库的 blob 记录（结果里的 `listing: database`）。
- 当副本无法列出时，只有它持有的 blob 不会被发现。
- 没有 blob 记录的对象（生成的仓库元数据和其他内部写入的对象）只能通过各存储自身的列表发现。当主存储是遍历数据库得到时，改由读取回退和读取修复来修好它们。

## 管理 API

两个端点都只供管理员使用（否则返回 `403`）。

```sh
curl -s -H "Authorization: Bearer $TOKEN" https://artifacts.example.com/api/v1/admin/storage/replication
curl -s -X POST -H "Authorization: Bearer $TOKEN" https://artifacts.example.com/api/v1/admin/storage/replication/verify
```

`GET /api/v1/admin/storage/replication` 返回状态。没有副本时它应答 `{"enabled": false, ...}`。字段如下：

- `enabled`、`replica`（`type` 以及不含凭据的 `location`）和 `read_fallback`；
- `backlog_copy`、`backlog_delete`、`oldest_pending_age_seconds` 和 `failing`；
- `replicated_total`、`replicated_bytes_total`、`last_error` 和 `last_error_at`；
- `verify_requested`、`verify_running` 和 `last_verify`。

`last_verify` 包含 `started_at`、`finished_at`、`deep`、`listing`、`replica_listed`、`checked`、`missing_replica`、`missing_primary`、`mismatched`、`repaired`、`unreferenced`、`lost` 和 `errors`。

`POST /api/v1/admin/storage/replication/verify` 请求一次校验轮次，并以 `202` 应答 `{"requested": true}`。当已有一个轮次正在运行或已被请求时它应答 `409`，没有配置副本时应答 `404`。

路由 `replication` 优先于 `GET /api/v1/admin/storage/{name}`。字面名称为 `replication` 的存储后端记录只出现在列表里。

## 指标与告警

| 指标 | 类型 | 含义 |
|---|---|---|
| `openartifact_replication_backlog{op}` | gauge | 按 `op`（`copy`、`delete`）统计的排队操作 |
| `openartifact_replication_oldest_pending_age_seconds` | gauge | 最旧排队操作的年龄，即复制滞后（空闲时为 0） |
| `openartifact_replication_replicated_total` | counter | 复制到副本的 blob 数 |
| `openartifact_replication_replicated_bytes_total` | counter | 已复制的字节数 |
| `openartifact_replication_failures_total{op}` | counter | 失败的尝试，它们会被重试 |
| `openartifact_replication_enqueue_failures_total` | counter | 无法排入队列的操作；下一次校验轮次会补上它们 |
| `openartifact_replication_missing_primary_total` | counter | 其 blob 不在主存储上的已排队复制 |
| `openartifact_replication_fallback_reads_total{call}` | counter | 由副本应答的读取，按 `get`、`size`、`exists`、`metadata` 分类 |
| `openartifact_replication_verify_checked_total` | counter | 校验检查过的 blob 数 |
| `openartifact_replication_verify_missing_total{side}` | counter | 在 `replica` 或 `primary` 上发现缺失的 blob 数 |
| `openartifact_replication_verify_mismatched_total` | counter | 两份副本不同的 blob 数 |
| `openartifact_replication_verify_repaired_total{side}` | counter | 在 `replica` 或 `primary` 上修复的 blob 数 |
| `openartifact_replication_last_verify_timestamp_seconds` | gauge | 上次校验完成的 Unix 时间（0 表示从未） |

处理队列的服务端副本每 15 秒刷新一次 gauge。建议的告警：

```yaml
- alert: OpenArtifactReplicationLag
  expr: openartifact_replication_oldest_pending_age_seconds > 900
  for: 15m
- alert: OpenArtifactReplicationFailing
  expr: increase(openartifact_replication_failures_total[30m]) > 20
- alert: OpenArtifactPrimaryReadsFromReplica
  expr: increase(openartifact_replication_fallback_reads_total[10m]) > 0
- alert: OpenArtifactReplicaNeverVerified
  expr: time() - openartifact_replication_last_verify_timestamp_seconds > 3 * 86400
```

## 主存储丢失后的恢复

恢复期间保持配置里的 `storage.replica` 不动，让回退继续提供服务。

1. **把主存储指向一个新的空位置**（新的存储桶或目录）。把旧副本保留为副本。在新主存储上找不到任何东西的读取会由副本提供，并自行修复回主存储（`readFallback: notfound`）。
2. **运行一次校验轮次**，用 `POST /api/v1/admin/storage/replication/verify`。它会恢复数据库引用的全部内容，而不只是客户端碰巧读到的那些。跟踪 `last_verify`（`missing_primary`、`repaired`、`lost`）。
3. **处理 `lost` blob。** 一个 `lost` blob 在两侧都不存在。从[备份](backup.md)恢复它，或重新发布它。

如果**数据库**也丢了，见[从存储重建](rebuild-from-storage.md)。

### 把副本变成新的主存储

1. 停止服务端。
2. 交换两个 `storage` 配置块，让副本的键成为 `storage:`。
3. 用一个新的副本或没有副本启动服务端。

不需要数据转换。服务端按 sha256 寻址每个 blob，而每种后端类型都会把该哈希映射到它自己的对象键或文件路径。两个后端可以为同一个 blob 使用不同的路径：

| 后端 | blob 的存放位置 |
|---|---|
| filesystem | `<sha[:2]>/<sha[2:]>` |
| s3、garage、seaweedfs、gcs、azure | `blobs/<sha[:2]>/<sha[2:4]>/<sha>` |
| oci | 仓库里的 `blobs/sha256:<sha>` |

复制通过存储接口复制每个 blob：从一个后端按 sha256 读取字节，再按 sha256 把它们写入另一个后端。因此副本的布局与它作为主存储时其后端类型所期望的一致。当你交换配置块或在后端类型之间复制时，blob 从不需要重命名。

## 与存储层级的配合

复制包裹整个分层存储。

- 写入落在主层级上，并被排入副本的队列。
- 读取在尝试副本之前，会在持有该 blob 的那个层级上找到它。
- 通过清扫器进行的删除会移除每个层级上以及副本上的副本。
- [层级迁移器](storage-tiering.md)不受影响。在层级之间搬移一个 blob 只改变主存储侧保存它的位置，不改变它是否存在。
- 校验会列出每个层级的后端。

## 限制

- 复制是异步的。丢失前的最后几秒可能不在副本上。没有同步模式。
- 副本在宽限期之后跟随删除。它不是备份，也不保留历史。
- 队列存放在服务端的 PostgreSQL 数据库中。复制不复制数据库本身；见[备份](backup.md)和 [PITR](postgres-pitr.md) 指南。
- 使用 OCI 后端时，校验看不到没有 blob 记录的对象，也看不到只存在于副本上的 blob。
- 没有 blob 记录的对象（生成的元数据、重建工具写入的对象）在写入时被复制。只有当后端能列出时，校验才会修复它们。
- 开启预签名下载时，每次预签名重定向都会在主存储上多花一次 `HEAD`。
- 第二份副本会让存储成本翻倍。在云后端上，它还会让初始回填和 `verifyDeep` 的出流量翻倍。
