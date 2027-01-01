<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 9892559bde847566975e622aeb6a092680a260107b37c16929e96b4cc7647889 -->

# 供应商 VEX 订阅源

> 简体中文 · [English](../../security/vex-feeds.md)

用 VEX 订阅源导入供应商以 CSAF 2.0 发布的漏洞影响声明。当某个供应商说它的某个软件包不受某漏洞影响(`not_affected`)或已修复(`fixed`)它时,服务端会为你扫描标记过的每个匹配制品记录该结果,该[发现项](findings.md)像管理员做过决策一样被抑制。

订阅源是实例范围的,且仅限管理员。

## 添加订阅源

在 Web UI 中,打开 **设置 > VEX 订阅源**,用一个名称和供应商的 URL 添加一个订阅源。列表显示每个订阅源的上次同步、上次错误,以及它持有并应用了多少条声明。

用 API 时,发送一个管理员 [API 令牌](authentication.md#api-令牌):

```sh
curl -sS -X POST HOST/api/v1/vex/feeds -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"name":"acme","url":"https://acme.example.com/.well-known/csaf/provider-metadata.json"}'
```

答复是 `201`,带该订阅源。服务端在它的下一次订阅源检查时同步一个新订阅源,之后每 `interval_hours` 同步一次。要立即同步:

```sh
curl -sS -X POST HOST/api/v1/vex/feeds/<ID>/sync -H 'Authorization: Bearer <TOKEN>'
```

同步在后台运行,调用回答 `202`,带 `{"status":"started"}`。在该订阅源仍在同步时再次请求会回答 `409 conflict`。UI 里的订阅源列表有相同的同步操作。

## 订阅源设置

| 字段 | 默认值 | 含义 |
|---|---|---|
| `name` | | 唯一名称,显示为声明的来源 |
| `url` | | 供应商发布的位置,见[接受的 URL](#接受的-url) |
| `enabled` | `true` | 已禁用的订阅源不同步;它的声明保留 |
| `require_signature` | `true` | 拒绝没有有效签名的文档 |
| `pgp_keys` | 空 | 要为此订阅源信任的 ASCII 封装 OpenPGP 公钥,最多 64 KiB |
| `interval_hours` | `24` | 两次同步之间的小时数,1 到 720 |

`PUT /api/v1/vex/feeds/{id}` 替换以上所有字段。修改 URL 会让下次同步重新读取每个文档。

### 接受的 URL

- 一个 CSAF `provider-metadata.json`。服务端顺着它的分发找到文档。
- 一个 ROLIE 订阅源(JSON)。服务端读取它列出的文档。
- 单个 CSAF 文档。

URL 必须是 `https`。纯 `http` 只对回环地址接受。和其他出站 URL 一样,私有地址被拒绝,除非 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。

## 文档如何被检查

每次同步只读取自上次成功同步以来变更过的文档。一次同步最多读取 5000 个文档,20 分钟后不再读取新文档,从最早的变更开始。下一次同步从那里继续,所以大型订阅源需要多次同步。想更快读完时,用 `POST …/sync` 启动下一次同步。

- **哈希。** 当供应商在文档旁边发布 `.sha256` 或 `.sha512` 文件时,文档必须与它匹配。
- **签名。** 当供应商发布分离的 `.asc` 签名时,它必须校验通过。密钥来自 `pgp_keys`(当你设置了它时)。否则服务端使用供应商 `provider-metadata.json` 中列出、且指纹匹配的密钥。
- **未签名文档。** 打开 `require_signature` 时,没有有效签名的文档被拒绝。只对不签名的供应商才关掉它。

被拒绝的文档计入 `rejected_total`,它的声明不被使用。该次同步的其他文档仍然照用。重新发布的文档会替换它之前给出的声明。

一次同步只抓取自上次以来变更过的文档,所以被拒绝的文档在供应商修改它之前不会被再次抓取。修改订阅源的 `url`、`pgp_keys` 或 `require_signature` 会让下次同步重新读取每个文档。

能固定供应商的密钥时就固定在 `pgp_keys` 里。这样变更过的提供方元数据文件就无法引入新密钥。

## 产品如何匹配

服务端读取每个文档的 `known_not_affected` 和 `fixed` 产品。其他状态被忽略。一条 `fixed` 声明包含列为 `first_fixed` 的产品。

一个供应商产品按如下方式匹配制品:

- **按 package URL。** 产品的 purl(带它的版本)等于制品的 purl。限定符和子路径被忽略。没有版本的 purl 不匹配任何东西。
- **按 CPE。** 只在产品没有 purl 时。CPE 产品名等于制品的软件包名,或它最后一个 `/` 或 `:` 段(`org.apache.commons:commons-text` 的 `commons-text`),忽略大小写,并把 `-` 和 `_` 视为相同。CPE 版本与制品版本完全相等。

匹配到的声明只应用到制品最新一次扫描报告的漏洞。供应商的漏洞 id 必须等于扫描的 id 或它的某个别名,忽略大小写。声明记录在扫描的 id 下,所以当扫描把某个 CVE 列为别名时,一条供应商的 `CVE-...` 会落在报告为 `GHSA-...` 的扫描发现项上。

匹配在每次同步之后以及每小时运行一次,所以新扫描的制品会拾取已有的声明。

## 订阅源声明与你自己的决策

- 订阅源绝不替换管理员记录的决策、来自[联邦对等节点](../operations/federation.md#共享-vex-决策)的决策,或另一个订阅源的声明。某个制品和漏洞的第一条声明保持不动。
- 你自己记录决策会替换订阅源的声明,订阅源不会把它收回。
- 删除订阅源会移除它创建的所有声明。
- 禁用订阅源保留它的声明。

## 来源显示在哪里

来自订阅源的声明,其 `source_kind` 为 `csaf`,`source_name` 为订阅源名,`source_ref` 为 CSAF 文档的 URL。它在仓库的 **VEX 决策** 列表、发现项抽屉和 `GET …/vex/statements` 中带该来源出现。在生成的 VEX 文档中,它的状态说明会指明该订阅源。见[决策来自哪里](sbom.md#决策的来源)。

## 订阅源 API

所有路由都需要管理员。

| 端点 | |
|---|---|
| `GET /api/v1/vex/feeds` | `{"feeds":[...]}` |
| `POST /api/v1/vex/feeds` | 创建;`201` |
| `GET /api/v1/vex/feeds/{id}` | 一个订阅源 |
| `PUT /api/v1/vex/feeds/{id}` | 替换可编辑字段 |
| `DELETE /api/v1/vex/feeds/{id}` | 删除订阅源及其声明;`204` |
| `POST /api/v1/vex/feeds/{id}/sync` | 开始一次同步;`202` |

一个订阅源还携带 `cursor_at`(见到的最新文档日期)、`last_attempt_at`、`last_success_at`、`last_error`、`documents_total`、`rejected_total`、`statements`(从供应商读取的声明)和 `applied`(记录在你的制品上的声明)。

创建、修改、删除和手动同步订阅源会作为 `vex.feed_created`、`vex.feed_updated`、`vex.feed_deleted` 和 `vex.feed_synced` 记录在审计日志中。

## 限制

- 只导入 `known_not_affected` 和 `fixed`。`known_affected` 和 `under_investigation` 不导入。
- 版本范围不求值。一个产品只匹配一个精确版本。
- 只匹配具有已完成或部分的漏洞扫描、且报告了漏洞的制品。
- `last_error` 是一段简短摘要。完整原因在服务端日志里。

## 排错

| 现象 | 可能的原因与修复 |
|---|---|
| `rejected_total` 增长 | 文档未签名,或用了你没有固定的密钥签名。检查 `pgp_keys`,或对不签名的供应商关闭 `require_signature` |
| `statements` 大于 0 但 `applied` 为 0 | 没有已扫描的制品匹配。检查供应商的 purl 是否有与制品相同的类型、名称和版本,以及扫描是否报告了该漏洞 |
| 某条声明没有应用到某个发现项 | 该发现项已经有来自管理员、对等节点或另一个订阅源的决策 |
