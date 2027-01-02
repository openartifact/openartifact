<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 2f50c4bef9b779c580e87c537e8f0b2b3550c181fbe34158d921dc2b246f0493 -->

# Helm

> 简体中文 · [English](../../formats/helm.md)

在经典的 chart 仓库里托管 Helm chart,并带一个生成的 `index.yaml`,用普通的 HTTP `POST` 上传 chart。用托管仓库存放你自己的 chart,用代理缓存上游的 chart 仓库,用组合把若干个放到一个 URL 之后。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO` |
| 索引 | `HOST/repos/REPO/index.yaml` |
| 格式 id | `helm` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无 |

仓库类型见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

## 配置客户端

仓库的 Web UI 连接面板会用你自己的 URL 显示同样的命令。

```sh
helm repo add REPO HOST/repos/REPO --username <USERNAME> --password <TOKEN>
helm repo update
helm install my-release REPO/my-chart
```

用户名被忽略。令牌是密码。对代理或组合仓库,用 `HOST/repos/PROXY_OR_GROUP` 作为 URL。

## 发布

把原始的 chart 归档作为请求体上传:

```sh
curl -u <USERNAME>:<TOKEN> --data-binary @my-chart-0.1.0.tgz HOST/repos/REPO/charts
```

不要用 `helm push` 或 `-F` multipart:服务端期望请求体是原始的 `.tgz`。应答是 `201`,带 `{"id","name","version"}`。

- 请求体最大 100 MiB(`413 chart too large`)。不是合法 chart 的归档返回 `400`。
- `name` 和 `version` 来自 `Chart.yaml`,是必需的。它们不能为空、不能是 `.` 或 `..`,不能包含 `/`、`\`、空白或控制字符,且限制为 255 个字符。
- 缺失的 `apiVersion` 默认为 `v2`,缺失的 `type` 默认为 `application`。
- 已存在的名称和版本返回 `409 chart version already exists`。chart 版本不可变,所以请提升 `version`。
- [存储配额](../repositories/cleanup-and-quotas.md)在上传时强制执行,在删除时释放。

## 安装与使用

路径相对于 `HOST/repos/REPO`:

| 请求 | 行为 |
|---|---|
| `GET /index.yaml` | 仓库索引 |
| `GET /charts/<name>-<version>.tgz` | 下载;`ETag` 是 chart 摘要 |
| `POST /charts` | 上传 |
| `GET /charts` | JSON 列表:id、name、version、appVersion、description、digest、size、createdAt、updatedAt |
| `DELETE /charts/<name>-<version>.tgz` | 删除一个 chart 版本,`200` |

下载时解析 `<name>-<version>.tgz`,依次尝试每个后跟数字的 `-`(或 `v` 加一个数字)作为名称和版本的分界,所以带连字符的名称也能工作。

### 索引

`index.yaml` 列出已存储的 chart(`apiVersion: v1`、`generated`、`entries`)。每个条目有 `name`、`version`、`appVersion`、`description`、`digest`、`created`、`home`、`sources`、`maintainers`、`icon`、`apiVersion`、`type`、`keywords` 和 `urls: [charts/<name>-<version>.tgz]`。

URL 是相对的。Helm 拿它相对仓库 URL 解析,所以 `BASE_URL` 不起作用。

只有当 chart 集合变化时,索引才重新渲染。它的 `ETag` 跟随 chart 集合,所以在没有任何变化时,用 `If-None-Match` 重新校验的客户端得到 `304`。

## 代理

Helm 代理镜像一个经典 chart 仓库。把 `upstream_url` 设为存放 `index.yaml` 的目录,例如 `https://charts.jetstack.io` 或 `https://prometheus-community.github.io/helm-charts`。没有默认值。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"jetstack","format":"helm","repo_type":"proxy","upstream_url":"https://charts.jetstack.io"}'
helm repo add jetstack HOST/repos/jetstack --username <USERNAME> --password <TOKEN>
helm pull jetstack/cert-manager --version 1.15.0
```

向代理上传(`POST /charts`)以及其他每一次写入都返回 `405`。

- **`index.yaml`。** 代理抓取上游索引,按收到的内容缓存 `cache_ttl_seconds`,并在上游失败时继续提供陈旧副本。无法解析为索引的请求体(HTML 错误页、被截断的文档、使用 YAML 锚点的文档)返回 `502`,且不缓存。
- **chart URL。** 每个 chart 的 `urls` 条目,无论绝对还是相对上游,都重写为相对引用 `charts/<file>`,`<file>` 是 chart URL 路径的最后一段。Helm 拿它相对仓库 URL 解析,所以 `BASE_URL` 不起作用。其他所有字段(`digest`、`created`、`dependencies`、`annotations`)都不改动。
- **非 HTTP chart。** 只列出非 HTTP URL(`oci://`,当前 Bitnami 索引就是这样)的 chart 版本会从提供的索引中去掉,因为本服务端无法提供它。这类 chart 请用 [Docker](docker.md) 代理。Helm OCI 仓库(`helm push` 和 `oci://`)不是经典仓库。
- **chart。** `GET /charts/<file>` 首次拉取时从缓存索引为该文件名列出的 URL 抓取 chart。没有任何版本列出的文件返回 `404`,并且永远不会被抓取。如果两个条目列出以同一文件名结尾的不同 URL,第一个保留朴素名称,后来的条目列为 `<name>-<8 hex of a hash of its URL>.<ext>`。
- **摘要校验。** 对 chart 做哈希,并与条目的 `digest` 比较(SHA-256 十六进制,接受 `sha256:` 前缀)。不匹配,或 `digest` 不是 SHA-256 十六进制,返回 `502`,且不存储任何内容。通过校验的 chart 不可变,所以上游宕机时二次拉取仍可用。没有 `digest` 的条目未经校验就被缓存,只按仓库 TTL 缓存。
- **来源证明。** `GET /charts/<file>.prov`(`helm pull --verify`)从 chart 旁边(chart URL 加 `.prov`)抓取,并按仓库 TTL 缓存。它不做摘要校验。
- **凭据。** 上游 Basic 凭据只发送到上游自己的来源。其他主机上的 chart(CDN、GitHub release 资产)抓取时不带凭据。
- **上游宕机。** `helm repo add` 和 `helm repo update` 由缓存索引应答(陈旧,`Warning: 110`,最长到 `max_stale_seconds`)。已缓存的 chart 始终提供。之前从未拉取过的 chart 返回 `502`。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。Helm 特有的部分:

- **最小发布时长。** 上游 `index.yaml` 中 `created` 时间戳比 `min_age_hours` 更年轻的 chart 版本会从提供的索引中去掉。没有任何版本剩下的 chart 会消失。没有可解析 `created` 的版本不被扣留。
- **策展。** 规则按 chart 在索引中的名称(即 `entries` 下的键)和索引所显示的版本命名。匹配的版本像太年轻的版本一样从索引中去掉,不需要 `created`。匹配的允许规则还会让版本豁免最小发布时长。
- **被隐藏的版本。** 只有被隐藏版本列出的文件,`GET /charts/<file>`(及其 `.prov`)返回 `403` 并附带原因,即使因策展而被缓存也一样。因最小发布时长时它返回 `403`,除非文件已被缓存。
- Helm 自己挑选最新版本,所以没有指针移动。
- 索引的 `ETag` 随阈值变化,并且每 5 分钟随时钟变化。已经足够老的 chart 会出现,而不会得到陈旧的 `304`。

## 组合

Helm 组合是一个有序列表,由托管和代理 Helm 成员组成,位于一个仓库 URL 之后。

- `index.yaml` 是成员 chart 的并集。一个名称和版本只列出一次,来自第一个拥有它的成员,摘要也一样。chart URL 指向组合仓库。
- chart 下载和 `.prov` 文件来自第一个拥有它们的成员。
- 托管成员优先赢得软件包名:当某个可读的托管成员持有某个 chart 名称时,索引只列出它的托管版本,该名称的下载也只来自托管成员。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 某个成员失败,或有其他成员贡献时提供无法读取的索引,它就被忽略。没有任何贡献者时,组合返回 `404`;若有成员失败则返回 `502`。去掉了失败成员的索引以 `Cache-Control: no-store` 提供,且不带 `ETag`。
- 带代理成员的组合只列出该代理列出的内容。
- 只提供 `index.yaml` 和 `charts/<file>`。托管成员的 chart 列表(`GET /charts`)不暴露。
- 向组合上传返回 `405`。请上传到托管成员,并通过组合读取。

## 限制与行为

- **缓存。** 匿名读取公开仓库时,`index.yaml` 以 `Cache-Control: public, max-age=60` 发送;其他情况是 `private, no-cache`。chart 下载把 chart 摘要作为 `ETag` 携带。
- **删除。** 默认情况下,删除把 chart 移入[回收站](../operations/trash.md)。它从 `index.yaml` 和下载中消失,配额在清除时释放。保留期为 `0` 时,它移除记录、释放配额,并在没有其他东西引用该 blob 时释放它。
- **不可变发布。** 在带有 `immutable_releases` 的仓库中,删除发布 chart(没有 semver 预发布)返回 `409`,除非管理员传入 `?force=true`。
- **隔离。** 被隔离 chart 的下载被拒绝。
- **扫描。** Trivy 可以检查 chart 是否有不安全的设置([Helm chart](../security/scanning.md#helm-chart))。
- **签名。** 托管仓库不支持 `.prov` 来源证明文件,也没有仓库签名,所以 `helm install --verify` 不由它们提供。代理会透传上游发布在 chart 旁边的 `.prov` 文件。你拿上游的密钥来校验它。GPG 签名只覆盖 Debian 和 RPM([签名](../security/signing.md))。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 上传以 `400` 失败 | 请求体不是合法的 chart 归档,或缺少 `name` 或 `version` | 发送 `helm package` 生成的原始 `.tgz` |
| `helm push` 或 multipart 上传失败 | 服务端期望请求体是原始的 `.tgz` | 用上面的 `curl --data-binary` 命令 |
| `409 chart version already exists` | chart 版本不可变 | 提升 `version` |
| `413 chart too large` | 归档超过 100 MiB | 缩小 chart |
| 上传时返回 `405` | 目标是代理或组合仓库 | 上传到托管仓库 |
| 代理索引中缺少 chart | 对 `min_age_hours` 来说太年轻、被策展规则阻止,或只列出 `oci://` URL | 检查规则和上游索引 |
| 通过代理下载 chart 返回 `403` | 最小发布时长或策展规则隐藏了该版本 | 等待,或请管理员修改规则 |
| 通过代理下载 chart 返回 `502` | 摘要不匹配,或上游失败且 chart 未被缓存 | 重试;检查上游 |
