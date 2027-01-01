<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: b2d57facbc48d711fb0cfcb8bc72a0a9e941f80cb9e9b50e823d3d6cf9eb2cd0 -->

# NuGet

> 简体中文 · [English](../../formats/nuget.md)

用 NuGet v3 源,就能通过 `dotnet` 和 `nuget` 推送、还原、搜索和删除软件包。它可以是托管仓库、nuget.org 之类上游源的代理仓库,或两者的组合仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO/v3/index.json` |
| 格式 id | `nuget` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://api.nuget.org/v3/index.json` |

## 配置客户端

Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
dotnet nuget add source HOST/repos/REPO/v3/index.json --name REPO --username <USERNAME> --password <TOKEN> --store-password-in-clear-text
dotnet nuget push my-package.1.0.0.nupkg --source REPO --api-key <TOKEN>
```

源凭据把令牌作为 Basic 密码携带。服务端不读取 `X-NuGet-ApiKey`(即 `--api-key` 的值)。推送由源凭据完成认证。见[认证](../security/authentication.md)。

`--store-password-in-clear-text` 会把令牌以未加密形式写入 `NuGet.Config`。NuGet 只在 Windows 上加密存储的密码,所以在 Linux 和 macOS 上必须加这个旗标。请让该 `NuGet.Config` 远离版本控制,或让令牌不出现在文件里:NuGet 会展开写在 `NuGet.Config` 值中形如 `%NAME%` 的环境变量,所以 `--password '%OA_TOKEN%'` 只存储变量名。

在明文 `http://` 上,NuGet 要求源上有 `allowInsecureConnections="true"`,或使用 `--allow-insecure-connections`。

## 发布

用 `dotnet nuget push` 推送,或向 `PUT /v3/package` 发送一个 multipart 表单,其 `package` 字段是 `.nupkg`。成功返回 `201`。

- 软件包至多 100 MiB(超过返回 `413`)。整个请求的上限是在此基础上再加 1 MiB 的表单开销。
- `.nupkg` 必须是一个 zip,且根目录下恰好有一个 `.nuspec`(至多 4 MiB)。嵌套的 `.nuspec` 文件属于软件包内容,会被忽略。
- `.nuspec` 需要一个 1 到 100 个字符、取自 `A-Z a-z 0-9 . _ -` 的 `id`,以及一个合法的 `version`。否则返回 `400 invalid package`。
- 软件包 id 会被转成小写,版本会被规范化,见[版本](#版本)。
- 版本已存在时返回 `409 package version already exists`,且不会有任何改动。要再次发布,请先删除该版本。`dotnet nuget push --skip-duplicate` 会把该 `409` 当作跳过处理。
- [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)会被强制执行(超出配额返回 `507`),并在版本被彻底删除时释放。

用 `DELETE /v3/package/<id>/<version>` 删除一个版本。

## 版本

版本以 NuGet 的规范化小写形式存储、列出和匹配:

- 去掉前导零。
- 第四部分为 `0` 时去掉它。
- 去掉 `+build` 元数据。
- 发布标签转成小写。

```text
1.0.0.0, 1.0, 01.0.0  ->  1.0.0
2.0-Beta+abc          ->  2.0.0-beta
```

推送一个规范化后与现有版本相同的版本,就是重复。URL 接受版本的任意写法。版本非法的 `.nuspec` 返回 `400 invalid package`。

版本列表、注册页和搜索结果使用 SemVer 2.0 的优先级规则,并用 NuGet 的第四部分加以扩展:`1.0.0-beta` < `1.0.0` < `1.0.0.1` < `1.10.0`。

## 安装与使用

### 服务索引

`GET /v3/index.json` 返回服务索引(版本 `3.0.0`)。路径相对于 `HOST/repos/REPO`:

| `@type` | 路径 |
|---|---|
| `RegistrationsBaseUrl` | `/v3/registration/` |
| `PackageBaseAddress/3.0.0` | `/v3/package/` |
| `SearchQueryService` | `/v3/query` |
| `SearchAutocompleteService` | `/v3/autocomplete` |
| `PackagePublish/2.0.0` | `/v3/package` |

| 方法及路径 | 用途 |
|---|---|
| `GET /v3/package/<id>/index.json` | 版本列表 `{"versions": [...]}`,最旧的在前;未知 id 返回 `404` |
| `GET /v3/package/<id>/<version>/<id>.<version>.nupkg` | 下载软件包 |
| `GET /v3/package/<id>/<version>/<id>.nuspec` | 该 nuspec(`application/xml`) |
| `GET /v3/registration/<id>/index.json` | 注册索引 |
| `GET /v3/registration/<id>/<version>.json` | 某个版本的注册叶 |
| `GET /v3/query` | 搜索:`q`、`skip`、`take`(默认 20,被限制在 1 到 100) |
| `GET /v3/autocomplete` | 软件包 id 补全 |

id 按大小写不敏感匹配。`/v3/package/<id>/<version>/` 下的其他任何文件名都返回 `404`。

### 注册文档

注册索引按升序列出版本,每页至多 64 个。

- 每页有 `@id`、`lower`、`upper`、`count`、`parent` 和 `items`。
- 每个 item 有作为 `@id` 的叶 URL、`packageContent`、`registration` 和 `catalogEntry`。
- `catalogEntry` 保存 id、版本、描述、作者、标题、摘要、标签、`projectUrl`、`licenseUrl`、`iconUrl`、`listed`(始终为 `true`)、`published`(推送时间)以及按目标框架分组的依赖组。
- 依赖组在首次使用时从已存储的软件包读取,之后保留在内存中。
- 叶文档有 `@id`、`catalogEntry`、`listed`、`packageContent`、`published` 和 `registration`。

### 搜索

- 搜索每个软件包返回一条结果。`totalHits`、`skip` 和 `take` 统计的是软件包数。
- 每条结果携带最新版本的元数据:最高的稳定版本;没有稳定版本时,是最高的预发布版本。
- 每条结果还有跨所有版本的 `totalDownloads`,以及一个由 `{"@id", "version", "downloads"}` 组成的 `versions` 数组。下载计数分批写入,最多滞后 `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL`(默认 5 秒)。
- 自动补全每个软件包 id 只列一次,并像搜索一样用 `skip` 和 `take` 分页。带 `id` 时列出该软件包的版本,只有 `prerelease=true` 时才包含预发布版本。

## 代理

用 `repo_type: "proxy"` 以及作为 `upstream_url` 的上游**服务索引**创建代理。省略它时,默认是 `https://api.nuget.org/v3/index.json`。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"nuget-org","format":"nuget","repo_type":"proxy"}'
```

客户端像使用托管源那样,把 `HOST/repos/REPO/v3/index.json` 作为源。代理是只读的:`dotnet nuget push` 和删除返回 `405`(`Allow: GET, HEAD`)。

```sh
dotnet nuget add source HOST/repos/REPO/v3/index.json --name REPO
dotnet restore
```

- **服务索引:** 从 `upstream_url` 获取,按仓库 TTL 缓存并重写。它只公布代理所提供的内容:注册、平面容器(`PackageBaseAddress`),以及上游有它们时的搜索和自动补全。每个 URL 都指向代理,基于请求来源,设置了 `BASE_URL` 时基于 `BASE_URL`。
- **注册:** 内联或分页,先做 gzip 解码,再重写,使 `@id`、`parent`、`registration` 和 `packageContent` 指向代理。分页注册在 `/v3/registration/<id>/page/<lower>/<upper>.json` 下提供。索引未列出的页返回 `404`,且绝不会去获取。Catalog URL 保持原样。
- **平面容器:** 版本列表、`.nupkg` 和 `.nuspec` 来自上游的 `PackageBaseAddress`。id 和版本以规范化形式匹配,所以所有写法共用一个缓存条目。
- **软件包:** `.nupkg` 在缓存前会被检查。有 catalog 条目时,它必须与 `packageHash`(SHA-512 或 SHA-256)和 `packageSize` 匹配。没有时,它必须是一个带根级 `.nuspec` 的 zip。不匹配返回 `502`,且不存储任何内容。
- **一旦缓存即不可变:** `.nupkg` 和 `.nuspec` 文件。没有 `packageHash` 的 `.nupkg` 只按仓库 TTL 缓存。
- **搜索和自动补全:** 原样透传,不缓存,并重写 URL。上游没有它们时返回 `404`。
- **凭据:** 只发送给 `upstream_url` 的来源。其他来源上的资源可达,但那些请求是匿名的。
- **上游不可用:** 已缓存的软件包始终提供。服务索引、版本列表和注册在过期后最多 `max_stale_seconds` 内继续提供陈旧副本(`Warning: 110`)。从未请求过的软件包返回 `502`。
- 上游的 Catalog 资源和发布资源不被代理。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。NuGet 特有的部分:

- **写法:** 规则写出软件包 id(按小写匹配)和规范化后的版本(`1.0` 即 `1.0.0`)。
- **时间来源:** 注册条目的 `published` 时间。未列出的软件包写的是 1900 年,这不是日期,所以它们不会被扣留。上游已列出但尚未登记的版本视为新版本，版本列表和文件都如此。没有该软件包登记信息的源不提供日期，因此不扣留任何版本。
- **隐藏版本:** 它会从注册索引、其分页和平面容器的版本列表中移除。它的注册叶返回 `404`。
- **文件:** 它的 `.nupkg` 和 `.nuspec` 返回 `403`。在最小发布时长之下,已缓存的会继续提供。策展也会阻止已缓存的文件。
- **没有剩余版本:** 该软件包返回 `404`。
- **上游未内联的页** 原样提供,并在获取时施加门禁。
- **平面容器版本列表:** 它没有时间,所以用软件包注册中的日期来筛选它。注册尚未列出的版本会被当作过新。如果该源只提供 semver 1 注册,或没有注册,该列表不筛选。
- **搜索和自动补全** 不筛选,可能仍会写出被隐藏的版本。它的文件会被拒绝。
- **新鲜度:** 这些文档的 `ETag` 随阈值变化,且每 5 分钟变化一次,所以已存放足够久的版本会出现,而不会得到陈旧的 `304`。

## 组合

组合仓库有托管成员和 NuGet 代理成员。它使用与托管源相同的源 URL,并且是只读的。

- 服务索引是组合仓库自己的,带有注册和平面容器,但没有搜索。`/v3/query` 和 `/v3/autocomplete` 返回 `404`。
- 版本列表跨成员合并。
- 注册按版本合并进 64 条的内联页。对于多个成员都持有的版本,成员顺序中第一个成员胜出。
- 成员未内联的页会向它获取。无法完整交付其注册的成员会被略过。
- 注册叶、页、`.nupkg` 和 `.nuspec` 来自第一个拥有它们的成员。每个 URL 都指向组合仓库。
- 托管成员先赢得软件包 id,见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 代理成员的门禁通过组合仓库生效。隐藏文件返回 `403`,组合仓库不会去尝试下一个成员。
- 其他成员有贡献时,失败的成员会被忽略。没有贡献者时,组合仓库返回 `404`;若有成员失败则返回 `502`。略过了失败成员的合并结果会带 `Cache-Control: no-store` 且没有 `ETag`。

## 限制与行为

- 软件包大小至多 100 MiB。超出配额的返回 `507`。
- 注册文档带有 `ETag`,并用 `If-None-Match` 重新校验。
- NuGet 没有仓库签名。GPG 签名只覆盖 Debian 和 RPM([签名](../security/signing.md))。

## 排错

| 症状 | 原因 | 修复 |
|---|---|---|
| 推送时 `400 invalid package` | 没有单个根级 `.nuspec`,`id` 或 `version` 不合法 | 修正 nuspec |
| `409 package version already exists` | 该 id 和规范化版本已存在 | 提升版本,或删除旧版本 |
| 推送时 `405` | 仓库是代理或组合 | 推送到托管仓库 |
| 推送时 `401` | 源没有凭据 | 用 `--username` 和 `--password <TOKEN>` 添加源 |
| NuGet 拒绝 `http://` 源 | 不安全源被关闭 | 设置 `allowInsecureConnections="true"` |
| 通过代理获取软件包时 `502` | 下载与其哈希不匹配 | 重试,然后检查上游 |
| `.nupkg` 返回 `403` | 最小发布时长或策展扣留了它 | 见[最小发布时长与策展](#最小发布时长与策展) |
| 从组合仓库还原找不到搜索 | 组合仓库没有搜索 | 搜索某个成员仓库 |
