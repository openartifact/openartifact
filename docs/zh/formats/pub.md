<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 98c670ce04fdea3221cc1fe265f9cd0687ea7c76a6944e4795a9c492b18ed05a -->

# Pub(Dart 与 Flutter)

> 简体中文 · [English](../../formats/pub.md)

把 pub 仓库用作 Dart 和 Flutter 的私有软件包服务器:`dart pub publish` 把软件包发布到它,`dart pub get` 和 `flutter pub get` 从它安装。代理镜像 `pub.dev`(或任何说托管 pub 仓库规范 v2 的服务端),组合合并托管和代理仓库。

| 项 | 值 |
|---|---|
| 服务端 URL | `HOST/repos/pub/REPO`(`PUB_HOSTED_URL`,或依赖项的 `hosted` URL) |
| 格式 id | `pub` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://pub.dev` |

仓库存储名为 `NAME-VERSION.tar.gz` 的软件包归档。软件包名是 1 到 64 个小写字母、数字和下划线,不以数字开头,也不是 Dart 关键字。版本是语义化版本(`1.2.3`、`1.2.3-rc.1`、`1.2.3+4`)。权限、配额、[回收站](../operations/trash.md)、Webhook 和[清理策略](../repositories/cleanup-and-quotas.md)与其他格式一样工作。

仓库在 `/repos/pub/` 前缀下提供服务,所以名为 `pub` 的仓库不可能存在(见 [URL 约定](README.md#url-约定))。

范围:托管 pub 仓库规范 v2(软件包文档、归档、发布)。撤回和停用软件包、公告、发布者和上传者管理、`dart pub deps --advisories` 数据以及软件包搜索都不提供。托管仓库对客户端的公告请求返回 `404`,客户端把它当作"无"。

## 配置客户端

按[认证](../security/authentication.md)所述创建 API 令牌。`dart pub` 把已存储的令牌作为 `Authorization: Bearer <TOKEN>` 发送。读取权限用于安装,写入权限用于发布。公开仓库,或带 `allowAnonymousRead` 的服务端,无需令牌即可读取。Web UI 的连接面板会用你自己的 URL 显示同样的命令。

为该仓库存储一次令牌。命令会向你要它:

```sh
dart pub token add https://HOST/repos/pub/REPO
```

在没有终端的 CI 任务里,改为从环境变量读取:`dart pub token add https://HOST/repos/pub/REPO --env-var OA_TOKEN`。

从该仓库解析每个软件包:

```sh
export PUB_HOSTED_URL=https://HOST/repos/pub/REPO
dart pub get
```

或者在 `pubspec.yaml` 里为每个依赖项指定仓库:

```yaml
dependencies:
  NAME:
    hosted: https://HOST/repos/pub/REPO
    version: ^1.0.0
```

从命令行添加一个依赖项:`dart pub add NAME:1.0.0 --hosted-url https://HOST/repos/pub/REPO`。

`/repos/pub/REPO` 下的请求映射到 `read`(GET 和 HEAD)和 `write`(POST)。一次发布的两个 GET 请求(上传 URL 和收尾请求)也需要 `write`,所以只有读取权限的调用者在归档发出之前就会知道这一点。见 [RBAC](../security/rbac.md)。

## 发布

把 `publish_to` 指向仓库,或在命令行上传入服务端:

```sh
dart pub publish --server https://HOST/repos/pub/REPO
```

```yaml
# pubspec.yaml
publish_to: https://HOST/repos/pub/REPO
```

`dart pub publish` 发出三个请求,都相对于 `HOST/repos/pub/REPO`:

| 方法与路径 | 用途 |
|---|---|
| `GET /api/packages/versions/new` | 返回上传 URL 和(空的)表单字段 |
| `POST /api/packages/versions/newUpload` | multipart 上传,归档在 `file` 部件里;返回 `204` 和一个 `Location` 响应头 |
| `GET /api/packages/versions/newUploadFinish?package=NAME&version=VERSION` | 返回 `{"success": {"message": "..."}}` |

服务端在存储归档之前先检查它。被拒绝的归档返回 `400`,带 `{"error": {"code": "PackageRejected", "message": "..."}}`,且不存储任何内容。

- 归档是 gzip 压缩的 tar,根目录有 `pubspec.yaml`。
- `name` 是合法的软件包名,且不是 Dart 关键字。`version` 是合法的版本。
- `pubspec.yaml` 最大 128 KiB,嵌套深度有上限。
- 条目是普通文件和目录;路径不是绝对路径,且不含 `..`;归档不超过其大小上限。

归档限制为 100 MiB(pub.dev 的限制);解包后的文件限制为 256 MiB。更大的上传返回 `413`(`RequestTooLarge`)。超出配额的仓库返回 `507`(`RequestRejected`)。

版本不可变。发布已存在的版本返回 `409`;先删除它才能替换。

其他发布方式:本格式不支持 `oa upload` 和 Web 上传区,因为发布是一个三步交互;请用 `dart pub publish`。

## 安装与使用

所有路径相对于 `HOST/repos/pub/REPO`。

| 方法与路径 | 用途 |
|---|---|
| `GET /api/packages/NAME` | 软件包文档:`name`、`latest` 以及每个 `versions` 条目及其 `pubspec`、`archive_url` 和 `archive_sha256`。媒体类型 `application/vnd.pub.v2+json` |
| `GET /api/packages/NAME/versions/VERSION` | 某一个版本的条目 |
| `GET /api/archives/NAME-VERSION.tar.gz` | 下载 |

`latest` 是最高稳定版本;软件包只有预发布版本时,它是其中最高的。每个 `archive_url` 都是指向该仓库的绝对 URL,因为服务端从请求的 scheme 和 `Host` 构建来源。它只信任列在 `OPENARTIFACT_TRUSTED_PROXIES` 中的对端发来的 `X-Forwarded-Host` 和 `X-Forwarded-Proto`。显式设置的 `BASE_URL` 始终优先。

软件包文档带有 `ETag`;没有任何变化时,重新校验的客户端或缓存得到 `304`。

<a id="proxy-repositories"></a>

## 代理

用 `repo_type: "proxy"` 创建代理。没有 `upstream_url` 时默认为 `https://pub.dev`。客户端使用与托管仓库相同的 `HOST/repos/pub/REPO` URL。代理是只读的,所以没有发布。

- **软件包文档。** 服务端抓取上游文档,并按仓库 TTL 缓存。上游宕机时它继续提供陈旧副本。每个请求都渲染缓存文档,其中每个 `archive_url` 都指向 OpenArtifact,绝不指向上游。
- **归档。** 服务端从上游文档的 `archive_url` 抓取归档。只有当它的 SHA-256 等于该文档的 `archive_sha256` 时,才缓存归档;不匹配就被拒绝,且不存储任何内容。不发布摘要的上游未经校验就被提供。已缓存的归档永不改变。
- **未知版本。** 上游未列出的版本返回 `404`。隔离适用于已缓存的归档。
- **不做代理。** 公告和搜索。

### 最小发布时长与策展

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **名称。** 规则按软件包的 pub 名和 pub.dev 所显示的版本命名。
- **最小发布时长所用的日期。** 服务端使用该版本的 `published` 日期。没有可读日期的版本不被扣留。
- **被隐藏的版本。** 被规则或最小发布时长隐藏的版本从软件包文档中移除,`latest` 移到剩余版本中最新者。没有任何版本剩下的软件包返回 `404`。
- **被隐藏的版本,请求。** 它的版本文档和归档返回 `403`。
- **新鲜度。** 服务端按请求构建文档,所以已足够老的版本立刻出现。它的 `ETag` 跟随它所列出的内容。

## 组合

组合合并托管和代理 `pub` 仓库。它在 `HOST/repos/pub/GROUP` 提供服务,链接指向自身。

- 软件包的**版本**按成员顺序跨成员合并,`latest` 重新计算。较早的成员赢得重复的版本。
- **归档**来自第一个拥有它们的成员。
- **托管成员优先赢得软件包名。** 如果某个可读的托管成员持有某个软件包名,只有托管成员提供它。上游无法遮蔽私有软件包。把 `merge_proxy_versions` 设为 `true` 会关闭这一行为。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- **最小发布时长与策展。** 代理成员被隐藏的版本在组合仓库中保持隐藏。
- 组合仓库是只读的:发布返回 `404`。

## 扫描

托管 pub 仓库从每个版本的 `pubspec` 扫描漏洞。扫描器读取 OSV 的 `Pub` 生态和软件包 URL 类型 `pub`。制品详情中的依赖列表来自 pubspec 的 `dependencies` 和 `dev_dependencies`。本格式不提供许可证检测和 SBOM 提取。

## 限制与行为

- **归档大小:** 100 MiB。
- **删除:** 通过 API 或 Web UI 删除版本是软删除。该版本移入[回收站](../operations/trash.md)(类型 `pub`),在清除之前都可以恢复。带不可变发布的仓库拒绝删除已发布版本;见[发布规则](../operations/trash.md#不可变发布)。`dart pub` 没有删除命令。
- **配额:** [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)在归档存储之前预留,每次失败时释放。每个软件包版本是一个制品。
- **状态码:** `204` 上传已接受,`400` 归档无效,`409` 版本重复,`413` 归档过大,`507` 超出配额。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 发布时返回 `409` | 版本已存在。 | 先删除它,或发布一个新版本。 |
| `400` `PackageRejected` | 归档未通过校验。 | 检查归档根目录的 `pubspec.yaml`、软件包名和版本。 |
| 发布时返回 `401` 或 `403` | 令牌缺失或没有写入权限。 | 用一个可以写入的令牌运行 `dart pub token add https://HOST/repos/pub/REPO`。 |
| 代理上某个版本返回 `403` | 最小发布时长或策展隐藏了它。 | 等到它足够旧,或修改规则。 |
| `dart pub get` 无法下载 | `archive_url` 在服务端构建的来源上不可达。 | 设置 `BASE_URL`,或把反向代理列入 `OPENARTIFACT_TRUSTED_PROXIES`。 |
| 仓库返回 `404` | 名为 `pub` 的仓库不可达,或该仓库不是 `pub` 格式。 | 重命名该仓库并检查它的格式。 |
