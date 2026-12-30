<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 0ef3ba17f30c1818b092680dd5c0f35bc49fef9851a270206811205e76a9bd57 -->

# Cargo

> 简体中文 · [English](../../formats/cargo.md)

用 Cargo 仓库作带稀疏索引的私有 crate 仓库:`cargo publish` 向它上传,`cargo` 从它解析并下载 crate。代理仓库镜像 crates.io(或另一个稀疏仓库),组合仓库合并托管仓库和代理仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `sparse+HOST/repos/REPO/index/` |
| 格式 id | `cargo` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://index.crates.io` |

## 配置客户端

按[认证](../security/authentication.md)所述创建一个 API 令牌。Web UI 的连接面板会用你自己的地址显示同样的命令。

```toml
# ~/.cargo/config.toml
[registries.REPO]
index = "sparse+HOST/repos/REPO/index/"
token = "Bearer <TOKEN>"
```

Cargo 把 `token` 原样作为 `Authorization` 头发出,所以该值要带上 `Bearer ` 前缀。服务端接受 `Authorization: Bearer <TOKEN>`,或把令牌作为密码的 Basic 认证。不带前缀的裸令牌不被接受。

Cargo 从你给它的索引根读取 `config.json`,即 `HOST/repos/REPO/index/config.json`。

私有仓库、代理仓库或组合仓库会在 `config.json` 里设置 `"auth-required": true`。Cargo 于是对每个请求(索引、下载、搜索)都发送令牌,而不只在收到 `401` 之后。公开仓库可匿名读取,该键不存在。

## 发布

```sh
cargo publish --registry REPO
```

请求体是标准的 Cargo 发布载荷:一个 32 位小端元数据长度、元数据 JSON、一个 32 位小端 crate 长度,然后是 `.crate` 字节。服务端在存储任何内容之前先校验元数据。非法载荷返回 `400`,带 `{"errors":[{"detail":"..."}]}`,即 cargo 打印的形状。

- `name` 以 ASCII 字母或 `_` 开头,后续为 ASCII 字母、数字、`-` 和 `_`,最多 64 个字符。
- `vers` 是完整的 SemVer 2.0 版本(`MAJOR.MINOR.PATCH`,可选的 `-pre-release` 和 `+build`),最多 100 个字符。

成功返回 `200`,带 `{"warnings": []}`。

一个版本只发布一次。再次发布已存在的 `name` 和 `vers` 返回 `409`,带同样的 JSON 错误形状。构建元数据被忽略,所以 `1.0.0+a` 等于 `1.0.0`。服务端仅凭元数据判定这一点,在读取 crate 部分之前就完成。如果同一个版本的两次发布同时进行,失败者得到 `409`,绝不会是 `500`。

发布一个与已有 crate 仅大小写不同的名称会被拒绝,返回 `409`。

声明的长度上限为元数据 1 MiB、crate 128 MiB;更大返回 `413`。比声明更短的请求体返回 `400`。服务端不会预先保留声明的长度。

服务端存储 `description`、`homepage`、`documentation`、`repository`、`license`、`readme`、`keywords`、`categories`、`authors` 以及原始 JSON(`deps`、`features`、`links`)。crate 的 SHA-256 就是索引里的 `cksum`。每条索引行携带 `name`、`vers`、`deps`、`cksum`、`features`、`yanked`、`links`、`rust_version`。

发布时适用[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)(超出配额返回 `507`)。已被 yank 的 crate 仍会继续计入。

<a id="yank"></a>

### Yank 与 unyank

```sh
cargo yank --registry REPO --version 1.0.0 CRATE
cargo yank --registry REPO --version 1.0.0 --undo CRATE
```

Yank 会在索引条目里设置 `"yanked": true`,于是新的依赖解析会跳过该版本。`.crate` 仍可下载,所以已经固定该版本的 `Cargo.lock` 还能继续构建。Unyank 清除该标志。

## 安装与使用

用 `registry = "REPO"` 添加依赖,或直接用该仓库替代 crates.io(见[代理](#代理))。路径相对于 `HOST/repos/REPO`。

| 方法与路径 | 用途 |
|---|---|
| `GET /index/config.json`(也支持 `GET /config.json`) | 带 `dl` 和 `api` 的仓库配置 |
| `GET /index/<crate>`、`/index/<p1>/<crate>`、`/index/<p1>/<p2>/<crate>` | 稀疏索引条目,换行分隔的 JSON |
| `GET /api/v1/crates/<crate>/<version>/download` | `.crate` 文件;被 yank 的版本也会提供 |
| `PUT /api/v1/crates/new` | 发布 |
| `DELETE /api/v1/crates/<crate>/<version>/yank` | Yank |
| `PUT /api/v1/crates/<crate>/<version>/unyank` | Unyank |
| `GET /api/v1/crates?q=&per_page=` | 搜索,每个 crate 一条 |

`config.json` 形如 `{"dl": ".../repos/REPO/api/v1/crates", "api": ".../repos/REPO"}`。两个 URL 都是绝对地址,位于请求来源上;设置了 `BASE_URL` 时则位于 `BASE_URL` 上,因为 `dl` 是一个 cargo 不会相对任何东西解析的 URL 模板。

### crate 名称

crate 名称不区分大小写,与 crates.io 一样。Cargo 在索引路径和下载 URL 里把它们转成小写,查找时也按大小写不敏感比较。以 `Demo-Crate` 发布的 crate 用 `demo-crate` 找到。索引条目保留发布时的名称。与 crates.io 一样,`-` 和 `_` 视为同一个字符:当仓库里已存在 `foo-bar` 时,发布 `foo_bar` 会被拒绝,反之亦然。

### 搜索

`GET /api/v1/crates?q=<text>&per_page=<1..100, default 10>` 匹配 crate 名称或描述(子串,大小写不敏感)。它每个 crate 返回一条,按名称排序:

- `name`
- `max_version`:按 SemVer 优先级,最高的未被 yank 的稳定版本,否则是最高未被 yank 的预发布版本,否则(全部被 yank)是最高版本
- 最新版本的 `description`
- `downloads`,对全部版本求和(计数按批写入,所以一次下载最迟在 `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL` 后出现,默认 5 秒)

`meta.total` 是匹配查询的 crate 数量,不是页面里的数量。

## 代理

用 `repo_type: "proxy"` 创建代理仓库。没有 `upstream_url` 时默认是 `https://index.crates.io`。Cargo 代理是一个稀疏仓库,不是路径镜像。用 `sparse+HOST/repos/REPO/index/` 让 cargo 指向它,或替换 crates.io 源:

```toml
# ~/.cargo/config.toml
[source.crates-io]
replace-with = "oa"

[source.oa]
registry = "sparse+HOST/repos/REPO/index/"
```

- **`config.json`** 由服务端生成,绝不从上游抓取。`dl` 和 `api` 指向代理仓库。
- **索引文件**使用常见的 `1/`、`2/`、`3/<c>/` 和 `<ab>/<cd>/` 小写布局。服务端从上游抓取它们,并检查其是否为格式正确的换行分隔 JSON。一个以 `200` 提供的 HTML 错误页会变成 `502`,且不被缓存。
- **索引缓存。** 索引文件按仓库 TTL 缓存,上游不可用时继续提供陈旧副本。服务端用 `304` 应答 `If-None-Match`。不遵循该布局的路径返回 `404`,且不做上游请求。
- **crate 文件**从上游自己的 `config.json` `dl` 模板生成的 URL 抓取。服务端先检查该版本是否列在该 crate 的索引文件里。没有列出的版本返回 `404`,且绝不抓取。
- **crate 校验。** 字节必须匹配索引条目的 SHA-256 `cksum`,否则服务端以 `502` 拒绝,且不缓存。已缓存的 crate 文件永不改变。与上游一样,被 yank 的版本仍可下载。
- **凭据。** 上游 Basic 凭据只发往配置的上游主机,绝不发往 `dl` 模板指向的主机。需要 cargo 裸令牌 `Authorization` 头的仓库不能作为上游。
- **写入。** `cargo publish`、`yank` 和 `unyank` 返回 `405`(`Allow: GET, HEAD`)。`cargo search` 不代理(`404`)。
- **上游不可用。** 构建继续用缓存进行。已缓存的 crate 总是会提供。索引文件在过期后最多 `max_stale_seconds` 内继续提供陈旧副本(`Warning: 110`)。从未请求过的 crate 返回 `502`。

### 最小发布时长与策展

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **名称。** 规则里的 crate 名转小写并把 `_` 写成 `-`(`serde-json`),版本按索引显示的样子写。
- **最小发布时长日期。** 服务端使用索引条目的 `pubtime`(RFC 3339)。没有 `pubtime` 的条目不会被扣留。
- **被隐藏的版本。** 它的条目从索引文件里移除。它的 `.crate` 返回 `403`。仅被最小发布时长隐藏时,已缓存的 crate 仍会提供。策展即使对已缓存的也会拒绝。
- **被隐藏的 crate。** 没有任何版本足够旧、或被允许的 crate 返回 `404`。
- **解析。** 索引没有"最新"指针,所以 cargo 解析到剩余版本中满足要求的最新一个。`Cargo.lock` 里固定的版本在被隐藏期间无法抓取。
- **新鲜度。** 索引的 `ETag` 随阈值变化,也每 5 分钟随时钟变化。已足够陈旧变得可见的版本无需过期的 `304` 就能出现。

## 组合

组合仓库把托管仓库和 Cargo 代理仓库放到一个索引 URL 之后。客户端使用 `sparse+HOST/repos/GROUP/index/`。

- **`config.json`** 是组合仓库自己的。`dl` 和 `api` 指向组合仓库。
- **索引文件**在可读的托管和代理成员之间合并。列出各版本的并集,比较时忽略构建元数据。多个成员都列出的版本由最早的成员胜出。其他每一行保持原样。
- **crate 下载**来自索引条目在合并中胜出的那个成员。
- **托管成员赢得 crate 名称。** 如果某个可读的托管成员持有某个 crate,它的索引文件只列出托管版本,`.crate` 下载也只来自托管成员。把 `merge_proxy_versions` 设为 `true` 可以关闭这一行为。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- **失败的成员。** 在另一个成员有贡献时,失败的成员被忽略。没有贡献者时组合仓库返回 `404`;若有成员失败或提供的不是索引文件,则返回 `502`。
- **最小发布时长与策展。** 组合仓库列出并提供其代理成员所提供的内容,所以被隐藏的版本保持隐藏。
- **写入。** 向组合仓库发布返回 `405`。发布到托管成员,再通过组合仓库读取。

## 限制与行为

- **发布限制:** 元数据 1 MiB,crate 128 MiB(超出返回 `413`)。
- **缓存:** 匿名读取公开仓库时,稀疏索引以 `Cache-Control: public, max-age=60` 提供,其他情况为 `private, no-cache`。`config.json` 遵循同样的规则,`max-age=300`。两者都带 `ETag`。
- **状态码:** `400` 非法发布载荷,`409` 已存在版本或仅大小写不同的名称冲突,`413` 太大,`507` 超出配额。
- **Yank:** `.crate` 仍可下载。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 发布或抓取索引时返回 `401` | 令牌缺失,或没有 `Bearer ` 前缀。 | 在 `~/.cargo/config.toml` 里设置 `token = "Bearer <TOKEN>"`。 |
| 发布时返回 `409` | 版本已存在,或名称与已有 crate 仅大小写不同。 | 发布一个新版本。 |
| 代理对索引文件返回 `502` | 上游返回的不是索引。 | 检查 `upstream_url`。 |
| 代理对 crate 返回 `502` | 下载内容与索引 `cksum` 不匹配。 | 重试;若持续出现,说明上游提供的是不同的文件。 |
| 代理对 crate 返回 `403` | 最小发布时长或策展隐藏了该版本。 | 等到它足够陈旧,或修改规则。 |
| 发布时返回 `405` | 仓库是代理仓库或组合仓库。 | 发布到托管仓库。 |
