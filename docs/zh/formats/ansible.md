<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: c35b1460f8eb3d7c56d42a40c795ca9ded0f27f6ef52f05f937c7caa40c0fce9 -->

# Ansible 集合

> 简体中文 · [English](../../formats/ansible.md)

把 Ansible 仓库当作私有的 Galaxy 服务器:`ansible-galaxy` 通过 Galaxy API v3 向它发布集合并从它安装集合。代理仓库镜像 `galaxy.ansible.com`(或任何 Galaxy NG 或自动化中心),组合仓库合并托管仓库和代理仓库。

| 项 | 值 |
|---|---|
| 服务端 URL | `HOST/repos/REPO/api/`(末尾的 `/api/` 是 URL 的一部分) |
| 格式 id | `ansible` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://galaxy.ansible.com` |

仓库存储名为 `NAMESPACE-NAME-VERSION.tar.gz` 的集合归档。集合由 `NAMESPACE.NAME` 标识(例如 `community.general`)。权限、配额、[回收站](../operations/trash.md)、Webhook 和[清理](../repositories/cleanup-and-quotas.md)与其他格式一样工作。

范围:仅限集合,通过 Galaxy API v3。不支持角色、Galaxy v1 和 v2 API、集合签名生成,以及 Galaxy 命名空间和内容搜索 API。托管仓库总是返回空的 `signatures` 列表。

## 配置客户端

按[认证](../security/authentication.md)中所述创建 API 令牌。`ansible-galaxy` 以 `Authorization: Token <TOKEN>` 发送它,OpenArtifact 会像 `Bearer` 一样接受。读权限用于安装,写权限用于发布。公开仓库,或开启了 `allowAnonymousRead` 的服务端,无需令牌即可读取。Web UI 的连接面板会用你自己的 URL 显示同样的命令。

`ansible.cfg`:

```ini
[galaxy]
server_list = openartifact

[galaxy_server.openartifact]
url = https://HOST/repos/REPO/api/
token = <TOKEN>
```

`requirements.yml`:

```yaml
collections:
  - name: NAMESPACE.NAME
    version: 1.0.0
    source: https://HOST/repos/REPO/api/
```

`/repos/REPO/api/` 下的请求映射到仓库上的 `read`(GET 和 HEAD)和 `write`(POST 和 DELETE);见 [RBAC](../security/rbac.md)。

## 发布

构建集合,然后发布归档:

```sh
ansible-galaxy collection build
ansible-galaxy collection publish NAMESPACE-NAME-VERSION.tar.gz --server openartifact
```

其他发布方式:

- CLI:`oa upload REPO NAMESPACE-NAME-VERSION.tar.gz`([CLI](../integrations/cli.md))。
- Web UI:上传区接收构建好的 `.tar.gz`。服务端从 `MANIFEST.json` 读取命名空间、名称和版本。

端点是 `POST /api/v3/artifacts/collections/`:一个带 `file`(归档)和 `sha256` 的 multipart 表单。它返回 `202`,带 `{"task": "<URL of the import task>"}`。

服务端在存储归档之前先检查它。被拒绝的集合返回 `400`,重复返回 `409`,且不存储任何内容。

- 文件名是 `NAMESPACE-NAME-VERSION.tar.gz`,并与 `MANIFEST.json` 一致。
- `MANIFEST.json` 存在。`namespace` 和 `name` 匹配 `^[a-z_][a-z0-9_]*$`。
- 版本是严格的语义化版本(`1.2.3`、`1.2.3-rc.1`)。
- 依赖格式良好:把 `NAMESPACE.NAME` 映射到一个版本要求。它们会被存储,并在版本详情里返回。
- `FILES.json` 的校验和与 `MANIFEST.json` 匹配,归档的每个文件都与 `FILES.json` 匹配。`FILES.json` 没有列出的文件会被拒绝。
- 绝对路径或 `..` 路径、链接和其他非普通条目会被拒绝。
- `sha256` 表单字段等于上传文件的摘要。
- `ansible-galaxy` 以 base64 编码发送归档(`Content-Transfer-Encoding: base64`)。服务端会解码它。

归档限制为 500 MiB。更大的上传会被拒绝。

版本不可变。发布已存在的版本返回 `409`;先删除它再替换。

## 安装与使用

```sh
ansible-galaxy collection install NAMESPACE.NAME --server openartifact
```

所有路径相对于 `HOST/repos/REPO`。

| 方法与路径 | 用途 |
|---|---|
| `GET /api/` | 服务发现:`{"available_versions":{"v3":"v3/"}}` |
| `GET /api/v3/collections/` | 集合索引 |
| `GET /api/v3/collections/NAMESPACE/NAME/` | 一个集合 |
| `GET /api/v3/collections/NAMESPACE/NAME/versions/?limit=&offset=` | 分页的版本列表(`meta.count`、`links`、`data`) |
| `GET /api/v3/collections/NAMESPACE/NAME/versions/VERSION/` | 版本详情:`download_url`、`artifact.filename`、`artifact.sha256`、`artifact.size`、`metadata.dependencies` |
| `GET /api/v3/imports/collections/ID/` | 发布导入任务的状态 |
| `POST /api/v3/artifacts/collections/` | 发布 |
| `GET /api/v3/artifacts/collections/NAMESPACE-NAME-VERSION.tar.gz` | 下载 |
| `DELETE /api/v3/collections/NAMESPACE/NAME/versions/VERSION/` | 删除一个版本(`204`,移入回收站) |

响应里的每个链接(`download_url`、`href`、分页链接、导入任务)都是绝对 URL,因为 `ansible-core` 2.15 无法解析以根路径为基准的 `download_url`。服务端从请求的 scheme 和 `Host` 构建来源。它只信任列在 `OPENARTIFACT_TRUSTED_PROXIES` 中的对端发来的 `X-Forwarded-Host` 和 `X-Forwarded-Proto`。显式设置的 `BASE_URL` 始终优先。服务发现文档保持 `"v3": "v3/"`。

<a id="proxy-repositories"></a>

## 代理

用 `repo_type: "proxy"` 创建代理。不给 `upstream_url` 时默认是 `https://galaxy.ansible.com`;Galaxy NG 或自动化中心就设置它。客户端使用与托管仓库相同的 `HOST/repos/REPO/api/` URL 和 `ansible.cfg`。代理是只读的,所以没有发布。

- **版本列表。** 服务端获取上游的完整版本列表,并按仓库 TTL 缓存。上游不可用时继续提供陈旧副本。它自己用 `limit` 和 `offset` 对列表分页。
- **版本详情。** 上游的详情文档按仓库 TTL 缓存。`signatures` 原样透传。每个链接都指向 OpenArtifact,绝不指向上游。
- **归档。** 服务端从版本详情的 `download_url` 获取归档。只有当它的 SHA-256 等于该详情的 `artifact.sha256` 时才缓存。不匹配会被拒绝,且不存储任何内容。已缓存的归档永不改变。
- **集合索引。** `GET /api/v3/collections/` 返回 `404`,因为上游无法枚举。
- **未知版本。** 上游没有列出的版本返回 `404`。隔离作用于已缓存的归档。
- **不代理的内容。** 角色、Galaxy v1 和旧版 v2 API。

### 最小发布时长与策展

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **名称。** 规则按 Galaxy 写下的样子用小写把集合命名为 `namespace.name`,版本按 Galaxy 显示的样子命名。
- **最小发布时长日期。** 服务端使用版本的 `created_at`。它忽略会后移的 `updated_at`。没有可读 `created_at` 的版本不被扣留。
- **被隐藏的版本。** 被规则或最小发布时长隐藏的版本从版本列表里消失。`highest_version` 移到剩余的最新版本。不剩任何版本的集合返回 `404`。
- **被隐藏的版本,请求。** 它的版本详情和归档返回 `403`。仅被最小发布时长隐藏时,已缓存的归档仍会提供。策展即使对已缓存的也会拒绝。
- **新鲜度。** 服务端按请求构建这些文档,所以已足够陈旧变得可见的版本立即出现。它们的 `ETag` 跟随它们列出的内容。

## 组合

组合仓库合并托管和代理 `ansible` 仓库。它在 `HOST/repos/GROUP/api/` 提供服务,链接指向它自己。

- 集合的**版本**按顺序在各成员之间合并,按最新在前列出。更早的成员赢得重复的版本。
- **详情和下载**来自第一个拥有它们的成员。
- **托管成员赢得集合名。** 如果某个可读的托管成员持有 `NAMESPACE.NAME`,只有托管成员提供它。上游无法遮蔽私有集合。其他集合来自代理。把 `merge_proxy_versions` 设为 `true` 会关闭这一行为。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- **集合索引**只列出托管成员的集合。
- **最小发布时长与策展。** 代理成员被隐藏的版本在组合仓库里保持隐藏。
- 组合仓库是只读的。

## 限制与行为

- **归档大小:** 500 MiB。
- **删除:** 对版本执行 `DELETE` 是软删除。该版本移入[回收站](../operations/trash.md)(类型 `ansible`),在清除之前都可以恢复。带不可变发布的仓库拒绝删除已发布版本;见[发布规则](../operations/trash.md#不可变发布)。
- **配额:** 在存储集合之前先保留[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容),每次失败时释放。每个集合版本是一个制品。
- **状态码:** `202` 已接受,`400` 非法集合,`409` 重复版本,`204` 已删除。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 发布时返回 `409` | 版本已存在。 | 先删除它,或发布一个新版本。 |
| 发布时返回 `400` | 集合未通过校验。 | 检查文件名、`MANIFEST.json`、`FILES.json` 校验和以及 `sha256` 字段。 |
| 代理上 `GET /api/v3/collections/` 返回 `404` | 代理无法列出它的上游。 | 改为指名一个集合。 |
| 代理上某个版本返回 `403` | 最小发布时长或策展隐藏了它。 | 等它足够陈旧,或修改规则。 |
| `ansible-core` 无法下载 | 服务端构建的来源上访问不到 `download_url`。 | 设置 `BASE_URL`,或把反向代理列进 `OPENARTIFACT_TRUSTED_PROXIES`。 |
| `401` | 令牌缺失,或没有读/写权限。 | 在 `ansible.cfg` 里设置 `token`。 |
