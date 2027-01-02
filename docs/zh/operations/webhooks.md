<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 1c679bab86d2620e0abbed3207978283afa4222e7e92d8671ab6d56a5abccb32 -->

# Webhook

> 简体中文 · [English](../../operations/webhooks.md)

仓库或制品发生事件时,Webhook 会向你的服务发起一个 HTTP 回调。用它触发 CI、通知某个聊天频道,或向事件总线喂数据。

每次投递都用 HMAC-SHA256 签名,失败按退避重试,并记录在投递日志里。Webhook 要么是全局的(覆盖每个仓库),要么限定到某一个仓库。只有管理员能管理,入口在 UI 的 **设置 > Webhook**(`/settings/webhooks`)、`oa` CLI,或 API。

## 创建 Webhook

用 CLI 时,全局 Webhook 需要 `--name`、`--url` 和 `--events`:

```sh
printf '%s' "<SECRET>" > webhook-secret.txt
oa webhook create --name ci --url https://ci.example.com/hook \
  --events artifact.uploaded,artifact.deleted --secret-file webhook-secret.txt
```

`oa webhook create` 的旗标:

| Flag | Meaning |
|---|---|
| `--name` | required |
| `--url` | required |
| `--events` | required, comma-separated event names |
| `--secret-file` | file with the signing secret, or `-` for stdin. The environment variable `OA_WEBHOOK_SECRET` works too |
| `--active` | defaults to `true`; use `--active=false` to create it disabled |

CLI 没有 `--secret` 旗标,因为命令行参数在进程列表里可见。

针对单个仓库,用 `oa webhook repo create REPO`,旗标相同,只是没有 `--active`(仓库 Webhook 总是创建为启用)。`oa webhook repo list REPO` 列出它们。

其他子命令:

```sh
oa webhook list
oa webhook show <ID>
oa webhook update <ID> --url https://ci.example.com/new --active=false
oa webhook test <ID>
oa webhook deliveries <ID>
oa webhook delete <ID>
```

`oa webhook update` 只修改你传入的旗标(`--name`、`--url`、`--events`、`--active`)。负载格式、重试、超时和 TLS 校验只能通过 API 或 UI 设置。

用 API 做同样的事,包括可选字段:

```sh
curl -X POST HOST/api/v1/repositories/REPO/webhooks \
  -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
  -d '{"name":"ci","url":"https://ci.example.com/hook","secret":"<SECRET>","events":["artifact.uploaded","artifact.deleted"]}'

# CloudEvents consumers (Knative, Argo Events, EventBridge pipes, ...)
curl -X POST HOST/api/v1/webhooks \
  -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
  -d '{"name":"events","url":"https://broker.example.com/in","events":["artifact.uploaded"],"payload_format":"cloudevents"}'
```

## 测试并查看投递日志

排入一次测试投递,然后读日志:

```sh
curl -X POST -H "Authorization: Bearer <TOKEN>" HOST/api/v1/webhooks/<ID>/test
curl -H "Authorization: Bearer <TOKEN>" "HOST/api/v1/webhooks/<ID>/deliveries?limit=20"
```

无论订阅和启用旗标如何,测试都会发送一个 `webhook.test` 事件。它使用该 Webhook 的负载格式。

日志条目有这些字段:

- `id`、`webhook_id`、`event_type` 和 `payload`(始终是原生负载)。
- `status`:`pending`、`success` 或 `failed`。
- `response_status` 和 `response_body`(最多 64 KiB)。
- `attempt_count`、`next_retry_at`、`delivered_at`、`created_at` 和 `updated_at`。

对于 `pending` 条目,`next_retry_at` 是下一次计划尝试的时间。刚创建的投递,它是其租约的结束时间。

列表接受 `limit`,取 1 到 500(默认 50)。

### 投递日志保留期

服务端每小时删除一次超过 30 天的已完成条目(`success` 或 `failed`)。`pending` 条目永不删除。删除一个 Webhook 会删除它的日志。

用 `OPENARTIFACT_WEBHOOK_DELIVERY_RETENTION_DAYS`,或 YAML 配置里的 `workers.webhookDeliveryRetentionDays` 修改该期限。`0` 表示永久保留条目,负值会在启动时被拒绝。

## 校验签名

当 Webhook 有密钥时,每次投递都带 `X-Hub-Signature-256: sha256=<hex>`。它是用密钥对原始请求体做键的 HMAC-SHA256,与 GitHub Webhook 用的是同一套方案。无论哪种负载格式,该标头都基于实际发送的请求体计算。

在解析请求体之前先校验它,用常量时间比较:

```python
import hashlib, hmac

def valid(body: bytes, header: str, secret: bytes) -> bool:
    expected = "sha256=" + hmac.new(secret, body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, header)
```

该标头只覆盖请求体,所以被捕获的一次投递永远有效。要拒绝重放,改校验下面这组较新的内容:

- `X-OA-Timestamp`:本次尝试发出的 Unix 时间(秒)。每次重试都会用新的时间戳重新签名。
- `X-OA-Signature-V2: sha256=<hex>`:用密钥对 `<timestamp>.<delivery id>.<body>` 做键的 HMAC-SHA256,其中投递 ID 就是 `X-OA-Delivery` 标头。

当时间戳与你本机时钟相差超过 5 分钟时就拒绝该投递,并用常量时间比较:

```python
import hashlib, hmac, time

def valid_v2(body: bytes, headers: dict, secret: bytes) -> bool:
    ts = headers["X-OA-Timestamp"]
    if abs(time.time() - int(ts)) > 300:
        return False
    signed = ts.encode() + b"." + headers["X-OA-Delivery"].encode() + b"." + body
    expected = "sha256=" + hmac.new(secret, signed, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, headers["X-OA-Signature-V2"])
```

Slack 和 Discord 的入站 Webhook 会忽略这些标头。它们仍会照常发送。

## 事件

| Event | Fired when |
|---|---|
| `artifact.uploaded` | an artifact is published to a repository |
| `artifact.deleted` | an artifact is deleted, softly or permanently |
| `artifact.restored` | an artifact is restored from the [trash](trash.md) |
| `artifact.purged` | a trashed artifact is removed for good |
| `repository.created` | a repository is created |
| `repository.deleted` | a repository is deleted, to the trash or permanently |
| `repository.restored` | a repository is restored from the trash |
| `repository.purged` | a trashed repository is removed for good |
| `bundle.promoted` | a [release bundle](../repositories/release-bundles.md) is promoted into the target repository of a pipeline stage |
| `scan.completed` | a vulnerability, license or secret scan stored its final result (vulnerability scans: `completed`, `partial` or `failed`) |
| `vulnerability.found` | a vulnerability scan that completed (or partly completed) has at least one finding |
| `quarantine.changed` | an artifact is quarantined or released, by a blocking license policy or an administrator's review |
| `bundle.check_updated` | a CI system reported a check against a [release bundle](../repositories/release-bundles.md#必需检查) |
| `webhook.test` | only by the test route; you cannot subscribe to it |

事件触发时机的说明:

- `artifact.uploaded` 对每种格式都会触发。代理缓存回填不会触发它。
- `artifact.deleted` 对 Go 模块和 Cargo 不发出。
- `artifact.purged` 对管理员执行的清除和保留期清除都会触发。
- `bundle.promoted` 发往目标仓库的 Webhook 以及全局 Webhook。
- `scan.completed`、`vulnerability.found` 和 `quarantine.changed` 发往被扫描仓库的 Webhook 以及全局 Webhook。无论扫描是通过 API、后台 worker 还是许可证属性变更运行,每个存储结果都恰好触发一次。Maven 部署之后的扫描也会触发:被许可证策略拒绝的 pom 隔离在它之前部署的文件时,以及 pom 从稍后上传的父 pom 得到许可证时。当 OSV 镜像重新匹配某个制品时,如果该制品有一次针对同一软件包和版本、更早开始的 `osv` 扫描正在排队或运行,重新匹配的发现项会结束该扫描,并代替它触发这些事件(如果 worker 恰好在此时停止,这些事件可能触发两次)。其他扫描保留自己的结果:在重新匹配之后才开始的扫描、指定了其他软件包或版本的扫描,以及其发现被仓库作为仅元数据而跳过的版本的扫描。`vulnerability.found` 针对你发起的扫描;`vulnerability.new` 是 OSV 镜像在早先扫描过的制品上发现新公告。
- `quarantine.changed` 只在状态变化时触发:解除一个本就没被隔离的制品的隔离,或隔离一个本就已隔离的制品,都不会触发。许可证扫描重新评估一个制品后隔离状态不变,只会触发 `scan.completed`。
- `bundle.check_updated` 发往捆绑包第一个源仓库的 Webhook 以及全局 Webhook;没有条目的捆绑包只到达全局 Webhook。它对每一份报告都触发,包括同一状态的重复上报。
- 事件在操作成功后发布。记录事件失败绝不会让引发它的上传或删除失败。

没有 `artifact.downloaded` 事件,因为下载是量最大的操作,每次投递都要一次数据库插入和一个 HTTP 请求。订阅它会被 400 拒绝。下载也不会写入[审计日志](monitoring.md);请改用下载指标。

### 负载

以下是原生(`openartifact`)负载。其他[格式](#负载格式)会重新渲染同一份数据。

制品事件:

```json
{
  "event": "artifact.uploaded",
  "timestamp": "2026-01-02T15:04:05Z",
  "repository": "REPO",
  "format": "npm",
  "artifact": {
    "name": "left-pad",
    "path": "left-pad/-/left-pad-1.3.0.tgz",
    "version": "1.3.0",
    "sha256": "<hex>",
    "size": 4096
  }
}
```

当格式或操作不提供时,`version`、`sha256` 和 `size` 会被省略。

- 仓库事件携带 `event`、`timestamp`、`repository`、`format` 和 `type`(`hosted`、`proxy` 或 `group`)。
- `artifact.restored` 和 `artifact.purged` 使用制品负载。`repository.restored` 和 `repository.purged` 使用仓库负载。只有 `event` 不同。见[回收站](trash.md#审计与-webhook-事件)。
- `bundle.promoted` 携带目标仓库的仓库负载,外加下表中的字段。
- 测试事件是 `{"event":"webhook.test","message":"This is a test webhook delivery","timestamp":<unix seconds>}`。

`bundle.promoted` 的额外字段:

| Field | Meaning |
|---|---|
| `bundle` | `name` and `version` of the bundle |
| `from_stage` | the source stage, empty when the bundle had no stage |
| `to_stage` | the target stage |
| `items` | bundle items promoted |
| `copied` | artifacts newly written to the target |
| `existing` | artifacts the target already held with the same content |
| `replaced` | artifacts a forced promotion moved to the target's trash |

扫描和隔离事件携带仓库负载(`repository`、`format`、`type`),外加一个块:

```json
{
  "event": "vulnerability.found",
  "timestamp": "2026-01-02T15:04:05Z",
  "repository": "npm-hosted", "format": "npm", "type": "hosted",
  "scan": {
    "id": "<scan id>", "kind": "vulnerability", "status": "completed",
    "artifact_id": "lodash@4.17.20", "package": "lodash", "version": "4.17.20",
    "counts": {"total": 3, "critical": 1, "high": 2, "medium": 0, "low": 0}
  }
}
```

`scan.completed` 形状相同。`kind` 是 `vulnerability`、`license` 或 `secret`;`status` 是存储的扫描状态(`completed`、`partial`、`failed`;密钥扫描为 `clean` 或 `flagged`)。`counts` 在漏洞扫描中保存 `total` 和四个严重级别,在许可证扫描中保存 `licenses`,在密钥扫描中保存 `findings`。`package` 和 `version` 在扫描指名它们时出现。

```json
{
  "event": "quarantine.changed",
  "timestamp": "2026-01-02T15:04:05Z",
  "repository": "npm-hosted", "format": "npm", "type": "hosted",
  "quarantine": {
    "state": "quarantined", "kind": "license", "artifact_id": "lodash@4.17.20",
    "reason": "blocking license policy", "actor": "alice"
  }
}
```

`state` 是 `quarantined` 或 `released`;系统执行时 `actor` 为空。

`bundle.check_updated` 携带第一个源仓库的仓库负载(`type` 始终是 `hosted`)、`bundle`(`name`、`version`)和 `check`:

```json
{
  "event": "bundle.check_updated",
  "timestamp": "2026-01-02T15:04:05Z",
  "repository": "build", "format": "raw", "type": "hosted",
  "bundle": {"name": "shop", "version": "2.4.0"},
  "check": {
    "name": "conforma", "status": "success", "summary": "all rules passed",
    "details_url": "https://ci.example.com/run/1", "reported_by": "tekton-ci",
    "expires_at": null
  }
}
```

## 负载格式

`payload_format` 决定某个 Webhook 每次投递的请求体。默认是 `openartifact`。

投递日志始终保留原生负载。格式在发送请求时才应用,所以修改它也会作用于待重试的投递。

| `payload_format` | Body | `Content-Type` |
|---|---|---|
| `openartifact` | the native payloads above | `application/json` |
| `cloudevents` | a [CloudEvents 1.0](https://github.com/cloudevents/spec/blob/v1.0.2/cloudevents/spec.md) event in structured JSON mode | `application/cloudevents+json` |
| `slack` | a Slack [incoming webhook](https://api.slack.com/messaging/webhooks) message with Block Kit blocks | `application/json` |
| `teams` | a Teams Workflows ("When a Teams webhook request is received") message with an Adaptive Card 1.4 | `application/json` |
| `discord` | a Discord [webhook](https://discord.com/developers/docs/resources/webhook#execute-webhook) message with one embed | `application/json` |

这些格式是固定的内置模板。没有用户提供的模板语言。

### CloudEvents

```json
{
  "specversion": "1.0",
  "id": "5b1f3c1e-0000-4000-8000-00000000d001",
  "source": "https://oa.example.com",
  "type": "io.openartifact.artifact.uploaded",
  "time": "2026-01-02T15:04:05Z",
  "subject": "npm-hosted/left-pad/-/left-pad-1.3.0.tgz",
  "datacontenttype": "application/json",
  "data": { "event": "artifact.uploaded", "timestamp": "2026-01-02T15:04:05Z", "repository": "npm-hosted", "format": "npm", "artifact": { "name": "left-pad", "path": "left-pad/-/left-pad-1.3.0.tgz" } }
}
```

- `id` 是投递 ID,每次重试都相同。用它去重。
- `source` 是服务端的公开 `BASE_URL`(默认 `http://localhost:8080`),结尾不带斜杠。
- `type` 是 `io.openartifact.` 加上事件名,例如 `io.openartifact.repository.created`。
- `time` 是事件时间,采用 RFC 3339。
- `subject` 对制品事件是 `<repository>/<path>`,对仓库事件是 `<repository>`。`webhook.test` 没有它。
- `data` 是原生负载。

### Slack、Teams 和 Discord

每条消息有一个标题(`Artifact uploaded`、`Repository deleted`、`Webhook test` 等)以及事件的事实:仓库、格式和类型。制品事件会加上名称、版本、路径、SHA-256 和大小。

这些值不可信,因为谁上传谁就能决定制品名。它们会针对目标服务做转义:

- **Slack**:`&`、`<` 和 `>` 会做实体转义,所以 `<!channel>`、`<@U123>` 和 `<url|text>` 无法成形。值以内联代码显示。
- **Discord**:值是内联代码段,且 `allowed_mentions.parse` 为空,所以什么都无法 ping 到 `@everyone`、角色或用户。
- **Teams**:markdown 字符会加反斜杠转义,所以值按字面渲染,没有链接或强调。

三种格式中,超过 1000 个字符的值都会被截断。

## 重试

每次投递都是一次 HTTP `POST`,请求体是格式化后的正文,并带这些标头:

| Header | Value |
|---|---|
| `Content-Type` | `application/json`, or `application/cloudevents+json` for the `cloudevents` format |
| `User-Agent` | `OpenArtifact-Webhook/1.0` |
| `X-Hub-Signature-256` | `sha256=<hex>`, only when the webhook has a secret |
| `X-OA-Timestamp` | Unix time in seconds of this attempt, only when the webhook has a secret |
| `X-OA-Signature-V2` | `sha256=<hex>` over `<timestamp>.<delivery id>.<body>`, only when the webhook has a secret |

`2xx` 响应即为成功。其他任何结果都算一次失败尝试:其他状态码、连接错误、超时,或无法解密的密钥。绝不跟随重定向,所以 `3xx` 响应算作失败尝试。

重试行为:

- `max_retries` 是总尝试次数:默认 3,范围 0 到 10。值 0 和 1 都表示只尝试一次。
- 第 `n` 次尝试失败后,下一次在 `30 * 2^(n-1)` 秒后运行,上限为 1 小时:30 秒、1 分钟、2 分钟、4 分钟,依此类推。
- 一次重试可以在计划时间之后最多 30 秒才开始。
- 一次投递以 `success` 结束,或在尝试用尽后以 `failed` 结束。
- `timeout_seconds` 限制单次尝试:默认 30,限定在 1 到 30。

每个服务端实例同时最多发送 8 个投递,其中同一个 Webhook 最多 2 个。因此,单个缓慢或无响应的端点绝不会占满所有名额。只有 8 个名额全部被占用时,其他 Webhook 才需要等待,例如有四个缓慢的 Webhook 时。为缓慢的端点调低 `timeout_seconds` 可以缩短它的积压。

投递是至少一次。投递先被存储,再被发送。如果服务端停止或其队列已满,该投递保持 `pending` 并稍后发送。如果某个实例在投递中途崩溃,另一个实例会在 2 分钟后再次发送它。有多个副本时,每个待处理投递由其中一个实例认领。请让接收端保持幂等。

## 允许的目标地址

URL 必须是 `http` 或 `https`,且其主机在保存 Webhook 时必须能解析。只要解析出的任一地址属于下列情况,服务端就拒绝该 URL:

- 未指定、多播或链路本地,其中包括云元数据地址 `169.254.169.254` 和 `fd00:ec2::/32`。始终阻止。
- 属于保留的 IPv4 段,或内嵌了被封 IPv4 地址的 IPv6 形式(NAT64、6to4、Teredo)。始终阻止。
- 环回、私有(RFC 1918,`fc00::/7`)或运营商级 NAT(`100.64.0.0/10`)。除非服务端以 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` 运行,否则阻止。

当接收方是内部 CI 或聊天桥接时,设置该变量。它也会放宽代理仓库上游,见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

该检查在投递时会针对实际拨号到的地址再次运行,所以一个后来解析到被封地址的名字无法被访问。环境代理设置会被忽略。`ssl_verify=false` 只禁用 TLS 证书校验。地址检查仍然适用。

## API 参考

| Route | Purpose |
|---|---|
| `GET /api/v1/webhooks` | list global webhooks, as `{"webhooks":[...]}` |
| `POST /api/v1/webhooks` | create a global webhook |
| `GET /api/v1/repositories/{name}/webhooks` | list a repository's webhooks |
| `POST /api/v1/repositories/{name}/webhooks` | create a repository webhook |
| `GET /api/v1/webhooks/{id}` | show one |
| `PUT /api/v1/webhooks/{id}` | update; omitted fields stay unchanged |
| `DELETE /api/v1/webhooks/{id}` | delete (`204`), including its delivery log |
| `POST /api/v1/webhooks/{id}/test` | queue a `webhook.test` delivery (`202`) |
| `GET /api/v1/webhooks/{id}/deliveries` | delivery log |

仓库 Webhook 只对其仓库内的事件触发。全局 Webhook 对所有仓库触发。请求体限制为 64 KiB。

字段:

| Field | On create | Notes |
|---|---|---|
| `name` | required | up to 255 characters |
| `url` | required | up to 2048 characters |
| `events` | required | 1 to 32 names from the events table, without `webhook.test`; duplicates are dropped |
| `secret` | optional | write-only, up to 512 characters |
| `enabled` | default `true` | |
| `content_type` | default `application/json` | no other value is accepted; the `cloudevents` format sends `application/cloudevents+json` regardless |
| `payload_format` | default `openartifact` | `openartifact`, `cloudevents`, `slack`, `teams` or `discord`; anything else is a 400 |
| `ssl_verify` | default `true` | |
| `max_retries` | default `3` | clamped to 0 to 10 |
| `timeout_seconds` | default `30` | clamped to 1 to 30 |

响应携带 `id`、`repository_id`(全局为 null)、`name`、`url`、`enabled`、`events`、`content_type`、`payload_format`、`ssl_verify`、`max_retries`、`timeout_seconds`、`has_secret`、`created_at` 和 `updated_at`。密钥从不返回。

更新时空的 `"secret": ""` 会移除签名密钥。

## 密钥存储

密钥用 `OPENARTIFACT_SECRET_KEY` 以 AES-256-GCM 加密,只在为投递签名时解密。没有该密钥时,它以明文存储,服务端会在启动时告警。

如果密钥变了,签名会失败,受密钥保护的 Webhook 的投递会失败,直到你重新设置密钥。详见[存储](storage.md#存储的密钥)。[备份](backup.md)会丢弃 Webhook 密钥,所以在恢复后要重新设置。
