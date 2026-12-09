<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: d9ffc832017812321bad92d2d5fcfa3745c2155806b13624a1d1603076173d6f -->

# Hugging Face

> 简体中文 · [English](../../formats/huggingface.md)

用 Hugging Face 仓库，就能通过你自己的服务端下载模型、数据集和 space。`hf download`、`huggingface_hub` 和 `transformers` 与 OpenArtifact 通信，而不是跟 `huggingface.co` 通信，每个文件按 commit 缓存一次，策展和最小发布时长规则决定什么可以被提供。

| 项 | 值 |
|---|---|
| 客户端端点 | `HF_ENDPOINT=https://HOST/repos/REPO`（结尾不带斜杠） |
| 格式 id | `huggingface` |
| 仓库类型 | 仅[代理](#创建代理仓库)与[组合](#组合仓库) |
| 默认上游（代理） | `https://huggingface.co` |

这种格式没有托管仓库：创建会被拒绝。不会向 OpenArtifact 上传任何东西，代理也不保留软件包列表。已缓存的文件显示在仓库的缓存列表里，并按惯常的[代理缓存控制](../repositories/hosted-proxy-group.md#缓存-ttl)淘汰。[软件包回收站](../operations/trash.md)、清理策略、联邦和晋级都不适用。

## 创建代理仓库

公开模型不需要上游令牌。以管理员身份创建该代理。

Web UI：选择 **新建仓库**，类型 **代理**，格式 **Hugging Face**。

API：

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"hf","format":"huggingface","repo_type":"proxy"}'
```

声明式配置，用 `oa apply -f hf.yaml` 应用（[声明式配置](../integrations/declarative.md)）：

```yaml
apiVersion: openartifact.io/v1
kind: Repository
metadata:
  name: hf
spec:
  format: huggingface
  repo_type: proxy
  upstream_password:
    secretRef: {env: HF_UPSTREAM_TOKEN}
```

仓库字段见[创建仓库](../repositories/hosted-proxy-group.md#创建仓库)。对这种格式，`upstream_password` 存放 Hugging Face 访问令牌，`upstream_username` 被忽略。为[门控与私有仓库](#门控与私有仓库)设置该令牌。

## 配置客户端

按[认证](../security/authentication.md)里所述创建 OpenArtifact API 令牌；有读权限就够了。`huggingface_hub` 客户端把它作为 `Authorization: Bearer <TOKEN>` 发送。公开仓库，或开了 `allowAnonymousRead` 的服务端，无需令牌即可读取。Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
export HF_ENDPOINT=https://HOST/repos/REPO
export HF_TOKEN=<TOKEN>
export HF_HUB_DOWNLOAD_TIMEOUT=600
```

`HF_TOKEN` 是 OpenArtifact 令牌，不是 Hugging Face 的令牌。大文件请调高 `HF_HUB_DOWNLOAD_TIMEOUT`（默认 10 秒）：服务端要从上游取完整个文件之后才发送文件的第一个字节（见[冷下载](#缓存与版本固定)）。

用 `hf` CLI 下载：

```sh
hf download hf-internal-testing/tiny-random-bert
hf download hf-internal-testing/tiny-random-bert config.json
hf download SOME_ORG/SOME_DATASET --repo-type dataset
```

从 Python 下载：

```python
from huggingface_hub import snapshot_download
snapshot_download("hf-internal-testing/tiny-random-bert")

from transformers import AutoModel
AutoModel.from_pretrained("hf-internal-testing/tiny-random-bert")
```

不使用 Xet 传输：代理会把 Xet 头从它的应答里去掉，于是客户端退回普通 HTTP 下载，你不需要任何额外设置。

## 门控与私有仓库

对门控或私有模型，创建一个有读权限的 Hugging Face 访问令牌，存为该代理的 `upstream_password`。用 `PATCH /api/v1/repository/REPO` 发送它，或在 Web UI 的代理设置里设置它。令牌加密存储，永不会被返回。

- 服务端只把令牌发给配置的上游主机，绝不发给上游把文件下载重定向到的那些 CDN 主机。
- 令牌的访问权限就是能读该代理的每个人的访问权限。给代理配一个它自己的只读令牌，并且只把 OpenArtifact 仓库授予可以看这些模型的人。
- 没有某个模型访问权限的令牌，会让客户端收到 `403`（`X-Error-Code: GatedRepo`），或带上游错误代码的 `401`。
- 更改上游主机会移除已存储的令牌；见[上游地址与凭据](../repositories/hosted-proxy-group.md#上游地址与凭据)。

## 缓存与版本固定

一个模型用修订版（revision）寻址：一个分支、一个标签、一个诸如 `refs/pr/1` 的引用（发送为 `refs%2Fpr%2F1`），或一个 commit 哈希。

- **解析。** 服务端向上游把一个分支、标签或引用解析成 commit 哈希，并把结果按仓库的缓存 TTL（`cache_ttl_seconds`）缓存。每个响应都带 `X-Repo-Commit: <commit hash>`。
- **按 commit 缓存。** 文件按它的 commit 缓存，之后不再获取。同一修订版第二次下载时，只要引用结果还没过期，就直接从缓存提供，不联系上游。
- **TTL 之后。** 只重复那次很小的引用查询。如果分支移动了，服务端只获取发生变化的文件；不同的 commit 有自己的缓存条目。
- **校验。** 服务端在缓存文件之前先校验 LFS 文件的 SHA-256，或其他文件的 git blob 哈希（两者都来自上游的 `ETag` 或 `X-Linked-Etag`）。不匹配返回 `502`，不缓存任何东西。
- **冷下载。** 未缓存的文件会在第一个字节发给客户端之前完整取入缓存。大文件会落盘暂存并从存储流式读取，绝不放在内存里。大于代理 4 GiB 请求体上限的文件会被拒绝。
- **HEAD。** `HEAD` 请求返回 `200` 以及 `X-Repo-Commit`、`ETag`、`X-Linked-Etag`（上游的那个）、`X-Linked-Size` 和 `Content-Length`。它从不重定向。

要让构建可复现，请固定一个 commit 哈希：`hf download ORG/MODEL --revision COMMIT`。

### 支持的请求

所有路径都相对于 `HOST/repos/REPO`。`ID` 是 `ORG/NAME`，或像 `gpt2` 这样的单个名称。数据集在文件路径里用前缀 `datasets/`，space 用 `spaces/`。

| 请求 | 用途 |
|---|---|
| `GET`、`HEAD /ID/resolve/REVISION/PATH` | 下载模型文件。其他类型用 `datasets/ID/resolve/...` 和 `spaces/ID/resolve/...`。 |
| `GET /api/models/ID`、`/api/datasets/ID`、`/api/spaces/ID` | 仓库信息：commit 哈希 `sha` 和文件列表 `siblings`。`?blobs=true` 会被处理，其他查询参数被忽略。 |
| `GET /api/models/ID/revision/REVISION` | 同一个东西，针对某个修订版。 |
| `GET /api/models/ID/tree/REVISION[/PATH]` | 目录列表，带 `recursive`、`expand` 和游标分页。`Link` 头指向 OpenArtifact，条目里的 `xetHash` 被移除。 |

## 最小发布时长与策展

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分：

- **名称。** 规则按 Hub 上的写法、以小写命名仓库：`org/model`。数据集是 `datasets/org/name`，space 是 `spaces/org/name`。像 `datasets/*` 这样的 glob 匹配所有数据集。
- **版本。** 版本就是完整的 commit 哈希。用 `*` 匹配任意值。
- **最小发布时长日期。** 服务端使用 commit 日期。
- **分支与标签。** 分支或标签解析为已经足够陈旧的最新 commit。服务端沿提交历史向上回溯，最多 500 个 commit。所以 `main` 会停留在上一个修订版，直到更新的 commit 满足时长要求。
- **显式 commit。** 比最小发布时长更新的 commit 哈希返回 `403` 并附带原因。如果某个引用没有任何 commit 足够陈旧，结果同样是 `403`。

## 组合仓库

组合仓库是一串普通的「首个命中」Hugging Face 代理。对每个请求，服务端按顺序尝试各成员，并提供第一个不是 `404` 或服务端错误的应答。某个成员返回 `401` 或 `403`（它无权访问的门控或私有模型）时，请求以该应答结束。不做任何合并。

- 给各成员配不同的上游，例如先内部 Hub、后公共 Hub。不认识某个模型的成员返回 `404`，接着问下一个。
- 同一个模型的仓库信息、文件列表和下载应来自同一个成员。各成员持有不相交的模型集合时，这一点自然成立。
- 成员必须是 Hugging Face 代理；这种格式不存在托管成员。
- 组合仓库只读。

像所有格式那样创建它：

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"hf-all","format":"huggingface","repo_type":"group","member_repos":["hf-private","hf"]}'
```

## 限制与行为

- **范围请求。** 带 `Range` 头的请求会以完整内容应答（`200`）。客户端随后从头重新开始下载。
- **Xet。** 不使用 Xet 传输；见[配置客户端](#配置客户端)。
- **不支持。** 上传、commit 和讨论，对 `paths-info`、`refs` 的 `POST`，搜索与列表端点（`/api/models?search=`）、`whoami` 和 `raw/` 返回 `404` 或 `405`。
- **大文件。** 超过 4 GiB 的文件会被拒绝。大文件请调高客户端超时。
- **配额与缓存。** 代理缓存不计入[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 客户端在大文件上超时 | 第一个字节要在整个文件缓存完之后才发送，而默认超时是 10 秒。 | 设置 `HF_HUB_DOWNLOAD_TIMEOUT=600` 或更高。 |
| 返回 `403` 且带 `X-Error-Code: GatedRepo` | 上游令牌没有该模型的访问权限，或模型受门控且未设置令牌。 | 在 Hub 上接受该模型的条款，然后设置一个有访问权限的令牌为 `upstream_password`。 |
| `401` | OpenArtifact 令牌缺失或没有读权限，或上游令牌无效。 | 把 `HF_TOKEN` 设为 OpenArtifact 令牌；检查 `upstream_password`。 |
| 返回 `404` 且带 `X-Error-Code: RepoNotFound` | 上游不存在该模型，或令牌看不到它。 | 检查仓库 id 和令牌。 |
| 返回 `404` 且带 `X-Error-Code: RevisionNotFound` | 分支、标签或 commit 不存在。 | 检查修订版。 |
| 返回 `404` 且带 `X-Error-Code: EntryNotFound` | 该修订版里没有这个文件。 | 检查 Hub 上的文件名。 |
| 文件返回 `502` | 文件的校验和与上游公布的校验和不一致。没有缓存任何东西。 | 重试；若持续出现，向上游报告。 |
| 某个修订版返回 `403` | 最小发布时长或策展把它拦下了。 | 等到它足够陈旧，改用更旧的 commit，或修改规则。 |
| `main` 比 Hub 上的旧 | 最新的 commit 比 `min_age_hours` 新，或引用结果仍被缓存。 | 等待，或调低最小发布时长；否则缓存 TTL 决定了延迟的上限。 |
| 下载在中断后重新开始 | 范围请求会以完整内容应答。 | 重新下载；已缓存的文件会立即提供。 |
