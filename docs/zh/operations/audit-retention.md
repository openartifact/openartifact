<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: a75eb1d89b115689a8ebd8669a3137aa84be4e0bdedd4c2c0bf69afc5107f4a1 -->

# 审计日志保留期

> 简体中文 · [English](../../operations/audit-retention.md)

审计日志(`audit_logs` 表,展示在 **设置 > 审计日志** 下)记录每一次管理和安全相关的操作,繁忙的实例会不停写入:`http.request` 条目一年就能达到数百万行。默认情况下 **什么都不删除**,所以这张表会无限增长。设置保留期后,后台 worker 会删除旧条目。

## 启用它

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_AUDIT_RETENTION_DAYS` | `audit.retentionDays` | `0` | 早于这么多天的条目会被删除。`0` 表示永久保留(默认值,所以升级不会改变任何行为)。不能为负 |
| `OPENARTIFACT_AUDIT_PURGE_INTERVAL` | `audit.purgeInterval` | `1h` | 两次保留期清理之间的停顿。必须为正 |
| `OPENARTIFACT_AUDIT_PURGE_BATCH_SIZE` | `audit.purgeBatchSize` | `5000` | 一条删除语句移除的条目数。必须为正 |

```yaml
audit:
  retentionDays: 365
```

该设置只能通过配置(没有管理 API 或 UI 设置),并在启动时读取:要改它请重启服务端。

## 删除之前先导出

删除是永久的,而且 **不会自动导出任何东西**。如果你必须保留历史(合规、取证),请在打开保留期之前先归档,并让归档节奏快于保留期。导出会流式输出整个日志,所以在很大的表上也能用:

```sh
oa audit export --format jsonl --until 365d -o audit-before-$(date -u +%F).jsonl
```

格式、过滤条件以及把日志投送到 SIEM 见[审计导出](monitoring.md#导出)。当这份日志是证据链时,持续导出到 Splunk、Elasticsearch 或 Loki(同一页,或经由 Collector 的 [OTLP 审计流](monitoring.md#通过-otlp-流式传输))是更好的答案:那时保留期只限定了数据库的大小。该流与保留期相互独立:删除旧条目永远不会影响已经发送出去的内容。

## 工作原理

- 一次清理在启动时运行,之后每 `audit.purgeInterval` 运行一次。它计算"当前时间减去 `retentionDays`"作为截止点,删除在此之前的条目,**最旧优先**(按 `created_at`,再按 `id` 排序,由现有的 `idx_audit_logs_created_at` 索引支撑;不需要迁移)。
- 每条删除语句最多移除 `audit.purgeBatchSize` 个条目,并自行提交,所以没有事务会变得很大,锁保持短暂,WAL 也以小步产生。完整批次之间,清理会等一个 200 ms 的定时器,从而限定对数据库的负载;当某个批次返回的条目不足一整批时本次清理结束,因此数百万行的积压会在数分钟内处理完,而不会有任何单条很重的语句。
- 其他事务正在触碰的行会在该批次中被跳过(`SKIP LOCKED`),而不是让清理等待。
- 一次清理最多 30 分钟;下一次从剩余最旧的条目继续。在清理中途停掉服务端不会丢失任何东西,每个已提交的批次都保持已删除。
- 多个副本时,**一个**副本运行清理。其他副本看到清理正在运行,就跳过它,并在下一个间隔再试。
- 没有 `created_at` 的条目永远不会被删除。
- 删除审计条目本身不会被记录进审计日志(这张表只接受已命名的操作);每当一次清理删除了内容,服务端日志里会出现一行 `audit retention finished`,带删除条目数和批次数,下面的指标也会统计它们。

## 指标

| 指标 | 类型 | 含义 |
|---|---|---|
| `openartifact_audit_retention_deleted_total` | counter | 保留期 worker 删除的审计条目数(按副本) |
| `openartifact_audit_retention_last_run_timestamp_seconds` | gauge | 该副本上最后一次无错误完成的清理的 Unix 时间,包括什么都没删掉的那次;在第一次完成之前为 `0`。有多个副本时,只有持有锁的那个更新它,所以对 `max(...)` 告警 |

例如,想被告知保留期已启用但一整天都没完成一次清理:

```text
time() - max(openartifact_audit_retention_last_run_timestamp_seconds) > 86400
```

## 相关

- [监控:审计日志](monitoring.md#审计日志):事件、过滤器、导出和投送。
- [监控:通过 OTLP 流式传输](monitoring.md#通过-otlp-流式传输):把审计事件作为 OpenTelemetry 日志事件、属性 schema 和 Collector 路由。
- [回收站](trash.md):已删除制品的保留期,是另一个单独的设置。
