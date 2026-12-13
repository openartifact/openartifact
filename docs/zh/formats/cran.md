<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 93c3b10660b9811cc32095e718de44a0075b4de84ba2d5925c3a2a212047c8b8 -->

# CRAN (R)

> 简体中文 · [English](../../formats/cran.md)

把 R 软件包托管在 CRAN 风格的仓库中,`install.packages()` 和 `available.packages()` 都能读取它,并用普通的 HTTP `PUT` 上传源码包和二进制包。自己的软件包用托管仓库,缓存 CRAN 镜像用代理仓库,把两者放在同一个 URL 后面用组合仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/cran/REPO` |
| 索引 | `HOST/repos/cran/REPO/src/contrib/PACKAGES` |
| 格式 id | `cran` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://cloud.r-project.org` |

仓库类型见[托管、代理、组合](../repositories/hosted-proxy-group.md)。该仓库在 `/repos/cran/REPO` 下提供服务,因此绝不会与其他格式冲突。

## 配置客户端

仓库的 Web UI 连接面板会用你自己的 URL 显示同样的命令。

```r
# ~/.Rprofile (or Rprofile.site)
options(repos = c(oa = "HOST/repos/cran/REPO"))
install.packages("mypackage")
```

私有仓库要把凭据放进 URL(用户名被忽略,令牌就是密码):

```r
options(repos = c(oa = "https://<USERNAME>:<TOKEN>@HOST/repos/cran/REPO"))
```

只有当你还希望 R 直接向 CRAN 请求时,才把 `CRAN = "https://cloud.r-project.org"` 加进 `repos`。带有 CRAN 代理成员的组合仓库已经同时提供两者。

## 发布

构建软件包,用 `PUT` 上传文件:

```sh
R CMD build mypackage
curl -u <USERNAME>:<TOKEN> -T mypackage_1.0.0.tar.gz HOST/repos/cran/REPO/src/contrib/mypackage_1.0.0.tar.gz
```

二进制包放到平台和 R 版本的目录树中(`R CMD INSTALL --build` 会生成它们):

```sh
curl -u <USERNAME>:<TOKEN> -T mypackage_1.0.0.zip HOST/repos/cran/REPO/bin/windows/contrib/4.5/mypackage_1.0.0.zip
curl -u <USERNAME>:<TOKEN> -T mypackage_1.0.0.tgz HOST/repos/cran/REPO/bin/macosx/big-sur-arm64/contrib/4.5/mypackage_1.0.0.tgz
```

响应是 `201`,带 `{"id","package","version","path","md5","sha256","size"}`。

- 文件名必须是 `<package>_<version>.tar.gz`(源码)、`.zip`(Windows)或 `.tgz`(macOS),路径必须是它所属的目录树。归档的 `DESCRIPTION` 会被读取:它的 `Package` 和 `Version` 必须与文件名以及归档的顶层目录一致。其他情况返回 `400`。
- 每个软件包最大 1 GiB(`413`)。
- 路径已存在返回 `409`。发布不可变:请提升 `Version`。
- 二进制包并入其源码对应的版本。只有上传源码才会设置某个版本的标题、许可证等描述性字段。
- 上传时会用仓库的[许可证策略](../repositories/hosted-proxy-group.md)检查 `License` 字段。以 `|` 分隔的备选许可证会逐一检查,`+ file LICENSE` 被去掉。R 有自己的一套许可证写法(`GPL-3`、`MIT + file LICENSE`),所以策略必须按软件包写入的名称来列。
- 上传时强制执行[存储配额](../repositories/cleanup-and-quotas.md)(`507`),删除时释放。

## 安装与使用

路径相对于 `HOST/repos/cran/REPO`:

| 请求 | 行为 |
|---|---|
| `GET /src/contrib/PACKAGES`, `.gz`, `.rds` | 源码树的索引 |
| `GET /src/contrib/<pkg>_<ver>.tar.gz` | 源码包 |
| `GET /src/contrib/Archive/<pkg>/` | 某个软件包文件的 HTML 列表,`remotes::install_version` 和 renv 就是这样读取的 |
| `GET /src/contrib/Archive/<pkg>/<pkg>_<ver>.tar.gz` | 与规范路径相同的文件 |
| `GET /bin/windows/contrib/<R>/PACKAGES` 及该文件 | Windows 二进制包,例如 `4.5` |
| `GET /bin/macosx/[<flavour>/]contrib/<R>/PACKAGES` 及该文件 | macOS 二进制包 |
| 对上面任何文件路径的 `PUT` | 上传 |
| 对上面任何文件路径的 `DELETE` | 删除一个文件,`204` |

### 索引

每个 `PACKAGES` 列出其目录树中每个软件包的最新版本,以及 R 需要的 `DESCRIPTION` 字段(`Depends`、`Imports`、`LinkingTo`、`Suggests`、`License`、`NeedsCompilation`、`MD5sum` 等)。更旧的版本不列出;它们像在 CRAN 上一样,在规范路径和 `Archive/` 下提供。

`PACKAGES`、`PACKAGES.gz` 和 `PACKAGES.rds` 在被请求时由已存储的软件包记录渲染。没有生成 worker,也没有锁:上传一旦存储就进入索引。`ETag` 跟随现存文件的集合,所以客户端用 `If-None-Match` 重新验证时,只要没有变化就得到 `304`。

## 代理

CRAN 代理镜像一个 CRAN 镜像(默认是 `https://cloud.r-project.org`,除非 `upstream_url` 另有指定)。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"cran-mirror","format":"cran","repo_type":"proxy"}'
```

```r
options(repos = c(oa = "https://<USERNAME>:<TOKEN>@HOST/repos/cran/cran-mirror"))
install.packages("glue")
```

向代理仓库上传以及其他任何写入都返回 `405`。

- **索引。** 一次抓取上游的 `PACKAGES` 就服务于 `PACKAGES`、`.gz` 和 `.rds`,缓存 `cache_ttl_seconds`,上游故障期间继续提供陈旧副本。响应体不是索引(比如 HTML 错误页)时返回 `502`,且不缓存。
- **源码包。** 缓存索引中列出的文件在首次拉取时会对照其 `MD5sum` 校验。不匹配返回 `502`,且不存储任何内容。校验通过的文件不可变,所以上游宕机时再次拉取仍可用。
- **归档版本。** 不在索引中的版本(`Archive/<pkg>/<pkg>_<ver>.tar.gz`)没有可对照校验的内容;它会被抓取,只按仓库 TTL 缓存,不做固定。
- **归档列表。** `Archive/<pkg>/`,即 `remotes::install_version` 读取的软件包旧版本列表,从上游抓取并按 `cache_ttl_seconds` 缓存。从未归档过的软件包返回 `404`。所有归档软件包的列表(`Archive/`)不做镜像。
- **版本检查。** 当源码索引和该软件包的归档列表都已缓存、且归档列表是在缓存着同一份索引时抓取的(一次发布会把之前的版本从索引移到归档;与已缓存索引不匹配的归档列表会在下次被请求时重新抓取),[可用性检查](../integrations/ci.md)(`oa check`、MCP `check_dependencies`)就知道该软件包的版本:索引列出的版本和归档的版本为 `available`(或 `held`),其他版本为 `not_found`。在此之前答案为 `unknown`。`oa check --fetch` 会为 `renv.lock` 中的每个软件包抓取这两者。
- **二进制包。** CRAN 就地重建二进制包,所以它们只按 TTL 缓存。索引条目比文件更旧的二进制包返回 `502`,直到索引 TTL 到期并重新抓取索引。
- **最小发布时长。** 没有:CRAN 的索引不带发布日期。
- **策展。**[规则](../repositories/hosted-proxy-group.md#软件包策展)按软件包名和版本命名。匹配的版本拒绝下载,并被排除在索引和归档列表之外。由于索引只列出最新版本,被扣住的最新版本会让该软件包从索引中消失,直到它被放行;更旧的版本仍可通过 `Archive/` 访问。
- **上游宕机。** 已缓存的索引和文件始终提供。

## 组合

CRAN 组合仓库是一个有序列表,由托管和代理 CRAN 成员组成,放在同一个仓库 URL 后面。

- `PACKAGES`、`.gz` 和 `.rds` 由各成员普通的 `PACKAGES` 构建:每个软件包的最高版本胜出,版本相同时取更靠前的成员。某个成员失败、或在有其他成员贡献时提供了无法读取的索引,它会被忽略。没有任何贡献者时,组合仓库返回 `404`;若有成员失败则返回 `502`。
- 文件和 `Archive/<pkg>/` 列表来自第一个拥有它们的成员。
- 托管成员优先赢得软件包名:当某个可读的托管成员持有某个软件包时,索引只列出它的托管版本,该名称的下载也只来自托管成员。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。失败的托管成员返回 `502`,绝不会退回代理的软件包。
- 只提供索引、软件包文件和 `Archive/<pkg>/` 列表。`Archive/` 根目录以及其他一切返回 `404`。
- 向组合仓库上传返回 `405`。请上传到托管成员,并通过组合仓库读取。

## 限制与行为

- **缓存。** 公开仓库的匿名读取,索引和列表带 `Cache-Control: public, max-age=60`;其他情况带 `private, no-cache`。
- **删除。** 默认情况下,删除会把文件移入[回收站](../operations/trash.md)(类型 `cran_package`)。它立即从索引和下载中消失,配额在清除时释放。某个软件包的最后一个文件被删除时,该软件包也随之消失。
- **不可变发布。** 每个 R 版本都是一个发布,因此启用 `immutable_releases` 后,删除文件返回 `409`,除非管理员传入 `?force=true`。
- **隔离。** 被隔离的文件拒绝下载。
- **漏洞。** 扫描在线使用 OSV 生态 `CRAN`(package URL 类型 `cran`)。没有本地镜像,也不对软件包内容做依赖或清单分析。
- **不支持联邦。** CRAN 仓库不能联邦。

## 排错

- **`install.packages` 提示 “package ‘x’ is not available”。** 仓库的索引没有为你的 R 版本列出它。Windows 和 macOS 上的二进制安装读取二进制目录树;可用 `type = "source"` 回退。
- **R 返回 `401`。** 凭据不在 URL 里。按上面的示例把它们放进 `options(repos = ...)`。
- **上传返回 `409`。** 路径已存在。请提升 `Version`。
- **代理下载返回 `502`。** 上游文件与其索引中的 `MD5sum` 不匹配;等索引 TTL 过后重试,或检查上游。
