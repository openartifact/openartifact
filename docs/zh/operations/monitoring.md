<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 4aa14aefaf347b170f837018e775d08688b5b362241a0748d0534723f334b98a -->

# 监控与日志

> 简体中文 · [English](../../operations/monitoring.md)

探测服务端健康状况、抓取 Prometheus 指标、导出 OpenTelemetry 数据、读取审计日志，并调整服务端日志。直接看你要的那种信号所在的章节。

REST API、OpenAPI 规范和交互式 API 参考见 [API](../integrations/api.md)。

## 健康与就绪

把负载均衡器或 Kubernetes 的就绪探针指向 `/ready`，把存活探针指向 `/health`。惯用的名字是别名：`/healthz` 和 `/livez` 的响应与 `/health` 完全一致，`/readyz` 与 `/ready` 一致。这些之外的任何路径都不会响应探针：它会落到 Web UI 上。

`/health`、`/ready` 和 `/metrics` 位于公开路由器上：无需登录，也不经过 RBAC。它们仍会通过服务端范围的中间件，所以 `OPENARTIFACT_IP_ALLOWLIST` 和 `OPENARTIFACT_RATE_LIMIT_RPS` 同样作用于探针和抓取器。

```sh
curl -fsS HOST/ready
curl -fsS HOST/health
```

| Endpoint | Status | Body |
|---|---|---|
| `GET /health` | `200` | JSON with `"status":"healthy"` or `"status":"degraded"` |
| `GET /health` | `503` | `{"status":"not ready","reason":"storage tiers not loaded"}` |
| `GET /ready` | `200` | `{"status":"ready"}` |
| `GET /ready` | `503` | `{"status":"not ready","reason":"<reason>"}` |

### /health

`/health` 是存活检查，不是就绪检查。即使数据库或存储宕机，它也响应 `200`；故障在响应体里表现为 `"status":"degraded"`。只有当存储分层尚未加载完成时它才响应 `503`，这只会出现在启动后的一小段时间。

```json
{
  "status": "healthy",
  "version": "<build version>",
  "instance_id": "<OPENARTIFACT_INSTANCE_ID, omitted when empty>",
  "components": {
    "database": {"status": "ok"},
    "storage": {"status": "ok"}
  }
}
```

出错的组件带有 `"status":"error"` 和 `"message":"unavailable"`。原因在服务端日志里，绝不出现在响应中。此时总体状态是 `degraded`。

服务端用 ping 检查数据库。它通过与处理请求相同的存储栈检查存储：

- `s3`、`garage`、`seaweedfs` 和 `gcs`：对存储桶的访问。
- `azure`：对容器的访问。
- `oci`：`GET /v2/`。
- `filesystem`：blob 目录存在，且能在其中写入并删除临时文件。

存储结果缓存 10 秒，每次探测限时 3 秒。因此轮询 `/health` 不会变成对后端的请求，故障也会在这个时间窗内显现。见[存储](storage.md#健康)。

### /ready

`/ready` 在数据库和对象存储都能响应后返回 `200`。否则返回 `503`，并给出以下原因之一：

- `database unavailable`
- `storage unavailable`
- `shutting down`：收到了关闭信号，见[优雅关闭](#优雅关闭与滚动更新)。

`/ready` 只对 S3 系列后端（`s3`、`garage`、`seaweedfs`、`gcs`）检查对象存储，超时 3 秒；结果复用 2 秒，所以大量请求每 2 秒只消耗一次存储桶往返。其他后端不由 `/ready` 探测；它们由 `/health` 覆盖。

主存储属于这些后端并使用[存储分层](storage-tiering.md#透明读取)时，`/ready` 会同时探测后端具备读取检查或健康检查的每个层级，只要有一个成功即可。没有这类检查的层级会被跳过。主存储宕机时，有响应的层级上的 blob 仍然可用（[迁移刚完成时的例外](storage-tiering.md#透明读取)除外），但新的上传会失败；`/health` 会把这次故障报告为 `degraded`，请据此告警。

### 容器健康检查

镜像里没有 shell，也没有 `wget`。Dockerfile 和 compose 文件用二进制自身：

```yaml
healthcheck:
  test: ["CMD", "/app/openartifact", "-healthcheck"]
  interval: 30s
  timeout: 5s
  retries: 3
  start_period: 5s
```

`-healthcheck` 向本地服务端发送 `GET /health`，使用的端口和 TLS 设置取自与服务端相同的配置和环境。它在该响应为 `200` 时退出 `0`，否则退出 `1`，包括 `503` 和连接失败。由于降级时 `/health` 也是 `200`，这项检查能发现进程已死或尚未就绪，发现不了数据库已坏。

### 优雅关闭与滚动更新

收到 `SIGTERM` 或 `SIGINT` 时，服务端按这个顺序关闭：

1. `/ready` 开始返回 `503 {"status":"not ready","reason":"shutting down"}`。`/health` 照常响应。HTTP keep-alive 被关闭，客户端会重连到其他副本。服务端继续处理请求 `server.shutdownDelay` 秒（`SERVER_SHUTDOWN_DELAY`）。第二次信号会跳过剩下的延迟。
2. 监听器停止。进行中的请求最多有 `server.shutdownTimeout` 秒（`SERVER_SHUTDOWN_TIMEOUT`）完成。
3. 后台任务排空（最多 15 秒），worker 停止，审计日志刷盘（5 秒）。

在 Kubernetes 上，把延迟设成没有任何请求会到达已停止接受连接的 Pod：

- 把 `shutdownDelay` 设得大于就绪探针失效所需的时间，再加上 Service 把该 Pod 从端点中移除所需的时间。`10` 是个好值。
- 把 `terminationGracePeriodSeconds` 设为至少 `shutdownDelay + shutdownTimeout`，再加上约 20 秒的排空时间。
- 不要用 `preStop` 的 `sleep` 钩子：镜像里没有 shell。`shutdownDelay` 取代了它。

默认值是就是 `0`：没有延迟，因为在 Kubernetes 之外没有什么需要等待。Helm chart 会替你设好。

## 指标

用 Prometheus 抓取 `GET /metrics`。该端点以 Prometheus 文本格式提供默认注册表中的指标，所以 Go 运行时（`go_*`）和进程（`process_*`）指标会与 `openartifact_*` 各家族一起出现。

`/metrics` 默认拒绝访问。用两个环境变量配置访问（只能通过环境变量，不支持 YAML）：

| `METRICS_AUTH_TOKEN` | `METRICS_ALLOW_ANONYMOUS` | 结果 |
|---|---|---|
| 已设置 | 任意 | 要求 `Authorization: Bearer <METRICS_AUTH_TOKEN>`，否则 `401` |
| 未设置 | 正好是 `true` | 开放，无需认证 |
| 未设置 | 其他任何值 | 所有人都得到 `401`；启动时记录一条警告 |

`METRICS_AUTH_TOKEN` 是静态共享密钥，与 API 令牌无关。只有字面量 `true` 才会启用匿名访问。

```yaml
scrape_configs:
  - job_name: openartifact
    metrics_path: /metrics
    authorization:
      credentials: <METRICS_AUTH_TOKEN>
    static_configs:
      - targets: ["HOST:8080"]
```

### 入门查询

```promql
# error ratio per route
sum by (path) (rate(openartifact_http_requests_total{status=~"5.."}[5m]))
  / sum by (path) (rate(openartifact_http_requests_total[5m]))

# p95 latency per route
histogram_quantile(0.95, sum by (le, path) (rate(openartifact_http_request_duration_seconds_bucket[5m])))

# p95 latency of OCI manifest and blob traffic
histogram_quantile(0.95, sum by (le, path) (rate(openartifact_http_request_duration_seconds_bucket{path=~"/v2/.*"}[5m])))

# upload rate and failure ratio per format
sum by (format) (rate(openartifact_uploads_total[5m]))
sum by (format) (rate(openartifact_uploads_total{result="error"}[5m]))
  / sum by (format) (rate(openartifact_uploads_total[5m]))

# database pool utilisation (1 = every connection checked out)
openartifact_db_pool_connections{state="in_use"} / openartifact_db_pool_max_connections

# average time an acquisition waited, for acquisitions that had to wait
rate(openartifact_db_pool_acquire_wait_seconds_total[5m]) / rate(openartifact_db_pool_acquire_waits_total[5m])

# requests that waited for a database connection, per second
sum by (pool) (rate(openartifact_db_pool_acquire_waits_total[5m]))

# audit events being dropped (should stay 0)
increase(openartifact_audit_dropped_total[1h]) > 0

# a scanner database older than a day (the updater refreshes every 6 h by default)
time() - openartifact_scanner_db_last_success_timestamp_seconds > 86400

# database refreshes failing (the updater retries with backoff, so the old database keeps serving)
increase(openartifact_scanner_db_update_attempts_total{result="failure"}[6h]) > 0
```

内存分配和 CPU 性能分析见[性能](performance.md)。

### 指标家族

生成的[指标参考](../../reference/metrics.md)列出每个家族的类型、标签和说明。下面的表格按需要解释的家族分组。带标签的指标只在其首次观测之后才出现。

#### 请求与上传

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_http_requests_total` | counter | `method`、`path`、`status` |
| `openartifact_http_request_duration_seconds` | histogram | `method`、`path` |
| `openartifact_uploads_total` | counter | `format`、`result` |

- `path` 是处理该请求的路由模板，没有路由匹配时为 `unmatched`。见 [`path` 标签](#path-标签)。
- 耗时直方图的分桶从 0.005 到 10 秒。
- `openartifact_uploads_total` 统计托管上传请求。`format` 是 `apk`、`cargo`、`conan`、`conda`、`deb`、`docker`、`go`、`helm`、`ivy`、`maven`、`npm`、`nuget`、`pypi`、`raw`、`rpm`、`rubygems`、`sbt`、`terraform` 之一。`result` 是 `success`（HTTP 状态码低于 400）或 `error`（400 及以上）。见[什么算一次上传](#什么算一次上传)。

#### Blob 存储

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_blob_bytes_total` | counter | `operation` |
| `openartifact_blob_operation_duration_seconds` | histogram | `operation`、`result` |
| `openartifact_blob_downloads_total` | counter | `mode`、`reason` |
| `openartifact_blob_deletions_pending` | gauge | 无 |
| `openartifact_blob_deletions_pending_bytes` | gauge | 无 |
| `openartifact_blob_deletions_swept_total` | counter | `result` |

- `blob_bytes_total` 统计写入（`operation="put"`）和读取（`get`）的字节数。
- `blob_operation_duration_seconds` 是服务端所见的对象存储延迟。`operation` 是 `put`、`get`、`exists`、`exists_by_sha256`、`delete`、`size` 或 `metadata`；`result` 是 `ok` 或 `error`。它是每次上传的下限：在同步到复制卷的存储上它是几十毫秒，所以每条写入路由的 p50 都差不多。
- `put` 包含读取客户端请求体的时间，所以慢客户端会把它抬大。`get` 是打开对象的时间，不是流式传输的时间。
- `blob_downloads_total` 按投递方式统计 blob 的 `GET`。`mode=redirect` 时 `reason=presigned`。`mode=stream` 时 `reason` 为 `disabled`、`unsupported`、`below_min_size`、`sign_failed`、`repo_lookup_failed` 或 `missing_object`。见[预签名 URL](storage.md#预签名-url)。
- `blob_deletions_pending` 是排队等待[延迟删除](storage.md#延迟删除-blob)的 blob 副本数。它在宽限期内以及备份运行期间增长，之后应该回落。
- `blob_deletions_pending_bytes` 是这些副本入队时记录的大小。在记录大小之前已入队的条目按 0 字节计。清理器删除字节，或因 blob 被重新上传而丢弃条目时，它会下降。
- `blob_deletions_swept_total` 统计清理器的决定：`deleted`（字节已移除）或 `kept`（该 blob 又被引用或又被放回，因此条目被丢弃）。

#### 存储分层

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_storage_tier_blobs`、`openartifact_storage_tier_bytes` | gauge | `tier` |
| `openartifact_storage_tier_reads_total` | counter | `tier` |
| `openartifact_storage_tier_moves_total` | counter | `from`、`to`、`result` |
| `openartifact_storage_tier_moved_bytes_total` | counter | `from`、`to` |
| `openartifact_storage_tier_moves_pending` | gauge | 无 |

- `blobs` 和 `bytes` 两个 gauge 显示各[存储分层](storage-tiering.md#指标)上有多少数据。它们在每次迁移器运行后刷新。
- `moves_total` 的 `result` 为 `moved`、`skipped` 或 `failed`。
- `moves_pending` 统计被中断或失败、等待恢复的迁移。它应该回到 0。

#### 复制、恢复与联邦

这些家族属于 [blob 复制](replication.md)、灾难恢复日志和[联邦](federation.md)。每个名字都以 `openartifact_replication_`、`openartifact_recovery_` 或 `openartifact_federation_` 开头；完整列表见[指标参考](../../reference/metrics.md)。

| 家族 | 该关注什么 | 文档 |
|---|---|---|
| `openartifact_replication_*` | `backlog` 和 `oldest_pending_age_seconds`（复制滞后）应该回到 0；`failures_total` 和 `verify_mismatched_total` 应该保持平稳 | [复制](replication.md) |
| `openartifact_recovery_*` | `journal_backlog` 和 `oldest_dirty_age_seconds` 应该回到 0；`failures_total` 应该保持平稳 | [灾难恢复](disaster-recovery.md) |
| `openartifact_federation_*` | 每个对等节点的 `lag_seconds` 和 `backlog_units` 应该保持很低；对 `pull_errors_total` 和过旧的 `last_success_timestamp_seconds` 告警 | [联邦](federation.md) |

#### 元数据、审计与回收站

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_metadata_regenerations_total` | counter | `format` |
| `openartifact_metadata_regeneration_duration_seconds` | histogram | `format` |
| `openartifact_audit_dropped_total` | counter | 无 |
| `openartifact_audit_retention_deleted_total` | counter | 无 |
| `openartifact_audit_retention_last_run_timestamp_seconds` | gauge | 无 |
| `openartifact_trash_purged_total` | counter | `kind` |

- 元数据再生成只对 `maven`、`npm` 和 `rpm` 计数。该直方图使用与请求直方图相同的分桶。
- `audit_dropped_total` 统计因背压或关闭之后而丢失的审计事件：它们从未写入 `audit_logs`。因背压丢失的事件仍会[流式传输](#通过-otlp-流式传输)；关闭开始之后记录的事件不会。
- `audit_retention_deleted_total` 统计因超过 [`audit.retentionDays`](audit-retention.md) 而被删除的条目。保留期关闭时它保持为 0。
- `audit_retention_last_run_timestamp_seconds` 是本副本上一次无错完成保留期清理的 Unix 时间。在完成一次之前它是 0。
- `trash_purged_total` 统计被保留期清除永久删除的回收站条目，包括仓库（`kind="repository"`）。`kind` 是回收站类别，例如 `maven_artifact` 或 `docker_manifest`。

#### 漏洞数据

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_osv_mirror_last_import_timestamp_seconds` | gauge | `ecosystem` |
| `openartifact_osv_mirror_advisories` | gauge | `ecosystem` |
| `openartifact_osv_mirror_imports_total` | counter | `ecosystem`、`result` |
| `openartifact_osv_mirror_rematch_duration_seconds` | histogram | 无 |
| `openartifact_osv_mirror_findings_total` | counter | `change` |
| `openartifact_exploit_import_attempts_total` | counter | `feed`、`result` |
| `openartifact_exploit_feed_last_success_timestamp_seconds` | gauge | `feed` |
| `openartifact_scanner_install_attempts_total` | counter | `scanner`、`result` |
| `openartifact_scanner_db_update_attempts_total` | counter | `scanner`、`result` |
| `openartifact_scanner_db_last_success_timestamp_seconds` | gauge | `scanner` |

- `osv_mirror_*` 家族描述[本地 OSV 镜像](../security/osv-mirror.md)。`last_import_timestamp_seconds` 是某个生态最近一次成功导入的 Unix 时间；发现导出未变化的一次检查也算。`advisories` 是影响某个生态的在用（未撤回）公告数量。
- `osv_mirror_imports_total` 的 `result` 为 `imported`、`unchanged` 或 `error`。`rematch_duration_seconds` 是把已存储软件包与某个生态变化过的公告重新匹配的时间，分桶从 1 秒到 1 小时。`findings_total` 统计重新匹配改变了结果的发现项：`change` 为 `new`、`updated` 或 `resolved`。
- `exploit_import_attempts_total` 统计 [KEV 和 EPSS 数据源](../security/exploit-signals.md#指标)的导入。`feed` 是 `kev` 或 `epss`；`result` 是 `imported`、`unchanged` 或 `failed`。`exploit_feed_last_success_timestamp_seconds` 变旧时告警。
- `scanner_install_attempts_total` 统计 Trivy 和 Grype 的运行时安装（`scanners.<name>.install: auto`）。`result` 是 `installed`、`reused`（已存在通过校验的副本）、`unsupported_platform`、`download_failed`、`checksum_mismatch`、`extract_failed`、`noexec`、`insecure_location` 或 `failed`。
- `scanner_db_update_attempts_total` 统计 Trivy 和 Grype 的后台漏洞数据库刷新。`result` 是 `success` 或 `failure`；被关闭打断的刷新不计数。
- `scanner_db_last_success_timestamp_seconds` 是上一次成功刷新的 Unix 时间。重启后它从磁盘上数据库的年龄算起。没有数据库的扫描器不出现该指标。

#### 数据库连接池

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_db_pool_connections` | gauge | `pool`、`state` |
| `openartifact_db_pool_open_connections` | gauge | `pool` |
| `openartifact_db_pool_max_connections` | gauge | `pool` |
| `openartifact_db_pool_acquire_waits_total` | counter | `pool` |
| `openartifact_db_pool_acquire_wait_seconds_total` | counter | `pool` |
| `openartifact_db_pool_connections_closed_total` | counter | `pool`、`reason` |
| `openartifact_db_pool_acquires_total`、`openartifact_db_pool_acquire_seconds_total`、`openartifact_db_pool_acquire_canceled_total`、`openartifact_db_pool_connections_created_total` | counter | `pool` |

服务端保持两个到 PostgreSQL 的连接池，`pool` 标签把它们区分开。`pgx` 是大多数查询使用的连接池。`sql` 是第二个连接池，用于逐请求的认证查询、迁移和 worker。两者都受 `database.maxOpenConns` 限制并各自独立打开连接，所以同时最多可能有 `maxOpenConns` 两倍的连接处于打开状态。请据此设置 PostgreSQL 的 `max_connections`。这些 gauge 在 Prometheus 抓取时读取，不在后台采样。

- `connections` 的 `state` 为 `in_use`（已借出）或 `idle`。
- `open_connections` 统计存在的连接数，对 `pgx` 而言包括正在打开的连接。
- `max_connections` 是配置的上限。
- `acquire_waits_total` 统计发现所有连接都忙而不得不等待的获取次数。`acquire_wait_seconds_total` 是它们等待的累计时间。
- `connections_closed_total` 的 `reason` 为 `max_lifetime` 或 `max_idle`。
- 最后四个家族只对 `pool="pgx"` 存在：成功的获取、获取耗时、被取消的调用方放弃的获取，以及打开的连接数。

饱和表现为 `in_use` 接近 `max_connections`，同时 `acquire_waits_total` 和 `acquire_wait_seconds_total` 增长。`connections_closed_total` 速率很高，说明连接池反复打开和关闭连接，而不是复用它们。

#### 遥测

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_telemetry_log_records_dropped_total` | counter | `scope` |
| `openartifact_frontend_telemetry_requests_total` | counter | `signal`、`result` |

`telemetry_log_records_dropped_total` 统计因导出队列已满而未通过 OTLP 导出的日志记录。`scope` 是埋点作用域（审计事件为 `openartifact.audit`）。见[日志记录](#通过-otlp-导出日志记录)。前端家族见[前端遥测](#前端遥测实验性)。

#### `path` 标签

`path` 是处理该请求的处理器的路由模板，绝不是原始 URL。仓库名、软件包名、镜像名、版本、标签和摘要都无法进入标签，所以基数由路由表限定。

- 模板保留其参数名，例如 `/repos/{name}/{pkg}/{version}`。
- 通配路由保留其 `/*`，例如 `/repos/raw/{name}/*` 和 `/repos/maven/{name}/*`。每个通配路由无论服务多少文件，都只是一条时间序列。
- 不匹配任何路由的请求是 `unmatched`。

OCI 仓库由一个通配路由 `/v2/*` 处理。服务端按路径指向的端点拆分它，使用 distribution-spec 的模板：

| `path` | 请求 |
|---|---|
| `/v2/{name}/manifests/{reference}` | manifest 的 get、head、put、delete |
| `/v2/{name}/blobs/{digest}` | blob 的 get、head、delete |
| `/v2/{name}/blobs/uploads` | 开始一次 blob 上传（也包括单体 `POST ?digest=`） |
| `/v2/{name}/blobs/uploads/{uuid}` | 上传状态、分块、完成、取消 |
| `/v2/{name}/tags/list` | 标签列表 |
| `/v2/{name}/referrers/{digest}` | referrers |
| `/v2/*` | `/v2/` 下的其他任何路径 |
| `/v2`、`/v2/_catalog` | 版本检查、目录 |

其他值得知道的模板：`/repos/{name}/*`（向 Go 或 npm 仓库发布，`PUT`）、`/repos/{name}/{pkg}`（npm packument）、`/repos/{name}/{platform}`（conda）、`/*`（Web UI）。

#### 什么算一次上传

`openartifact_uploads_total` 对每个到达上传处理器的托管上传请求计一次，无论客户端协议是什么，因此每种格式都有相同的序列：

- `deb`、`go`（GOPROXY 上传）、`maven`（`PUT`）、`npm`（发布）、`raw`（预签名上传完成）和 `rpm`（API 上传）由各自的处理器计数。
- `apk`、`cargo`、`conan`、`conda`、`helm`、`ivy`、`nuget`、`pypi`、`raw`（直接 `PUT`）、`rubygems`、`sbt` 和 `terraform` 由 HTTP 中间件根据上传路由的响应状态计数（`PUT /api/v1/crates/new`、`POST /charts`、`POST /legacy/`、`PUT /_api/modules/...` 等）。
- `docker` 统计完成推送一个对象的那些请求：manifest 的 `PUT`、完成一次 blob 上传的 `PUT`，以及单体 `POST ?digest=`。开始上传和分块的 `PATCH` 不计数。推送多层会按每层各计一次，再为 manifest 计一次。
- 由多个文件组成的软件包按每个文件请求计一次。一次 Maven 部署会为 POM、jar 和每个校验和发出一次 `PUT`；Conan 和 Ivy/sbt 同理。
- 被认证或 RBAC 拒绝的请求（`401`、`403`）根本到不了路由，不计数。
- 上传路由自己以 `4xx` 或 `5xx` 响应的任何情况都是 `result="error"`：未知仓库、校验、配额、不可变发布、存储故障。

对于预签名的 Raw 上传（`POST /api/v1/repositories/{name}/uploads/{id}/complete`），失败的完成是 `error`。失败情形包括大小或 sha256 不匹配、上传过期、配额和存储错误。对已完成上传的重试完成和中止都不计数。

## OpenTelemetry

OpenArtifact 可以通过 OTLP 把分布式追踪、指标和日志记录导出到任何 Collector（OpenTelemetry Collector、Jaeger、Tempo、Honeycomb 等）。它**默认关闭**：关闭时不安装任何 provider，不创建任何 span，也不发送 `traceparent` 头。

`enabled` 是总开关，该配置块持有所有信号共用的端点、协议、头和 TLS 设置。每个信号在它下面有自己的开关：`traces`（默认开启，所以只写 `enabled: true` 就意味着追踪）、`metrics`、`logs` 和 `audit`。只为已开启的信号创建对应的 provider。

```yaml
telemetry:
  otlp:
    enabled: true
    endpoint: "otel-collector:4317"   # host:port or http(s) URL
    protocol: grpc                    # grpc | http
    headers: {}                       # sent with every export, e.g. authorization
    insecure: false                   # plaintext to the collector
    serviceName: openartifact
    sampleRatio: 1.0
    traces: true
    metrics: false
    logs: false
    audit: false
```

| 键 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | `OPENARTIFACT_OTLP_ENABLED` | `false` | 总开关：没有它什么都不导出；`OTEL_SDK_DISABLED=true` 强制关闭。下面的信号全关时不安装任何东西，服务端启动时记录一条警告 |
| `endpoint` | `OTEL_EXPORTER_OTLP_ENDPOINT` | 空 | `host:port` 或 `http(s)://host:port[/prefix]`；留空使用 SDK 默认值（gRPC 为 `localhost:4317`，HTTP 为 `localhost:4318`）。对于 `http`，会在前缀后追加 `/v1/traces`（`/v1/metrics`、`/v1/logs`）后缀 |
| `protocol` | `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | `grpc`，或 `http`（别名 `http/protobuf`） |
| `headers` | `OTEL_EXPORTER_OTLP_HEADERS` | 无 | `k=v,k2=v2`，值会做百分号解码；在 YAML map 之上合并。视为机密，绝不记录到日志 |
| `insecure` | `OTEL_EXPORTER_OTLP_INSECURE` | `false` | 不用 TLS 连 Collector；`http://` 端点隐含此设置 |
| `serviceName` | `OTEL_SERVICE_NAME` | `openartifact` | `service.name` 资源属性 |
| `sampleRatio` | `OTEL_TRACES_SAMPLER_ARG` | `1` | 记录的**新**追踪的比例（0 到 1）；见[采样](#采样) |
| `traces` | `OTEL_TRACES_EXPORTER=otlp`（`none` 关闭它） | `true` | 分布式追踪；HTTP 服务端中间件、客户端和数据库 span，以及日志关联字段都只在它开启时存在 |
| `metrics` | `OTEL_METRICS_EXPORTER=otlp`（`none` 关闭它） | `false` | 同时通过 OTLP 导出指标，见下文 |
| `logs` | `OTEL_LOGS_EXPORTER=otlp`（`none` 关闭它） | `false` | 应用日志记录也通过 OTLP 导出，日志输出不变；见[日志记录](#通过-otlp-导出日志记录) |
| `audit` | `OPENARTIFACT_OTLP_AUDIT` | `false` | 把每个审计事件作为 OTLP 日志事件导出（作用域 `openartifact.audit`），与 `traces` 无关；见[流式传输审计日志](#通过-otlp-流式传输) |

环境变量优先于 YAML 文件。`OTEL_*_EXPORTER` 变量是逗号分隔的列表：包含 `otlp` 就开启该信号，否则 `none` 关闭它，其他任何值（`zipkin`）被忽略。只设置 `OTEL_EXPORTER_OTLP_*` 变量不会启用遥测：还要设置 `enabled`。表格没有说明的地方，SDK 也会读取其余的标准环境变量：`OTEL_RESOURCE_ATTRIBUTES` 增加资源属性，`OTEL_METRIC_EXPORT_INTERVAL` 设置指标间隔，而 `endpoint` 为空时信号特有的 `OTEL_EXPORTER_OTLP_TRACES_*`、`OTEL_EXPORTER_OTLP_METRICS_*` 和 `OTEL_EXPORTER_OTLP_LOGS_*` 变量生效。`service.version` 会被填上，设置了 `OPENARTIFACT_INSTANCE_ID` 时 `service.instance.id` 也会。导出失败最多每分钟记录一条警告。

### 采样

`sampleRatio` 是服务端记录新追踪的比例，从 0 到 1。

- 携带凭据的请求跟随其 `traceparent`：被采样的父级总是记录，未被采样的父级从不记录。凭据是 `Authorization` 或 `X-Api-Key` 头，或会话 cookie。
- 不带凭据的请求无论其 `traceparent` 说什么，都按 `sampleRatio` 采样。因此匿名客户端无法强制每个请求都被记录和导出。
- 服务端此时不校验凭据，因为 span 在认证之前就开始。发送无效凭据的客户端会被当作已认证处理。

### 追踪什么

| Span | 类型 | 名称 | 说明 |
|---|---|---|---|
| HTTP 请求 | server | `GET /repos/{name}`、`POST /api/v1/repositories/{name}` | chi 路由模板，绝不是原始路径，因此 span 名称的数量由路由表限定；不匹配任何路由的请求只按其方法命名（`GET`），非标准方法是 `_OTHER`。`/health`、`/ready` 和 `/metrics` 不被追踪 |
| 出站 HTTP | client | `HTTP GET` | 代理上游（包括 Go sumdb）、Webhook 投递、OSV 漏洞扫描器、AI 提供方、OIDC 和 SAML 元数据、联邦对等节点，以及 blob 存储的 Azure、OCI 和 GCS compose 调用（S3 SDK 的调用不追踪）。span 持续到响应体被读取，因此覆盖大文件下载的传输过程 |
| 数据库 | client | sqlc 语句名（`GetUserByName`），手写 SQL 为动词（`SELECT`），`batch` | 只在被记录的请求 span 之下，因此后台 worker 不会为每条查询创建一个追踪 |
| Blob 存储 | internal | `storage.put`、`storage.get`、`storage.exists`、`storage.exists_by_sha256`、`storage.delete`、`storage.size`、`storage.metadata`；在 S3 后端 `storage.put` 被拆成 `storage.s3.spool`（请求体被哈希到临时文件）、`storage.s3.head` 和 `storage.s3.upload` | 只在被记录的请求 span 之下；让对象存储延迟作为独立步骤可见，而不是数据库 span 之间的一段空档。只有 `blob.operation` 属性，绝不含 blob id |

服务端 span 在 `5xx` 状态时标记为错误（panic 记录为 `500`），客户端 span 在传输错误和 `4xx`/`5xx` 响应时标记为错误。

属性：服务端 span 上有 `http.request.method`、`url.scheme`、`network.protocol.version`、`http.route`、`http.response.status_code`；客户端 span 上有 `http.request.method`、`url.scheme`、`server.address`、`server.port`、`http.response.status_code`、`error.type`；数据库 span 上有 `db.system.name`、`db.operation.name`、`db.query.summary`、`db.response.status_code`（SQLSTATE）；blob 存储 span 上有 `blob.operation` 和 `error.type`。**其他一概不记录**：请求的路径或查询字符串（令牌在它们里面传递）、`Authorization` 或其他任何头、客户端 IP、用户名、SQL 文本或参数、错误消息（它们会引用 URL 和值；只保留 Go 类型或 SQLSTATE）。

### 传播

入站请求的 W3C `traceparent`、`tracestate` 和 `baggage` 头会被尊重，所以 OpenArtifact 会加入调用方的追踪（一个 CI 作业、一个追踪的反向代理）。在该上下文下发出的**出站请求**（代理上游、Webhook 端点、扫描器、AI 提供方、OIDC 和 SAML）只添加 `traceparent` 和 `tracestate`：它们只标识追踪，别无其他。`baggage` 来自不受信任的客户端，绝不转发；它只在进程内可用。启用追踪后，`X-Trace-Id` 响应头携带 W3C trace id（否则它是一个随机 id，或客户端在它是由 32 个小写十六进制字符组成时发来的那个）。

### 日志关联

启用追踪后，每条 `HTTP request` 日志行都带 `trace_id` 和 `span_id`，与导出的 span 和 `X-Trace-Id` 中的 id 相同：

```json
{"message":"HTTP request","method":"GET","path":"/repos/npm/left-pad","status":200,"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7"}
```

追踪关闭时这些字段不出现。通过 OTLP 导出（`logs: true`）时，同一行是一条日志记录，它自身的 trace 和 span id 就是请求 span 的 id，因此后端无需解析字段就能把它关联到追踪。

目前只有 `HTTP request` 这一行带请求上下文写入。处理请求时记录的其他行（处理器、上传、代理和组合的错误）没有上下文：在 stdout 上它们没有 `trace_id`，通过 OTLP 时其记录也没有 trace 或 span id。

### 通过 OTLP 导出指标

Prometheus 仍是主要接口，`/metrics` 不变。开启 `metrics: true`（或 `OTEL_METRICS_EXPORTER=otlp`）后，同一个注册表（`openartifact_*`、`go_*`、`process_*`）也会通过 OpenTelemetry 的 Prometheus 桥接推送到 Collector，使用相同的端点、协议和头：不存在第二套指标对象，所以两种视图不可能不一致。

### 通过 OTLP 导出日志记录

开启 `logs` 或 `audit` 后，会在相同端点、协议和头（`http` 为 `/v1/logs`）上启动一个 OTLP 日志 provider。`logs` 用于应用日志记录，`audit` 用于埋点作用域 `openartifact.audit` 下的审计事件（见[流式传输审计日志](#通过-otlp-流式传输)）；两者都可以在 `traces` 关闭时工作。`audit_logs` 表仍是审计追踪的事实来源。

开启 `logs` 后，遥测建立起来之后服务端记录的每一行（`LOG_LEVEL` 及以上）也会作为一条记录导出，埋点作用域为 `github.com/openartifact/openartifact`；启动横幅和未加密机密警告出现得更早，只留在日志输出里。配置的[日志输出](#日志)不变：同样的行，同样的字段。每条记录有：

| 记录字段 | 值 |
|---|---|
| body | 消息（`HTTP request`） |
| severity | 来自级别的数字（`debug` 5 DEBUG、`info` 9 INFO、`warn` 13 WARN、`error` 17 ERROR），文本是级别本身 |
| attributes | 该行的字段（`method`、`path`、`status` 等）、`code.file.path`、`code.line.number` 和 `code.function.name`；`error` 字段变成 `exception.type` 和 `exception.message`，文本是日志行中擦除过 URL 和 ticket 后的内容（见下文） |
| trace 和 span id | 请求 span 的 id，用于带请求上下文写入的行（见[日志关联](#日志关联)） |
| resource | 与追踪和指标相同：`service.name`、`service.version`、`service.instance.id` 和 `OTEL_RESOURCE_ATTRIBUTES` |

这些属性就是该行的字段，在离开进程之前被擦除（日志输出本身不变；只有 OTLP 副本被擦除）：

- URL（`url`、`uri`、`upstream_url`、`upstream`、`endpoint`、`href`、`redirect`、`location`、`referer`）会去掉 userinfo、查询字符串和片段；
- `path` 会去掉查询字符串，其中的下载 ticket（`/terraform/dl/` 之后的段，以及任何形如已签名 ticket 的段）变成 `[redacted]`；
- `query`、`raw_query` 和 `query_string` 字段变成 `[redacted]`；
- `exception.message`（来自 `error` 字段）、其他所有文本字段和记录正文会以同样的方式扫描 URL 和 ticket，所以引用了上游 URL 的错误会保留主机和路径，但不保留凭据或签名。`exception.type` 被保留。

`HTTP request` 行仍带 `remote_addr` 和 `request_id`，错误文本仍可能在这些模式之外引用上游或数据库细节。擦除是下限，不是保证：Collector 的 `redaction`、`attributes` 或 `transform` 处理器仍是放置后端特有规则的地方（[处理敏感数据](https://opentelemetry.io/docs/security/handling-sensitive-data/)），或者在你不想把日志转发给不由你运行的后端时关掉 `logs`。

导出器的错误只写入日志输出，绝不导出，所以 Collector 故障不会把自己的错误喂回队列。

```yaml
telemetry:
  otlp:
    enabled: true
    endpoint: "otel-collector:4317"
    traces: true
    logs: true
```

写入一条记录绝不等待 Collector。记录排队等待导出（`OTEL_BLRP_MAX_QUEUE_SIZE`，默认 2048）；队列满时，如果是因为 Collector 慢或不可达，新记录会被丢弃，`openartifact_telemetry_log_records_dropped_total` 按埋点作用域统计它们。它应该保持为 0。最终失败的导出（导出器最多重试一分钟）其记录也会丢失，且不计入：该失败只表现为 `OpenTelemetry export error` 警告。

### 开销与二进制体积

OpenTelemetry SDK 和 OTLP 导出器始终编译进去，无论开不开。它们让 44 MB 的精简 `linux/amd64` 服务端二进制增加约 5 MB。关闭追踪时，运行时的开销是每个出站请求和数据库语句一次原子加载，HTTP 中间件完全不会安装。

在繁忙实例上降低 `sampleRatio`：每个代理下载都是一个请求。

### 在本地试用

用自带的 compose 文件，把这些变量加到 `openartifact` 服务的 `environment:`（该文件只传递它列出的变量），例如在同一网络上有 Jaeger 服务时加 `OPENARTIFACT_OTLP_ENABLED: "true"` 和 `OTEL_EXPORTER_OTLP_ENDPOINT: http://jaeger:4317`。

```sh
docker run --rm -d --name jaeger -p 16686:16686 -p 4317:4317 -p 4318:4318 docker.io/jaegertracing/jaeger:latest
OPENARTIFACT_OTLP_ENABLED=true OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317 ./bin/openartifact
# browse http://localhost:16686, service "openartifact"
```

### 本地 Collector

服务端只说 OTLP。批处理、重试、排队、擦除以及路由到一个或多个后端，都属于运行在它旁边的 [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/)（`otelcol-contrib` 发行版），所以只有 Collector 需要出网。

[`docker/otel-collector.yaml`](../../../docker/otel-collector.yaml) 是一份基线配置：在 `localhost` 上接收 OTLP（gRPC `4317`，HTTP `4318`；`OTELCOL_LISTEN_HOST` 改变绑定地址），启用 `memory_limiter`、`redaction/frontend`（见[前端遥测](#前端遥测实验性)）和 `batch` 处理器，并通过 OTLP/HTTP 输出到 `OTELCOL_EXPORT_ENDPOINT`，`Authorization` 头取自 `OTELCOL_EXPORT_AUTHORIZATION`。它有分别针对追踪、指标和日志的管道。

compose 文件把它作为可选的 `otel-collector` profile 运行：compose 网络上的一个独立服务，在那里监听 `0.0.0.0`，不发布端口，所以服务端默认端点 `http://otel-collector:4317` 能到达它，两个容器都能各自重启。在 `docker/.env` 中：

```sh
OPENARTIFACT_OTLP_ENABLED=true
OTELCOL_EXPORT_ENDPOINT=https://otlp.example.com
OTELCOL_EXPORT_AUTHORIZATION=Bearer <token>
```

```sh
docker compose -f docker/docker-compose.yml --env-file docker/.env --profile otel-collector up -d
```

`OTELCOL_EXPORT_ENDPOINT` 是必填的：没有它，Collector 会以 `exporters::otlp_http: at least one endpoint must be specified` 退出，compose 会不断重启它（`docker compose logs otel-collector`）。空的 `OTELCOL_EXPORT_AUTHORIZATION` 仍会作为空的 `Authorization` 头发送；对于不做认证的后端，从配置中删掉 `headers` 块。

各信号变量（`OTEL_TRACES_EXPORTER`、`OTEL_METRICS_EXPORTER`、`OTEL_LOGS_EXPORTER`、`OPENARTIFACT_OTLP_AUDIT`）和 `OTEL_EXPORTER_OTLP_ENDPOINT` 也会从 `docker/.env` 传入；各信号变量和 `OPENARTIFACT_OTLP_ENABLED` 只在其中设置时才传入，所以它们绝不会覆盖挂载的配置文件。在 compose 之外，用 `otelcol-contrib --config docker/otel-collector.yaml` 在主机上或作为 sidecar 运行同样的配置。

### 前端遥测(实验性)

Web UI 可以把自身的错误、Web Vitals,以及每次 API 调用的一条客户端 span 发给与服务端相同的 Collector。它是**实验性**的:默认关闭,不作兼容性承诺,pinned OpenTelemetry 浏览器软件包的升级可能在任何版本改变数据模型(事件名、属性)。不要基于这些数据做看板或告警,它只用于临时研究。

```yaml
telemetry:
  otlp:
    enabled: true
  frontend:
    enabled: true
    endpoint: "http://localhost:4318"   # OTLP/HTTP base URL of the Collector
```

| 键 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `frontend.enabled` | `OPENARTIFACT_TELEMETRY_FRONTEND_ENABLED` | `false` | 唯一的开关;需要 `otlp.enabled`(没有它服务端会记录一条警告,该功能保持关闭) |
| `frontend.endpoint` | `OPENARTIFACT_TELEMETRY_FRONTEND_ENDPOINT` | 空 | 中继转发的 OTLP/HTTP 基础地址;会追加 `/v1/traces` 和 `/v1/logs`。留空则使用 `otlp.endpoint`,此时它必须是 OTLP/HTTP(`protocol: http`);用 `protocol: grpc` 时必须设置它。compose 文件默认把它设为 `http://otel-collector:4318`;Collector sidecar 旁用 `http://localhost:4318` |

浏览器从不直接与 Collector 通信。它把 OTLP/HTTP protobuf 发到同源中继,即 `POST /api/v1/telemetry/traces` 和 `POST /api/v1/telemetry/logs`,由中继校验导出内容、限制其大小,再带上 `otlp.headers` 转发,这样 Collector 保持在内网,没有 CORS,页面的 CSP 也保持原样。中继:

- 只接受已登录的浏览器会话,并像其他所有 UI 调用一样要求 `X-CSRF-Token` 请求头:匿名请求得到 `401`,API 令牌(包括部署令牌)得到 `403`;
- 要求 `Content-Type: application/x-protobuf`,不压缩,每个请求至多 1 MiB(`415`、`413`);
- 把请求体按该信号的 OTLP protobuf 导出请求解析,不是导出请求、trace 或 span id 长度不对、或者含超过 256 条 span 或日志记录时返回 `400`(UI 每个请求至多发 64 条)。只是太大的内容会被裁剪后重新编码转发:每条 span、event、link、scope 或日志记录至多 32 个属性,每条 span 至多 16 个 event 和 16 个 link,键长 128 字节,span 名 256 字节,string 和 bytes 值 8 KiB,数组和映射嵌套至多 3 层。resource 会被替换为 `service.name=openartifact-web` 和浏览器的 `service.version`,因此会话无法冒充服务端自身的遥测或添加 resource 属性;
- 把每个用户限制在每秒 2 个请求、突发 20(返回带 `Retry-After` 的 `429`;浏览器导出器会重试);
- 功能关闭时以及用于任何其他信号(`/api/v1/telemetry/metrics`)时返回 `404`;
- Collector 不可达或失败时返回 `502`(浏览器导出器稍后重试),Collector 拒绝载荷时返回 `400`;一次转发 10 秒后超时,不影响其他请求;
- 已有 32 次转发在途时返回带 `Retry-After` 的 `503`,让卡住的 Collector 无法把请求体堆积在内存里(浏览器导出器会重试);
- 像其他所有路由一样受 `server.rateLimitRps` 约束,不写入审计日志,并在 `openartifact_frontend_telemetry_requests_total{signal, result}` 中统计它处理的请求,`result` 为 `relayed`、`rejected` 或 `failed`(`401` 和缺失 CSRF 令牌在它之前就被拒绝,不计入;`400`、`429` 和 `503` 计为 `rejected`)。

`GET /api/v1/telemetry/frontend` 告诉已登录的 UI 是否加载 SDK:`{"enabled": true, "sample_ratio": ...}`,关闭时返回 `404`。`sample_ratio` 就是 `otlp.sampleRatio`:UI 用它对自己的 trace 采样,因此它的 `traceparent` 无法让服务端记录得比自己采样更多。

中继限制载荷,但不重写浏览器放进值里的内容:脱敏属于 Collector。UI 只导出 `ApiError` 的类型(绝不含其消息或堆栈,它们可能引用仓库、软件包或用户名);其他错误仍带消息和堆栈。[`docker/otel-collector.yaml`](../../../docker/otel-collector.yaml) 已经在它的 traces 和 logs 管道上配了 `redaction` processor,所以 compose profile 不会导出原始堆栈跟踪;它会遮蔽浏览器可能记录的 URL,以及错误消息和堆栈跟踪里的查询串。用别的 Collector 时,加上同一个 processor:

```yaml
processors:
  redaction/frontend:
    allow_all_keys: true
    blocked_key_patterns:
      - '^url\.(full|path|query)$'
      - '^browser\.document\.url\.'
    blocked_values:
      - '[?&][^=&\s]+=[^&\s)]*'
    summary: silent

service:
  pipelines:
    traces:
      processors: [memory_limiter, redaction/frontend, batch]
    logs:
      processors: [memory_limiter, redaction/frontend, batch]
```

UI 设置 `service.name=openartifact-web`:按它过滤即可把 UI 与服务端分开。中继原样转发载荷,并接受来自每个已登录账号的载荷,因此用户可以发送带任意 resource 属性的记录,包括服务端自己的 `service.name`:把这些数据当作不可信。

#### UI 发送什么

登录后 UI 询问 `GET /api/v1/telemetry/frontend`。只有 `200` 才会让它加载 OpenTelemetry 包装层,即一个单独的 `otel-*` 分块,Service Worker 不预缓存它;功能关闭时默认 bundle 不含任何 OpenTelemetry 代码,也不会请求其他内容。pinned 的软件包是 `@opentelemetry/api`、`sdk-trace`、`sdk-logs`、`resources`、`exporter-trace-otlp-proto`、`exporter-logs-otlp-proto` 和 `browser-instrumentation`(只取它的 `errors` 和 `web-vitals` instrumentation)。

| 数据 | 信号 | 内容 |
|---|---|---|
| 错误 | 日志事件 `exception` | 未处理的错误和 promise rejection,以及被 Vue 错误处理器捕获的错误:`exception.type`、`exception.message`、`exception.stacktrace`。来自其他源的脚本只报告 `Script error.` |
| Web Vitals | 日志事件 `browser.web_vital` | CLS、INP、LCP、FCP 和 TTFB:`browser.web_vital.name`、`.value`、`.delta`、`.rating`、`.id`、`.navigation_type` |
| API 调用 | 客户端 span `HTTP GET`(`POST` 等) | 每次经过 UI API 客户端的调用一条,带 `http.request.method`、`http.response.status_code` 和 `error.type`,从不要 URL;它的 `traceparent` 让该调用的服务端 span 成为它的子 span。按 `sample_ratio` 采样 |

每条记录都带 web 构建的 `service.name=openartifact-web` 和 `service.version`。其他内容都不收集:没有 console 输出、点击、文档加载、导航或资源计时,没有 fetch/XHR instrumentation,也没有会话 id;cookie、local storage 或全局变量里什么都不存。记录会批量处理(每请求 64 条),每隔几秒发送一次,页面隐藏时也发送。

## 审计日志

服务端记录谁改了什么。事件存在 `audit_logs` 表中,在 UI 的 **设置 > 审计日志**(`/settings/audit`)下展示。该页按查看者的本地时区显示每条事件,精确到秒。API 与 JSONL/CSV 导出仍使用 UTC 的 RFC 3339 时间戳。

项目成员无需管理员权限即可读取与自己有关的那一段(项目自身的事件及其仓库的事件):见[项目动态](../security/projects.md#项目活动)。

记录的内容:

- 每个已认证的 `POST`、`PUT`、`PATCH` 和 `DELETE` 请求(读取不记录),带操作者(用户名,或 `anonymous`)、客户端 IP,以及一个 `details` 对象,含 `method`、`path`(路由模板,如 `/api/v1/repositories/{name}`,不是具体 URL)、`status`,以及状态码 400 及以上时的 `error: true`。
- 命名操作:`repository.created`、`repository.deleted`(resource 是该仓库;details 是它的名称,以及它是被移到回收站还是被永久删除)、`repository.restored`、`repository.purged`、`artifact.uploaded`(仅通过 `POST /api/v1/repositories/{name}/debs` 的 deb 上传)、`artifact.deleted`(详情为 `moved to trash` 或 `deleted`)、`artifact.restored`、`artifact.purged`(见[回收站](trash.md#审计与-webhook-事件))、`artifact.copied` 和 `artifact.moved`(仓库之间的[复制或移动](../repositories/copy-and-move.md#审计与-webhook);repository 是目标,resource 是源仓库,details 是数量和条目)、`bundle.promoted`(一次发布捆绑包晋级;resource 是该捆绑包,repository 是晋级目标,details 是阶段和数量)、`auth.password_changed`、`auth.token_created`、`auth.token_revoked`(resource 是该令牌;details 是令牌的名称、类型和所有者,绝不含令牌本身)。这些操作中被拒绝的请求改为记录为 `http.request`;删除、创建令牌和吊销令牌还会在命名条目旁边留下一条 `http.request` 条目。管理员变更还会写一条点名目标(`resource_type`、`resource_id`,以及变更的字段,绝不含机密)的显式事件:`user.created`、`user.updated`(变更的字段,例如 `password_reset`、`disabled=true`)、`user.disabled`、`group.created`、`group.updated`、`group.deleted`、`group.member_added`、`group.member_removed`、`group.members_set`、`permission_target.created`、`permission_target.updated`、`permission_target.deleted`、`permission_target.assigned`、`permission_target.unassigned`、`sso_provider.created`、`sso_provider.updated`、`sso_provider.deleted`、`user.deleted` 和 `token.created_for_user`(为其他用户铸的令牌)。这些管理员和运维变更也会写显式事件(details 中绝不含机密):`DELETE /api/v1/admin/tokens/{tokenId}` 的 `auth.token_revoked`(resource:该令牌;details 是令牌名及其所有者)、`bundle.created`、`bundle.sealed`(details 说明清单是否已签名及用哪个 GPG 密钥指纹签名)和 `bundle.archived`(resource:该捆绑包)、`bundle.check_reported`(resource:该捆绑包;details 点出该检查及其状态)、`backup.restore_started`(所上传归档的文件名,在恢复运行前写入)、`cleanup.policy_changed`(创建、更新、删除)和 `cleanup.run_started`(一次手动运行)、`license.policy_changed`(仓库级和全局策略)、`dependency_track.config_changed`(全局设置和每个仓库的覆盖;details 只把 API key 报告为已替换、已清除或未变,绝不含基础地址),以及[联邦](federation.md)的 `federation.enabled_changed`、`federation.peer_created`、`federation.peer_updated`(变更的字段名)、`federation.peer_deleted`、`federation.peer_resynced`、`federation.token_created` 和 `federation.token_revoked`。仓库范围内的事件带上该仓库。被拒绝(403)的请求不审计。其他所有写入,包括 `PUT /repos/...` 这类格式上传,都是 `http.request`。
- 由[本地 OSV 镜像](../security/osv-mirror.md)写入的扫描事件:`scan.vuln_detected`(新影响已存储软件包版本的公告;resource 是该软件包,details 是公告 id)和 `scan.vuln_resolved`(已撤回或不再影响它的公告)。其他任何以发现漏洞结束的扫描(包括导入的扫描)也会记录 `scan.vuln_detected`;对于镜像,每个指向它的标签记录一条,没有标签时为其摘要记录一条。该条目是扫描结果存储之后写入的通知:发生崩溃或[审计队列溢出](#元数据审计与回收站)时可能缺失,因此请以[安全收件箱](../security/findings.md)而不是活动记录作为漏洞清单。镜像对某个生态的首次导入两者都不写。
- 登录流量:`auth.login`、`auth.login_failed`(带尝试的用户名,绝不含密码;[OTLP 流](#通过-otlp-流式传输)不含用户名)、`auth.logout` 和 `auth.sso_login`。被 `429` 应答的请求不记录。
- [CI OIDC 令牌交换](../integrations/ci.md#免令牌-cioidc-令牌交换):`auth.oidc_exchange`(操作者是服务账号,details 点出策略、issuer 和令牌 subject)和 `auth.oidc_exchange_failed`(签名有效但没有策略接受的令牌;details 带 issuer 和 subject)。管理这些账号和策略记录为 `service_account.created`、`service_account.updated`、`service_account.deleted`、`oidc_policy.created`、`oidc_policy.updated` 和 `oidc_policy.deleted`。

查询它(仅管理员):

```sh
curl -H "Authorization: Bearer <TOKEN>" \
  "HOST/api/v1/admin/audit?page=1&per_page=50&action=auth.login&actor=alice"
```

| 参数 | 默认值 | 含义 |
|---|---|---|
| `page` | 1 | 1 到 10000 |
| `per_page` | 25 | 1 到 100 |
| `actor` | | 操作者的大小写不敏感子串 |
| `action` | | 操作的大小写不敏感子串 |

响应为 `{"data":[...],"page":1,"per_page":25,"total":N}`,最新的在前。每条记录含 `id`、`timestamp`、`action`、`actor`、`actor_name`、`subject`、`target`、`details`、`ip`、`repository_id`、`resource_type` 和 `resource_id`。`actor_name` 是随事件记录的名称,否则是用户当前的名称,否则是后台工作的 `system`。`subject` 是该事件作用的对象,`{"kind","name","version?","repository?","project?"}`(kind 如 `repository`、`package`、`project`、`user`、`group`、`token`、`bundle`、`setting`),由 id 解析,每页一次查询;对不点名任何东西的事件(登录、通用请求行)它为 `null`。已删除的对象保留其事件记录的名称(回收站事件如此),否则 `name` 为 `null`。导出保持同样的字段集。

### 导出

`GET /api/v1/admin/audit/export`(仅管理员)下载整个日志而不是其中一页,格式为 JSONL 或 CSV:

```sh
curl -fOJ -H "Authorization: Bearer <TOKEN>" \
  "HOST/api/v1/admin/audit/export?format=csv&since=2026-01-01&until=2026-02-01"

oa audit export --format jsonl --since 24h -o audit.jsonl   # or stdout without -o
```

| 参数 | 默认值 | 含义 |
|---|---|---|
| `format` | `jsonl` | `jsonl`(每行一个 JSON 对象)或 `csv`(表头行,然后每条记录一行) |
| `since` | | 该时刻及之后的条目:RFC 3339 时间戳或 `YYYY-MM-DD` 日期(00:00 UTC) |
| `until` | | 严格早于该时刻的条目(同样的形式);必须在 `since` 之后 |
| `actor`, `action` | | 与列表相同的子串过滤 |

`oa audit export` 接受与列表相同的过滤条件 `--format`、`--since`、`--until`、`--actor` 和 `--action`,外加 `-o FILE`(原子写入,因此被中断的传输不会留下残缺文件;不带 `-o` 时导出到 stdout)。`--since` 和 `--until` 也接受 `36h` 或 `7d` 这样的时长,按当前时间解析。

响应是一个名为 `openartifact-audit-<UTC timestamp>.<jsonl|csv>` 的下载(`Content-Disposition`),最新条目在前。它是流式的:条目按每页 1000 条以 keyset 方式从数据库读出,每页之后刷出,不统计任何行数,日志无论多大内存都保持在一页。响应体是分块的,因此没有 `Content-Length`。如果服务端在头几个字节发出后出错,或连接中断,响应会异常结束,而不是像完整文件那样收尾;把传输错误当作部分导出,重新运行一次。导出运行期间记录的条目比它的起始点更新,可能包含也可能不包含。

字段按此顺序。字段集是稳定的:可以追加字段,但绝不重命名或删除。

| 字段 | 含义 |
|---|---|
| `id` | 条目的 UUID;唯一,可用作去重键 |
| `timestamp` | UTC 的 RFC 3339,带微秒,例如 `2026-03-01T12:00:00.123456Z` |
| `action` | 操作名,例如 `auth.login` |
| `actor` | 用户名或令牌名(事件没有时为空) |
| `actor_type` | `user`、`system`、`token` 或 `sso` |
| `actor_id` | 操作者的用户 UUID,如果有 |
| `resource_type`, `resource_id` | 该事件点名的对象,如果有 |
| `repository_id`, `project_id` | 相关仓库或项目的 UUID,如果有 |
| `ip` | 客户端地址 |
| `details` | 事件详情:JSONL 中是一个 JSON 对象,CSV 中是它的 JSON 文本放在一个单元格里。键只在设置时出现:`message`、`actor`、`package`、`version`、`subject`、`via_group`(一次经过组合仓库[部署目标](../repositories/hosted-proxy-group.md#通过组合仓库发布部署目标)的上传:组合仓库的名字,该事件的 repository 是目标)、`outcome`(`success` 或 `failure`)、`username`(已认证用户的登录名)、`token_id`(请求使用的 API 令牌)、`request_id`(它的 `X-Request-ID`)和 `status`(HTTP 状态,一个数字) |

未设置的值在 JSONL 中是 `null`,在 CSV 中是空单元格。CSV 遵循 RFC 4180(单元格加引号,引号翻倍,引号内允许换行)。为防止电子表格执行攻击者控制的文本,以 `=`、`+`、`-`、`@`、制表符或回车开头的 CSV 单元格会加一个前导 `'`;需要精确值时就读取 JSONL。

项目成员用 `GET /api/v1/projects/{project}/activity/export` 导出项目自身的动态(同样的 `format`、`since`、`until`、`actor` 和 `action` 参数,文件名为 `openartifact-<project>-activity-<timestamp>.<ext>`)。它适用与[项目动态](../security/projects.md#项目活动)流相同的可见性规则:`project.token_*` 事件只对维护者及以上可见,且不含客户端地址。它的字段是 `id`、`timestamp`、`action`、`actor`、`actor_type`、`message`、`resource_type`、`resource_id` 和 `repository_id`。**设置 > 审计日志**区块和项目的"动态"标签页都有 **导出 JSONL** 和 **导出 CSV** 按钮,用于同样的下载(管理员按钮应用页面上已输入的过滤条件)。

#### 把日志送往 SIEM

每条记录都有唯一的 `id` 和 RFC 3339 的 `timestamp`,且 `since` 是包含的,因此一个定期任务可以摄取最后一个窗口并让目标丢弃重叠部分。示例假定有 `jq`,并在 `OA_TOKEN` 中有一个带管理员权限的令牌。

Splunk(HTTP Event Collector,事件时间取自 `timestamp`):

```sh
oa audit export --since 1h \
  | jq -c '{time: (.timestamp | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601), sourcetype: "openartifact:audit", event: .}' \
  | curl -fsS -H "Authorization: Splunk $HEC_TOKEN" --data-binary @- https://splunk.example.com:8088/services/collector/event
```

Elasticsearch(bulk API;用 `id` 作为文档 id 使重叠窗口的重新摄取幂等):

```sh
oa audit export --since 1h \
  | jq -c '{index: {_index: "openartifact-audit", _id: .id}}, (. + {"@timestamp": .timestamp})' \
  | curl -fsS -H "Content-Type: application/x-ndjson" -u "$ES_USER:$ES_PASS" --data-binary @- https://es.example.com:9200/_bulk
```

积压很大时先把流切分(`split -l 10000` 切分导出内容,每部分一次 `_bulk` 调用)。

Loki(push API;条目按最旧的在前发送,每条作为带自身时间的日志行;Loki 的 `reject_old_samples` 上限默认 7 天,会拒绝更旧的条目):

```sh
oa audit export --since 1h \
  | jq -cs 'reverse | {streams: [{stream: {job: "openartifact-audit"}, values: map([(.timestamp | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601 | tostring) + "000000000", tostring])}]}' \
  | curl -fsS -H "Content-Type: application/json" --data-binary @- http://loki.example.com:3100/loki/api/v1/push
```

需要了解的行为:

- 写入经过一个带缓冲的队列(1000 个事件)。队列满时,请求最多等待 2 秒,然后该条目从数据库丢弃([OTLP 流](#通过-otlp-流式传输)若开启则已经把它发出),`openartifact_audit_dropped_total` 增加。队列在优雅关闭时刷出(5 秒)。
- 条目 id 和 `timestamp` 在事件被记录时、入队之前就分配好,因此 [OTLP 流](#通过-otlp-流式传输)携带相同的值。
- 因为时间是在入队前取的,条目到达数据库时可能不按 `timestamp` 顺序:原因有队列延迟(通常远小于一秒,但数据库慢时可达整个积压,每次插入最多等待 10 秒)和副本之间的时钟偏差。用 `--since` 轮询的任务必须把每个窗口的起点设在它见过的最新 `timestamp` 之前几分钟,并按 `id` 丢弃重复项;数据库事故之后,从它的起点重新导出。
- 除非你设置 `audit.retentionDays`(`OPENARTIFACT_AUDIT_RETENTION_DAYS`),否则条目永久保留:设置后 worker 会按节奏分批删除更旧的条目。删除前不导出任何东西,所以请事先运行 `oa audit export`;见[审计日志保留期](audit-retention.md)。
- 审计日志不属于[备份](backup.md)。

### 通过 OTLP 流式传输

开启 [`telemetry.otlp.enabled`](#opentelemetry) 和 `telemetry.otlp.audit`(`OPENARTIFACT_OTLP_AUDIT=true`)后,每个审计事件还会作为 [OpenTelemetry 日志事件](https://opentelemetry.io/docs/specs/otel/logs/data-model/#field-eventname)持续发送到配置的 Collector,而不是用 `oa audit export` 拉取。它在 traces、metrics 和应用日志都关闭时也能用。这样 Syslog/CEF、Splunk HEC、Elasticsearch 和 Loki 的路由就在 [Collector](#本地-collector) 里,而不是 OpenArtifact 的代码里。

每个事件是一条日志记录:

| 字段 | 值 |
|---|---|
| instrumentation scope | `openartifact.audit` |
| 事件名 | 每个操作都是 `openartifact.audit`(事件名不含动态值;操作是一个属性) |
| timestamp | 事件被记录的时间:`audit_logs` 中该条目的 `timestamp`,与导出一致,精确到微秒 |
| trace id、span id | traces 开启时为该请求的 span,因此事件能链接到它的 trace;否则为空 |
| severity | `INFO`(`9`),outcome 为 `failure` 时为 `WARN`(`13`) |
| body | details 的 `message`,没有时就是操作名 |

属性只在事件有值时出现。它们按[导出](#导出)字段和 `details` 的键命名,因此该流与 `oa audit export` 对同一条目的描述一致;客户端地址以及 HTTP 方法、路由和状态还会按它们的[语义约定](https://opentelemetry.io/docs/specs/semconv/http/http-spans/)名称发送,Collector processor 和后端能理解这些名称。这个集合是一份契约:可以添加属性,但绝不重命名或删除。

| 属性 | 类型 | 含义 |
|---|---|---|
| `openartifact.audit.id` | string | 条目的 UUID,即导出的 `id`:流与导出之间的去重键 |
| `openartifact.audit.action` | string | 操作名,例如 `auth.login` |
| `openartifact.audit.outcome` | string | `success` 或 `failure`(HTTP 状态 400 及以上、登录失败) |
| `openartifact.audit.actor` | string | 操作主体的用户名或名称;未认证写入为 `anonymous` |
| `openartifact.audit.actor_type` | string | `user`、`system`、`token` 或 `sso` |
| `openartifact.audit.actor_id` | string | 操作者的用户 UUID |
| `openartifact.audit.username` | string | 已认证用户的登录名 |
| `openartifact.audit.token_id` | string | 请求认证所用 API 令牌的 UUID |
| `openartifact.audit.resource_type`, `openartifact.audit.resource_id` | string | 该事件点名的对象 |
| `openartifact.audit.repository_id`, `openartifact.audit.project_id` | string | 相关仓库或项目的 UUID |
| `openartifact.audit.package`, `openartifact.audit.version`, `openartifact.audit.subject` | string | 事件涉及的软件包版本,以及它所作用对象的显示名 |
| `openartifact.audit.via_group` | string | 上传所经过的组合仓库(由该组合仓库的部署目标存储时) |
| `openartifact.audit.ip` | string | 客户端地址 |
| `openartifact.audit.request_id` | string | 请求的 `X-Request-ID`,也出现在 `HTTP request` 日志行中 |
| `openartifact.audit.status` | int | 请求的 HTTP 状态,针对由 HTTP 中间件记录的事件 |
| `client.address` | string | 与 `openartifact.audit.ip` 相同 |
| `http.response.status_code` | int | 与 `openartifact.audit.status` 相同 |
| `http.request.method`, `http.route` | string | 请求的方法和路由模板(如 `/api/v1/repositories/{name}`,从不是具体 URL),针对由 HTTP 中间件记录的事件;导出把这些事件的方法和路由放在它们的 `message` 中 |

`auth.login_failed` 事件既不带 `actor` 也不带 `username`:尝试的用户名是客户端输入的任意内容,往往是密码。按 `ip` 关联失败的登录;`audit_logs` 条目仍为管理员点出尝试的用户。哈希帮不上忙:对输入的密码做无密钥哈希会被字典反推。

这些事件带个人数据:`openartifact.audit.ip` 和 `client.address` 是客户端地址,操作者标识(`actor`、`username`、`actor_id`、`token_id`)点出每个操作背后的人。Collector 转发到的每个后端都会处理这些数据,按自己的保留期,与 `audit.retentionDays` 无关。后端不需要知道是谁操作时,在 Collector 中先丢弃或改写这些属性(`attributes`、`transform` 或 `redaction` processor)。

投递是尽力而为,每个事件至多一次。事件在记录时、入队到数据库之前就发送,因此数据库拒绝的、或因队列满而从未收到的事件仍会被流式发送。任何操作都绝不等待 Collector:装不进导出队列的事件(Collector 慢或宕机)会被丢弃并计入 `openartifact_telemetry_log_records_dropped_total{scope="openartifact.audit"}`;一次重试一分钟后最终失败的导出,它的事件会丢失且不计入。`openartifact_audit_dropped_total` 统计数据库从未收到的条目:队列满时已流式发送,关闭开始后记录的两者都不是。用 `oa audit export --since <start of the gap>` 从事实来源补上缺口,并按 `id`(流中的 `openartifact.audit.id`)丢弃重复项。

对它告警:

```promql
increase(openartifact_telemetry_log_records_dropped_total{scope="openartifact.audit"}[15m]) > 0
```

#### 数量

每个没有命名操作的已认证 `POST`、`PUT`、`PATCH` 和 `DELETE` 都是一条 `http.request` 事件,这包括每个软件包上传的每个文件(一次 Maven 部署每个文件一条)。只做读取的请求不会记录,除非它们失败:`npm audit` 和 `POST /api/v1/repositories/{name}/availability`。流发送它们是因为数据库存储它们;如果 SIEM 只需要命名操作,就在 Collector 中丢弃它们。事件在记录时就被流式发送,因此流的速率跟随服务端的写入速率,而不是数据库吸收的速率。

#### Collector 路由

下面这份 Collector 配置把审计事件发送到 Splunk(HTTP Event Collector)和 Loki(原生 OTLP 摄取,Loki 3),不含 `http.request` 事件,并把其他每条日志记录发送到一个 OTLP 后端。`routing` connector 按 instrumentation scope 选择:

```yaml
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: localhost:4317

processors:
  batch: {}
  # Optional: drop the generic http.request events (one per write request).
  filter/audit-http-request:
    error_mode: ignore
    logs:
      log_record:
        - attributes["openartifact.audit.action"] == "http.request"

connectors:
  # Audit events go to logs/audit, every other log record to logs/app.
  routing/audit:
    default_pipelines: [logs/app]
    table:
      - context: log
        condition: instrumentation_scope.name == "openartifact.audit"
        pipelines: [logs/audit]

exporters:
  splunk_hec/audit:
    endpoint: https://splunk.example.com:8088/services/collector
    token: ${env:SPLUNK_HEC_TOKEN}
    source: openartifact
    sourcetype: openartifact:audit
    index: audit
  otlphttp/loki:
    endpoint: http://loki.example.com:3100/otlp
  otlphttp/app:
    endpoint: https://otlp.example.com

service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [routing/audit]
    logs/audit:
      receivers: [routing/audit]
      processors: [filter/audit-http-request, batch]
      exporters: [splunk_hec/audit, otlphttp/loki]
    logs/app:
      receivers: [routing/audit]
      processors: [batch]
      exporters: [otlphttp/app]
```

用 `otelcol-contrib validate --config <file>` 检查它。Splunk 把属性索引为字段,并从记录取事件时间。Loki 把它们存为结构化元数据(`openartifact_audit_action` 等),并用 `service_name` 给流打标签,因此 `{service_name="openartifact"} | openartifact_audit_action="auth.login_failed"` 能找到失败的登录。Syslog/CEF 用 Collector 的 `syslog` exporter 同理。基线 [`docker/otel-collector.yaml`](../../../docker/otel-collector.yaml) 没有路由:审计事件与其他日志一起发往 `OTELCOL_EXPORT_ENDPOINT`。

## 日志

日志是结构化的,由 zap 写入。开启 [`telemetry.otlp.logs`](#通过-otlp-导出日志记录) 后它们还会通过 OTLP 导出;下面的输出不变。

| 环境变量 | YAML 键(`log:`) | 取值 | 默认值 |
|---|---|---|---|
| `LOG_LEVEL` | `level` | `debug`、`info`、`warn`、`error`;其他任何值都是 `info` | `info` |
| `LOG_FORMAT` | `format` | `json`;其他任何值给出人类可读的控制台输出(示例配置写的是 `text`) | `json` |
| `LOG_OUTPUT` | `output` | `stdout`、`stderr`,或一个文件路径(创建、追加、权限 `0644`,不轮转) | `stdout` |

每个请求都以 `info` 记录为 `HTTP request`,含 `request_id`、`method`、`path`(不含查询串,它可能带凭据)、`status`、`duration_ms` 和 `remote_addr`。每个响应都带 `X-Request-ID`(每请求生成,传入的值会被替换)和 `X-Trace-Id`(如果请求里的是 32 个小写十六进制字符就采用,否则生成),因此客户端报告能与日志行对上。panic 会被恢复,以 `error` 记录并带上请求 ID,并以 `500` 应答。

其他值得告警的行:关于 `OPENARTIFACT_SECRET_KEY` 的启动警告、`/metrics is disabled`、`pprof enabled`、Webhook 投递失败,以及 `restore completed with failures`([备份](backup.md))。

容器中保持 `LOG_OUTPUT=stdout`,让运行时收集该流。文件输出只打开一次,服务端不会轮转它。
