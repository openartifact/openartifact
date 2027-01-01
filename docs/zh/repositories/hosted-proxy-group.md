<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: d1436bc56035e2f8ade1da6ee563a8581156aad0f303e6e6befba292a8e40ab8 -->

# 托管、代理与组合仓库

> 简体中文 · [English](../../repositories/hosted-proxy-group.md)

每个仓库都有一个格式和一个类型(`repo_type`)。本页用来创建仓库,并说明它们的行为。

- `hosted`(默认)存储你发布的软件包。
- `proxy` 镜像一个上游仓库,并缓存客户端获取的内容。
- `group` 把同一格式的托管仓库和代理仓库合并到单个 URL 之后。

代理仓库和组合仓库使用与托管仓库相同的客户端 URL。

## 我需要看哪一节?

- 创建仓库:[创建仓库](#创建仓库)。
- 镜像公共仓库:[代理仓库](#代理仓库)。
- 隐藏刚发布的版本:[最短发布时长](#最短发布时长)。
- 阻止或允许软件包:[软件包策展](#软件包策展)。
- 把仓库合并到单个 URL 之后:[组合仓库](#组合仓库)。
- 让仓库无需令牌即可读取:[公开仓库与 RBAC](#公开仓库与-rbac)。
- 各格式特有的行为(URL、上传、代理与组合细节):[格式矩阵](../formats/README.md#格式矩阵)里你所用格式的页面。

## 类型与格式支持

除 gitlfs 外,每种格式都能做代理;除 cocoapods、gitlfs、homebrew 和 p2 外,每种格式都能做组合;除 cocoapods、homebrew、huggingface 和 p2 外,每种格式都能做托管(托管的 cocoapods、homebrew、huggingface 或 p2 仓库,组合的 cocoapods、homebrew 或 p2 仓库,以及代理或组合的 gitlfs 仓库,都以 `400 validation_failed` 拒绝)。代理仓库是只读的:上传和删除返回 `405`。组合仓库同样如此,除非设置了[部署目标](#通过组合仓库发布部署目标):此时发往组合仓库的发布会存进那个托管成员(删除仍返回 `405`)。

代理需要一个 `upstream_url`;raw 代理也可以改为使用[多个上游](#一个-raw-代理中的多个上游)。下列格式有默认值,可以省略:

| 格式 | 默认上游 |
|---|---|
| ansible | `https://galaxy.ansible.com` |
| cargo | `https://index.crates.io` |
| cocoapods | `https://cdn.cocoapods.org` |
| composer | `https://repo.packagist.org` |
| conan | `https://center2.conan.io` |
| cran | `https://cloud.r-project.org` |
| docker | `https://registry-1.docker.io` |
| go | `https://proxy.golang.org` |
| homebrew | `https://formulae.brew.sh` |
| huggingface | `https://huggingface.co` |
| nix | `https://cache.nixos.org` |
| pub | `https://pub.dev` |
| nuget | `https://api.nuget.org/v3/index.json` |
| pacman | `https://geo.mirror.pkgbuild.com` |
| pypi | `https://pypi.org/simple` |
| rubygems | `https://rubygems.org` |
| terraform | `https://registry.terraform.io` |

其他所有格式都需要显式给出 `upstream_url`(raw:或 `upstream_urls`)。conda 代理接收 channel URL,例如 `https://conda.anaconda.org/conda-forge`。

## 创建仓库

创建、更新和删除仓库需要管理员主体(否则返回 `403 forbidden`)。

名称匹配 `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`(首字符是字母或数字,所以点只能出现在它之后;仓库可以按它代理的上游仓库命名,例如 `ghcr.io`;已有仓库保留其名称),且不能是 `new`、`settings`、`trash`、`ivy`、`maven`、`raw`、`sbt` 之一(不区分大小写;`400 validation_failed`)。

- `new`、`settings` 和 `trash` 与 `/repos/` 下的 Web UI 页面冲突。
- `ivy`、`maven`、`raw` 和 `sbt` 与 `/repos/<format>/{name}/...` URL 前缀冲突。
- 早先在这些名称之一下创建的仓库仍能通过 API 和 CLI 正常工作,但某些 Web 页面和原生 URL 可能无法加载。要修复,请换一个名称创建仓库并复制内容(`oa import` 或原生客户端)。

```sh
# Hosted (repo_type defaults to "hosted")
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"releases","format":"maven","description":"Release builds","public":false}'

# Proxy
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-central","format":"maven","repo_type":"proxy",
       "upstream_url":"https://repo.maven.apache.org/maven2",
       "upstream_username":"","upstream_password":"",
       "cache_ttl_seconds":3600,"negative_cache_ttl_seconds":60,"max_stale_seconds":604800}'

# Group: ordered members, first has priority
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-all","format":"maven","repo_type":"group",
       "member_repos":["releases","maven-central"]}'
```

| 字段 | 适用于 | 含义 |
|---|---|---|
| `name`、`format`、`description`、`public` | 全部 | `public` 授予匿名读([见下文](#公开仓库与-rbac))。 |
| `repo_type` | 全部 | `hosted`(默认)、`proxy`、`group`。其他任何值:`400`。 |
| `upstream_url` | proxy | 纯 `http(s)` 基础地址。除非该格式有[默认上游](#类型与格式支持)或设置了 `upstream_urls`,否则必填。 |
| `upstream_urls` | raw proxy | 用多个上游代替单个 `upstream_url`([多个上游](#一个-raw-代理中的多个上游))。其他仓库返回 `400`。 |
| `upstream_username`、`upstream_password` | proxy | 发往上游的 HTTP Basic 凭据(对 docker:发给上游仓库的令牌服务)。加密存储,从不返回。 |
| `cache_ttl_seconds` | proxy | 默认 3600(1 h),最大 2592000(30 d)。 |
| `negative_cache_ttl_seconds` | proxy | 默认 60,最大 86400(1 d)。 |
| `max_stale_seconds` | proxy | 默认 604800(7 d),最大 31536000(365 d),`0` 关闭继续提供陈旧副本。 |
| `min_age_hours` | proxy | 默认 `0`(关闭),最大 87600(10 y)。见[最短发布时长](#最短发布时长)。 |
| `curation_mode` | proxy | `off`(默认)、`denylist` 或 `allowlist`;[策展规则](#软件包策展)只在后两者下生效。其他任何值:`400`。 |
| `retain_cached_files` | raw proxy | 默认 `false`。为 `true` 时,代理已缓存的每个文件都永久保留([保留文件](#保留文件))。对其他任何仓库都是 `400`。 |
| `cache_max_age_days`、`cache_max_idle_days` | proxy | 默认 `null`(关闭),取值 1 到 36500。删除缓存文件([缓存保留期](#缓存保留期))。对其他任何仓库,或与 `retain_cached_files` 同时使用,都是 `400`。 |
| `skip_metadata_only_findings` | proxy | 默认 `false`。为 `true` 时,对代理只缓存了元数据文件的版本不记录漏洞发现项([仅元数据的版本](../security/findings.md#仅元数据的版本与缓存来源))。对 hosted 或 group 仓库是 `400`。 |
| `member_repos` | group | 按优先级排列的成员仓库名,最多 200 个。 |
| `deploy_target` | group | 一个托管成员的名称(因此与该组合仓库同格式,且属于 `member_repos`),由它承接发往组合仓库的发布。缺失或 `""`:没有,组合仓库只读。更新时,`""` 会清除它,缺失则保持不变。对代理、非成员、组合仓库、不支持该功能的格式或非组合仓库都是 `400 validation_failed`。见[通过组合仓库发布](#通过组合仓库发布部署目标)。 |
| `trash_retention_days` | 全部 | 已删除条目在[回收站](../operations/trash.md)中保留的天数。整数 `>= 0`,或 `null`/省略表示服务端默认值(`OPENARTIFACT_TRASH_RETENTION`,7);`0` 立即永久删除。负数返回 `400`。 |
| `immutable_releases` | 全部 | 默认 `false`。为 `true` 时,删除或覆盖已发布的版本返回 `409`,除非管理员传入 `?force=true`([按格式](../operations/trash.md#不可变发布))。 |
| `merge_proxy_versions` | group | 默认 `false`:对于某个可读托管成员持有的软件包名,组合仓库隐藏代理成员在该名称下提供的内容(托管成员优先,见[托管成员优先](#托管成员优先获得软件包名称))。为 `true` 时把代理版本与托管版本合并。仅全局管理员:被委派的项目维护者发送它会得到 `403`。在其他仓库类型上被忽略或拒绝。 |
| `login_challenge` | group | 默认 `false`。为 `true` 时,匿名请求可能收到 `401` 而不是 `404`([登录质询](#登录质询))。托管或代理仓库返回 `400`。 |
| `sign_packages` | hosted rpm | 默认 `false`。为 `true` 时,新的 RPM 上传用当前激活的 GPG 密钥签名;已有软件包不会重新签名。对其他任何仓库都是 `400`。 |
| `honour_quay_expiry` | hosted docker | 默认 `false`。为 `true` 时,带 `quay.expires-after` 的镜像在那之后被删除([Quay 镜像过期](../formats/docker.md#quay-镜像过期))。对其他任何仓库,或与 `immutable_releases` 同时使用,都是 `400`。 |
| `allow_full_unpublish` | hosted npm | 默认 `false`。为 `true` 时,[任意时间的版本都可以撤回](../formats/npm.md#撤回发布与弃用);`immutable_releases` 仍然优先。其他仓库返回 `400`。 |
| `npm_audit_upstream` | npm proxy | 默认 `false`。为 `true` 时,在服务器没有 npm 公告数据期间,`npm audit` 转发到上游([npm audit](../formats/npm.md#转发到上游))。其他仓库上是 `400`。 |
| `federated` | hosted | 默认 `false`。为 `true` 时,仓库与对等实例复制([联邦](../operations/federation.md))。需要服务端开启 `federation.enabled`、支持联邦的格式以及全局管理员权限;否则 `400`。也可以之后从仓库设置标签页的联邦小节或 `PUT /api/v1/repositories/{name}/federation` 打开。 |

- 对 `cache_ttl_seconds` 和 `negative_cache_ttl_seconds`,`0` 或省略该字段会选择默认值(并不会关闭缓存);负值返回 `400`;超过最大值的会被夹到最大值。对 `max_stale_seconds`,只有省略字段才选择默认值:显式 `0` 表示"从不提供陈旧副本";负数返回 `400`。
- 在其他类型的仓库上给出 `upstream_*`、各 TTL 字段、`min_age_hours`、`curation_mode` 和 `member_repos` 都会返回 `400 validation_failed`;在非 raw 代理上给出 `retain_cached_files: true` 同样如此。已存在的名称返回 `409 conflict`,包括仍在[回收站](../operations/trash.md#仓库)中的仓库名(名称一直保留到该仓库被清除或恢复)。
- 响应中只对代理显示 `upstream_url`、`upstream_username`、三个 TTL 字段、`min_age_hours` 和 `curation_mode`(`retain_cached_files` 总是存在);密码从不包含在内。存储了密码时 `upstream_password_set` 为 `true`,这样客户端无需看到机密就能显示这一点。

用 `PATCH /api/v1/repository/{repo}` 更新(注意是单数 `repository`;仅管理员)。接受的字段:`description`、`public`、`blocked`、`trash_retention_days`、`immutable_releases`、托管 npm 仓库的 `allow_full_unpublish`、上面的代理字段(`upstream_url` 不可清空;更改 `upstream_url`、`upstream_urls`、`upstream_username` 或 `upstream_password` 会丢弃仓库已缓存的上游响应,包括 404,所以不会再提供旧上游的任何内容;带 `retain_cached_files` 的 raw 代理保留其已缓存的文件,只丢弃 404)、组合仓库的 `merge_proxy_versions`(仅全局管理员)、组合仓库的 `login_challenge`,以及组合仓库的 `member_repos`(替换列表;`[]` 清空它,缺失该字段则保持不变)。名称、格式和类型不能更改。被封锁的仓库对代理请求返回 `403`,并作为组合成员被跳过。`GET /api/v1/repository/{repo}` 返回一个仓库;`GET /api/v1/repositories` 列出调用方可以读取的那些。

每种仓库类型在创建和 `PATCH` 时还接受 `presign_downloads`:`true` 把 blob 下载重定向到预签名的对象存储 URL,`false` 始终流式传输,`null` 继承全局的 `storage.presignDownloads`(在 `PATCH` 中省略它表示保持不变)。它只在 S3 和 GCS 存储上有效果;见[预签名 URL](../operations/storage.md#预签名-url)。

组合成员也可以单独管理:

```sh
curl HOST/api/v1/repositories/maven-all/members -H "Authorization: Bearer <TOKEN>"
curl -X PUT HOST/api/v1/repositories/maven-all/members -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"member_repos":["releases","maven-central"]}'
```

每个条目有 `id`、`name`、`format`、`repo_type`、`priority`。`DELETE /api/v1/repository/{repo}` 需要以仓库名确认(`?confirm=<name>` 或 JSON 请求体 `{"confirm":"<name>"}`;没有它则 `400 confirmation_required`),并且在发布捆绑包或晋级仍引用该仓库时返回 `409`(见[发布捆绑包](release-bundles.md))。否则仓库会移入[回收站](../operations/trash.md)并在各处隐藏;当它的保留期到期时(或 `trash_retention_days` 为 0 时立即),清除会移除这些软件包并回收变成孤儿的 blob。

## 代理仓库

代理仓库镜像一个上游仓库。文件在首次请求时获取,只存储一次,列在该仓库下(它出现在软件包列表里,也可以在那里下载),之后从缓存提供。

- 大多数格式逐路径镜像上游路径。
- Cargo、Composer、Conan、Helm、npm、NuGet、PyPI 等会重写元数据,让客户端通过 OpenArtifact 下载。各格式页面会说明这一点。
- 含空段、`.`、`..`、反斜杠、控制字符或结尾 `/` 的路径返回 `404`。
- 发往上游的请求要求 `Accept-Encoding: identity`,所以字节被原样镜像。

各格式特有的代理行为在各格式页面:[Ansible](../formats/ansible.md#代理)、[apk](../formats/apk.md#代理)、[Cargo](../formats/cargo.md#代理)、[CocoaPods](../formats/cocoapods.md#缓存了哪些内容)、[Composer](../formats/composer.md#代理)、[Conan](../formats/conan.md#代理)、[Conda](../formats/conda.md#代理)、[CRAN](../formats/cran.md#代理)、[Debian](../formats/debian.md#代理)、[Docker](../formats/docker.md#代理)、[Go](../formats/go.md#代理)、[Helm](../formats/helm.md#代理)、[Homebrew](../../formats/homebrew.md#what-is-cached)(英文)、[Hugging Face](../formats/huggingface.md#缓存与版本固定)、[Ivy 与 sbt](../formats/ivy-sbt.md#代理)、[Maven](../formats/maven.md#代理)、[Nix](../formats/nix.md#代理)、[npm](../formats/npm.md#代理)、[NuGet](../formats/nuget.md#代理)、[Eclipse p2](../formats/p2.md#代理会重写什么)、[pacman](../formats/pacman.md#代理)、[Pub](../formats/pub.md#代理)、[PyPI](../formats/pypi.md#代理)、[raw](../formats/raw.md#代理)、[RPM](../formats/rpm.md#代理)、[RubyGems](../formats/rubygems.md#代理)和 [Terraform](../formats/terraform.md#代理仓库)。

### 在 Web UI 里编辑代理设置

代理的仓库页面显示它的上游、缓存 TTL、继续提供陈旧副本的窗口、最短发布时长和封锁状态,而**编辑代理设置**会把它们作为表单打开,供全局管理员或该仓库所属项目的维护者使用。表单只发送一次 `PATCH`,且只带改动过的字段:

- 空的 TTL 会发送服务端默认值(`cache_ttl_seconds` 3600,`negative_cache_ttl_seconds` 60);空的继续提供陈旧副本窗口发送默认的 7 天,而显式 `0` 从不提供陈旧副本。时长以易读单位显示在输入框旁边。
- 上游密码只写、从不显示。**保留**维持已存储的那个,**替换**设置一个新的,**移除**清除它。更改上游主机、端口、方案或用户名会在服务端移除已存储的密码,所以表单会说明这一点并提供**替换**。
- 只有全局管理员能更改 `blocked`;维护者看到该开关被禁用。
- 值在浏览器里按服务端范围检查,服务端对某个字段报告校验错误时会显示在该字段下方。

尚未缓存任何内容的代理不显示空列表,而是显示该仓库的客户端命令,并说明首次请求会从它的上游获取并缓存结果。

#### 封锁仓库

`blocked: true` 以 `403` 拒绝对仓库内容的一切读写:经由软件包协议、Web UI 的上传和下载、联邦以及晋级。它适用于托管、代理和组合仓库。设置、软件包列表和删除仍然可用。

## 缓存 TTL

已缓存的文件要么不可变,要么可变。

- **不可变**文件只获取一次,从不重新校验。即使上游宕机也会提供它。
- **可变**文件在 `cache_ttl_seconds` 内提供,之后重新获取。
- 已缓存文件的 blob 在存储中缺失时,会重新获取该文件。如果存储无法应答(超时或故障),请求以 `503` 和 `Retry-After` 失败;已缓存的文件会保留,存储恢复后再次提供。
- 上游的 `404` 或 `410` 会按 `negative_cache_ttl_seconds` 缓存,并丢弃该文件的任何已缓存副本。它从不以陈旧形式提供。带 [`retain_cached_files`](#保留文件)的 raw 代理是例外:它保留其已缓存的文件。

哪些文件不可变取决于格式:

| 格式 | 可变(按 `cache_ttl_seconds` 缓存) | 缓存后不可变 |
|---|---|---|
| apk | `APKINDEX.tar.gz` | 与上游索引匹配的 `.apk` 文件 |
| cargo | 索引文件 | crate 文件 |
| conan | `latest`、revision 列表、未固定的文件列表 | 某个已发布 revision 的文件 |
| deb | `dists/` 元数据;`pool/` 之外的 `.deb` 和 `.udeb` | `pool/` 之下的 `.deb` 和 `.udeb` |
| go | `@v/list`、`@latest`、分支查询的 `.info` | 规范版本的 `.info`、`.mod`、`.zip` |
| helm | `index.yaml`、`.prov` | chart 归档 |
| homebrew | `api/....json`、按版本请求的 manifest | bottle 和按 digest 请求的 manifest |
| ivy、sbt | `-SNAPSHOT` 文件和元数据 | 通过其已发布校验和的发布文件 |
| maven | `maven-metadata.xml`、`archetype-catalog.xml`、`-SNAPSHOT` 文件 | 已发布的制品及其校验和与签名文件 |
| npm | packument | tarball |
| nuget | 元数据 | `.nupkg` 和 `.nuspec` |
| pypi | simple index 和项目页面 | 发行文件及其 `.metadata` |
| rpm | `repodata/`;`Packages/` 之外的 `.rpm` | `Packages/` 之下的 `.rpm` |
| terraform | 发现、版本列表、提供方文档、`SHA256SUMS`、模块归档 | 提供方 zip,按上游校验和检查 |
| raw | 全部,除非打开了 [`retain_cached_files`](#保留文件) | 按名称没有;打开 `retain_cached_files` 后是每个已缓存文件 |

细节和例外在各格式页面。三条规则适用于每种格式:

- 上游不发布摘要的文件按 `cache_ttl_seconds` 缓存,而不是不可变。它过期后会重新获取并再次检查。例如:索引里没有 sha256 的 PyPI 文件、既没有 `dist.integrity` 也没有 `dist.shasum` 的 npm tarball、没有 `digest` 的 Helm chart、没有 `packageHash` 的 NuGet `.nupkg`,以及校验和数据库未记录的 Go 文件。
- Debian、Maven 和 RPM 文件不按摘要检查。只有当布局保证文件名永不重用时它们才是不可变的。
- 对二进制路径返回带 HTML `Content-Type` 的 `200`(强制门户或防火墙页面)会以 `502` 拒绝且不缓存。这覆盖 Maven 的 `.jar`、`.pom`、`.zip`、`.war`、`.ear`、`.aar`、`.module` 和 `.gz` 文件、`.deb`/`.udeb` 文件以及 `.rpm` 文件。

### 上游故障与继续提供陈旧副本

除 404/410 外的任何上游故障都会以 `502` 和一条通用消息应答且不缓存任何内容,下文所述除外:401/403、超时、重定向到不允许的地址、超过 4 GiB 的文件、429(速率限制)或 5xx。

当已过期的条目因上游不可达(包括无法解析的主机名)、超时(响应头 30 s)、应答 5xx 或 429(速率限制,就像 Maven Central 对繁忙的 CI 地址那样)或传输中断而无法重新校验时,已缓存的副本会以 `200` 和 `Warning: 110 - "Response is Stale"` 提供,并记录一条警告。2 秒内没有空出下载名额时也是如此。这只在条目过期后最多 `max_stale_seconds` 内成立;为 `0` 时客户端得到 `502`。成功重新获取会替换该条目。来自上游的 401/403 不被视为故障,仍返回 `502`。代理因请求会通过明文 `http` 携带凭据而拒绝发送的请求,视为故障(见[上游地址与凭据](#上游地址与凭据))。

代理缓存 worker 每 5 分钟运行一次,删除过期超过一小时的条目。已缓存的文件还会为仓库的 `max_stale_seconds` 保留,所以更大的值用磁盘换可用性。之后会删除没有其他缓存条目引用的 blob。同一 worker 每小时应用一次[缓存保留期](#缓存保留期)。带 [`retain_cached_files`](#保留文件)的 raw 代理的文件从不删除。

### 保留文件

raw 代理默认把每个文件都视为可变:它在 `cache_ttl_seconds` 后重新获取,在上游应答 `404` 或 `410` 时被丢弃,并在 `max_stale_seconds` 过后由缓存 worker 删除。这对接管旧文件而客户端仍需要它们的上游来说是错的,例如移走旧发行版的发行服务器。

在 raw 代理上把 `retain_cached_files` 设为 `true`,让每个已缓存的文件永久保留:

- 已在缓存中的文件无需联系上游即可提供,无论其过期时间如何。`cache_ttl_seconds` 和 `max_stale_seconds` 设置对它不再适用。
- 上游的 `404` 或 `410` 无法移除它,因为不会询问上游。
- 代理缓存 worker 从不删除它,更改 `upstream_url` 或上游凭据也不会。
- 代理尚未缓存的文件照常获取,未知路径仍按 `negative_cache_ttl_seconds` 负缓存。
- 没有 `Content-Length` 且不是分块的响应会以 `502` 拒绝且不缓存,因为被关闭连接截断的响应体无法与完整的区分开,会永久保留下来。

打开该设置时,它对已缓存的文件生效。关闭它会把每个文件交回正常的 TTL、继续提供陈旧副本和淘汰规则;那一刻不会删除任何东西。保留文件会占用空间,直到仓库被删除或该设置被关闭,所以要按此规划存储容量。管理员仍可以[移除单个缓存文件](#移除缓存文件)。

### 缓存保留期

过期时间只决定可变文件何时重新获取;已缓存的发布文件在代理存在期间会一直保留。代理有两个默认关闭的设置可以删除它:

- `cache_max_age_days`:文件首次缓存指定天数后删除。在记录该时间之前缓存的文件,从其缓存条目创建时起算。
- `cache_max_idle_days`:指定天数内没有被下载的文件会被删除。没有下载记录的文件从缓存时起算。下载记录最多每小时更新一次,所以正在使用的文件不会被删除。

任一规则满足即删除。代理缓存 worker 每小时应用一次。被删除的文件会在下次请求时从上游重新获取,因此当上游不可用或上游已移除该文件时将无法提供。可以用 `POST` 或 `PATCH`(`null` 关闭某一项)、仓库设置(保留期部分)、声明式配置或 `oa` 设置:

```sh
oa repo update npm-proxy --cache-max-idle-days 90
oa repo cache preview npm-proxy --max-idle-days 90
```

预览(`POST /api/v1/repositories/{name}/proxy-cache/retention/dry-run`)统计现在会被删除的文件数和字节数,不做任何更改。请求中不带天数时使用已保存的设置。字节数是缓存条目的大小:仍被其他内容引用的 blob 会保留,所以实际释放的存储可能更少。

以下仅为起始建议而非实测值:软件包代理(npm、Maven、PyPI 等)设为 90 天无下载;Docker 镜像和大型 raw 文件重新获取代价高,可设得更长或不启用。

保留期不会删除:

- 在缓存条目本身记录了[隔离](../security/scanning.md)的文件,因为重新获取会解除隔离。当缓存的字节不得不丢弃时(上游设置改变,或已存储的 blob 丢失),该条目保留,重新获取的文件仍处于隔离状态。
- Nix 代理用来校验重新获取的归档所需的旁路记录。
- 未作为仓库文件存储的缓存索引和元数据。它们仍可能列出已移除的版本。

带 [`retain_cached_files`](#保留文件) 的 raw 代理不接受这两个设置。

### 移除缓存文件

仓库管理员可以在 Web 界面的软件包页面、通过 API 或 `oa` 移除一个缓存文件,或某个软件包版本的全部缓存文件:

```sh
oa repo cache rm npm-proxy <file-id>
oa repo cache rm npm-proxy --package left-pad --version 1.3.0
```

对应的 API 是 `DELETE /api/v1/repositories/{name}/proxy-cache/{id}`(`id` 与软件包列表中的一致)和 `DELETE /api/v1/repositories/{name}/proxy-cache?package=<name>&version=<version>`。两者都会写入审计日志。下次请求会从上游重新获取文件。

- 在缓存条目上被隔离的文件返回 `409`。请先解除隔离。
- 仅当文件路径中包含版本号时才能按版本移除。Docker、Hugging Face、Nix 和 raw 代理请逐个移除文件。

### 一个 raw 代理中的多个上游

一个 raw 代理可以代理多台服务器。用 `upstream_urls` 代替 `upstream_url`;请求路径的第一段就是上游的主机名:

```json
{
  "name": "sources",
  "format": "raw",
  "repo_type": "proxy",
  "retain_cached_files": true,
  "upstream_urls": ["https://nginx.org", "https://github.com"]
}
```

`https://nginx.org/download/nginx-1.28.0.tar.gz` 通过 `/repos/raw/sources/nginx.org/download/nginx-1.28.0.tar.gz` 提供。

- 每一项是协议加主机名,非默认端口时带上端口。带路径、查询串或凭据返回 `400`,同一主机出现两次也是如此。含非 ASCII 字母的主机名要写成 `xn--` 形式。最多 256 项。
- 不在列表中的主机返回 `404`,并且不会有任何请求发出服务器。例外是已经由 [`retain_cached_files`](#保留文件) 保留的文件:它仍然可以获取。
- 不能设置 `upstream_username` 和 `upstream_password`,因为它们会被发送给每一个上游。
- 设置 `upstream_urls` 会替换 `upstream_url`,反之亦然。
- 列表的顺序没有意义;存储时会排序。更改列表(包括添加主机)会像任何[上游变更](#创建仓库)一样清空缓存。由 [`retain_cached_files`](#保留文件) 保留的文件会保留下来,包括你移除的主机的文件。

### 最短发布时长

`min_age_hours` 隐藏上游最近发布的版本,这样刚发布(可能恶意)的发行版不会被立即取用。上游发布时间距现在不足 `min_age_hours` 的版本有两个后果:

- 它从代理渲染的元数据里被丢弃,"latest" 之类的指针移到剩下的最新版本;所有版本都太新的软件包表现得像没有版本的软件包;
- 它的文件在下载时以 `403` 拒绝,原因写在响应体里(见[被阻止的下载](#被阻止的下载))。

上游未说明发布时间的版本不会被隐藏。已在缓存中的文件继续提供。版本一旦足够旧就会自动可见(渲染出的文档最多每几分钟重新校验一次)。包含该代理的组合仓库继承这个过滤器。

该闸门适用于上游元数据为每个版本标注日期的格式:npm、pypi、composer、helm、nuget、rubygems、go、cargo、conda、ansible、pub、huggingface(按提交日期;分支或 tag 移到足够旧的最新提交,见 [Hugging Face](../formats/huggingface.md#最小发布时长与策展))。闸门打开时 conda 代理会重建 `repodata.json` 和 `.zst`(`.bz2` 返回 `404`)。其他代理格式(例如 deb、rpm、apk、pacman、maven、docker、nix、terraform、raw、cocoapods、homebrew)忽略该设置,因为它们的上游元数据不为任何版本标注日期。

### 软件包策展

软件包策展让管理员决定代理可以提供哪些上游软件包和版本,而不是镜像上游发布的一切。代理仓库有一个 `curation_mode` 和一组规则:

| `curation_mode` | 效果 |
|---|---|
| `off`(默认) | 规则保留但被忽略;代理提供一切。 |
| `denylist` | 匹配 `block` 规则的版本不可用;其他一切都会提供。`allow` 规则只对[最短发布时长](#最短发布时长)有意义。 |
| `allowlist` | 只有匹配 `allow` 规则的版本可用。没有规则允许的软件包不可用。 |

规则有一个 `action`(`block` 或 `allow`)、一个 `package_pattern`、一个可选的 `version_pattern`(为空匹配每个版本)和一个可选的 `reason`(最多 500 个字符),被拒绝该版本的客户端会看到它。模式是针对不含空格名称的 glob:`*` 匹配任意长度的字符(包括零个、`/` 和 `:`),`?` 恰好一个字符,其他字符匹配自身;匹配区分大小写,恶意模式无法让它变慢。package 模式最多 255 个字符,version 模式最多 128 个;一个仓库最多有 1000 条规则。

规则按下表中的软件包名形式、以及格式向客户端展示的精确版本进行匹配:

| 格式 | 软件包名 | 版本 |
|---|---|---|
| npm | 小写并带 scope:`@scope/name` | 同 packument |
| pypi | 按 PEP 503 规范化:小写,连续的 `-`、`_`、`.` 视为一个 `-` | 该发行版的任意 PEP 440 写法(见下文) |
| composer | `vendor/name`,小写 | Composer 视为该版本的任意写法(见下文) |
| helm | chart 名(`entries` 下的键) | 同索引 |
| nuget | 软件包 id,小写 | 规范化(`1.0` 即 `1.0.0`) |
| rubygems | gem 名 | 不含平台 |
| go | `go.mod` 所显示的模块路径(已解码) | 带上它的 `v`:`v1.2.3` |
| cargo | 小写,`_` 视为 `-` | 同索引所显示 |
| conda | repodata 条目的 `name`,小写 | 该条目的 `version` |
| ansible | `namespace.name`,小写 | 同 Galaxy 所显示 |
| homebrew | `brew` 所显示的 formula 名:`jq`、`openssl@3` | 带上 revision:`3.24.52_1` |
| huggingface | 与 Hub 上一致的仓库 id,小写:`org/model`、`datasets/org/name`、`spaces/org/name` | 完整的提交哈希 |
| cocoapods | 发布时的 pod 名,保留大小写:`Alamofire` | pod 版本:`5.9.1` |
| maven、ivy、sbt | `group:artifact` | 同版本目录所显示 |
| docker | 写在仓库下方的镜像名(`library/alpine`) | 请求的 tag 或 digest |
| conan | recipe 名,小写 | 同引用所显示 |
| cran | 书写时的软件包名(`data.table`) | 同索引所显示(`1.2-3`) |
| deb、rpm、apk、pacman | 文件名中的软件包名 | 文件名所显示的 `version`(rpm、apk 和 pacman 为 `<version>-<release>`) |

PyPI 版本有很多写法:pip 把 `2.0`、`2.0.0`、`2.0.0.0`、`02.0.0` 和 `v2.0.0` 读作同一个版本,文件名可能用其中任意一种,而 `==2.0.0` 也会选中 `2.0.0+cpu` 这样的本地构建。因此 PyPI 规则既按 PEP 440 规范形式、也按书写形式匹配版本,且忽略大小写:

- 普通的版本模式(没有 `*` 或 `?`)匹配该发行版的每一种写法及其本地构建:`2.0.0` 也会扣住 `requests-2.0-py3-none-any.whl` 和 `requests-2.0.0+cpu-cp312-…whl`。`2.0.0+cpu` 只扣住那个本地构建。为单个发行版写规则就按这种方式。
- glob 会按书写形式以及其规范形式匹配,规范形式会去掉末尾的零(`2.0.0` 即 `2`)。所以 `2.0.*` 匹配 `2.0.0`、`2.0.5` 和 `2.0.0.post1`,但不匹配文件书写为 `2.0`(规范形式 `2`)的发行版:要用 glob 也覆盖 `2.0` 发行版,请再加上普通规则 `2.0`。

Composer 版本同样有很多写法:Composer 把 `1.1.0`、`v1.1.0`、`V1.1.0`、`1.1`、`1.1.0.0` 和 `1.1.0+build1` 读作同一个版本(规范化为 `1.1.0.0`),把 `1.1.0-rc1` 读作 `1.1.0-RC1`,把 `master` 读作 `dev-master`。因此 Composer 规则既按规范化形式、也按书写形式匹配版本,且忽略大小写:

- 普通版本模式(不含 `*` 或 `?`)匹配该版本的每一种写法:`1.1.0` 也会挡住 `v1.1.0`、`1.1` 和 `1.1.0+build1`,`v1.1` 表示同一条规则。针对单个版本的规则请这样写。
- 通配模式既与书写的版本匹配,也与其规范化形式匹配,所以 `1.1.*` 匹配 `1.1.0`、`v1.1.5` 和 `1.1`(规范化为 `1.1.0.0`),但不匹配 `1.10.0`。

规则如何应用:

- `block` 规则胜过 `allow` 规则:同时匹配两者的版本不可用。
- 匹配的 `allow` 规则(在 `denylist` 或 `allowlist` 模式下)还使该版本免于[最短发布时长](#最短发布时长),所以管理员审核过的版本会立即提供。
- terraform 或 nix 代理无法启用策展:此类仓库上 `curation_mode` 不为 `off` 会返回 `400 validation_failed`,因为没有任何东西会强制执行这些规则。
- `curation_mode` 为 `off` 时任何规则都没有效果,所以可以先准备好规则列表,之后再打开。
- 不可用的版本从代理渲染的元数据里被丢弃(其他版本保留,"latest" 之类的指针移到剩下的最新版本;剩下没有版本的软件包表现得像没有版本的软件包,`404`),它的文件以 `403` 拒绝,原因写在响应体里。拒绝对已在缓存中的文件同样成立,所以某文件被缓存后新增的规则会立即生效。渲染出的文档在模式或规则变化时会改变其 `ETag`。
- 对于上游不再列出的已缓存文件,npm 或 Helm 代理同样会判定,依据是缓存时记录的发行版本。如果文件由尚未记录发行版本的 OpenArtifact 版本缓存,只要有规则可能隐藏该软件包的任何版本,就会拒绝它。
- 策展从不需要发布日期:不会仅为应用某条规则而向上游获取任何内容。
- 包含该代理的组合仓库通过该成员继承这些规则:组合仓库提供其代理成员提供的内容。
- 某个仓库的规则会按 `DB_AUTH_CACHE_TTL_MS` 缓存(默认 2000 ms):通过同一服务端实例做出的更改立即生效,通过另一个副本做出的会在该时间内生效。如果规则无法读取,请求以 `500` 失败;它绝不会不经过闸门就被提供。
- 规则表是[恢复日志](../operations/disaster-recovery.md)的一部分,所以重建的实例不会再次提供曾被阻止的内容。

覆盖范围因格式而异:

| 格式 | 元数据 | 下载 |
|---|---|---|
| npm、pypi、composer、helm、nuget、rubygems、go、cargo、conda、ansible、pub、maven | 被阻止的版本不出现在代理渲染的内容里 | `403`,已缓存文件同样 |
| ivy、sbt、deb、rpm、apk、pacman、conan | 按上游的样子提供:客户端仍可能列出被阻止的软件包 | `403`,已缓存文件同样 |
| docker | tag 列表透传 | manifest:`403 DENIED`;按 digest 寻址的 blob 不受闸门限制 |
| homebrew | 索引已签名,原样提供 | `403`,已缓存文件同样 |
| huggingface | 被阻止的 revision 返回 `403` | `403` |
| cocoapods | 被阻止的版本不出现在 shard 里;podspec 返回 `403` | `403`,已缓存文件同样 |
| terraform、raw、nix | 不覆盖:规则没有效果 | 不覆盖 |

各格式页面会说明哪些内容受闸门限制以及其名称如何书写,例如 [npm](../formats/npm.md#最小发布时长与策展)和 [PyPI](../formats/pypi.md#最小发布时长与策展)。

用 REST API 管理策展。设置模式需要与任何仓库更新相同的权限(`PATCH /api/v1/repository/{repo}` 仅管理员);规则端点需要全局管理员或该仓库所属项目中的维护者或所有者角色,且对不是代理的仓库返回 `400`:

```sh
# mode: off, denylist or allowlist
curl -X PATCH HOST/api/v1/repository/npm-proxy -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"curation_mode":"denylist"}'

# add a rule; 201 with the rule, including its id
curl -X POST HOST/api/v1/repositories/npm-proxy/curation-rules -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"action":"block","package_pattern":"left-pad","version_pattern":"1.*","reason":"malware"}'

curl HOST/api/v1/repositories/npm-proxy/curation-rules -H "Authorization: Bearer <TOKEN>"
curl -X PATCH HOST/api/v1/repositories/npm-proxy/curation-rules/<ID> -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"reason":"confirmed malware"}'
curl -X DELETE HOST/api/v1/repositories/npm-proxy/curation-rules/<ID> -H "Authorization: Bearer <TOKEN>"
```

该列表按创建顺序返回 `{"rules":[...]}`;每条规则有 `id`、`action`、`package_pattern`、`version_pattern`、`reason`、`created_by` 和 `created_at`。`PATCH` 更改 `action`、`package_pattern`、`version_pattern` 和 `reason` 中的任意一个,缺失的字段保持原样。属于另一个仓库的规则 id,或不是 UUID 的,返回 `404`;无效的 action 或模式返回 `400 validation_failed`;第 1001 条规则返回 `409 conflict`。每次更改都写入[审计日志](../operations/monitoring.md#审计日志),事件为 `curation.rule_created`、`curation.rule_updated` 或 `curation.rule_deleted`(模式变化是一个 `repository.updated` 事件,标出旧模式和新模式)。这两项设置也可以放在[声明式](../integrations/declarative.md)`Repository` 清单里,作为 `curation_mode` 和 `curation_rules`。

要看某个版本为何被或不被提供,问该仓库:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/availability?package=left-pad&version=1.3.0' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "available": false,
  "reasons": [{"source": "curation", "detail": "blocked by repository curation: malware", "rule_id": "..."}],
  "min_age": "off"
}
```

它需要对仓库的读权限。每个 reason 有一个 `source`(`curation`、`min_age`、`quarantine`、`license_policy` 或 `repository_blocked`)和一个 `detail`;`min_age` reason 带有 `until`,`curation` reason 带有阻止该版本的 `rule_id`(允许列表只是未列出它时为无)。对代理,回答覆盖封锁标志、规则和最短发布时长。发布时间从已缓存的元数据读取,从不获取,并报告为 `published_at`;`min_age` 为 `off`(没有最短发布时长)、`checked` 或 `unknown`(仓库有最短发布时长,但已缓存的元数据未给该版本标注日期,所以无法检查)。对托管仓库,它覆盖已存储版本的封锁标志以及隔离和许可证策略的扣留,适用于存储在通用软件包表中的格式(扫描结果通过该版本的文件匹配)。组合仓库没有自己的判定,返回 `400`:问它的某个成员,或使用下面的批量形式。

### 一次检查多个版本

要检查整个 lockfile,或你即将添加的依赖,可以 `POST` 最多 1000 个软件包版本。这在组合仓库上同样可行:把它指向你的包管理器使用的 URL。

```sh
curl -X POST HOST/api/v1/repositories/php/availability -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"packages":[{"package":"guzzlehttp/guzzle","version":"7.8.1"},{"package":"guzzlehttp/guzzle","version":"6.5.8"}]}'
```

```json
{
  "repository": "php",
  "results": [
    {"package": "guzzlehttp/guzzle", "version": "7.8.1", "status": "available", "repository": "php-proxy",
     "available": true, "reasons": [], "min_age": "off", "published_at": "2023-12-03T20:35:24Z"},
    {"package": "guzzlehttp/guzzle", "version": "6.5.8", "status": "held", "repository": "php-proxy",
     "available": false, "reasons": [{"source": "curation", "detail": "blocked by repository curation: EOL, use 7.x", "rule_id": "..."}],
     "min_age": "off", "published_at": "2022-06-20T22:16:07Z"}
  ]
}
```

每个条目按请求顺序有一条结果,带单个回答的字段,外加:

- `status`:`available`;`held`(见 `reasons`);`not_found`(托管仓库未存储该版本,代理的已缓存元数据未列出它,或该代理的上游对软件包返回了 `404` 或 `410` 且代理仍记着);或 `unknown`(代理未缓存该软件包的元数据且没有此类回答,或其格式不列出任何版本,所以无法判断它是否有该版本;安装或获取该软件包一次即可填上缓存)。
- `repository`:做出判定的仓库。对组合仓库,这是做出判定的成员,或没有任何成员有该版本时的组合仓库本身。

组合仓库按其提供服务的方式作答:

1. 被封锁的组合仓库拒绝一切。
2. 嵌套的组合仓库、其他格式的成员、被封锁的成员以及你无法读取的成员都会被跳过。被封锁的托管成员仍然不让代理成员提供它的名称。
3. 除非设置了 `merge_proxy_versions`,某个剩余托管成员持有的软件包只由托管成员判定(见[组合仓库](#组合仓库))。
4. 否则按顺序第一个拥有该版本的成员做出判定,即使它扣住该版本也是如此:该成员的拒绝会到达客户端,不会再试后面的成员。
5. 上游对软件包返回 `404` 或 `410` 的代理成员没有它的任何版本,会被跳过。
6. 否则无法判断的代理成员会让回答为 `unknown`。

该检查从不询问上游。代理只有在客户端(或 `oa check --fetch`)通过它请求该软件包的元数据并得到回答时,才得知其上游缺少某个软件包:代理会在 `negative_cache_ttl_seconds` 内记住 `404` 或 `410`(见[缓存 TTL](#缓存-ttl)),在这段时间里该软件包为 `not_found`。之后,或者对于没有自己的每软件包元数据的格式(Debian 之类),该软件包又变成 `unknown`。无法到达的上游永远不会被记住,所以它绝不会让某个软件包变成 `not_found`。

对 Maven,软件包名写作 `group:artifact`,例如 `org.apache.commons:commons-lang3`。代理从缓存的 `group/path/artifact/maven-metadata.xml` 读取版本,所以请先通过仓库请求该文件(`oa check` 不读取任何 Maven 锁文件)。`.pom` 已缓存的版本视为存在,即使该文件没有列出它、未被缓存或得到的回答是 `404`。该文件没有发布时间,所以最短发布时长不适用于 Maven。

#### 漏洞

在请求体里加上 `"vulnerabilities": true`,也会把每个软件包版本与服务端的[本地 OSV 镜像](../security/osv-mirror.md)进行匹配。服务端为此从不请求 api.osv.dev。此时每条结果都会列出影响其版本的安全公告:

```json
{"package": "lodash", "version": "4.17.20", "status": "available", "repository": "npm-proxy", "...": "...",
 "vulnerabilities": [{"id": "GHSA-29mw-wpgm-hmr9", "aliases": ["CVE-2020-28500"], "severity": "MEDIUM",
                      "summary": "Regular Expression Denial of Service (ReDoS) in lodash", "fixed_in": "4.17.21"}]}
```

回答里的 `vulnerabilities` 说明匹配是否发生:

- `checked`:每个版本都匹配过。没有 `vulnerabilities` 的结果表示该版本没有已知的安全公告。
- `unavailable`:镜像已关闭、尚未完成该生态的首次导入,或者不覆盖该格式。它覆盖 cargo、Go、Maven、npm、NuGet、PyPI 和 RubyGems。这些结果没有说明任何漏洞信息:它们没有被匹配过。

版本按你书写的形式进行匹配,无论哪个成员决定它的可用性。安全公告从不会改变 `status`:只有当某次扫描把版本隔离(`quarantine`)时,该版本才会因漏洞被扣留。VEX 决定不会被应用,因为它们记录在已存储的制品上,而你检查的大多数版本并未存储。

策展规则可以在没有缓存的情况下做出判定。某些格式的代理仅凭请求路径就能拒绝被策展的版本(apk、Composer、Conan、Debian、Ivy、Maven、pacman、PyPI、RPM、sbt),无论其上游是否有该版本都会回答 `403`,所以这样的版本在这种代理上即使从未被获取过也是 `held`,在组合仓库里即使后面的成员有它也是如此。其他格式(npm、Helm 等)会先在缓存元数据里找到版本再应用规则;对于它们尚未获取的软件包,回答仍是 `unknown`。

`version_pattern` 是按你发送的版本来匹配的,而这些代理则是按文件名里书写的版本来匹配。当规则带有版本模式时,请用那种形式发送版本:Debian 和 RPM 的文件名会省略 epoch(`2.0-1`,而不是 `1:2.0-1`),RPM 和 pacman 的版本则包含 release(`2.0-1`)。PyPI 和 Composer 是例外:它们匹配该版本的任意写法(PyPI 按 PEP 440,Composer 按其规范化形式;见上面的策展规则),而单个检查和批量检查按缓存项目页或 p2 文档里书写的版本来判定。

和单个检查一样,它只读取已缓存的元数据,从不请求上游。它需要对仓库的读权限。请求体最大 1 MiB(超过则 `413`);超过 1000 条,或者缺少 `package`、`version`,都是 `400 validation_failed`,docker 仓库也是,因为批量检查不支持它。编码代理可以通过 MCP 工具 `check_dependencies` 使用同样的检查([MCP 服务器](../integrations/mcp.md))。


要把仓库扣留的版本与不存在的版本区分开,可以列出某个软件包被扣留的版本:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/held-back-versions?package=left-pad' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "supported": true,
  "versions": [
    {"version": "1.3.1", "published_at": "2026-10-31T08:00:00Z",
     "reasons": [{"source": "min_age", "detail": "version is younger than the repository's minimum age", "until": "2026-11-01T08:00:00Z"}]},
    {"version": "1.2.0",
     "reasons": [{"source": "curation", "detail": "blocked by repository curation: malware", "rule_id": "..."}]}
  ]
}
```

该列表按新到旧排列,用与下载相同的闸门计算,数据来自已缓存的上游元数据(从不请求上游);所以当该软件包还没有任何内容被缓存,或者该格式无法列出各个版本时,列表为空并带 `"supported": false`。Maven 代理从缓存的 `maven-metadata.xml` 列出版本,没有时间,所以只有策展能扣住它们;只能从已缓存的 `.pom` 得知的版本不在列表中。凡是闸门会过滤的格式也都能列:npm、cargo、composer、helm、rubygems、ansible 和 conda 来自它们的缓存元数据;PyPI 代理只有在其缓存的项目页是 JSON 时才行(HTML 页面不给出上传时间);NuGet 代理针对缓存的 registration 索引里内联的那些页面;Go 代理来自缓存的 `@v/list`,其中从未获取过 `.info` 的版本没有时间(最短发布时长扣不住它,策展仍可以);conda 版本以其最早的 build 作为时间。它需要对仓库的读权限;不是代理的仓库会得到 `400`。Web UI 的软件包页面会在 Versions 标签页里把这些版本置灰显示,并标出 "available in X" 或被阻止的原因。

要列出仓库已知的某个软件包的全部版本(不只是被扣留的),以及哪些已经缓存:

```sh
curl 'HOST/api/v1/repositories/npm-proxy/proxy-versions?package=left-pad' \
  -H "Authorization: Bearer <TOKEN>"
```

```json
{
  "supported": true,
  "cache_known": true,
  "versions": [
    {"version": "1.3.1", "status": "held", "published_at": "2026-10-31T08:00:00Z", "cached": false,
     "reasons": [{"source": "min_age", "detail": "version is younger than the repository's minimum age", "until": "2026-11-01T08:00:00Z"}]},
    {"version": "1.3.0", "status": "available", "published_at": "2026-09-02T10:00:00Z", "cached": true, "reasons": []},
    {"version": "1.2.0", "status": "available", "published_at": "2026-05-12T09:30:00Z", "cached": false, "reasons": []}
  ]
}
```

和扣留列表一样,它只读取缓存(从不请求上游),按新到旧排列,并遵循相同的 `supported` 规则和格式覆盖范围。`status` 为 `available`(客户端可以安装它)或 `held`(闸门阻止客户端获取它;`reasons` 说明原因,可用的版本该字段为空)。当该版本的某个文件已存储在代理缓存中时,`cached` 为 `true`(对 Maven 可能只有 `.pom`,所以安装时仍可能要下载 `.jar`);它从缓存键读取,对 npm、PyPI、cargo、Go、Helm、Maven、NuGet 和 RubyGems 这些缓存键会给出与版本对应的名称。对其他格式,`cache_known` 为 `false`,且每个版本的 `cached` 都为 `false`。代理的软件包页面会展示这份列表,带有可用、已缓存和已扣留徽章,并为每个可安装的版本给出安装命令。

### 被阻止的下载

因仓库策略而拒绝代理下载时,无论格式如何,形式都相同,所以构建工具或 CI 任务能把"故意阻止"与传输故障区分开。状态码是 `403`,响应头 `X-OA-Block-Reason` 指明策略,响应体是 JSON:

```json
{
  "error": "version is younger than the repository's minimum age",
  "code": "BLOCKED_BY_POLICY",
  "policy": "min_age",
  "package": "lodash",
  "version": "4.17.22"
}
```

| `policy` | 拒绝方 |
|---|---|
| `quarantine` | 对制品执行隔离的[漏洞或密钥扫描](../security/scanning.md#隔离) |
| `curation` | [软件包策展](#软件包策展)的阻止规则,或者未列出该版本的允许列表 |
| `min_age` | [最短发布时长](#最短发布时长) |
| `license` | 带有 `block` 动作、扣留该制品的许可证策略 |

- `package` 和 `version` 是该格式使用的坐标(docker 则是镜像和 tag 或 digest)。当被拒绝的文件没有给出这些信息时,例如某些 terraform 文件,它们为空字符串。
- `HEAD` 请求也会带上该响应头,而组合仓库会原样透传成员的拒绝:它不会去试下一个成员。
- **Docker** 保留 registry 的错误响应体,因为 docker 客户端只解析它:`{"errors":[{"code":"DENIED","message":"…","detail":{"code":"BLOCKED_BY_POLICY","policy":"curation","package":"library/alpine","version":"3.19"}}]}`,并带相同的 `X-OA-Block-Reason` 响应头。
- 闸门从渲染出的元数据里隐藏的版本(npm packument、PyPI 页面等)在那里直接不出现;而仍然请求其文件的客户端所得到的则是拒绝。代理软件包的可用性端点会解释每次扣留(见[软件包策展](#软件包策展))。
- 托管仓库对已隔离的制品仍返回 `ARTIFACT_QUARANTINED`。

### 行为说明

- 针对同一条未缓存路径的并发请求共用一次上游获取。客户端在整个文件缓存完成之后才收到第一个字节。
- 缓存命中不会更新 `hit_count` 或 `last_hit_at`:那会给每次下载增加一次数据库写入。
- 已隔离的文件返回 `403`,并带上[阻止原因约定](#被阻止的下载)。

### 上游地址与凭据

`upstream_url` 是不带凭据、查询串或片段的纯 `http(s)` 基础地址。凭据放在 `upstream_username` 和 `upstream_password` 里。PyPI 代理的上游是 simple index:`https://pypi.org`(裸的公共索引 origin)会存成 `https://pypi.org/simple`;其他任何 URL 都按原样保留,所以私有镜像必须包含它的索引路径。

- OpenArtifact 拒绝回环、私有、链路本地和保留地址上的上游。这会在你保存仓库时,以及每次抓取和重定向时检查。
- 仅当上游位于你的内网时才设置 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。云元数据网段(169.254.x)仍会被阻止。
- 除非上游是回环地址,否则凭据需要 `https` 上游。创建带 `upstream_username` 或 `upstream_password` 且 `upstream_url` 为非回环 `http://` 的代理会被以 `400` 拒绝。
- 只有发送了 `upstream_url`、`upstream_username` 或 `upstream_password` 并留下这种组合的更新才会被拒绝。对现有代理的其他修改照常接受。
- `http://127.0.0.1` 或 `http://localhost` 这样的回环上游可以保留凭据,因为凭据不会离开这台机器。和任何回环上游一样,它需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。
- 已经带有凭据且 URL 为非回环 `http://` 的代理从不发送这些凭据:会携带凭据的请求会被拒绝,服务器日志会说明原因。
- 大多数格式在每个上游请求中都发送凭据,因此什么也获取不到。docker 代理仍可拉取 registry 无需登录即提供的内容。
- 对于被拒绝的请求,代理提供未过期的缓存文件,过期文件只按[上游故障与继续提供陈旧副本](#上游故障与继续提供陈旧副本)所述提供,否则返回 `502`。
- 把 URL 改为 `https` 或删除凭据;两种修改都会像任何[上游修改](#创建仓库)一样清空缓存。
- 对于要求令牌的 registry,docker 代理还有一条规则:见[上游认证](../formats/docker.md#上游认证)。
- 只要重定向到另一个 scheme、主机或端口,`Authorization` 头就会被丢弃,所以凭据绝不会跟着重定向走。凭据和令牌绝不会通过明文 `http` 发往非回环地址。
- 在 `PATCH` 里修改 scheme、主机、端口或 `upstream_username` 会清除已存储的 `upstream_password`,除非同一个请求发送新的密码。因此维护者无法把已存储的凭据发到自己控制的主机上。
- 并行的上游下载数量有上限:默认 32 个文件(`OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES`),其中一个仓库最多使用一半。元数据(例如软件包索引和 docker manifest)另有同样数量的名额。更多的请求会等待空出的名额。如果请求的已过期副本可以[以陈旧形式提供](#上游故障与继续提供陈旧副本),它等待 2 秒后就得到该副本。

设置见 [`../../.env.example`](../../../.env.example)。

### 正向代理后面的上游

当你所在网络的唯一出口是 HTTP 正向代理时,设置 `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true`(`workers.proxyUpstreamEnvProxy`),并把常见的代理变量交给服务端:

```sh
OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true
HTTPS_PROXY=http://proxy.corp.example:3128
HTTP_PROXY=http://proxy.corp.example:3128
NO_PROXY=localhost,.corp.example
```

此时代理仓库的每次上游抓取都会对 `http` 上游使用 `HTTP_PROXY`,对 `https` 上游使用 `HTTPS_PROXY`,但 `NO_PROXY` 列出的主机会直接连接。这包括 registry 令牌请求、到 CDN 的重定向以及 Go 校验和数据库中继。这些变量在服务端启动时只读取一次;修改后请重启服务端。该设置默认关闭,服务端抓取的其他任何内容(Webhook、SSO、联邦、AI)都不受影响。

- 代理自身的地址不会按私有地址规则检查,因为它是你选定的,而且通常就是私有地址。
- 指名回环、私有或元数据 IP 地址的上游 URL 或重定向,会在代理看到它之前就被拒绝,与未开启该设置时一样。除非设置了 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS`,否则经 `NO_PROXY` 直接发送的主机在建立连接时会被检查。
- 保存代理仓库不再解析上游主机名,因为这台服务端可能无法解析公网名称。

安全提示:经代理转发的域名由正向代理解析并连接,而不是由 OpenArtifact 完成。OpenArtifact 无法判断该名称是否指向私有或元数据地址,所以在开启该设置后,**正向代理的出站策略就是这些上游的 SSRF 边界**。不仅运维人员,项目维护者也能设置上游地址,因此代理本身必须拒绝 OpenArtifact 用户不该到达的目标(内网和云元数据)。如果代理不执行这样的策略,而直接出站又能用,请保持该设置关闭。

#### 只让部分上游经过代理

默认情况下所有上游都经过正向代理。如果代理只应承载其中一部分(典型情况是只能通过它访问的内部镜像),其余的直接连接,请把使用代理的主机列在 `OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS`(`workers.proxyUpstreamProxyHosts`,逗号分隔)中:

```sh
OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true
OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS=repo.corp.example,*.pkgs.corp.example
HTTPS_PROXY=http://proxy.corp.example:3128
HTTP_PROXY=http://proxy.corp.example:3128
NO_PROXY=localhost
```

- 每个条目是主机名或 IP 字面量(只匹配该主机),或 `*.domain`、`.domain`(`domain` 下任意层级的子域名,但不含 `domain` 本身;要包含它请另外列出)。匹配忽略大小写和端口,按地址比较 IP 字面量(`2001:4860:4860::8888` 与 `[2001:4860:4860:0:0:0:0:8888]` 是同一个条目),国际化主机名则按其 ASCII(punycode)形式比较。带有 scheme、路径、端口或其他通配符的条目属于配置错误。
- 只有列出的主机使用代理,而 `NO_PROXY` 仍会让列出的主机直接连接:列表决定哪些主机有资格使用代理,`NO_PROXY` 随后照常对这些主机生效。因此列出的主机不得同时匹配 `NO_PROXY`。若 `NO_PROXY=localhost,.corp.example`(如上面的示例),列出的 `repo.corp.example` 和 `*.pkgs.corp.example` 会被直接抓取,所以该示例只保留 `localhost`。
- 其他所有主机都直接抓取,检查方式与没有代理的服务端相同:名称由本机解析,保存仓库时会拒绝无法解析或私有的主机,建立连接时还会再次检查地址。
- 该规则按每个请求自己的主机生效,重定向也一样:列出的主机重定向到未列出的主机时,后续请求直接连接,反之亦然。registry 令牌请求和 Go 校验和数据库中继同样适用。
- 该列表需要 `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true`,否则被忽略。为空(默认)则保持所有上游都经代理的行为。它在服务端启动时读取。
- 上面的安全提示只适用于列出的主机:对它们而言,代理的出站策略就是 SSRF 边界。

#### 按仓库选择正向代理

全局管理员可以用 `upstream_proxy_mode` 为单个代理仓库设置正向代理,而不使用服务端范围的设置:

```sh
curl -X PATCH -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"upstream_proxy_mode":"custom","upstream_proxy_url":"http://proxy.corp.example:3128"}' \
  https://artifacts.example.com/api/v1/repository/npm-proxy
```

| 模式 | 含义 |
|---|---|
| `inherit` | 上文服务端范围的行为。所有仓库的默认值。 |
| `direct` | 不使用正向代理,无论服务端范围的设置如何。 |
| `proxy` | 该仓库的所有主机都使用 `HTTP_PROXY` 和 `HTTPS_PROXY`。需要 `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY=true`。 |
| `custom` | 该仓库自己的代理 `upstream_proxy_url`,可选 `upstream_proxy_username` 和 `upstream_proxy_password`。 |

- `custom` 代理的 URL 必须列在 `OPENARTIFACT_PROXY_UPSTREAM_CUSTOM_PROXIES`(`workers.proxyUpstreamCustomProxies`,逗号分隔)中。条目为 `http://host[:port]` 或 `https://host[:port]`,不含凭据、路径、查询或片段。scheme 和主机忽略大小写匹配,端口默认为 80 或 443。为空(默认)则关闭 `custom`。该列表在服务端启动时读取,并在每次请求时再次检查,而不只是在保存时。
- 只有全局管理员能发送这些字段。项目维护者会得到 `403 forbidden`,在 Web UI 中只能只读地看到该模式。它们只适用于代理仓库。
- 密码只写。改动 URL 或用户名而不发送密码,会移除已存的密码。`custom` 以外的任何模式都会清除 URL、用户名和密码。
- 用户名或密码要求代理 URL 为 `https` 或回环地址:凭据在与上游的 TLS 会话开始之前就发给代理,所以普通 `http` 代理会以明文收到它们。不带凭据的普通 `http` 代理没有问题。
- 该模式适用于该仓库的每个请求:上游抓取、每一跳重定向、registry 令牌请求以及从其他主机的下载。在 `proxy` 模式下,`NO_PROXY` 列出的主机仍然直接连接,并按直接抓取的方式检查。
- 没有回退。如果在 `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY` 关闭时提供 `proxy` 仓库,或 `custom` 仓库的 URL 已不在列表中,或其密码无法解密,抓取会被拒绝,服务端绝不会改为直接连接。
- 与服务端范围的代理一样,`proxy` 或 `custom` 代理会解析上游主机,所以代理的出站策略就是 SSRF 边界。指名回环、私有或元数据地址的地址字面量,仍会在询问代理之前被拒绝。
- 服务端自己的 Go 校验和数据库验证器不属于任何仓库,遵循服务端范围的设置。Go 代理仓库的校验和数据库中继遵循该仓库的模式。

## 组合仓库

组合仓库是同一格式的托管成员和代理成员的有序列表。组合仓库不能嵌套、不能包含自身或重复项,最多容纳 200 个成员;违反这些约束会得到 `400 validation_failed`。

- 第一个拥有所请求文件的成员给出回答。回答 404 的成员会被跳过,以 5xx 失败的成员同样如此;当没有成员拥有该文件时,组合仓库回答 `404`,如果有成员失败则回答 `502`(这样客户端不会把某个坏掉的成员可能拥有的文件缓存为"不存在")。
- 每个成员都会按调用方直接请求它那样做授权(动作 `read`)。调用方无法读取的成员表现得就像没有该文件,所以公开的组合仓库绝不会暴露私有成员的文件。
- Deb、RPM 和 pacman 组合仓库生成自己的合并元数据(见 [Deb、RPM 和 pacman 组合仓库](#debrpm-和-pacman-组合仓库)),Alpine 组合仓库则为每个目录生成一个合并并重新签名的 `APKINDEX.tar.gz`(见 [Alpine 组合仓库](#alpine-apk-组合仓库));软件包文件由合并索引把它们列给的那个成员提供。
- 每一个漏掉失败成员的合并回答(cargo 索引文件、Composer p2 文档、Conan 修订列表与搜索、go `@v/list`、Helm `index.yaml`、npm packument、NuGet 版本列表与 registration、pypi 页面、RubyGems 的 info 与 versions 文件)都是不完整的:它以 `Cache-Control: no-store` 提供,且不带 `ETag`,这样客户端和缓存都不会留存它。完整的合并会带 `ETag` 并做重新验证。
### 托管成员优先获得软件包名称

<a id="hosted-members-win-a-package-name"></a>

该设置(`merge_proxy_versions`,默认 `false`)用于防范依赖混淆。

- 如果某个可读的托管成员持有某个软件包名称,代理成员上同名的公开软件包不会在该名称下添加任何版本、元数据条目或文件。
- 代理成员仍然提供没有任何托管成员持有的名称。
- 该规则按软件包名称生效,不按版本。一旦某个托管成员持有 `acme-lib` 的任意版本,`acme-lib` 的任何代理版本都不可见,即使版本号更高也一样。
- 调用方无法读取的托管成员视为不存在。
- 当某个名称没有任何版本可以提供时(成员被封锁,或每个版本都被隔离或撤回),该名称仍归属它的托管成员。此时组合仓库拒绝请求或回答 `404`;不会回退到代理成员。
- 把 `merge_proxy_versions` 设为 `true` 可重新合并所有成员的版本。这会让依赖混淆风险重新出现。

每个格式页面都会说明对它而言"软件包名称"指什么。组合仓库按首个命中回答的格式(例如 raw)不合并版本,并忽略该设置。

### 登录质询

<a id="登录质询"></a>

如果公开组合仓库的客户端只在收到 `401` 之后才发送凭据,或者你不希望缺少令牌看起来像软件包不存在,请开启 `login_challenge`:

```bash
curl -X PATCH HOST/api/v1/repository/maven-all -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"login_challenge":true}'
# oa repo update maven-all --login-challenge
```

当以下条件全部成立时,组合仓库返回 `401`(登录质询与私有仓库相同)而不是 `404`:

- 请求是匿名的。错误或过期的令牌也算匿名。
- 至少有一个成员,匿名客户端无法读取其全部内容。

该响应与请求的名称无关,因此不会透露私有成员持有哪些软件包。已登录用户仍然得到 `404`,可读成员拥有的文件照常提供。

它默认关闭,因为 `404` 允许客户端尝试下一个仓库,而 `401` 可能让客户端停下:Maven 会使构建失败,Go 命令不会转到 `GOPROXY` 中的下一项。只应对匿名用户别无其他来源的组合仓库开启。

### 组合仓库 URL

组合仓库使用与其格式的托管仓库相同的客户端 URL。把仓库名换成组合仓库名即可;见[格式矩阵](../formats/README.md#格式矩阵)。

### 通过组合仓库发布(部署目标)

<a id="publishing-through-a-group-deploy-target"></a>

组合仓库可以把它的某个托管成员指定为 `deploy_target`。此时客户端发布到组合仓库的 URL,也就是它们安装所用的同一个 URL,上传会存入那个成员。没有目标时组合仓库是只读的:写入回答 `405`,和以前一样。

```bash
curl -X PATCH HOST/api/v1/repository/maven-all -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"deploy_target":"releases"}'
# oa repo update maven-all --deploy-target releases     (--deploy-target= clears it)
```

- **格式。** ansible、cargo、composer、conan、conda、go、helm、ivy、maven、nix、npm、nuget、pypi、raw、rubygems、sbt 和 terraform。Docker/OCI、deb、rpm、apk 和 pacman 组合仓库、预签名上传以及对代理的写入不在覆盖范围内:它们照旧回答 `405`。在其他格式的组合仓库上设置目标会得到 `400 validation_failed`。
- **授权看目标成员。** 通过组合仓库写入能否允许,完全取决于调用方是否可以在该路径 `write` 目标成员,判定方式与直接上传相同(权限目标、目标成员所属项目的项目角色)。组合仓库上的权限既不授予也不需要。对目标成员没有写权限的调用方会得到 `403`。
- **干活的是目标成员。** 配额、策展和许可证策略、扫描、不可变版本、联邦、Webhook 和元数据重新生成都属于目标成员,因为请求由目标成员自己的处理器提供服务。回答就是目标成员的处理器给出的那个,所以它会指明目标成员。`artifact.uploaded` Webhook 指明目标成员,其审计条目记在目标成员上,并把 `via_group` 设为组合仓库的名称。
- **读取。** 组合仓库像处理任何成员的内容那样提供新版本,走它通常的合并和元数据重新生成。
- **删除仍然被拒绝。** 通过组合仓库的 `DELETE`、`npm unpublish` 以及 Cargo `yank`/Conan 移除都回答 `405`;请在目标成员里删除。
- **变更。** 把目标成员从组合仓库的成员列表中移除、删除它,或把它移入回收站,都会让组合仓库失去目标。再次设置 `deploy_target` 即可选定新的目标。[从存储重建](../operations/rebuild-from-storage.md)不会恢复它;备份会。
- **Web UI。** 组合仓库的创建和设置表单有一个 *通过组合仓库发布到* 下拉选择,列出它的托管成员。

### Alpine (apk) 组合仓库

apk 组合仓库为每个 `<branch>/<repo>/<arch>` 目录发布一个 `APKINDEX.tar.gz`,由其成员合并而来,并用组合仓库自己的密钥签名(`HOST/repos/GROUP/public.key`,需要安装到 `/etc/apk/keys`)。托管成员的软件包优先于代理成员获得某个名称,除非 `merge_proxy_versions` 为 `true`;下载来自索引为其列出条目的那个成员。规则、重新生成以及不提供的内容:[Alpine 组合仓库](../formats/apk.md#组合)。

### Deb、RPM 和 pacman 组合仓库

Debian、RPM 和 pacman 客户端读取索引,所以组合仓库不能把请求转发给单个成员:它发布自己的索引,由成员生成,并像其他任何生成的元数据一样存储。

- **合并。** 组合仓库的 `Release`/`InRelease`/`Release.gpg` 和 `Packages.gz`(Debian),或者带 `primary`、`filelists`、`other` 和 `modules` 的 `repomd.xml`/`repomd.xml.asc`(RPM),列出每个成员的每个软件包。托管成员贡献其数据库里的内容,代理成员贡献其上游发布的内容(通过代理缓存读取)。成员顺序决定结果:多个成员都提供的某个软件包版本(Debian 看名称、版本和架构;RPM 看名称、epoch、version、release 和架构)只列出一次,取自最靠前的成员。与其他格式相同的托管成员优先规则仍然适用,除非 `merge_proxy_versions` 为 `true`:托管成员持有的软件包名称不会由代理成员提供。
- **下载**来自索引为其列出文件的成员,所以客户端下载的文件始终是索引携带其校验和的那个文件。请求索引未列出的文件会得到 `404`,即使某个成员拥有它。
- **跨越仓库树的代理(RPM)。** RPM 代理可以镜像一个包含多个仓库的目录,每个仓库位于带自己 `repodata/` 的子目录里(`9/BaseOS/x86_64/os/`、`9/AppStream/x86_64/os/`、…)而顶层没有。这种代理在根路径上没有任何可让组合仓库合并的内容,所以组合仓库会把合并索引未列出的每条路径,从第一个拥有它的这类可读代理成员提供,就像代理自己做的那样:`baseurl=HOST/repos/GROUP/9/BaseOS/x86_64/os/` 可用,其下的 `repodata/` 和软件包都是代理的,未经组合仓库合并和签名(上游签名会透传)。根路径上确实有 `repodata/repomd.xml` 的代理由合并索引覆盖,所以它们未列出的文件仍是 `404`。如果组合仓库的所有代理成员都缺少根 `repodata/repomd.xml`,且没有其他软件包可列,它就没有合并索引:`GET /repos/GROUP/repodata/repomd.xml` 会回答 `404`,并在响应体里列出成员、指向子路径形式,而不是发布一个空索引。一旦某个托管成员拥有软件包,它就会被生成。访问控制不变:子路径只会从调用方可读的成员提供。
- **签名。** 组合仓库的元数据用与托管仓库相同的服务端全局密钥签名([签名](../security/signing.md));`HOST/repos/GROUP/public.key` 提供其公钥。上游签名不会透传,因为合并索引是一份新文档。没有密钥时组合仓库未签名,和托管仓库完全一样。
- **访问控制。** 调用方得到的索引只列出其可读的成员,下载则按所属成员授权。能读取全部成员的调用方共用一份索引,如上面所述在后台生成。只能读取部分成员的调用方,会在首次请求时得到一份仅针对那组成员生成的索引(带自己的签名),该请求会像组合仓库的首次请求那样等待生成;这些按成员集合生成的索引会保留到组合仓库重新生成,重新生成时丢弃它们,所以下一次这类请求会再次生成它。调用方无法读取的成员表现得就像不在组合仓库里,托管成员优先规则也是如此。无法读取任何成员的调用方会得到 `404`。签名密钥和 `public.key` 对所有调用方都相同。
- **重新生成。** 当托管成员发生变化(上传、删除、移入回收站、恢复、清理)、组合仓库的成员或设置变化、成员被删除或被封锁时,索引会在后台重新生成;对于还没有索引的组合仓库,则在启动时生成。代理成员没有变更信号,所以如果某个请求发现索引比它们中最短的 `cache_ttl_seconds` 还旧(至少一分钟),它会先提供该索引并在后台刷新。无法访问的代理成员会被排除在那次运行之外,该次运行标记为部分完成并在分钟后重试;上游只是没有某个发行版则算作完整答案。对还没有索引的组合仓库,首次请求会等待生成(最多两分钟,之后返回带 `Retry-After` 的 `503`),对于上游范围很广的组合仓库(完整的发行版镜像)来说,这会在首次把它们的索引下载一遍;后续运行复用代理缓存。一次重新生成只做变更所需的活:所有者表(哪个成员提供哪个文件)逐行更新,Debian 组合仓库会复用托管成员未改动文件的已渲染条目,并保留内容未变的索引已存储的压缩形式,所以对一个大成员的一次上传不再重写一切。运行期间,客户端继续获得之前的索引和 `Release`,两者彼此保持一致。
- **Debian 发行版。** 组合仓库发布被请求过、且至少存在于一个成员里的发行版(托管成员的发行版和代理的上游发布);请求没有任何成员拥有的发行版会得到 `404`。组件/架构索引遵循各成员声明内容的并集。首次被请求的发行版会单独添加:请求只等待该发行版的索引,已发布的发行版保留各自的文件,直到下一次后台重新生成(因此对 `jammy`、`jammy-updates` 和 `jammy-backports` 执行 `apt update` 时,不会为了添加 `jammy-updates` 而重新生成 `jammy`)。每次重新生成都会获取组合仓库的锁,所以如果新发行版的请求到达时整个组合仓库的后台重新生成正在运行,它仍需先等那次运行结束。
- **pacman 组合仓库**使用托管仓库的布局:`Server = HOST/repos/GROUP/os/$arch`,以组合仓库名作为数据库名(`GROUP.db`、`GROUP.files`),密钥用 `HOST/repos/GROUP/public.key`。对于组合仓库服务的每个架构目录,它发布由各成员针对该架构的数据库合并而来的 `.db` 和 `.files` 数据库(以及它们的 `.sig`)。托管成员贡献它们的软件包(`any` 软件包会列在每个架构里);代理成员的上游必须是**段(section)** URL,例如 `https://geo.mirror.pkgbuild.com/extra`,其 `os/<arch>/extra.db` 通过代理缓存读取(URL 没有路径的代理无法提供数据库,会被跳过并记一行日志;整个镜像根路径的代理仍可作为独立代理使用)。pacman 数据库对每个软件包名称只列一个版本,所以组合仓库每个名称只列一次:按顺序第一个拥有它的成员,但托管成员持有的名称绝不会取自代理成员,无论它们的顺序如何,除非 `merge_proxy_versions` 为 `true`,此时最新的版本胜出(按 pacman 的版本比较;打平则归更靠前的成员)。软件包文件及其 `.sig` 来自拥有所列文件名的成员,就像 deb 和 RPM 的下载一样。架构在首次请求它们时生成(`os/<arch>/GROUP.db`),前提是某个成员有针对它们的软件包(否则 `404`),之后与组合仓库保持同步。`.files` 数据库列出托管成员的文件;对代理成员则尽力从上游的 `<section>.files` 读取(有大小上限),没有文件列表的软件包就只列软件包不列文件。软件包签名不会被重做:每个数据库条目携带其软件包自身的签名(托管成员是服务端的,代理成员是上游的),所以在 `SigLevel = Required` 时,客户端必须信任它取软件包的每个成员的密钥:托管仓库除非有自己的密钥,否则用服务端全局密钥签名,而该密钥默认也就是组合仓库的密钥;由上游签名的软件包还需要上游的 keyring(Arch 镜像用 `archlinux-keyring`)。见 [pacman](../formats/pacman.md#组合)。
- **组合仓库不合并、也不提供的内容:** Debian 的 `by-hash`(普通的 `Packages` 文件也会提供,从已存储的 `Packages.gz` 解压而来,因为 `Release` 按 apt 的要求列出了它)、`Contents`、`Sources` 和翻译文件;RPM 的 `comps.xml`、`updateinfo` 和 sqlite 数据库,以及上游软件包的 `xml:base` 重定向(会被丢弃,这样客户端不会被送到另一台主机)。RPM 成员的模块会被合并(模块/流/版本/上下文由最靠前的成员胜出,每个模块的模块默认值也是如此)。

## 公开仓库与 RBAC

`public: true` 在该仓库上授予匿名 `read`(绝不含写入),与全局的 `allowAnonymousRead` 设置无关。其他一切都由 RBAC 决定:`/repos/{repo}/...` 按 HTTP 方法映射到 read/write,`/api/v1/*` 映射到 `manage`,都对照调用方的权限目标。组合仓库的成员按上面所述逐个检查。详情:[RBAC](../security/rbac.md)。软件包客户端用 API 令牌认证(Bearer,或者把令牌作为密码的 Basic);账号密码只用于 Web UI 登录。
