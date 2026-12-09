<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 529dd991ad6f4a4850d23627b1ec7149a8f83bbcef522fec519782945c5d0409 -->

# RubyGems

> 简体中文 · [English](../../formats/rubygems.md)

用 gem 服务器配合 `gem` 和 `bundler` 推送、撤回和安装 gem。它可以是托管仓库、rubygems.org 这类公共 gem 服务器的代理仓库,或两者的组合仓库。它提供紧凑索引(bundler 和当前的 `gem` 读取的内容)、较早的 Marshal spec 索引、gemspec、gem 下载、info 和搜索。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO/` |
| 格式 id | `rubygems` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://rubygems.org` |

## 配置客户端

Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
gem sources --add HOST/repos/REPO/
GEM_HOST_API_KEY="Bearer <TOKEN>" gem push my-gem-1.0.0.gem --host HOST/repos/REPO
```

在 Gemfile 里,把仓库 URL 用作 source:

```ruby
source "HOST/repos/REPO/"
```

服务端接受 `Authorization: Bearer <TOKEN>`,或 Basic,令牌作为密码。`gem` 把 API 密钥原样作为头值发送,所以它带着 `Bearer ` 前缀。见[认证](../security/authentication.md)。

## 发布

`POST /api/v1/gems`,请求体是原始的 `.gem`。成功返回 `201`。

| 方法与路径 | 用途 |
|---|---|
| `POST /api/v1/gems` | 推送(请求体是原始的 `.gem`) |
| `DELETE /api/v1/gems/yank` | 撤回;表单字段 `gem_name` 和 `version` |

### 推送校验

- 请求体最大 200 MiB(超过返回 `413`)。无效的 gem 归档返回 `400 invalid gem file`。
- 元数据需要合法的 `name` 和 `version`。平台默认为 `ruby`。非法标识符返回 `400`。版本以数字开头,且不含 `-`。
- 已存在的名称、版本和平台返回 `409 gem version already exists`。gem 推送后不可变。
- 某个 gem 的文件名(`<name>-<version>[-<platform>]`)已被另一个 gem 解析到,返回 `409`。`a-1-2.gem` 既是 `a` `1` 平台 `2`,也是 `a-1` `2`。对已经有歧义的文件名做下载或 gemspec 请求也返回 `409`。
- `metadata.gz` 解压后限制为 4 MiB。嵌套超过 64 层的 Marshal 元数据不会作为 gemspec 解码。它改用原始元数据,像任何其他无法解析的载荷一样。

### 撤回

- 撤回需要 `gem_name` 和 `version`(否则返回 `400`;请求体上限 64 KiB)。
- 被撤回的 gem 会从 spec 索引、info 应答和搜索中消失。
- 没有可撤回内容的版本返回 `404`。
- 仓库开启 `immutable_releases` 时,撤回一个发布版本返回 `409`。管理员可以用 `?force=true` 强制。

推送时强制[存储配额](../repositories/cleanup-and-quotas.md)。

## 安装与使用

`bundle install` 和 `gem install` 先请求 `versions`,再为需要的 gem 请求 `info/<gem>`,然后请求 `.gem`。`gem install` 还会读取 gemspec。

端点,相对 `HOST/repos/REPO`:

| 方法与路径 | 用途 |
|---|---|
| `GET /versions`, `/names`, `/info/<gem>` | 紧凑索引:gem 和版本、gem 名称,以及每个版本的运行时依赖和 `.gem` 的 SHA-256 |
| `GET /specs.4.8.gz`, `/latest_specs.4.8.gz`, `/prerelease_specs.4.8.gz` | gzip 压缩的 Marshal 索引(latest 是每个名称和平台的最新发布版本) |
| `GET /quick/Marshal.4.8/<file>` | gemspec |
| `GET /gems/<file>.gem` | gem 下载 |
| `GET /downloads/<file>.gem` | `/gems/<file>.gem` 的别名(见下文) |
| `GET /api/v1/gems/<gem>.json` | gem 信息 |
| `GET /api/v1/search.json?query=` | 搜索 |

`/downloads/<file>.gem` 是同一份下载,位于 rubygems.org 的 `gem_uri` 所用的路径下(`https://rubygems.org/downloads/<file>.gem`)。托管、代理和组合仓库都提供它,缓存、隔离、策展和最小发布时长规则与 `/gems/` 相同。因此,从仓库基 URL 重建 gem URL 的工具,例如封闭构建的预取器(Hermeto)和某些 lockfile 镜像,都能把 `HOST/repos/REPO` 用作仓库。只有 `.gem` 文件有别名:`/downloads/` 下任何其他名称都返回 `404`。

info 和搜索返回 snake_case 条目:`name`、`version`、`platform`、`summary`、`description`、`homepage`、`authors`、`licenses`、`sha256`、`downloads`、`size`、`created_at`。

### 紧凑索引

三种仓库类型都按 rubygems.org 的方式提供紧凑索引,因为 bundler 的增量更新依赖它。

- `ETag` 是该文件的 MD5。`Repr-Digest` 和 `Digest` 带 SHA-256。`If-None-Match` 返回 `304`。
- 紧凑索引文件从不做 gzip 编码,所以摘要是对线路上字节的描述。
- **托管仓库:** 文件在请求时从已存储的 gem 元数据生成。它们整份重新生成,所以忽略 `Range`,返回整个文件(`200`)。bundler 接受这样。
- 托管仓库的 info 行带运行时依赖(`name:>= 1.0&< 3`)和 `checksum`。可选的 `ruby:` 和 `rubygems:` 要求不存储也不输出。被撤回的 gem 被省略。
- 名称、版本或平台无法被该行格式承载的 gem,只列在旧的 specs 索引里。

## 代理

创建代理仓库时设 `repo_type: "proxy"`。省略 `upstream_url` 时,默认为 `https://rubygems.org`。任何会说紧凑索引的服务端都可用。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"rubygems-org","format":"rubygems","repo_type":"proxy"}'
```

客户端用 `HOST/repos/REPO/` 作为 source,如[配置客户端](#配置客户端)所示。

| 路径 | 处理 |
|---|---|
| `versions`, `info/<gem>`, `names` | 按 `cache_ttl_seconds` 原样缓存;上游宕机时继续提供陈旧副本,最长到 `max_stale_seconds` |
| `gems/<file>.gem` | 校验通过后永久缓存 |
| `quick/Marshal.4.8/<file>.gemspec.rz`, `specs.4.8.gz`, `latest_specs.4.8.gz`, `prerelease_specs.4.8.gz` | 检查它们是否含 Marshal 4.8 流后缓存 |

- **紧凑索引文件**存储前按紧凑索引文件校验。配置错误的上游返回的 HTML 登录页返回 `502`,且不缓存。
- **范围:** 代理遵守 `Range`(`206`、`416`、`If-Range`),所以 bundler 只取只追加的 `versions` 文件的新尾部。
- TTL 之后的**重新校验**会从上游整份重新获取文件。对 rubygems.org 来说约 25 MB。气隙镜像请调高 `cache_ttl_seconds`。
- **Gem 文件:** 字节必须与版本 info 行的 `checksum:` 一致。不匹配返回 `502`,且绝不存储。上游没有紧凑索引,或 info 行没有校验和时,只按 TTL 缓存。
- **有歧义的名称:** 文件名不说明 gem 名称在哪里结束(`a-1-2.gem` 是 `a-1` 2 或 `a` 1-2),所以代理会查找每一种解读。
- info 文件未列出的版本返回 `404`,且不联系上游。
- 代理是只读的:推送和撤回返回 `405`。上游凭据加密存储,且只发给上游主机。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。RubyGems 特有的部分:

- **拼写:** 规则按 info 文件路径里的写法命名 gem,版本不带平台,所以一条规则覆盖每个平台构建。
- **时长来源:** 紧凑索引没有时间。代理在门禁开启时从上游 API `/api/v1/versions/<gem>.json` 读取每个版本的 `created_at`,每个 gem 一次。它像其他元数据一样被缓存。
- **门禁需要那个 API。** 对它返回 `404` 的上游无法给版本定日期,所以这些版本通过。API 失败(`5xx`、不是 JSON)时,请求以 `502` 失败,而不是提供一个未过门禁的文件。
- **被隐藏的版本:** 它从 `info/<gem>` 中移除。它的 `.gem` 和 gemspec 返回 `403`。在最小发布时长下,如果已缓存则提供。策展连已缓存的文件也阻止。
- **API 不知道的版本:** API 未列出的版本算作太新。
- **不剩任何版本:** 该 gem 返回 `404`。bundler 和 `gem` 随后解析到较早的发布版本。
- **不过滤:** `versions`、`names` 和旧的 `specs.4.8.gz` 家族按上游发送的样子提供。`versions` 仍会提到被隐藏的版本,但它无法被解析或下载。
- 对有被隐藏版本的 gem,`versions` 里的 MD5 与收窄后的 info 文件不同。bundler 于是每次运行都获取该 gem 的 info(没有变化时返回 `304`),直到该版本"放够时长"。
- 收窄后的 info 文件有自己的 `ETag`、`Repr-Digest` 和 `Range` 支持。

## 组合

组合仓库是托管成员和 RubyGems 代理成员的有序列表。客户端用 `HOST/repos/GROUP/` 作为 source。组合仓库是只读的。

- 托管成员先拥有 gem 名称。对于可读的托管成员持有的名称,该名称的 versions、info 文件和 `.gem` 只来自托管成员,除非组合仓库设了 `merge_proxy_versions`。见[托管成员优先拥有软件包名称](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- `.gem` 和 gemspec 文件名有歧义(见上文)。如果托管成员持有该名称的任一解读,该 gem 就归托管所有。
- `info/<gem>`: 只有一个成员的文件时按原样提供。多个成员的文件合并为它们版本的并集,重复时靠前的成员胜出。
- 在代理成员中,只有第一个持有该 gem 的成员参与。由多个镜像组成的组合仓库不会从每个镜像都获取每个 gem。
- `versions` 按同样的规则用各成员的 `versions` 文件构建。对于被多个成员持有的 gem,该行带合并后 info 文件的 MD5,这是 bundler 的要求。一次请求中最多 5000 个 gem 可被多个成员持有(超过返回 `502`)。`names` 是并集。
- `.gem` 文件和 gemspec 由第一个持有它们的成员提供。
- 只有一个可读成员的组合仓库把所有请求都透传给它,包括范围。
- 代理成员的门禁经由组合仓库生效。被隐藏的 `.gem` 返回 `403`,组合仓库不会尝试下一个成员。
- 有成员失败会使应答不可缓存(`Cache-Control: no-store`,无校验值)。
- 旧的 `specs.4.8.gz` 家族不合并,返回 `404`。`gem search -r` 和 `gem list -r` 对组合仓库不起作用。`gem install` 和 bundler 可以。对它们请用单个成员的仓库。

## 限制与行为

- 推送请求体: 200 MiB。撤回请求体: 64 KiB。`metadata.gz`: 解压后 4 MiB。
- gem 推送后不可变。撤回会把 gem 从索引和搜索中隐藏。
- 托管仓库的 `versions` 按仓库状态缓存。
- RubyGems 没有仓库签名。GPG 签名只覆盖 Debian 和 RPM([签名](../security/signing.md))。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `gem push` 返回 `401` | API 密钥缺少 `Bearer ` 前缀 | 设置 `GEM_HOST_API_KEY="Bearer <TOKEN>"` |
| 返回 `400 invalid gem file` | 请求体不是 gem 归档 | 用 `gem build` 重新构建 |
| 返回 `409 gem version already exists` | gem 不可变 | 提升版本号 |
| 下载或 gemspec 返回 `409` | 文件名可能指两个不同的 gem | 通过只持有其中一个的仓库请求该 gem |
| 撤回时返回 `409` | `immutable_releases` 已开启 | 请管理员用 `?force=true` 撤回 |
| 推送或撤回时返回 `405` | 仓库是代理或组合仓库 | 推送到托管仓库 |
| 经代理请求 `.gem` 返回 `502` | 校验和不匹配,或上游发送了 HTML 页面 | 重试,然后检查 `upstream_url` |
| `.gem` 返回 `403` | 最小发布时长或策展扣留了它 | 见[最小发布时长与策展](#最小发布时长与策展) |
| 对组合仓库 `gem search -r` 失败 | 旧的 specs 索引不合并 | 搜索某个成员的仓库 |
| 组合仓库的 `versions` 请求返回 `502` | 超过 5000 个 gem 被多个成员持有 | 拆分组合仓库,让重叠的 gem 更少 |
