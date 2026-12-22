<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 70eb22bce5620e95250e191ca68da0c6baa734b1467703d0c33600f433d21e0d -->

# Composer (PHP)

> 简体中文 · [English](../../formats/composer.md)

把 Composer 仓库当作私有 PHP 包仓库:Composer 通过 `packages.json` 和 Composer 仓库 v2 元数据(`p2/`)安装,你以 dist zip 发布软件包。代理镜像 `repo.packagist.org`(或任何 Composer 仓库 v2),组合仓库合并托管和代理仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO`(Composer 读取 `HOST/repos/REPO/packages.json`) |
| 格式 id | `composer` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://repo.packagist.org` |

一个仓库为每个软件包版本存储一个 dist zip。软件包由小写的 `vendor/name` 标识,取自 zip 内 `composer.json` 的 `name` 字段。权限、配额、[回收站](../operations/trash.md)、Webhook 和[清理](../repositories/cleanup-and-quotas.md)都与其他格式一样工作。

范围:

- Composer 仓库 v2:`packages.json`、`p2/VENDOR/NAME.json`(稳定版本)、`p2/VENDOR/NAME~dev.json`(dev 版本)、`list.json` 和 `search.json`。
- 仅提供 dist。每个版本都有一个类型为 `zip` 的 `dist`;没有 `source`(VCS)条目。
- 不提供:`security-advisories` 和 `providers-api`。旧版 Composer 1 的 `provider-includes` 布局不做代理。

## 配置客户端

按[认证](../security/authentication.md)所述创建 API 令牌。Composer 以 HTTP Basic 发送凭据,令牌作为密码。服务端不检查用户名,所以用 `token`。读权限用于安装,写权限用于发布。公开仓库,或设置了 `allowAnonymousRead` 的服务端,无需凭据即可读取。Web UI 的连接面板会用你自己的地址显示同样的命令。

`composer.json`:

```json
{
  "repositories": [
    {"type": "composer", "url": "https://HOST/repos/REPO"}
  ]
}
```

在命令行中:

```sh
composer config repositories.openartifact composer https://HOST/repos/REPO
composer config http-basic.HOST token <TOKEN>
composer require VENDOR/NAME
```

`http-basic.HOST` 里的 `HOST` 是主机名,当仓库 URL 指定端口时后面跟 `:PORT`。Composer 按这两者匹配凭据。同样的凭据也可以放在 `auth.json` 里:

```json
{
  "http-basic": {
    "HOST": {"username": "token", "password": "<TOKEN>"}
  }
}
```

除非运行 `composer config secure-http false`,否则 Composer 会拒绝纯 `http` 仓库。优先使用 HTTPS。对于纯 http 的服务端,Web UI 会加上那一行。

`/repos/REPO/` 下的请求映射到仓库上的 `read`(GET 和 HEAD)和 `write`(PUT 和 DELETE);见 [RBAC](../security/rbac.md)。

## 发布

用原始 `PUT` 请求体上传 dist zip。zip 把软件包的 `composer.json` 放在归档根目录或它唯一的顶层目录里,即 `git archive` 和 `composer archive` 产生的布局。

```sh
curl -T vendor-name-1.0.0.zip -H "Authorization: Bearer <TOKEN>" \
  https://HOST/repos/REPO/packages/upload/VENDOR/NAME/1.0.0
```

用令牌作为密码的 `Authorization: Basic` 也可以。只支持原始 `PUT`,不支持 multipart 表单。

其他发布方式:

- CLI:`oa upload REPO vendor-name-1.0.0.zip --version 1.0.0`([CLI](../integrations/cli.md))。CLI 从 zip 的 `composer.json` 读取 `vendor/name`。它从 `version` 字段读取版本,或从 `--version` 读取,后者优先。用 VCS 标签确定版本的软件包没有 `version` 字段。
- Web UI:上传区域询问 `vendor/name` 和版本,然后用同样的原始 `PUT` 发送 zip。

在同一路径上用 `DELETE` 删除版本:

```sh
curl -X DELETE -H "Authorization: Bearer <TOKEN>" \
  https://HOST/repos/REPO/packages/upload/VENDOR/NAME/1.0.0
```

被拒绝的上传会应答 `400`(重复则是 `409`),且不存储任何内容。

- `composer.json` 存在且是有效 JSON。它的 `name` 等于 URL 里的 `VENDOR/NAME`(不区分大小写,以小写存储)。
- URL 里的版本是有效的 Composer 版本。`composer.json` 里的 `version` 字段归一化后必须与 URL 的版本相同。
- 服务端只从 zip 读取 `composer.json`,最多 4 MiB,不解压任何内容。条目数量不合理的归档会被拒绝。
- `composer.json` 的 `license`(字符串或 SPDX id 列表)会对照仓库的许可证策略检查。
- 版本不可变。发布已存在的版本会应答 `409`;要替换就先删除它。

zip 上限为 500 MiB;更大的上传应答 `413`。

### 版本

版本像 Composer 的 `VersionParser` 那样归一化。`v1.2.3` 变成 `1.2.3.0`。像 `dev-main` 这样的分支保持原样。`1.x-dev` 变成 `1.9999999.9999999.9999999-dev`。服务端保留发布时的版本用于显示和元数据的 `version` 字段。归一化后的形式才是身份,所以 `1.0.0` 和 `v1.0` 是同一个版本。

元数据按稳定性拆分,正如 Composer 所期望。`p2/VENDOR/NAME.json` 列出稳定和预发布版本。`p2/VENDOR/NAME~dev.json` 列出 dev 版本。

## 安装与使用

```sh
composer require VENDOR/NAME
```

所有路径都相对于 `HOST/repos/REPO`。

| 方法与路径 | 用途 |
|---|---|
| `GET /packages.json` | 仓库根:`metadata-url`、`available-packages`(仓库里的每个软件包)、`list` 和 `search` |
| `GET /p2/VENDOR/NAME.json` | 某个软件包的稳定版本 |
| `GET /p2/VENDOR/NAME~dev.json` | 某个软件包的 dev 版本(`dev-*` 和 `*-dev`) |
| `GET /list.json?filter=` | 软件包名,可选按 `*` 模式筛选 |
| `GET /search.json?q=` | 按名称和描述搜索 |
| `PUT /packages/upload/VENDOR/NAME/VERSION` | 发布一个版本(原始 zip 请求体) |
| `DELETE /packages/upload/VENDOR/NAME/VERSION` | 删除一个版本(移入回收站) |
| `GET /dists/VENDOR/NAME/VERSION/REF.zip` | 下载;`REF` 是 zip 的 SHA-256,VERSION 经过路径转义 |

元数据把每个版本指向 `HOST/repos/REPO/dists/VENDOR/NAME/VERSION/REF.zip`,设置 `type: zip` 和 SHA-1 的 `shasum`,所以 Composer 会校验下载。

版本的 `dist.url`、发布响应 URL 和搜索命中 URL 都是基于请求来源的绝对 URL,因为 Composer 不解析相对的 `dist.url`。显式的 `BASE_URL` 始终优先。`packages.json` 的根字段(`metadata-url`、`list`、`search`)是路径绝对形式(`/repos/REPO/...`),Composer 会针对仓库来源解析它们。在路径前缀下,设置 `BASE_URL`:服务端对这些字段只用它的路径部分。

<a id="proxy-repositories"></a>

## 代理

用 `repo_type: "proxy"` 创建代理。不给 `upstream_url` 时默认是 `https://repo.packagist.org`。对于私有 Packagist、Satis 或 Private Packagist,把 `upstream_url` 设为提供 `p2/` 的实例。客户端使用与托管仓库相同的 `HOST/repos/REPO` URL 和 `composer.json`。代理是只读的,所以没有发布。要用它代替 Packagist,就把 `"packagist.org": false` 加进项目的 `repositories`。

代理和组合仓库只提供 `packages.json` 和 `p2/`。`list.json`、`search.json` 和上传路由应答 `404`。

- **`packages.json`** 由 OpenArtifact 生成。它只指名代理自己的 `metadata-url`,别的什么都没有。它没有 `available-packages`,因为上游无法枚举。Packagist 从与元数据不同的主机提供 `list.json` 和 `search.json`,所以这里它们应答 `404`。
- **元数据**从上游获取,并按仓库 TTL 原样缓存。上游宕机时,服务端继续提供陈旧条目。每次请求时它把每个版本的 `dist.url` 改写为 `HOST/repos/REPO/dists/VENDOR/NAME/VERSION/REF.zip`。`source`、`dist.reference`、`dist.shasum` 及其他一切保持上游发布时的样子,所以 Composer 仍能端到端校验 `shasum`。
- **元数据缓存。** 服务端用 `ETag` 提供元数据,并对 `If-None-Match` 应答 `304`。服务端在应答时用请求来源(或 `BASE_URL`)构造改写后的 `dist.url`,绝不存储它。`packages.json` 根的 `ETag` 只取决于路径前缀和缓存的文档。
- **dist 文件。** 服务端从缓存元数据为该版本发布的 URL 获取 dist,绝不从客户端发来的 URL 获取。路径里的 `REF` 标识那个 URL 和 dist 引用。元数据未发布的路径应答 `404`。
- **dist URL。** dist URL 必须通过与 Webhook 相同的出站检查:不能是回环、私有或链路本地地址。服务端跟随重定向(GitHub 的 `zipball` 重定向到 `codeload.github.com`),并检查每一跳。
- **dist 缓存。** 无论有多少版本或仓库指向该 zip,它只缓存一次。
- **dist 校验。** 上游发布非空 `shasum` 时,下载必须匹配该 SHA-1,否则服务端以 `502` 拒绝它且不缓存它。Packagist 对大多数软件包不发布 `shasum`;那里的 dist 由提交 `reference` 背书。
- **dist 新鲜度。** 已发布版本的 dist 从不变动。分支(`dev-main`、`1.x-dev`)的 dist 遵循仓库 TTL,因为分支会移动。
- **隔离**适用于缓存的 dist。
- **凭据。** `upstreamUsername` 和 `upstreamPassword` 只发送到 `upstreamUrl` 的来源。它们绝不发送到下载 dist 的主机(`api.github.com`、`codeload.github.com`、GitLab、Bitbucket)。私有 Packagist 把自己的 dist 放在自己的来源上,因此可用。私有 GitHub 仓库的 dist 无法通过代理访问。
- **不是 zip 的 dist**(`tar`、`rar`、`gzip`)会失去它们的 `dist`,所以 Composer 从该版本的 `source`(`git clone`)安装。
- **未知软件包。** 上游未列出的软件包或版本应答 `404`。服务端拒绝大于 64 MiB 的单个文档。

第一次安装填满缓存之后,后续安装都从缓存提供,上游不可达时也一样。过期的元数据会在 `maxStaleSeconds` 内继续以陈旧副本提供;见[缓存 TTL](../repositories/hosted-proxy-group.md#缓存-ttl)。

### 最小发布时长与策展

规则和 `min_age_hours` 遵循[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。各格式特有的部分:

- **名称。** 规则用小写的 `vendor/name` 指名软件包。版本按 Composer 视为同一版本的任意写法匹配:规则 `1.1.0` 也会挡住 `v1.1.0`、`1.1`、`1.1.0.0` 和 `1.1.0+build1`,`1.1.0-rc1` 匹配 `1.1.0-RC1`([策展规则](../repositories/hosted-proxy-group.md#软件包策展))。
- **最小发布时长日期。** 服务端使用 p2 文档里该版本的 `time`。只从上游紧凑文档的前一条目继承 `time` 的版本,按继承来的值定日期。没有 `time` 的版本不被拦下。
- **dev 版本。** 它们也按 `time` 定日期。带有近期提交的分支会一直隐藏,直到那次提交足够旧。
- **隐藏的版本。** 它会离开 p2 文档。它的 dist 带着原因应答 `403`。当只有最小发布时长隐藏它时,缓存的 dist 仍然提供。策展即使在缓存时也拒绝它。
- **隐藏的软件包。** 所有版本都被隐藏的软件包应答 `404`,如同上游未列出的软件包。
- **允许规则。** 匹配的允许规则让某个版本豁免最小发布时长。
- **新鲜度。** 渲染文档的 `ETag` 随阈值变化,并每 5 分钟随时钟变化。已经足够旧的版本会立即出现,不会被陈旧的 `304` 挡住。

<a id="group-repositories"></a>

## 组合

组合仓库合并托管的和代理的 `composer` 仓库。它在 `HOST/repos/GROUP` 提供,链接指向自身。

- **`packages.json`** 是组合仓库自己的,带它自己的 `metadata-url`。只有当每个成员都是托管仓库时,它才列出 `available-packages`(成员列表的并集,已排序)。Composer 把该列表当作完整的,而代理无法保证这一点。
- **版本**按顺序跨成员合并,以归一化版本为键。较早的成员在版本重复时胜出,所以私有的 `1.0.0` 绝不会被公开版本替换。
- **稳定和 dev 文档**(`NAME.json` 和 `NAME~dev.json`)分别合并,因为 Composer 分别请求它们。
- **dist** 链接到组合仓库。下载按顺序询问各成员。只有发布了该版本的成员才有带该引用的 dist,所以版本被列出的那个成员提供它。`source` 块保持成员发布时的样子。
- **托管成员赢得软件包名。** 如果某个可读的托管成员持有某个软件包(稳定或 dev 版本),就只有托管成员提供它,所以公开软件包无法遮蔽私有软件包。只有 dev 版本的托管软件包也会隐藏代理的稳定版本。把 `merge_proxy_versions` 设为 `true` 可以关闭这一行为。见[托管成员赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- **失败的成员。** 在其他成员仍有贡献时,失败的成员会被忽略。此时服务端提供部分文档,带 `Cache-Control: no-store` 且没有 `ETag`。当只有失败的成员可能拥有该软件包时,组合仓库应答 `502`,而不是 `404`。
- **最小发布时长与策展。** 组合仓库读取代理的渲染结果,所以它不列出也不提供被隐藏的版本。
- **不合并。** `list.json` 和 `search.json` 应答 `404`。
- 组合仓库是只读的。配额、发布和删除只适用于托管仓库。

## 限制与行为

- **zip 大小:** 500 MiB(超出返回 `413`)。
- **zip 内的 `composer.json`:** 最多 4 MiB。
- **缓存:** 对公开仓库的匿名读取,元数据以 `Cache-Control: public, max-age=60` 提供,其他情况为 `private, no-cache`。dist 使用同样的规则,`max-age=3600`。
- **删除:** 对版本执行 `DELETE` 是软删除。版本移入[回收站](../operations/trash.md)(kind `composer`),在清除之前都可以恢复。
- **配额:** [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)在软件包存储之前预留,每次失败时释放。每个软件包版本是一个制品。
- **状态码:** `400` 上传无效,`409` 版本已存在,`413` 太大。

## 排错

| 现象 | 原因 | 解决办法 |
|---|---|---|
| 发布时返回 `409` | 版本已存在。 | 先删除它,或发布一个新版本。 |
| 发布时返回 `400` | `composer.json` 缺失,它的 `name` 与 URL 不符,或版本无效。 | 检查 zip 布局和 URL。 |
| Composer 拒绝该仓库 | URL 是纯 `http`。 | 使用 HTTPS,或运行 `composer config secure-http false`。 |
| `401` | 缺少令牌。 | 用用户 `token` 和你的令牌设置 `http-basic`。 |
| `list.json` 或 `search.json` 返回 `404` | 仓库是代理或组合仓库。 | 改用 `composer require` 或 `composer show`。 |
| 代理上的 dist 返回 `403` | 最小发布时长或策展隐藏了该版本。 | 等到它足够旧,或更改规则。 |
| 代理上的 dist 返回 `502` | 下载与上游 `shasum` 不匹配。 | 重试;如果持续出现,说明上游提供了不同的文件。 |
