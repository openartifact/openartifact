<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 91ec5606306b57e997d0fa33d2a1c9e569a4eee02086192867ed2f73d314c747 -->

# Swift

> 简体中文 · [English](../../formats/swift.md)

把 Swift 仓库用作私有的 Swift Package Registry(SE-0292 与 SE-0391):`swift package-registry publish` 向它上传软件包,SwiftPM 从它解析 `.package(id:)` 依赖。代理仓库镜像另一个 Swift 仓库,组合仓库合并托管仓库和代理仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/swift/REPO`(没有末尾斜杠) |
| 格式 id | `swift` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无:必须设置 `upstream_url` |

## 配置客户端

按[认证](../security/authentication.md)中所述创建 API 令牌。Web UI 的连接面板会用你自己的 URL 显示同样的命令。

创建格式为 `swift` 的仓库,然后让 SwiftPM 指向它:

```sh
swift package-registry set HOST/repos/swift/REPO
swift package-registry login HOST/repos/swift/REPO/login --token <TOKEN>
```

- `set` 写入当前软件包的 `.swiftpm/configuration/registries.json`。加上 `--global` 为你的用户写入,或加上 `--scope mona` 让该仓库只用于作用域 `mona` 的软件包。
- `login` 接收的是 **login URL**:仓库 URL 后接 `/login`。它把令牌存进 macOS 钥匙串或 `~/.netrc`;在 Linux 上它写入 netrc 文件前会询问(`--no-confirm` 跳过该询问)。你也可以用 `--username USER --password <TOKEN>`。服务端接受令牌作为 Bearer 令牌,或作为 Basic 密码,凭据有效时以 `200` 应答 `POST /login`。`swift package-registry logout HOST/repos/swift/REPO/login` 移除它。
- SwiftPM **只在 HTTPS 上**发送凭据。走纯 http(本地测试服务器)时 `login` 失败并报 `invalid URL`,请求也不使用 `~/.netrc` 条目:读取公开仓库可以用 `set` 上的 `--allow-insecure-http`,但向私有仓库发布或从私有仓库读取需要在服务端前面加 HTTPS。

公开仓库无需令牌即可读取。发布始终需要一个令牌。

## 发布

一个软件包是 `scope.name`,例如 `mona.LinkedList`。在软件包目录里运行:

```sh
swift package-registry publish mona.LinkedList 1.0.0 --url HOST/repos/swift/REPO
```

`publish` 自己构建源码归档(`swift package archive-source`),读取清单,并发送一个 multipart 请求:

```
PUT /repos/swift/REPO/<scope>/<name>/<version>
```

元数据不在 `package-metadata.json` 里时,传 `--metadata-path FILE`。该文件可以携带:

- `author`(带 `name`、`email`、`description`、`organization`、`url`)
- `description`
- `licenseURL`
- `originalPublicationTime`
- `readmeURL`
- `repositoryURLs`:软件包的源码位置,[使用](#安装与使用)中的查找会用到

一个版本只发布一次。对同一个作用域、名称和版本的第二次发布返回 `409`。向代理或组合仓库发布返回 `405`;请发布到托管仓库。会适用[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)(超出配额返回 `507`)。

### 限制

- 发布请求体最大 256 MiB。
- 版本是严格的 SemVer 2.0 版本。以 `.zip` 或 `.json` 结尾的版本会被拒绝,因为它会与下载和元数据 URL 冲突。
- 作用域匹配 `[A-Za-z0-9](-?[A-Za-z0-9])*`,最多 39 个字符。名称匹配 `[A-Za-z0-9](?:[-_]?[A-Za-z0-9])*`。
- 作用域和名称不区分大小写:`mona.LinkedList` 和 `Mona.linkedlist` 是同一个软件包。首次发布的大小写会保留用于展示。

### 签名

SwiftPM 可以签署源码归档(`--signing-identity`,或 `--private-key-path` 加 `--cert-chain-paths`)。服务端存储签名并回传给客户端,但它**不**校验签名。客户端自己决定是否信任某个签名。

## 安装与使用

在 `Package.swift` 里按 id 依赖一个软件包:

```swift
dependencies: [
    .package(id: "mona.LinkedList", from: "1.0.0"),
],
targets: [
    .target(name: "App", dependencies: [
        .product(name: "LinkedList", package: "mona.LinkedList"),
    ]),
]
```

然后运行:

```sh
swift package resolve
```

SwiftPM 获取发布版本列表、发布版本元数据(带校验和)、清单和源码归档。路径相对于 `HOST/repos/swift/REPO`:

| 方法与路径 | 用途 |
|---|---|
| `GET /<scope>/<name>` | 发布版本列表 |
| `GET /<scope>/<name>/<version>` | 发布版本元数据:带 SHA-256 校验和的资源,以及软件包元数据 |
| `GET /<scope>/<name>/<version>/Package.swift` | 清单(`?swift-version=` 选择特定版本的清单) |
| `GET /<scope>/<name>/<version>.zip` | 源码归档 |
| `GET /identifiers?url=` | 某个仓库 URL 的软件包 id |
| `PUT /<scope>/<name>/<version>` | 发布 |
| `DELETE /<scope>/<name>/<version>` | 删除一个发布版本 |
| `POST /login` | 凭据检查 |

用 `set` 配置且不带 `--scope` 的仓库是每个作用域的默认仓库。带 `--scope mona` 时只有 `mona.*` 软件包来自它,所以你可以混合使用公共仓库和私有仓库。

### 替换源码控制依赖

`GET /identifiers?url=` 返回那些 `repositoryURLs` 元数据包含该 URL 的软件包 id。SwiftPM 用 `--replace-scm-with-registry`(或 `swift package resolve --replace-scm-with-registry`)把它用于从仓库而非 git 获取 `.package(url: "https://github.com/mona/LinkedList", ...)` 依赖。

## 代理

用 `repo_type: "proxy"` 加一个 `upstream_url` 创建代理。没有默认上游:没有任何公共 Swift 仓库可以直接镜像,所以上游必须是讲 Swift Package Registry 协议的仓库。例如,另一个 OpenArtifact 实例上的 Swift 仓库:

```
upstream_url: https://other.example.com/repos/swift/libs
```

上游需要凭据就设置该仓库的上游凭据;它们只发往配置的上游主机。客户端像使用托管仓库一样使用代理,地址是 `HOST/repos/swift/PROXY`。发布版本列表、元数据、清单和归档在首次请求时缓存,上游不可用时从缓存提供。写入(`publish`、`DELETE`)返回 `405`。

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

## 组合

组合仓库把托管仓库和 Swift 代理仓库放到一个仓库 URL 之后,即 `HOST/repos/swift/GROUP`。

- 发布版本列表在可读成员之间合并。
- 托管成员赢得软件包名:如果某个可读的托管成员持有 `scope.name`,只列出它的发布版本。把 `merge_proxy_versions` 设为 `true` 会关闭这一行为。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 下载来自提供该发布版本的成员。
- 向组合仓库发布返回 `405`。请发布到托管成员,并通过组合仓库读取。

## 存储了什么

每个发布版本,服务端保留源码归档(`scope/name/version.zip`)和发布时从中提取的清单:`Package.swift` 以及每个 `Package@swift-X.Y.swift`。发布版本元数据里的校验和是归档的 SHA-256。SwiftPM 会把它与它下载的归档以及 `Package.resolved` 比对。

## 删除

从 Web UI 或通过 REST API 删除一个发布版本;它会像任何其他软件包一样移入[回收站](../repositories/cleanup-and-quotas.md)。对拥有删除权限的客户端,仓库路由 `DELETE /<scope>/<name>/<version>` 做同样的事。

## 安全扫描

Swift 映射到 Package URL 类型 `swift`:SBOM 把发布版本列为 `pkg:swift/scope.name@version`。OSV 按源码仓库 URL 命名 Swift 软件包,而仓库用 `scope.name` 标识它们,所以基于名称的[漏洞扫描](../security/scanning.md)无法把公告匹配到 Swift 发布版本。对 Swift 软件包的扫描会被拒绝,并返回 `400 validation_failed`。

## 不支持的内容

- 异步发布:带 `Prefer: respond-async` 的请求在发布版本存储完成后同步应答。
- 搜索或集合:仓库协议没有这类端点。
- 签名校验(见[签名](#签名))。
- 从 Web UI 发布:SwiftPM 构建并签署归档,所以没有上传表单。请用 `swift package-registry publish`。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `login` 报 `invalid URL` | URL 是纯 http。 | 使用 HTTPS。 |
| `login` 返回 `405` | URL 是仓库 URL,不是 login URL。 | 给 URL 加上 `/login`。 |
| `set`、`publish` 或 `resolve` 报 `insecure registry URL` | URL 是纯 http。 | 加上 `--allow-insecure-http`,或使用 HTTPS。 |
| 发布时返回 `401` | 令牌缺失或错误,或 URL 是纯 http(SwiftPM 不发送凭据)。 | 再次运行 `login`,并使用 HTTPS。 |
| 发布时返回 `409` | 发布版本已存在。 | 发布一个新版本。 |
| 发布时返回 `413` | 归档超过 256 MiB。 | 精简该软件包。 |
| 发布时返回 `405` | 仓库是代理仓库或组合仓库。 | 发布到托管仓库。 |
| `resolve` 报校验和不匹配 | `Package.resolved` 持有较早归档的校验和。 | 从 `Package.resolved` 移除该条目并再次 resolve。 |
