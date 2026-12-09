<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: f2002fc7efbad97c2575174df0b8341d1124085e3c046905835174e1e680ff98 -->

# Conan

> 简体中文 · [English](../../formats/conan.md)

把 Conan 仓库当作 C 和 C++ 软件包的私有 Conan 远程仓库,Conan 2 和 Conan 1.x 客户端都支持。它存储配方和软件包修订。代理仓库缓存另一个 Conan 远程仓库,组合仓库把多个仓库合为一个远程仓库。

| 项 | 值 |
|---|---|
| 远程仓库 URL | `HOST/repos/REPO` |
| Conan 2 API | `v2/conans/...` |
| Conan 1 API | `v1/conans/...` |
| 格式 id | `conan` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://center2.conan.io` |

## 配置客户端

按[认证](../security/authentication.md)所述创建一个 API 令牌。Web UI 的连接面板会用你自己的地址显示同样的命令。

### Conan 2

```sh
conan remote add REPO HOST/repos/REPO
conan remote login REPO <USERNAME> -p <TOKEN>
conan upload "my-lib/1.0" -r REPO --confirm
```

登录密码就是 API 令牌。`conan remote login` 把它作为 Basic 凭据发给 `users/authenticate`,该端点原样返回同一个令牌。客户端之后把它作为 Bearer 令牌发送。除合法 API 令牌之外的任何内容都返回 `401`,于是客户端会重新请求凭据。

### Conan 1.x

禁用修订(其默认设置)的 Conan 1.x 客户端使用 `v1` API。它先要一份文件名到 URL 的映射(`upload_urls`、`download_urls`、`digest`),然后对这些 URL 用普通的 `GET` 或 `PUT` 逐个传输文件。这些 URL 是绝对 URL,位于请求来源上,或者设置了 `BASE_URL` 时位于 `BASE_URL` 上。它们指向同一仓库的 `v1/files/...`。

```sh
conan remote add REPO HOST/repos/REPO
conan user -p <TOKEN> -r REPO <USERNAME>
conan upload "my-lib/1.0" -r REPO --all --confirm
conan install my-lib/1.0@ -r REPO
```

设置了 `general.revisions_enabled=1` 的 Conan 1 客户端改用 `v2` 端点,与 Conan 2 完全一样。

认证是 `v1/users/authenticate` 的交换。`conan user -p <TOKEN>` 把 API 令牌作为 Basic 密码发送,并把它作为 bearer 令牌收回来。不宣告 `oauth_token` 能力。

## 发布

```sh
conan upload "my-lib/1.0" -r REPO --confirm
```

每个存储的文件都是独立记录,由配方修订、软件包 id、软件包修订和文件名共同寻址(`conanfile.py`、`conan_export.tgz`、`conan_sources.tgz`、`conanmanifest.txt`、`conan_package.tgz`、`conaninfo.txt` 等)。一个配方及其每个软件包都可以有多个文件。

- 文件上传成功返回 `201` 和 `{id, name, sha256}`。
- 每个请求体上限为 200 MiB。
- 配方修订的 `conanmanifest.txt` 存储之后,该修订即发布,并会被 `latest`、`revisions` 和搜索列出。客户端最后上传这个文件。修订时间就是该清单的时间。
- 软件包只能上传到已具有其清单的配方修订。否则返回 `404`。
- 重复上传同样的字节是幂等的 `201`。不同的字节会替换已存储的文件,一旦没有其他文件引用旧 blob,服务端就删除它。
- 文件名、修订和软件包 id 都会被校验:不允许 `..`、不允许空段、长度有上限。格式错误的地址返回 `400`。

在带有[不可变发布](../operations/trash.md#不可变发布)的仓库中,对已有文件的不同上传以及每一次删除都返回 `409`,除非管理员传入 `?force=true`。每个 Conan 版本都算一个发布。

[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)按每个已存储文件强制执行(超出配额返回 `507`)。替换文件会释放旧内容。删除一个修订会释放它的文件,启用回收站时在清除阶段释放。

隔离和 Webhook(`artifact.uploaded`、`artifact.deleted`)与其他格式一样适用。UI 的列表和搜索按配方修订显示一条,而不是按文件。

### 校验和部署

服务端宣告 `checksum_deploy`。发送文件之前,Conan 先发一个空的 `PUT`,带 `X-Checksum-Deploy: true` 和文件的 SHA-1(`X-Checksum-Sha1`)。当同一仓库中已有该 SHA-1 的文件时,服务端把新文件存为对同一内容的引用。返回 `201`,不传输任何字节。否则返回 `404`,客户端按常规上传该文件。格式错误的校验和返回 `400`。

部署的文件经过与上传相同的检查:

- 软件包文件所属的配方必须已发布。
- 不可变发布拒绝替换不同的内容(`409`)。
- 配额计入新文件(`507`)。
- `artifact.uploaded` Webhook 触发。

查找绝不会离开该仓库,也绝不会重用被隔离的文件。SHA-1 未被记录的文件,在某个 Conan 1 客户端列出它、或它被重新上传之前,不是部署的来源。

## 安装与使用

```sh
conan install --requires=my-lib/1.0 -r REPO
```

路径相对于 `HOST/repos/REPO`。在 Conan 2 表格中,`<ref>` 是 `v2/conans/<name>/<version>/<user>/<channel>`(没有 user 和 channel 的配方使用 `_/_`),`<rrev>` 是配方修订,`<pid>` 是软件包 id,`<prev>` 是软件包修订。

| 方法与路径 | 用途 |
|---|---|
| `GET /v1/ping`, `GET /v2/ping` | `200`,带 `X-Conan-Server-Capabilities: revisions,checksum_deploy` |
| `GET /v2/users/authenticate`(也有 `/v1/`) | 用 Basic 凭据换取令牌 |
| `GET /v2/users/check_credentials`(也有 `/v1/`) | 已认证用户的名字,否则返回 `401` |
| `GET /v2/conans/search?q=` | 引用匹配该 glob 的配方(`zlib/*`、`*`;`ignorecase=False` 表示区分大小写) |
| `GET /<ref>/latest` | 最新的已发布配方修订,`{"revision", "time"}` |
| `GET /<ref>/revisions` | 已发布的配方修订,最新的在前 |
| `GET /<ref>/revisions/<rrev>/files` | 该配方修订的 `{"files": {"<name>": {"size": N}}}` |
| `GET`, `HEAD`, `PUT /<ref>/revisions/<rrev>/files/<filename>` | 下载、探测、上传(原始请求体)单个配方文件 |
| `GET /<ref>/revisions/<rrev>/search` | 该修订的软件包 |
| `GET /<ref>/revisions/<rrev>/packages/<pid>/latest` 和 `/revisions` | 软件包的最新修订和全部修订 |
| `GET /<ref>/revisions/<rrev>/packages/<pid>/revisions/<prev>/files` | 某个软件包修订的文件列表 |
| `GET`, `HEAD`, `PUT /<ref>/revisions/<rrev>/packages/<pid>/revisions/<prev>/files/<filename>` | 下载、探测、上传单个软件包文件 |
| `DELETE /<ref>` | 删除该配方的每个修订及其软件包 |
| `DELETE /<ref>/revisions/<rrev>` | 删除一个配方修订及其软件包 |
| `DELETE /<ref>/revisions/<rrev>/packages` | 删除该修订的每个软件包 |
| `DELETE /<ref>/revisions/<rrev>/packages/<pid>/revisions/<prev>` | 删除一个软件包修订 |

下载按 URL 中的文件名提供文件,带真实大小和 `Content-Length`。`HEAD` 只返回响应头。未知文件返回 `404`。

每次删除都返回 `200`,因为 Conan 客户端把其他成功码当作失败;没有匹配项时返回 `404`。

### Conan 1 端点

在此表格中,`<ref>` 是 `v1/conans/<name>/<version>/<user>/<channel>`(没有 user 和 channel 的配方使用 `_/_`)。

| 方法与路径 | 用途 |
|---|---|
| `GET /v1/conans/search?q=` | 配方搜索,与 `v2` 的那个相同 |
| `GET /<ref>` | 最新的已发布配方修订的 `{"<file>": "<md5>"}`,没有时返回 `404` |
| `GET /<ref>/digest` | `{"conanmanifest.txt": "<url>"}` |
| `GET /<ref>/download_urls` | 每个配方文件的 `{"<file>": "<url>"}` |
| `POST /<ref>/upload_urls` | 请求体 `{"<file>": <size>}`,为修订 `0` 返回 `{"<file>": "<url>"}` |
| `POST /<ref>/remove_files` | 请求体 `{"files": [...]}`,删除修订 `0` 的这些配方文件(即使都不存在也返回 `200`) |
| `GET /<ref>/search` | 该配方的软件包,`{"<pid>": {"content": "<conaninfo.txt>"}}` |
| `POST /<ref>/packages/delete` | 请求体 `{"package_ids": [...]}`;空列表表示每个软件包;没有匹配项时返回 `404` |
| `DELETE /<ref>` | 删除该配方及其全部修订和软件包 |
| `GET /<ref>/packages/<pid>`, `/digest`, `/download_urls` | 对软件包最新修订的同样三种响应 |
| `POST /<ref>/packages/<pid>/upload_urls` | 某软件包的上传 URL,挂到最新的已发布配方修订上(配方没有修订时返回 `404`) |
| `GET`, `HEAD`, `PUT /v1/files/<name>/<version>/<user>/<channel>/<rrev>/export/<file>` | 单个配方文件 |
| `GET`, `HEAD`, `PUT /v1/files/<name>/<version>/<user>/<channel>/<rrev>/package/<pid>/<prev>/<file>` | 单个软件包文件 |

两种协议如何共用一个仓库:

- 服务端只存储一次文件,无论由哪种客户端上传。
- Conan 1 没有修订。它的上传存放在配方修订 `0` 和软件包修订 `0` 下,与 `conan_server` 一样。Conan 2 客户端把它们看作修订 `0`。
- Conan 1 的下载提供最新的已发布配方修订及其最新软件包修订。它也能安装 Conan 2 客户端上传的内容。
- Conan 1 客户端的软件包搜索会遍历每个配方修订,最新的在前。响应的 `content` 带 `conaninfo.txt`,Conan 1.48 及更高版本会读取它。更旧的 1.x 客户端无法列出远程仓库的二进制文件。
- `remove_files` 和 `packages/delete` 是 POST,但令牌对它们需要删除权限,而不仅是写权限。

<a id="proxy-and-group-repositories"></a>

## 代理

用 `repo_type: "proxy"` 创建代理仓库。没有 `upstream_url` 时默认是 `https://center2.conan.io`。上游必须提供带修订的 Conan 2 REST API(`v2/conans/...`)。conan 代理是一个 Conan 远程仓库,不是路径镜像。客户端把 `HOST/repos/REPO` 当作远程仓库,与托管仓库一样。代理是只读的,所以 `conan upload` 和 `conan remove` 返回 `405`(`Allow: GET, HEAD`)。

```sh
conan remote add conan-proxy HOST/repos/conan-proxy
conan remote login conan-proxy <USERNAME> -p <TOKEN>
conan install --requires=zlib/1.3.1 -r conan-proxy
```

- **Conan 2 API。** 代理从上游的 `v2` API 提供[安装与使用](#安装与使用)中那些读端点:`latest`、`revisions`、软件包的 `latest` 和 `revisions`、文件列表、文件,以及配方和软件包搜索。
- **文档。** 服务端会检查 `latest`、`revisions` 和文件列表是否为 API 所发的内容。门户页面或格式错误的文档返回 `502`,且不会被缓存。文档按仓库 TTL 缓存,上游不可用时继续提供陈旧副本。文件列表一旦列出 `conanmanifest.txt`(这正是使一个修订发布的东西),就永久固定。
- 一个修订的**文件**一旦缓存就永不改变。服务端拒绝不是 gzip 的归档。隔离和扫描器适用于已缓存的文件。
- **搜索**透传,不缓存。服务端只转发 `q`、`ignorecase` 和 `list_only`。值超过 512 字节返回 `400`。
- **会话。** 本服务端响应 `ping` 和登录端点。客户端用 API 令牌登录到它,代理使用自己的上游凭据。`ping` 宣告 `revisions`,不宣告 `checksum_deploy`,因为无法上传任何内容。
- **凭据。** 有 `upstream_username` 和 `upstream_password` 时,代理在 `v2/users/authenticate` 登录,把收到的令牌作为 Bearer 令牌发送,并在过期时续期。没有该端点的上游会以 Basic 方式收到凭据。只提供 `upstream_password` 时,它作为 Bearer 令牌发送,适用于只有令牌的远程仓库。服务端加密存储凭据,绝不把它们发给上游主机之外的主机。
- **Conan 1.x 客户端**由同一批上游文档提供服务。代理对最新配方修订(以及软件包,即其最新软件包修订)的 `download_urls` 和 `digest` 返回代理自身的 `v1/files/...` URL。它按 Conan 2 的文件请求提供这些 URL,所以文件对两种客户端只缓存一次。
- **Conan 1 透传。** `GET /v1/conans/search`、软件包搜索 `GET /<ref>/search` 以及快照 `GET /<ref>` 会转发到上游自己的 `v1` 端点。为此上游仍须提供 Conan 1。
- **Conan 1 二进制文件。** Conan 1 客户端只能安装为它构建的内容。ConanCenter 这样只提供 Conan 2 的远程仓库上的二进制文件使用 Conan 2 软件包 id,Conan 1 客户端找不到它们。

### 最小发布时长与策展

规则遵循[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **最小发布时长。** `min_age_hours` 对 conan 代理没有效果。见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)。
- **名称。** 规则用配方的小写名称和引用中所显示的版本命名它(`zlib`、`1.3.1`)。
- **被阻止的配方。** Conan 2 的修订、文件列表和文件请求返回 `403` 并附带原因,即使已缓存也一样。Conan 1 对快照、`download_urls`、`digest` 和 `v1/files/...` 下载的请求也以同样方式被拒绝。
- **不受管控。** 搜索不命名任何配方,所以不受管控。

## 组合

conan 组合仓库把多个托管和 conan 代理仓库合为一个远程仓库。按托管仓库的方式设置:`conan remote add GROUP HOST/repos/GROUP`。组合仓库是只读的,所以 `conan upload` 返回 `405`。组合仓库宣告 `revisions`,不宣告 `checksum_deploy`。通用规则见[组合仓库](../repositories/hosted-proxy-group.md#组合仓库)。

- **修订列表和 `latest`。** 组合仓库在可读成员之间为某个配方或软件包合并它们。修订取并集,最新的在前,每个修订一条。`latest` 是其中最新的。
- 某配方的**软件包搜索**:第一个拥有该软件包的成员胜出。**配方搜索**取各成员结果的并集。
- **文件列表和文件**按成员顺序取首次命中。某个修订的文件来自第一个拥有它的成员。
- **Conan 1 客户端。** 组合仓库对某个配方的 `download_urls` 和 `digest` 来自第一个拥有该配方的成员,文件 URL 指向组合仓库。
- **托管成员优先赢得配方名。** 若某个可读托管成员持有某个配方名,则该名称的修订列表、`latest`、软件包搜索、文件列表和文件都只来自托管成员。组合仓库的搜索会略去代理为该名称给出的结果。Conan 1 或 2 客户端永远不会看到代理的版本。无法应答搜索的托管成员会让组合仓库的搜索以 `502` 失败。把 `merge_proxy_versions` 设为 `true` 会关闭这一行为。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- **失败的成员。** 某个成员失败而有其他成员贡献时,它被忽略。没有任何贡献者时,组合仓库返回 `404`,若有成员失败则返回 `502`。服务端提供省略了失败成员的合并结果时,带 `Cache-Control: no-store`,且不带 `ETag`。
- **最小发布时长与策展。** 组合仓库提供其代理成员所提供的内容。

## 限制与行为

- **上传大小:** 每个文件 200 MiB。
- **不可变发布:** 对已有文件的不同上传以及每一次删除都返回 `409`,除非管理员传入 `?force=true`。
- **配额:** 超出配额返回 `507`。
- **删除:** 每次删除都返回 `200`,没有匹配项时返回 `404`。启用回收站时,删除一个修订会把它的每个文件作为独立条目移入[回收站](../operations/trash.md),它们名称、版本和删除时间都相同。恢复每个文件即可让该修订回来。
- **状态码:** `201` 已存储,`400` 地址或校验和格式错误,`401` 令牌无效,`404` 未知文件或未发布的配方,`405` 对代理仓库或组合仓库写入。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 登录时返回 `401` | 密码不是合法的 API 令牌。 | 创建一个 API 令牌并把它用作密码。 |
| 上传软件包时返回 `404` | 配方修订还没有 `conanmanifest.txt`。 | 先上传配方。 |
| 上传或删除时返回 `409` | 仓库启用了不可变发布。 | 用新版本,或请管理员传入 `?force=true`。 |
| `conan upload` 返回 `405` | 仓库是代理仓库或组合仓库。 | 上传到托管仓库。 |
| Conan 1 客户端在代理上找不到二进制文件 | 上游只有 Conan 2 软件包 id。 | 改用 Conan 2 客户端,或用提供 Conan 1 二进制文件的上游。 |
| 代理返回 `502` | 上游不可用,或返回了不是 Conan API 的内容。 | 检查 `upstream_url` 和上游。 |
