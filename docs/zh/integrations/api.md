<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: e188868078ec5ab711148d23640333af66c29d56620e3b1948460855c0b4607a -->

# REST API

> 简体中文 · [English](../../integrations/api.md)

管理 API 位于 `/api/v1` 下;Web UI、[CLI](cli.md) 和 [MCP 服务器](mcp.md)都用它。包管理器协议(Docker、Maven、npm 等)是独立的原生路由,见[格式](../formats/README.md)。

## 规范与 API 浏览器

| URL | 内容 |
|---|---|
| `/api/v1/openapi.json` | OpenAPI 3.1 规范(内嵌自 [`internal/api/openapi.json`](../../../internal/api/openapi.json)) |
| `/api/v1/openapi.yaml` | 同一份规范,渲染为 YAML |
| `/api/reference` | 交互式 API 参考([Scalar](https://github.com/scalar/scalar)),关于对话框里也有链接 |
| `/swagger`, `/swagger/` | `301` 重定向到 `/api/reference`(旧的 Swagger UI 路径) |

这些路由无需认证。规范里的 `info.version` 是正在运行的服务端版本,`info.license` 是 `AGPL-3.0-or-later`。规范是请求与响应 schema 的权威来源;当某个已注册的路由在规范里缺失,或规范记录了没人提供的路由时,测试(`TestOpenAPISpecMatchesRoutes`)会失败。`GET /health`、`GET /ready` 和 `GET /metrics` 同样无需认证,详见[监控](../operations/monitoring.md)。

### API 参考

这份参考由二进制自身提供:Scalar 资源包(固定版本,MIT)是内嵌的,所以在隔离网络(air-gapped)主机上也能用,并且不会向其他源发起请求。页面运行在 `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'` 之下,没有内联脚本;遥测、托管请求代理和外部字体都已关闭。

“测试请求”会把调用发往同一源,有两种用法:

- **会话:** 先登录 Web UI。浏览器带上 `oa_session` cookie,页面会把 `X-CSRF-Token` 头(从 `oa_csrf` cookie 读取)加到 `POST`、`PUT`、`PATCH` 和 `DELETE` 上,这样写操作就不会被 `403 csrf_protection` 拒绝。
- **令牌:** 打开认证面板,选择 `bearerAuth`,粘贴一个访问令牌。Bearer 调用无需 CSRF 头。

要关掉它,设置 `api.docs.enabled: false`(`OPENARTIFACT_API_DOCS_ENABLED=false`,见[配置参考](../../reference/config.md#api))。此后 `/api/reference` 和 `/swagger` 重定向都会返回 `404`,关于对话框也会去掉该链接。`/api/v1/openapi.json` 和 `/api/v1/openapi.yaml` 始终会提供,因为 Web 客户端和外部工具依赖它们。该资源包以 `internal/api/apiref/scalar-<version>.js.gz` 形式内嵌;`scripts/update-scalar.sh <version>` 可以引入新的一份。

## 认证

细节、令牌类型和单点登录见[认证](../security/authentication.md);权限见 [RBAC](../security/rbac.md)。简而言之:

- **API 令牌:** `Authorization: Bearer <TOKEN>`。无需 CSRF 头。令牌分 `access`(管理 API,受所有者权限限制)和 `deploy`(仓库凭据;永远不会被授予 `manage`,因此不能发起 `/api/v1` 管理调用)。
- **会话 cookie:** `POST /api/v1/auth/login`(`{"username","password"}`)会设置 `oa_session`(HttpOnly、SameSite=Lax)和一个可读的 `oa_csrf` cookie。基于会话的写操作请求(`POST`、`PUT`、`PATCH`、`DELETE`)必须在 `X-CSRF-Token` 里回显它,否则返回 `403 {"error":"csrf_protection",...}`。这条规则在 `/repos/**` 和 `/v2/**` 上同样适用;该令牌属于那个会话,所以从另一个会话复制来的令牌会被拒绝。登录有速率限制(`429 rate_limited`,带 `Retry-After`)。
- **自助操作的限制:** API 令牌不能创建令牌、撤销其他令牌、修改密码,也不能编辑自己的用户资料;这些都需要登录会话。唯一的例外是 `DELETE /api/v1/auth/tokens/self`:令牌可以撤销自身。被标记 `must_change_password` 的账号,除了 `change-password` 和 `logout`,访问其他任何地方都会得到 `403 password_change_required`。
- **闸门:** 每个 `/api/v1/*` 路由都需要全局 `manage` 权限,例外如下:`GET /repositories`、`GET /packages/recent` 和 `GET /search`(任何已认证用户;结果按仓库过滤)、`/projects/**`(由调用者的[项目角色](../security/projects.md)决定;未列出的子路径仍需 `manage`)、`PATCH`/`DELETE /repository/{name}`、`/repositories/{name}/cleanup-policies...` 和 `/repositories/{name}/quota`(`manage`,或该仓库所属项目的维护者/所有者)、`GET /repository/{name}`(对该仓库的 `read`)、`/repositories/{name}/{packages,debs,comps}` 和 `/repositories/{name}/trash...`(对该仓库的 `read`/`write`/`delete`,或 `delete`;`DELETE .../trash` 需要对其 `manage`)。匿名调用者只能读取公开仓库(或 `allowAnonymousRead` 暴露的内容)。

### 示例:令牌与仓库

令牌在登录会话中签发,之后用于其他一切操作:

```sh
HOST=http://localhost:8080

# 1. log in (cookie jar), read the CSRF cookie
curl -sS -c jar.txt -X POST "$HOST/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<PASSWORD>"}'
CSRF=$(awk '$6=="oa_csrf"{print $7}' jar.txt)

# 2. create an access token; the secret is only returned here ("token")
curl -sS -b jar.txt -X POST "$HOST/api/v1/auth/tokens" \
  -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"name":"ci","kind":"access"}'
# -> {"id":"...","name":"ci","kind":"access","scopes":[],"created_at":"...","token":"<TOKEN>"}

# 3. use it
curl -sS -X POST "$HOST/api/v1/repositories" \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"npm-hosted","format":"npm","description":"internal packages","public":false}'

curl -sS -H "Authorization: Bearer <TOKEN>" "$HOST/api/v1/repositories?limit=10"
```

在仓库的检出目录里,`scripts/dev-token.sh` 会执行第 1 步和第 2 步,并且只打印令牌:`OA_PASS=<PASSWORD> scripts/dev-token.sh http://localhost:8080`(`--password-stdin` 从标准输入读取密码;`--change-password` 配合 `OA_NEW_PASS` 可以完成全新引导管理员的强制密码修改;`OA_USER`、`OA_TOKEN_NAME` 和 `OA_TOKEN_KIND` 覆盖默认值)。它需要 `curl` 和 `jq`。

令牌请求体字段:`name`(必填,最多 100 个字符)、`kind`(`access` 或 `deploy`)、可选的 `scopes`(权限目标 ID;scope 只能收窄所有者的访问范围)和 `expires_at`(RFC 3339,必须在未来,最多 2 年后)。创建仓库需要管理员身份。合法的 `format` 取值:`ansible`、`apk`、`cargo`、`composer`、`conan`、`conda`、`deb`、`docker`、`go`、`helm`、`ivy`、`maven`、`nix`、`npm`、`nuget`、`pacman`、`pypi`、`raw`、`rpm`、`rubygems`、`sbt`、`terraform`。代理/组合仓库的选项(`repo_type` 等)见规范;参见[托管、代理与组合仓库](../repositories/hosted-proxy-group.md)。

## 约定

- **JSON,snake_case。** 请求与响应体使用 snake_case 键。时间戳是 RFC 3339 字符串(`created_at`、`expires_at` 等);可选的那些为 `null`。
- **未知的请求字段会被忽略**,而不是被拒绝:拼错的键会静默失效,所以要查规范。
- **密钥永不返回**(Webhook 密钥、上游密码、单点登录客户端密钥、AI 密钥、存储凭据);只写字段返回时会打码,或写成 `has_*` 标志。

### 错误

处理函数返回的错误形状统一;只有处理函数主动添加时才有 `details`:

```json
{"error": "name must be 1-100 characters: letters, digits, dot, hyphen or underscore, starting with a letter or digit", "code": "validation_failed"}
```

| `code` | 状态码 | 含义 |
|---|---|---|
| `bad_request` | 400 | JSON 或参数格式错误 |
| `validation_failed` | 400 | 请求格式正确但取值非法 |
| `unauthorized` | 401 | 需要认证或认证无效 |
| `invalid_credentials` | 401 | 用户名/密码错误 |
| `forbidden` | 403 | 已认证但无权限 |
| `admin_required` | 403 | 需要管理员权限 |
| `not_found` | 404 | 资源不存在,或调用者无权看到的仓库 |
| `conflict` | 409 | 重复或状态冲突 |
| `immutable_release` | 409 | 在启用不可变发布的仓库里,发布捆绑包晋级会覆盖已发布版本([晋级](../repositories/release-bundles.md#晋升捆绑包)) |
| `artifact_conflict` | 409 | 发布捆绑包晋级时发现目标仓库同一坐标处的内容不同 |
| `artifact_missing` | 409 | 发布捆绑包中的某个条目已不在其源仓库中存储 |
| `quota_exceeded` | 507 | 目标仓库的[配额](../repositories/cleanup-and-quotas.md)容纳不下要晋级的制品 |
| `ARTIFACT_QUARANTINED` | 403 | 由于源制品被隔离,发布捆绑包晋级被拒绝 |
| `payload_too_large` | 413 | 请求体超过端点上限 |
| `rate_limited`, `too_many_scans` | 429 | 被限流 |
| `not_implemented` | 501 | 端点存在但该功能不可用 |
| `internal_error` | 500 | 服务端错误;原因记入日志,永不返回 |
| `LICENSE_BLOCKED` | 403 | 软件包上传或发布捆绑包晋级被动作为 `block` 的[许可证策略](../security/scanning.md#阻止许可证)拒绝;响应体额外带 `licenses` 和 `policies` |
| `LICENSE_METADATA_UNSAFE` | 422 | 软件包上传被拒绝,因为它的元数据过大或有歧义,无法检查其许可证([许可证元数据](../security/licenses.md#恶意文件)) |
| `LICENSE_METADATA_UNREADABLE` | 422 | 软件包上传被拒绝,因为仓库有阻断性的许可证策略,而该包的许可证无法从其文件中读取([许可证元数据](../security/licenses.md#许可证读不出来的文件)) |
| `unsafe_artifact` | 422 | 对已存储的软件包做许可证扫描或改许可证属性,但其元数据无法安全读取 |
| `unreadable_artifact` | 422 | 在阻断性许可证策略生效时,对已存储的软件包做许可证扫描或改许可证属性,但其文件无法读取 |
| `LICENSE_POLICY_UNAVAILABLE` | 500 | 无法读取许可证策略,因此上传被拒绝 |
| `upstream_error` | 502 | 上游(LLM、IdP、代理)失败 |

单点登录端点会加上自己的错误码(`oidc_*`、`saml_*`、`state_mismatch` 等)。处理函数运行之前抛出的错误,响应体更简单:`401 {"error":"unauthorized"}`、`403 {"error":"forbidden","action":"...","path":"..."}`、`403 {"error":"csrf_protection","message":"..."}`、`400 {"error":"invalid_path"}`。客户端应优先按 HTTP 状态码判断,存在 `code` 时再按 `code` 判断。

### 分页

列表端点并不共用一套分页方案。使用前务必查规范里该端点的说明:

| 风格 | 端点 | 请求 | 响应键 |
|---|---|---|---|
| `page` + `limit` | 仓库、仓库软件包、发布捆绑包 | `page` 从 1 开始,`limit` 默认 25,最大 100 | `total`、`page`、`limit`,外加列表(`repositories`、`packages` 等) |
| `page` + `per_page` | 用户、管理员令牌、管理员审计 | `per_page` 默认 25(用户 50),最大 100(用户 200) | `data`、`page`、`per_page`、`total` |
| `limit` + `offset` | AI 分析 | `limit` 默认 20,最大 100;`offset` 从 0 开始 | `analyses`、`total`、`limit`、`offset` |

超出范围的值会被截到边界,而不是被拒绝。回收站列表(`/trash`、`/repositories/{name}/trash`)使用 `page` + `limit` 风格,列表放在 `items` 下。

## 仓库设置与删除

`POST /api/v1/repositories` 和 `PATCH /api/v1/repository/{name}` 接受两个针对每个仓库的[回收站](../operations/trash.md)设置,并在仓库响应中返回:

| 字段 | 类型 | 含义 |
|---|---|---|
| `trash_retention_days` | 整数 >= 0,或 `null` | 该仓库中被删除的条目可恢复的天数。`null` 表示用服务端默认值(`OPENARTIFACT_TRASH_RETENTION`,7);`0` 表示立即永久删除。负值返回 `400` |
| `immutable_releases` | bool | 为 `true` 时,删除或覆盖已发布版本会返回 `409`,除非管理员传入 `?force=true`([各格式的定义](../operations/trash.md#不可变发布)) |
| `merge_proxy_versions` | bool | 仅组合仓库,默认 `false`;仅全局管理员可设(其他人返回 `403`)。默认情况下托管成员占用某个软件包名,同名的代理版本会被隐藏;设为 `true` 则合并它们([语义](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)) |
| `login_challenge` | bool | 仅组合仓库,默认 `false`。为 `true` 时,若有成员不可匿名读取,匿名请求得到 `401` 而不是 `404`([语义](../repositories/hosted-proxy-group.md#登录质询)) |
| `sign_packages` | bool | 仅托管的 `rpm` 仓库,默认 `false`(其他情况设为 `true` 时返回 `400`)。为 `true` 时,上传的 RPM 会用当前激活的 GPG 密钥签名;已有软件包不会重新签名 |
| `honour_quay_expiry` | bool | 仅托管的 `docker` 仓库,默认 `false`(其他情况设为 `true` 时返回 `400`,与 `immutable_releases` 组合时也返回 `400`)。为 `true` 时,带 `quay.expires-after` 的镜像会在该时间之后被删除;见 [Quay 镜像过期](../formats/docker.md#quay-镜像过期) |
| `allow_full_unpublish` | bool | 仅托管的 `npm` 仓库,默认 `false`(其他情况设为 `true` 时返回 `400`)。为 `true` 时,[任意时间的版本都可以撤回](../formats/npm.md#撤回发布与弃用);`immutable_releases` 仍然优先 |
| `federated` | bool | 仅支持联邦的格式的托管仓库,默认 `false`;仅全局管理员可设。会启动复制日志([联邦](../operations/federation.md));服务端关闭联邦或该仓库不符合条件时返回 `400` |

`DELETE /api/v1/repository/{name}` 要求以仓库名作为确认,可以通过查询参数或 JSON 请求体传入;没有确认时返回 `400 confirmation_required`:

```sh
curl -X DELETE "$HOST/api/v1/repository/old-repo?confirm=old-repo" -H "Authorization: Bearer <TOKEN>"
curl -X DELETE "$HOST/api/v1/repository/old-repo" -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"confirm":"old-repo"}'
```

之后该仓库会进入回收站,停留其保留期(除非保留期为 `0`);在被清除或恢复之前,它的名称一直保留。

## 回收站 API

| 方法与路径 | 认证 | 用途 |
|---|---|---|
| `GET /api/v1/trash` | 管理员 | 列出所有仓库的回收站条目,包括已进入回收站的仓库。查询参数:`page`、`limit`、`kind`、`repository` |
| `GET /api/v1/repositories/{name}/trash` | 对该仓库的 `delete` | 列出该仓库的回收站条目。查询参数:`page`、`limit`、`kind` |
| `POST /api/v1/trash/{kind}/{id}/restore` | 管理员 | 恢复一个条目或一个仓库;返回 `200` 和该条目 |
| `POST /api/v1/repositories/{name}/trash/{kind}/{id}/restore` | 对该仓库的 `delete` | 恢复该仓库的一个条目(kind 为 `repository` 时不适用) |
| `DELETE /api/v1/trash` | 管理员 | 清空整个回收站(仅条目,不含回收站中的仓库;每次调用最多 1000 个);返回 `200` `{"purged":N,"remaining":M}` |
| `DELETE /api/v1/trash/{kind}/{id}` | 管理员 | 立即清除(永久);返回 `204` |
| `DELETE /api/v1/repositories/{name}/trash` | 对该仓库的 `manage`(或管理员) | 清空该仓库的回收站(仅条目;每次调用最多 1000 个);返回 `200` `{"purged":N,"remaining":M}` |

一个条目是 `{"id","kind","repository_id","repository","format","name","version","size_bytes","deleted_at","deleted_by","deleted_by_name","expires_at","purge_at"}`(`expires_at` 和 `purge_at` 保存同一个清除时间;`deleted_by_name` 是删除者的显示名);一个列表是 `{"items":[...],"total":N,"page":P,"limit":L}`。恢复冲突返回 `409`(`trash_conflict`、`repository_in_trash`)。类别、示例与语义见[回收站](../operations/trash.md#api)。

## 令牌、活动与用量

| 方法与路径 | 认证 | 用途 |
|---|---|---|
| `GET /api/v1/tokens` | 任何已登录用户 | 把个人、项目和联邦令牌放在一个列表里,`{"tokens":[...],"total":N,"page":P,"limit":L}`,最新在前。查询参数:`type`(`personal`、`project`、`federation`)、`project`(名称)、`expires_before`(RFC 3339 或 `YYYY-MM-DD`)、`q`(名称或所有者的子串)、`page`、`limit`(默认 25,最多 100)。全局管理员能看到所有令牌;其他人只能看到自己的个人令牌,以及自己维护或拥有的项目的项目令牌和联邦令牌,并且需要会话(用 API 令牌访问会得到 `403`)。每个令牌有 `id`、`type`、`name`、`owner`、`created_at`、`expired`,在适用时还有 `project`、`repository`、`role`、`scopes`、`expires_at`、`last_used_at`;密钥永不返回,已撤销的令牌不会列出。撤销用 `DELETE /auth/tokens/{id}`、`/admin/tokens/{id}`、`/projects/{project}/tokens/{id}` 或 `/repositories/{name}/federation/tokens/{id}`。 |
| `GET /api/v1/repositories/{name}/activity` | 管理员,或该仓库所属项目的维护者或所有者 | 记录在该仓库上的审计事件,最新在前,`actor_name` 和 `subject` 已解析。查询参数:`package_name`、`version`、`actor`、`action`、`cursor`、`limit`(默认 25,最多 100)。键集分页:`{"data":[...],"per_page":N,"has_more":b,"next_cursor":"..."}`。 |
| `GET /api/v1/repositories/{name}/usage` | 管理员,或该仓库所属项目的维护者或所有者 | `package_count`、`version_count`、`size_bytes`、`last_published_at` 以及仓库 `quota`(`limit_bytes` 和 `soft_limit_bytes` 在无限制时不存在,还有 `used_bytes`、`usage_percent`、`exceeded`)。对于代理仓库,`size_bytes` 包含缓存的文件,其大小与 `GET /repositories` 一样在后台测量。该请求会扫描该仓库的软件包行:按需针对单个仓库读取。 |
| `GET /api/v1/admin/quotas` | 管理员 | 一次请求返回每个在用仓库和每个项目及其配额与实时用量,用量最大的在前:`{"quotas":[{"scope","name","project?","limit_bytes?","used_bytes",...}],"total","page","limit"}`。查询参数:`scope`、`limited=true`、`q`、`page`、`limit`(默认 500,最多 2000)。 |

`GET /admin/audit` 的审计条目,以及项目和仓库活动流中的审计条目,都带 `actor_name`(记录的姓名,否则用用户当前姓名,再否则为 `system`)和 `subject`(`kind`、`name`,在适用时还有 `repository`、`project` 或 `version`),由 id 解析而来,每页做一次批量查询;已不存在的 subject 保留事件记录的姓名,否则其 `name` 为 `null`。导出格式不变。`GET /api/v1/projects` 还会返回 `member_count`、`usage.size_bytes`、`usage.cache_size_bytes`,对有大小限制的项目还有 `quota.limit_bytes`,并且接受 `q`。

## 路由分组

前缀为 `/api/v1`。大多数分组仅限管理员(参见上面的闸门);方法、参数和 schema 见规范。

| 前缀 | 用途 |
|---|---|
| `/auth` | 登录、登出、`me`、`change-password`、自己的 API 令牌(`/auth/tokens`)、单点登录与回调(OIDC、SAML) |
| `/repositories`, `/repository/{name}` | 列出与创建;获取、更新和删除用**单数**路径 `/repository/{name}`。可选的 `presign_downloads` 字段(`true`、`false`、`null` 表示继承)按仓库控制[预签名下载](../operations/storage.md#预签名-url)。`GET /repositories` 在每一项上返回 `stats`(`package_count`、`size_bytes`、`last_published_at`,以及含 `critical`/`high`/`medium`/`low`/`secrets`/`license_violations`/`scanned_at` 的 `security`,和含 `limit_bytes`(无限制时不存在)与 `used_bytes` 的 `quota`),这些数据每页用一次查询从服务端按仓库维护的数字中读取:`quota` 和已上传软件包的大小是当前值,其余(包括代理仓库计入 `size_bytes` 的缓存文件)在变更后由后台重算,最多滞后 `workers.repoStatsInterval`(默认 15 秒;从未计算过数字的仓库在首次计算前读出来全是零)。它接受 `q`(名称子串)、`flagged=true`(存在未解决的 critical 或 high 漏洞、密钥发现或被隔离的结果)、`near_quota=true` 配合 `quota_threshold`(默认 0.8)、`unscanned=true` 和 `sort`(`name`、`updated`、`last_published`、`size`);这些过滤器按 AND 组合,`total`、`page` 和 `limit` 保持不变 |
| `/repositories/{name}/packages`, `/debs`, `/comps` | `DELETE /packages/{id}` 删除任意托管格式的一行数据(回收站感知);列表(`GET /packages` 接受 `format`、`package_name`(按已列出的名称精确匹配,返回某个软件包的所有版本)、`q`(名称或版本的大小写不敏感子串,最多 200 个字符)和 `sort`(`created`,默认,或 `name`);每文件的响应还带 `has_more`,并且在按最新在前的列表里 `has_more` 为真时带 `next_cursor`,把它放进下一次请求的 `cursor` 参数(键集分页:深页与第一页开销相同,而 `page` 需要逐行走过之前所有行;此时 `page` 被忽略,响应没有 `total`;游标格式错误,或带 `group=package` 或 `sort=name` 时返回 `400`);每一行带 `security`(`critical`、`high`、`medium`、`low`)和其最新扫描的 `scanned_at`;`group=package` 改为每个软件包返回一行,`{total, page, limit, packages:[{name, format, latest_version, version_count, size_bytes, updated_at, security, scanned_at}]}`,带最新版本的扫描状态,配合 `flagged=true` 时只返回最新版本有 critical 或 high 漏洞、密钥发现或被隔离结果的软件包;`GET /repositories/{name}/packages/{id}` 返回一个版本及其元数据、依赖和文件)、下载与删除软件包;上传(用于 Debian 的 `debs`,用于 RPM 的 `packages`) |
| `/repositories/{name}/uploads`, `/repositories/{name}/uploads/{id}/{complete,parts,abort}` | `POST`(写):在每种存储后端上为托管的 raw 仓库提供预签名直达后端的上传(S3/GCS/Azure URL;以及 OpenArtifact 为文件系统和 OCI 存储提供的带 HMAC 签名的 `/upload-relay/` URL,后者需要 `baseUrl`)。超过 5 GiB(最高 5 TiB)时用 `"multipart": true`(可选 `part_size`)创建,用 `.../parts`(`{"part_numbers": [...]}`,每次调用最多 100 个)获取分片 URL,并用 `.../abort`(`204`)丢弃。第一次调用返回预签名的 `PUT` URL(`Cache-Control: no-store`;后端没有可用的暂存区时返回 `501`,超过 `presignMaxPendingUploads` 时返回 `429` 并带 `Retry-After`)。第二次调用可由创建者或管理员发起,幂等(首次 `201`,重试 `200`),它把对象读回来,校验大小和 sha256,并记录该制品。`complete` 的错误:`403` 非创建者/管理员;`404` 未知;`409` 带错误码 `upload_missing`(还没上传任何东西)、`upload_incomplete`(multipart 上传缺少某个分片)、`upload_in_progress`(按 `Retry-After` 重试)或 `upload_changed`(校验期间暂存对象被重新上传);`410` 已过期;`422` 大小或 sha256 不匹配。见[预签名上传](../operations/storage.md#预签名上传) |
| `/repositories/{name}/client-setup` | `GET`(读):仓库的基础地址,以及其格式下每个客户端的配置和发布代码片段(Web UI 和 MCP `client_setup` 工具中的那些),还有每个客户端保存凭据的位置;`?client=npm` 只保留一个客户端。见[从脚本配置包客户端](ci.md#从脚本配置包客户端) |
| `/repositories/{name}/members` | 组合仓库的成员仓库;`GET` 也对仓库所属项目的维护者和所有者开放,`PUT` 仍仅限管理员 |
| `/trash`, `/repositories/{name}/trash` | [回收站](../operations/trash.md):列出、恢复和清除已删除的条目与仓库 |
| `/repositories/{name}/{cleanup-policies,quota,webhooks}`(清理策略还提供 `POST .../{id}/dry-run`,项目默认策略也一样) | [清理与配额](../repositories/cleanup-and-quotas.md)、按仓库的 [Webhook](../operations/webhooks.md) |
| `/projects/{project}/activity` | 面向每个成员的项目及其仓库的审计事件,最新在前,键集分页(`cursor`、`has_more`;没有 total),不包含客户端地址;见[项目活动](../security/projects.md#项目活动) |
| `/projects/{project}/activity/export` | 面向每个成员,把同样的事件下载为 JSONL 或 CSV(`format`、`since`、`until`、`actor`、`action`),令牌事件和客户端地址规则同上;见[审计导出](../operations/monitoring.md#导出) |
| `/projects/{project}/{usage,quota,cleanup-policies}` | 项目存储用量、项目[配额](../repositories/cleanup-and-quotas.md#项目配额)(`PUT` 仅限全局管理员)和[默认清理策略](../repositories/cleanup-and-quotas.md#项目默认清理策略);访问权限依调用者的[项目角色](../security/projects.md)而定 |
| `/repositories/{name}/registry-gc` | `POST`(管理员):运行 [Docker 仓库垃圾回收](../formats/docker.md#垃圾回收),可选择仅试运行 |
| `/repositories/{name}/{sbom,vex}` | [SBOM 与 VEX](../security/sbom.md);在 SBOM 下载或 VEX 文档上带 `?attest=true\|bundle` 会返回[已签名的 in-toto 证明](../security/sbom.md#已签名的-sbom-与-vex-证明) |
| `/.well-known/openartifact/attestation-key.pem`, `/admin/attestation` | 用于验证这些证明的公钥(无需认证的 `GET`),以及它的 id 和算法(管理员) |
| `/repositories/{name}/attestation-attach`, `/repositories/{name}/sbom/{id}/attach`, `/repositories/{name}/vex/attach` | 管理员:把已签名的 SBOM 和 VEX 证明作为 OCI referrer 附加到 docker 镜像的开关,以及按需附加 |
| `/admin/dependency-track`, `/repositories/{name}/dependency-track[/test,/push,/pushes]` | 管理员:全局和按仓库的 [Dependency-Track](../security/dependency-track.md) 设置(API 密钥只写)、连接测试、手动推送和推送状态 |
| `/repositories/{name}/{vuln,license,secrets}` | [扫描](../security/scanning.md)(扫描、隔离、许可证策略) |
| `/vuln/scans`, `/vuln/scans/summary`, `/vuln/scans/export` | `GET`(管理员):[所有仓库的漏洞扫描](../security/scanning.md#跨仓库总览),最严重的在前,键集分页(`cursor`、`has_more`;没有 total);`/vuln/scans/export`、`…/vuln/scans/{id}/export` 和 `…/secrets/scans[/{id}]/export` 下载 [SARIF、CSV 或 JSON](../security/scanning.md#导出发现项sarifcsvjson) |
| `/security/findings`, `/security/findings/summary`, `/security/findings/export`, `/security/health`, `/repositories/{name}/security/summary` | `GET`:[所有仓库和发现类型的安全发现](../security/findings.md),范围限于全局管理员以及调用者维护或拥有的项目(键集分页:`cursor`、`has_more`);导出为 CSV、JSON 或 CycloneDX VEX;`/security/health`(管理员)用于扫描器与集成的健康状况;仓库摘要(需要仓库 read 权限)只返回计数 |
| `/repositories/{name}/artifacts/...` | [属性](../repositories/properties.md)与属性搜索 |
| `/repositories/{name}/packages/{id}/{delta,deltas}` | deb 和 rpm 软件包的二进制增量,见[增量限制](#增量限制) |
| `/repositories/{name}/ai-analysis` | [AI 分析](ai-analysis.md) |
| `/packages/recent` | `GET`:调用者可读的仓库中最新的软件包版本,`{packages:[{repository, format, name, version, created_at}]}`;`limit`(默认 10,最大 50);`mine=true` 只保留调用者可写的仓库,因为服务端不记录发布者 |
| `/search` | 搜索软件包和仓库。查询参数 `q`、`format`、`repo`、`project`、`project_role`、`limit`(默认 25,最大 100)、`offset` 和 `group=package`(每个软件包一个命中,取其最新版本,`total` 统计软件包数)。`project`(名称或 slug)和 `project_role`(`viewer`、`developer`、`maintainer`、`owner`;即调用者的实际角色,在 projects API 上为 `my_role`,全局管理员在任何地方都算所有者)可重复,也可以写成 `q` 里的 `project:` 和 `project_role:`(以及 MCP `search_artifacts` 工具中),它们只收窄调用者本就可读的仓库,对软件包命中和仓库命中都一样:只有调用者在其中有角色的项目才匹配,所以不存在的项目和无角色的项目都返回空结果,系统项目永不匹配(其他角色或超过 50 个值返回 `400 invalid_filter`)。`prop=KEY=VALUE`(可重复,最多 10 个,必须全部成立;也可写成 `q` 里的 `prop:KEY=VALUE`)保留带该[属性](../repositories/properties.md)的制品,精确匹配,范围是可读的仓库;此时可以省略 `q`,且不返回任何仓库;docker 镜像 tag 像文件一样匹配,按 Web UI 存放其属性所用的 tag id(`400 invalid_filter` 表示过滤器格式错误)。`q` 中的自由文本还会在任意大小写下找到其 [AI 分析](ai-analysis.md#按标签搜索)以整段文本为 tag 的制品(`python` 能找到打了 `Python` tag 的软件包,而不会命中打了 `python-3` 的);`name:` 只匹配名称。命中会排序:精确名称、以查询开头的名称、其他匹配,然后按最新在前。返回 `{total, packages, repositories}`;超过 10000 个匹配返回 `400 query_too_broad`(响应体额外带 `max_results` 和 `narrow_by`,即查询还没用到的过滤器),`group` 取其他值返回 `400 invalid_group`。`group=package` 的命中带 `repository`、`format`、`name`、`latest_version` 和 `version_count`;`flagged=true` 只保留有 critical 或 high 漏洞、密钥发现或被隔离结果的软件包。`checksum=<hex>`(64 个十六进制字符的 SHA-256、40 个的 SHA-1 或 32 个的 MD5;大小写不敏感)在可读仓库中查已存储的文件校验和,返回 `{total, packages:[{repository, format, name, version, filename, checksum, algorithm}]}`(`400 invalid_checksum`;匹配文件太多时 `400 query_too_broad`)。SHA-256 通过 blob 存储匹配,SHA-1 和 MD5 只匹配记录了它们的格式 |
| `/users`, `/groups`, `/permission-targets` | 身份与 [RBAC](../security/rbac.md) 对象。`GET /permission-targets/{id}/assignments`(管理员)列出某个权限目标被分配给的用户和用户组,格式为 `{data:[{principal_type, principal_id, principal_name}]}`,先按类型、再按名称排序 |
| `/admin/declarative` | 仅限管理员:`oa apply` 的归属标记,以及它创建或接管的那些对象(`--prune` 只删除带标记的对象)。`GET` → `{items:[{kind, name, object_id, applied_hash, applied_at}]}`;`PUT {items:[{kind, name, object_id, applied_hash}]}` 在一个事务里最多插入或更新 1000 个标记(kind 未知或长度违规返回 `400 validation_failed`);`DELETE ?kind=K&name=N` → `204`,不存在时 `404`。标记不属于备份:恢复后的实例没有标记,直到下一次 apply 重新接管这些对象 |
| `/projects`(带 `/repositories`、`/members`、`/groups` 和 `/tokens`) | [项目](../security/projects.md):对每个已认证用户开放,按项目角色决定,而不是按全局 `manage`(非成员 `404`,成员但缺少该角色 `403`)。更新项目和成员角色用 `PATCH` |
| `/webhooks` | 全局 Webhook、测试、投递记录 |
| `/bundles`, `/pipelines` | [发布捆绑包](../repositories/release-bundles.md)与晋级流水线 |
| `/admin/{tokens,storage,backup,restore,audit,gpg,sso-providers,ai,license,system}` | 令牌管理、[存储](../operations/storage.md)、[备份](../operations/backup.md)、审计日志(`/admin/audit/export` 把它作为 JSONL 或 CSV [下载](../operations/monitoring.md#导出)流式输出)、GPG 签名密钥(`/admin/gpg/keys`:列出、导入、生成、激活、删除、导出;见[签名](../security/signing.md))、单点登录提供方、AI 设置、全局许可证策略、详细系统信息 |
| `/admin/tiering/{tiers,policies,dry-run,run,status}` | [存储分层](../operations/storage-tiering.md#管理-api):各层及其放置统计、生命周期策略(CRUD)、试运行(`POST /admin/tiering/dry-run`:计数、字节数以及会移动的样本,不做实际变更)、移动器触发与状态 |
| `/system/info` | 版本与构建信息 |

### 增量限制

服务端用 bsdiff 按需生成增量并缓存它。生成有上限:

- 同一时间运行两个生成任务。最多再有 8 个请求等待名额,且最多 32 个调用者共享一次运行。超过之后,服务端返回 `503` 并带 `Retry-After: 10`。
- 超过 64 MiB 的软件包会被拒绝,返回 `413`。
- 调用者未登录时(公开仓库),超过 8 MiB 的软件包同样会被拒绝,返回 `413`。
- 已存储的增量无论多大都会照常返回。

设置 `server.pprofEnabled` 时还会注册 `/admin/pprof/`(仅限管理员;用于诊断,见[性能](../operations/performance.md))。

## 重新生成 Web 客户端类型

规范是 OpenAPI 3.1.1(JSON Schema 2020-12):可空值写作 `type: [T, "null"]` 或带 `{"type": "null"}` 的 `anyOf`,而不是 3.0 的 `nullable` 关键字。`go test ./internal/api` 会用官方 3.1 元 schema 校验它。

SPA 的类型由该规范生成。改动路由或 schema 后,让 `internal/api/openapi.json` 与处理函数保持同步,然后:

```sh
cd web && bun run generate-api    # writes web/src/api/generated
```

SPA 发起的调用都经过 `web/src/api/client.ts`,它加上 CSRF 头并处理 401。
