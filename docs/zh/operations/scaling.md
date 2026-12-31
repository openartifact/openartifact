<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: da7245a292d95daa4539d090f52a3ac417d498caaccec5baf1fadec2eeb44e40 -->

# 扩缩容与角色

> 简体中文 · [English](../../operations/scaling.md)

同一个 OpenArtifact 镜像可以以三种角色运行：整个服务端放在一个进程里（`all`，默认值）、只跑回答请求的那部分（`web`），或只跑后台部分（`worker`）。拆分角色让你可以单独扩缩和升级回答客户端的那部分，与做后台工作的那部分互不影响。

- [何时拆分](#何时拆分)
- [三种角色](#三种角色)
- [工作如何交接](#工作如何交接)
- [配置](#配置)
- [部署形态](#部署形态)
- [运维](#运维)
- [限制](#限制)

## 何时拆分

单个实例，或者你运行多个完全相同的副本时，保持 `all`：什么都不变，也不需要任何设置。

在你想做下面这些事时拆分：

- 横向扩缩 HTTP 一侧（例如在 HPA 后面放多个无状态的 `web` 副本），同时不必在每一个副本里都跑调度器和扫描器；
- 把后台工作（元数据再生、漏洞扫描、Webhook 投递、复制）挪出回答客户端的 Pod；
- 把 `web` 跑在按请求扩缩、可以缩到零的平台上（见[按请求扩缩的平台](#按请求扩缩的平台)），并让 `worker` 常驻。

## 三种角色

角色就是同一个镜像配上不同的 `server.role`。

| 组件 | `all` | `web` | `worker` |
|---|---|---|---|
| HTTP API、Web UI、每个格式端点 | 是 | 是 | 否 |
| `/federation/v1` 对等节点端点 | 是 | 是 | 否 |
| MCP 端点与 AI 端点 | 是 | 是 | 否 |
| `/health`、`/ready`、`/metrics` | 是 | 是 | 是 |
| Go 性能分析器（`pprofEnabled` 打开时） | 是 | 是 | 是，需要 bearer 令牌 |
| 后台 worker 与调度器 | 是 | 否 | 是 |

`worker`（以及 `all`）会跑的后台 worker 与调度器：队列里的元数据再生、Webhook 投递与重试、清理、回收站清除、审计保留、存储分层迁移器、blob 删除清扫器、复制、恢复日志、OSV 镜像、漏洞利用信息源、代理缓存 worker、认证清理、预签名上传 worker、Docker GC 与上传清扫器、联邦拉取、漏洞扫描、Dependency-Track 推送、AI 分析、GPG 自动生成，以及启动时对陈旧元数据的再生。

`web` 进程一个都不跑。漏洞扫描器及其数据库只在 worker 上安装或下载。

`worker` 不提供任何仓库或 API 路由。它的 HTTP 监听器（和其他角色一样位于 `server.host` 和 `server.port`）只回答 `/health`、`/ready`、`/metrics`，以及 `pprofEnabled` 打开时的 Go 性能分析器。`/metrics` 和性能分析器需要与今天的 `/metrics` 相同的 bearer 令牌（`METRICS_AUTH_TOKEN`）；没有 `METRICS_AUTH_TOKEN` 或 `METRICS_ALLOW_ANONYMOUS=true` 时，`/metrics` 是关闭的。见[指标](monitoring.md#指标)。

## 工作如何交接

`web` 进程不做请求引发的后台工作。它把工作耐久地记到 PostgreSQL 里，由 worker 取走。

| 请求引发的工作 | 记录在哪里 | 由谁完成 |
|---|---|---|
| npm、maven、deb、rpm、pacman、apk 和组合仓库的元数据再生 | `worker_requests`，kind 为 `regen:<format>` | 一个 worker，经过惯常的防抖之后 |
| Webhook 投递 | `webhook_deliveries` 里的一行（pending，立即到期） | 一个 worker，它也负责重试 |
| 漏洞扫描 | 扫描行以 `scanning` 创建，并排入一个 `vuln:scan` 请求 | 一个 worker 运行扫描器 |
| OSV 镜像完成的扫描的后续处理 | `worker_requests`，kind 为 `vuln:completed` | 一个 worker 发送扫描事件，并启动扫描之后的处理 |
| Dependency-Track 推送 | `worker_requests`，kind 为 `dtrack:push` | 一个 worker |
| 联邦的「立即同步」 | `worker_requests`，kind 为 `federation:kick` | 一个 worker |
| 存储分层迁移器的「立即运行」 | `storage_tier_mover_state` 和 `worker_requests`，kind 为 `tiering:run` | 一个启用的 worker，在集群迁移器锁下运行 |

`worker_requests` 里的请求 kind 有 `regen:<format>`（`npm`、`maven`、`deb`、`rpm`、`pacman`、`apk`、`group`）、`vuln:scan`、`vuln:completed`、`dtrack:push`、`federation:kick` 和 `tiering:run`。这张表没有外键。

投递是至少一次的：

- worker 领取请求时带 30 秒租约，工作运行期间每次轮询都会续租。只有工作完成之后它才删除该请求。
- 工作运行期间再次发出的同一请求会被保留，留待再跑一次。
- 如果 worker 挂了，租约过期后另一个 worker 会接管该请求。
- 针对同一目标的请求会合并：每种 kind 和 key 只有一行。
- worker 每 1 秒轮询一次。角色为 `all` 的进程每 10 秒轮询一次。它自己的工作会立即执行，并把元数据再生记录在同一张表中，这样被中断或失败的再生会被重新执行；已认领 5,000 行之后，新的请求留待之后的轮询处理。元数据再生随后仍然要等惯常的防抖。

多个副本可以同时领取请求：领取使用 `FOR UPDATE SKIP LOCKED`。

### 留在接收进程里的工作

有些工作不交接；它在收到请求的那个进程里运行：

- 管理员的「立即运行」操作（清理、Docker GC、回收站清除）；
- 异步备份与恢复任务，以及其他长时 API 任务；
- AI 分析。它的队列在内存里，只有跑 worker 的进程才会消费，所以在 `web` 进程上请求的分析（手动触发，或上传后的自动分析）会一直停在 `pending`。在 AI 分析也通过 `worker_requests` 交接之前，请在 `all` 进程上运行它；
- API 上报的扫描器状态（已安装的二进制、数据库新鲜度）：它描述的是回答的那个进程的二进制和数据库缓存，所以在不安装扫描器的 `web` 进程上，它描述的并不是跑扫描的 worker；
- 复制读取修复。只有跑复制的进程才会做，而 `web` 不跑，所以一次本会触发修复的读取会退回到周期性校验。复制写入在数据库里排队，由 worker 复制。见 [blob 复制](replication.md)。

## 配置

| 环境变量 | YAML | 默认值 | 取值 |
|---|---|---|---|
| `OPENARTIFACT_ROLE` | `server.role` | `all` | `all`、`web`、`worker` |

未知取值会在启动时配置校验失败。其他服务端设置见[配置](../getting-started/configuration.md#服务端server)。

```yaml
server:
  role: web   # all | web | worker
```

一个部署的每个进程都必须共用：

- 同一个 PostgreSQL 数据库；
- 同一个 blob 存储（对象存储，或同一个文件系统卷）；
- 同一套密钥与配置：`OPENARTIFACT_SECRET_KEY`、`AUTH_HMAC_KEY`、签名密钥和配置文件。

## 部署形态

### Docker Compose

自带的 `docker/docker-compose.yml` 在 `worker` profile 里有一个可选的 `openartifact-worker` 服务。它使用与 `openartifact` 服务相同的镜像、环境、数据库和卷，不发布任何端口。角色来自 `OPENARTIFACT_ROLE`，默认是 `all`，所以直接 `docker compose up` 没有任何变化。

要拆分，就在 `docker/.env` 里设置主服务的角色，并启动该 profile：

```sh
# docker/.env
OPENARTIFACT_ROLE=web
```

```sh
docker compose -f docker/docker-compose.yml --env-file docker/.env --profile worker up -d --build
```

随后 `openartifact` 服务以 `web` 运行，`openartifact-worker` 以 `worker` 运行。不带 `--profile worker` 且 `OPENARTIFACT_ROLE=web` 时，没有任何进程会做[交接出去的工作](#工作如何交接)。

### Kubernetes

Helm chart 不在本仓库里，所以这里描述的是形态本身。两个 Deployment 跑同一个镜像，只有 `OPENARTIFACT_ROLE` 不同：

- `web`：位于 Service 和 Ingress 之后，带一个 HPA。就绪探针用 `/ready`，存活探针用 `/health`。
- `worker`：没有 Service，1 或 2 个副本，就绪探针用 `/ready`、存活探针用 `/health`，用 bearer 令牌抓取 `/metrics`。
- 两者：共享存储（对象存储，或文件系统后端的 ReadWriteMany 卷），以及同一个 Secret 和 ConfigMap。

一段只展示两个 Deployment 差异之处的通用节选：

```yaml
# web
kind: Deployment
metadata:
  name: openartifact-web
spec:
  template:
    spec:
      containers:
        - name: openartifact
          image: ghcr.io/openartifact/openartifact:<version>
          env:
            - name: OPENARTIFACT_ROLE
              value: web
          readinessProbe:
            httpGet: {path: /ready, port: 8080}
          livenessProbe:
            httpGet: {path: /health, port: 8080}
---
# worker: no Service, no Ingress, no HPA
kind: Deployment
metadata:
  name: openartifact-worker
spec:
  replicas: 2
  template:
    spec:
      containers:
        - name: openartifact
          image: ghcr.io/openartifact/openartifact:<version>
          env:
            - name: OPENARTIFACT_ROLE
              value: worker
          readinessProbe:
            httpGet: {path: /ready, port: 8080}
          livenessProbe:
            httpGet: {path: /health, port: 8080}
```

其余一切都相同（用 `envFrom` 引入同一个 Secret 和 ConfigMap、存储设置、使用文件系统后端时的那个卷）。用 bearer 令牌抓取 worker 的 `/metrics`，做法见[监控](monitoring.md#指标)。

### 按请求扩缩的平台

在按请求扩缩、甚至可以缩到零的平台上（issue #121），`web` 是与之契合的那部分：它无状态，也不启动任何后台工作。请让 `worker` 常驻，因为它没有入站流量来唤醒自己。`web` 交接出去的工作会在 PostgreSQL 里等待，直到某个 worker 取走它。

## 运维

### 观察队列

每种 kind 的待处理请求数，以及最旧一条的年龄：

```sql
SELECT kind, count(*), min(requested_at) FROM worker_requests GROUP BY kind;
```

待处理的 Webhook 投递是 `webhook_deliveries` 里 `status = 'pending'` 的那些行。

### 没有 worker 时

如果没有 worker 在跑，请求会越积越多：元数据保持陈旧，Webhook 停在 pending，扫描停在 `scanning`，直到有 worker 启动。

### 滚动更新

同样的[优雅关停](monitoring.md#优雅关闭与滚动更新)和 `server.shutdownDelay` 适用于每个角色。正在关停的 worker 手上的请求，会在它的租约过期后由另一个 worker 接管（投递是至少一次的）。

### 多个 worker

可以运行多个 `worker` 副本。定时任务同一时间只在一个副本上跑，也不会有两个副本取走同一个排队项。多个 `web` 副本是无状态的。混合部署也能用，例如若干 `web` 副本加一个 `all`。

## 限制

- `web` 需要一个 worker（一个 `worker` 或一个 `all` 进程）来完成[工作如何交接](#工作如何交接)里的所有事。
- 除存储分层迁移器外，管理员的「立即运行」操作、异步备份与恢复任务，以及其他长时 API 任务，在收到请求的那个进程里运行，不在 worker 上。
- 复制读取修复只在跑复制的进程里发生；`web` 不跑，所以这类读取会退回到周期性校验。
- `worker` 不提供任何仓库或 API 路由：请把客户端和 Web UI 指向 `web`（或 `all`）。
- Docker 分块上传在任何副本上都能用，不需要共享卷，适用于除 `oci` 之外的每种存储后端。上传是 blob 存储里的一个对象，会话（偏移、摘要状态、租约）在数据库里，所以一次推送的各个请求可以落到不同的副本上。用 `oci` 后端时，上传留在取走它的那个副本的 `workers.dockerUploadDir` 里：要么为 Docker 推送只跑一个副本，要么共享该目录。见 [Docker 推送行为](../formats/docker.md#推送行为)。
