<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: c809b59d3048d0871e9fe197e03194f0ad3637bf1238158618409aac21d05de4 -->

# MCP 服务器

> 简体中文 · [English](../../integrations/mcp.md)

用 MCP 服务器,让 AI 智能体通过 [Model Context Protocol](https://modelcontextprotocol.io) 浏览仓库,查看软件包、漏洞、许可证和 SBOM,查明某个软件包版本为何无法安装,读取仓库活动,并查询客户端配置命令。它默认禁用。

## 快速开始

1. 启用它:设置 `mcp.enabled: true`(`MCP_ENABLED=true`),并把 `BASE_URL` 设为客户端能访问到的地址。
2. 在 **设置 > 访问令牌** 下创建一个 API 令牌,最好是[只读](#只读令牌)的。
3. 把你的客户端指向 `<BASE_URL>/mcp`,带上请求头 `Authorization: Bearer <TOKEN>`。常见客户端的复制粘贴配置见[客户端配置](#客户端配置)。

```sh
claude mcp add --transport http openartifact <BASE_URL>/mcp \
  --header "Authorization: Bearer <TOKEN>"
```

服务端实现的是 MCP 2026-07-28 修订版,使用官方 [Go SDK](https://github.com/modelcontextprotocol/go-sdk)。它也协商更早的 2025-03-26、2025-06-18 和 2025-11-25 修订版。调用 `initialize` 的客户端会得到一个临时会话;请求之间不存储任何东西。

## 设置

| 设置 | 环境变量 | 默认值 | |
|---|---|---|---|
| `mcp.enabled` | `MCP_ENABLED` | `false` | 设为 `true` 启用 |
| `mcp.transport` | `MCP_TRANSPORT` | `http` | 只支持 `http`;启用 MCP 时,其他值(包括 `stdio`)会在启动时被拒绝 |
| `mcp.httpPath` | `MCP_HTTP_PATH` | `/mcp` | 端点的挂载路径 |
| `mcp.allowedOrigins` | `MCP_ALLOWED_ORIGINS` | 无 | 除 `BASE_URL` 的来源外还接受的浏览器来源,见 [Origin 校验](#origin-校验) |
| `mcp.maxBodyBytes` | `MCP_MAX_BODY_BYTES` | `1048576` | 单个请求体的最大大小(超过返回 413) |
| `mcp.rateLimitPerMinute` | `MCP_RATE_LIMIT_PER_MINUTE` | `600` | 每个已认证主体每分钟的请求数;`0` 表示禁用 |
| `mcp.aiTriggerPerMinute` | `MCP_AI_TRIGGER_PER_MINUTE` | `10` | 每个主体每分钟 `trigger_ai_analysis` 调用数;`0` 表示禁用 |

见 [`openartifact.example.yaml`](../../../openartifact.example.yaml) 和 [`.env.example`](../../../.env.example);常规配置见[配置](../getting-started/configuration.md)。

## 端点与传输

端点是在 `<BASE_URL>/mcp`(或你的 `mcp.httpPath`)上的无状态 Streamable HTTP 服务器。只提供 `POST`,回复是纯 JSON;`GET` 和 `DELETE` 得到 405。它从不作为 SPA 页面提供。全局 IP 允许列表和速率限制([认证](../security/authentication.md#网络控制))在任何 MCP 检查之前生效,且 `BASE_URL` 必须是客户端能访问到的地址:下载 URL(`get_package`)和客户端配置 URL(`client_setup`)都由它生成。

JSON-RPC 批量数组(一次请求里的多个调用)在 `MCP-Protocol-Version` 头为 `2025-06-18` 或更晚时,会以 HTTP 400 和 JSON-RPC 错误 `-32600` 被拒绝。没有该头时,批量会被处理。

## 认证

只接受 `Authorization: Bearer <credential>`。端点上**不**接受会话 cookie 和 Basic 凭据:浏览器会把它们附到任何页面发出的请求上,所以忽略它们就消除了环境凭据带来的 CSRF 风险。因此没有 CSRF 令牌需要发送。

| 凭据 | 说明 |
|---|---|
| API 令牌 `oa_pat_…` / `oa_dep_…` | 在 Web UI 的 **设置 > 访问令牌** 下创建(或从登录会话 `POST /api/v1/auth/tokens`,见 [REST API](api.md#认证));API 令牌不能创建其他令牌。项目令牌([项目](../security/projects.md#项目令牌)的服务账号)会被以 403 拒绝 |
| OIDC 访问令牌(JWT) | 来自已启用的 [OIDC 单点登录提供商](../security/sso.md);见下文 |
| 旧的 `API_KEY` | 已弃用,完全管理员权限;见[认证](../security/authentication.md#旧版-api-密钥)。不要用它给智能体 |

缺少或无效的凭据会得到 401,并带

```text
WWW-Authenticate: Bearer realm="openartifact", resource_metadata="<BASE_URL>/.well-known/oauth-protected-resource/mcp", error="invalid_token"
```

`error="invalid_token"` 只在发送了凭据时才加上,`resource_metadata` 只在设置了 `BASE_URL` 时才加上。

### OIDC 访问令牌

支持 OAuth 的客户端可以从你的身份提供商获取访问令牌,并作为 bearer 发送。服务端在以下情况接受它:

- 它是由已启用的 OIDC 单点登录提供商签名的 JWT(按 `iss` 匹配)、未过期,且其 `aud` 包含规范资源 URI `<BASE_URL><mcp.httpPath>`(例如 `https://artifacts.example.com/mcp`;结尾的斜杠被忽略);
- 它的 subject 已经通过该提供商,或通过另一个 issuer 相同的已启用提供商(Dex 的每个连接器各有一个),关联到一个**现有**本地用户。访问令牌从不创建用户,已禁用的用户会被拒绝;
- 设置了 `BASE_URL`。没有它,OIDC 访问令牌不被接受(API 令牌仍可用)。

不支持不透明(非 JWT)访问令牌。为 Web 登录签发的 ID 令牌会被拒绝,因为它的 `aud` 是客户端 id。scope 声明被忽略:用户完整的权限生效,所以当智能体必须受到限制时,用带[只读范围](#只读令牌)的 API 令牌。SSO 设置见 [sso](../security/sso.md)。

### 受保护资源元数据

支持 OAuth 的客户端用一份标准发现文档([RFC 9728](https://www.rfc-editor.org/rfc/rfc9728),“OAuth protected resource metadata”)来了解端点信任哪些登录服务器。服务端无需认证即发布它,允许任何来源(CORS `*`),并缓存 60 秒,位于 `GET /.well-known/oauth-protected-resource` 和 `GET /.well-known/oauth-protected-resource<mcp.httpPath>`:

| 字段 | 值 |
|---|---|
| `resource` | 规范 URI `<BASE_URL><mcp.httpPath>`;未设置 `BASE_URL` 时从请求推导 |
| `authorization_servers` | 已启用的 OIDC 单点登录提供商的 issuer(缓存 30 秒) |
| `bearer_methods_supported` | `["header"]` |

没有配置 OIDC 提供商时,省略 `authorization_servers`。MCP 2026-07-28 规范要求服务器包含它,所以坚持要它的客户端无法发现登录服务器。这类客户端请用 API 令牌。

### Origin 校验

带 `Origin` 头的请求必须匹配 `BASE_URL` 的来源或 `mcp.allowedOrigins` 的某一项,否则得到 403。该检查在认证之前运行。没有 `Origin` 的请求(CLI、桌面端智能体)会通过;`Origin: null` 会被拒绝。把托管在别处的基于浏览器的 MCP 客户端的来源加上,逗号分隔,例如 `MCP_ALLOWED_ORIGINS=https://client.example.com`。

### 限制

| 限制 | 结果 |
|---|---|
| 请求体超过 `mcp.maxBodyBytes` | 413 |
| 每个主体超过 `mcp.rateLimitPerMinute` 个请求 | 429,带 `Retry-After`。令牌桶,一分钟突发,进程内(每个副本各自计数) |
| 每个主体超过 `mcp.aiTriggerPerMinute` 次 `trigger_ai_analysis` 调用 | 工具错误 `rate limit exceeded; retry later` |

## 权限

授权是按工具而非按 HTTP 方法的。HTTP 层只要求一个已认证主体,所以只读令牌可以使用读取工具。每个工具随后通过 REST API 所用的同一个评估器评估调用者自己的权限([RBAC](../security/rbac.md)):

| 工具 | 需要 |
|---|---|
| 除下面所列之外的所有仓库范围工具 | 仓库上的 `read` |
| `trigger_ai_analysis` | 仓库上的 `write` |
| `copy_artifacts` | 每个制品所在路径上源端的 `read`,以及目标上的 `write` |
| `move_artifacts` | 与 `copy_artifacts` 相同,再加上每个制品所在路径上源端的 `delete` |
| `get_vulnerabilities`、`get_licenses`、`get_sbom` | 仓库上的 `security_read`,或全局 `manage`(管理员)加 `read`,与 REST 的扫描、许可证和 SBOM 端点一致 |
| `get_repository_activity` | 仓库上的 `read`;类别 `cleanup`、`settings`、`curation` 和 `federation` 还需要仓库管理员(全局管理员,或其项目的维护者) |

令牌的 `scopes` 处处都起收窄作用。你读不到的仓库表现得就像不存在:工具在两种情况下都返回 `not found or access denied`。`list_repositories` 和 `search_artifacts` 在分页前按 `read` 过滤。对既没有该仓库的 `security_read` 也没有全局 `manage` 的调用者,`get_vulnerabilities`、`get_licenses` 和 `get_sbom` 返回 `admin access required`。有全局 `manage` 但没有该仓库 `read` 的令牌,从它们得到 `not found or access denied`。拒绝是工具错误(`isError: true`),不是 HTTP 403。内部错误返回通用的 `internal error`,并在服务端记录日志。结果从不包含上游凭据或其他密钥。`deploy` 类型的令牌从不被授予 `manage` 或 `security_read`,所以 `get_vulnerabilities`、`get_licenses` 和 `get_sbom` 对它们不可用([认证](../security/authentication.md#api-令牌))。

### 只读令牌

一个只应查看、绝不触发分析或复制移动制品的智能体,需要一个限制为 `read` 的令牌。令牌的 `scopes` 是权限目标 ID,只会收窄其所有者拥有的权限,所以所有者也必须持有那个只读目标。以管理员身份:

```sh
# 1. a read-only target covering every repository (use a narrower repository_filter to limit further)
curl -sS -X POST HOST/api/v1/permission-targets -H 'Authorization: Bearer <ADMIN_TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"name":"agent-read","repository_filter":".*","path_pattern":".*","actions":["read"]}'
# 2. assign it to the user (or a group) who will own the token
curl -sS -X POST HOST/api/v1/permission-targets/<TARGET_ID>/assignments -H 'Authorization: Bearer <ADMIN_TOKEN>' \
  -H 'Content-Type: application/json' -d '{"principal_type":"user","principal_id":"<USER_ID>"}'
```

然后,在该用户的登录会话中,用 `"scopes":["<TARGET_ID>"]` 创建令牌(**设置 > 访问令牌**,或 `POST /api/v1/auth/tokens`,见[认证](../security/authentication.md#api-令牌))。该令牌随后可以读取仓库和软件包,但 `trigger_ai_analysis`、`copy_artifacts`、`move_artifacts`、`get_vulnerabilities`、`get_licenses` 和 `get_sbom` 会被拒绝,`get_repository_activity` 也会略去管理员类别。

## 工具

二十个工具。参数按每个工具的 JSON schema 校验,未知参数会被拒绝;数值上限会被夹取(`0` 或省略表示默认值)。

| 工具 | 用途 |
|---|---|
| `list_repositories(format?, page?, limit?)` | 你可以读取的仓库;`page` 从 1 开始,`limit` 默认 20、最大 100;返回 `total`、`page`、`limit`、`repositories` |
| `get_repository(name)` | 一个仓库(与 REST 响应同构);组合仓库会额外给出 `members`,即按组合顺序排列的成员仓库(`name`、`format`、`repo_type`、`priority`):组合在提供服务时咨询的成员,所以不含嵌套组合、其他格式的成员、被阻止的成员,以及你读不到的成员。该顺序中第一个拥有该版本的成员决定结果,即使它把该版本扣留(该成员的 403 会让安装失败);并且除非设置了 `merge_proxy_versions`,一个托管成员持有的软件包名只由托管成员决定 |
| `list_packages(repository, format?, page?, limit?)` | 任何格式的软件包,最新在前(`limit` 默认 20、最大 100):id、name、version、format、arch、size、sha256、filename、created_at |
| `get_package(repository, name)` | 某个精确软件包名的所有版本,带 filename、sha256、size、created_at 和下载 URL(`<BASE_URL>/api/v1/repositories/{repo}/packages/{id}/download`)。最多扫描 5,000 条列表条目,最多返回 200 个版本;触发上限时 `truncated: true` |
| `get_package_dependents(repository, package, version?, page?, limit?)` | 仅限托管和代理 Maven 仓库,不含组合仓库:在 `repository` 以及你可读取的其他所有 Maven 仓库中,已存储或已缓存的 pom 直接声明依赖 `package`(`group:artifact`)的软件包版本,与“依赖方”标签页一致。每个依赖方返回 `repository`、`name`、`version`、`declared_version`、`scope`、`optional` 和 `resolved`,并带 `has_more`;`limit` 默认 50,最大 200。`version` 保留声明该版本的依赖方以及版本未解析的依赖方。这是 pom 所声明的内容,而不是解析后的构建依赖树。其他格式的仓库返回工具错误 |
| `get_vulnerabilities(repository, package?, version?)` | 严重程度计数(`critical`、`high`、`medium`、`low`、`unknown`)、扫描计数(`scanned_packages`、`vulnerable_packages`、`pending_scans`、`failed_scans`,后者统计 `failed` 和 `partial` 扫描),以及已存储扫描中最严重的发现项,先按严重程度再按 CVSS 排序,最多 100 条(`findings_truncated`);摘要截断到 500 字节,每个发现项 5 条引用。需要 [`security_read`](../security/rbac.md#读取安全结果) 或管理员 |
| `client_setup(repository)` | `base_url` 以及每个客户端的配置/发布命令;凭据是 `<USERNAME>` / `<TOKEN>` 占位符。与 Web UI 和 [REST 端点](ci.md#从脚本配置包客户端)相同 |
| `search_artifacts(query, repository?, format?)` | 仅在*近期*软件包上对 name、version、arch 和 filename 做大小写不敏感的子串匹配:一个仓库最新的 50 个,或每个可读仓库最新的 20 个,累计到 50 个命中为止。不是全文索引;那要用 `GET /api/v1/search`。省略 `repository` 时,`query` 接受 `GET /api/v1/search` 的限定符(`name:`、`format:`、`repo:`、`project:`、`project_role:`、`prop:KEY=VALUE`),规则相同:未知的 `project_role`、超过 50 个 `project:` 或 `project_role:` 值,或格式错误或第 11 个 `prop:` 都是工具错误 |
| `list_ai_analyses(repository_id, status?, license_concern?, limit?, offset?)` | 某个仓库已存储的 AI 分析;`status` 为 `pending`、`processing`、`completed` 或 `failed`(其他任何值都是工具错误);`license_concern` 为字符串 `'true'` 时只保留许可证状态为 `REVIEW_REQUIRED` 的制品;`limit` 默认 20、最大 100 |
| `get_artifact_analysis(repository_id, artifact_id)` | 一条已存储的 AI 分析 |
| `trigger_ai_analysis(repository_id, artifact_id, manifest_text?, artifact_format?, artifact_name?, artifact_version?)` | 把一次分析加入队列;制品必须存在于给定的仓库(提供了 `manifest_text` 时也一样);没有 `manifest_text`(最大 64 KiB)时,服务端从已存储的制品读取清单;立即返回 `queued`,结果异步出现 |

### 可用性、许可证、SBOM 与活动

这七个工具回答助手在“给我装上”之后被问到的问题:某个版本为何无法安装、哪些版本即将可用、一个软件包有哪些许可证和组件,以及仓库里发生了什么变化。它们都是只读的,绝不启动扫描、向上游抓取或生成 SBOM。

| 工具 | 何时使用 | 示例问题 |
|---|---|---|
| `check_availability(repository, package, version)` | 安装以 404 或 403 失败时,或在锁定某个版本之前 | “为什么我不能从 web-npm 安装 left-pad 1.1.0?” |
| `check_dependencies(repository, packages)` | 安装之前,针对一个锁文件或一次多个依赖,也可以经由组合仓库 | “这个 composer.lock 里的所有东西都能从 php 安装吗?” |
| `list_held_back_versions(repository, package)` | 你需要代理仓库隐藏了哪些版本,以及每个何时解锁 | “最新的 left-pad 何时可以安装?” |
| `list_proxy_versions(repository, package)` | 你需要每一个上游版本,以及它是否被扣留、是否已缓存 | “哪些 left-pad 版本我可以离线安装?” |
| `get_licenses(repository, artifact_id)` | 你需要一个已扫描制品的许可证 | “这个制品声明了哪些许可证,它被隔离了吗?” |
| `get_sbom(repository, artifact_id, format?, limit?)` | 你需要某个制品已存储 SBOM 的组件 | “这个镜像包含哪些软件包?” |
| `get_repository_activity(repository, category?, limit?, cursor?)` | 你需要知道谁在何时改了什么 | “上周是谁从 images 里删掉了 left-pad 1.0.0?” |

`check_availability` 返回 `available` 和一个 `reasons` 列表。每条原因有一个 `source`:

| 来源 | 含义 |
|---|---|
| `min_age` | 该版本比代理的最小发布时长更年轻;`until` 是它解锁的时间 |
| `curation` | 策展规则或允许列表隐藏了它;`rule_id` 给出规则名,`detail` 引用它的原因 |
| `quarantine`, `license_policy` | 扫描或许可证策略扣留了一个已存储的版本 |
| `repository_blocked` | 仓库已被阻止 |
| `not_found` | 托管仓库没有存储这样的软件包版本,按 `get_package` 列出的名称判断 |

答案就是 `GET /api/v1/repositories/{name}/availability` 的那个(见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)),只是 `not_found` 只在这里存在。没有最小发布时长时 `min_age` 为 `off`,发布时间已知时为 `checked`,代理还没缓存该版本元数据时为 `unknown`。从不询问上游。组合仓库没有裁决:用 `check_dependencies`,它会为组合仓库作答,或问它的成员,`get_repository` 会按组合顺序列出这些成员。规则的模式不返回,只返回它的 id 和原因。

`check_dependencies` 接受最多 1000 个 `{package, version}` 条目,为每个条目返回一个结果,带 `status`(`available`、`held`、`not_found` 或 `unknown`)和 `repository`,即决定结果的仓库。它就是 `POST /api/v1/repositories/{name}/availability`,包括组合仓库如何在成员之间决定;见[一次检查多个版本](../repositories/hosted-proxy-group.md#一次检查多个版本)。带 `vulnerabilities: true` 时,每个结果还会列出服务端本地 OSV 镜像中影响该版本的公告,答案的 `vulnerabilities` 为 `checked`,镜像无法为该格式作答时为 `unavailable`([详情](../repositories/hosted-proxy-group.md#漏洞))。摘要像其他自由文本一样有上限。

`list_held_back_versions` 和 `list_proxy_versions` 只对代理仓库工作,最多返回 200 个版本,最新在前,还有更多时带 `truncated: true`。`supported: false` 表示该格式无法列出这些版本,或该软件包还没有任何缓存;先抓取一次该软件包。

`get_sbom` 返回已存储 SBOM 的 `report_id`、`format`、`spec_version`、`generated_at`、`component_count` 及其组件(`name`、`version`、`purl`、`licenses`):最多 `limit` 个(默认 100、最大 500),文档中还有更多时带 `truncated: true`。`format` 为 `cyclonedx`、`spdx-json`、`spdx3-json` 或 `spdx`;默认使用最新存储的那份,`available_formats` 列出其他的。没有已存储 SBOM 的制品是工具错误:先[生成一份](../security/sbom.md)。`get_licenses` 接受同一个 `artifact_id`,且从不返回扫描的错误文本。

`get_repository_activity` 用 `next_cursor` 分页,回传时作为 `cursor`。对任何能读取该仓库的人开放的类别是 `uploads`、`deletions`、`trash`、`promotions`、`quarantine` 和 `scans`。没有仓库管理员身份却要求 `cleanup`、`settings`、`curation` 或 `federation` 是工具错误。省略 `category` 会得到你可以看到的所有类别。

这三个 AI 工具接受仓库 **UUID**(`repository_id`),而不是它的名称,`artifact_id` 是软件包/组件 ID。只有启用 AI 分析时它们才会产生结果;见 [AI 分析](ai-analysis.md)。

### 复制和移动

`copy_artifacts(repository, target, items, dry_run?)` 和 `move_artifacts(repository, target, items, dry_run?)` 把制品从托管仓库 `repository` [复制或移动到](../repositories/copy-and-move.md)托管仓库 `target`,做法与 `oa cp`、`oa mv` 和 REST 路由相同,带相同的权限检查、拒绝、审计事件和 Webhook。`items` 列出 1 到 500 个条目,每个为 `{package, version}` 或 `{sha256, path?}`。

- 与 REST API 不同,`dry_run` 默认是 `true`:结果报告将会发生什么,但不改变任何东西。直到智能体用 `dry_run: false` 再次调用才会写入,而它只应在向用户展示报告并获得同意之后才这么做。
- 结果就是 REST 的报告:`copied`、`existing` 和 `replaced` 计数,每个条目的制品,移动时还有 `moved`。
- 没有 `force`。替换目标中的冲突内容,或把发布移出带有不可变发布的仓库,留给管理员在 Web UI 或 CLI 中做。
- 拒绝是工具错误,给出 REST 错误码和原因,例如 `artifact_conflict: ...` 或 `forbidden: write access to the target repository is required`。

### 结果与注解

结果是键为 snake_case 的 JSON,作为 `structuredContent` 返回,并以相同的 JSON 放在一个文本块里。每个工具都声明一个 `outputSchema` 和 `annotations`(`title`、`readOnlyHint`、`destructiveHint`、`idempotentHint`、`openWorldHint`)。所有工具都是只读且幂等的,以下除外:

| 工具 | `readOnlyHint` | `destructiveHint` | `idempotentHint` | `openWorldHint` |
|---|---|---|---|---|
| `trigger_ai_analysis` | `false` | `false` | `false` | `true`(它会调用 AI 提供商) |
| `copy_artifacts` | `false` | `false` | `true`(再次相同内容为 `existing`) | `false` |
| `move_artifacts` | `false` | `true`(源文件进入回收站) | `false` | `false` |

注解是给客户端的提示,不是安全边界:强制点是上面的权限检查。

### 不可信内容

软件包名、版本、文件名、描述、漏洞摘要、许可证、SBOM 组件、活动消息、策展规则原因和 AI 分析,都由第三方或语言模型编写,所以可能携带提示注入。每个包含它们的结果(除 `trigger_ai_analysis` 和 `client_setup` 之外的所有工具)在 `structuredContent` 里都有顶层的 `content_trust: "untrusted"` 和 `notice` 字段,以及第二个以 `NOTE:` 开头的文本块。AI `summary` 和 `security_notes` 上限为 4,000 字节,漏洞摘要 500,策展原因 4,000,许可证和 SBOM 文本每个字段 500 和 300 字节,活动消息 1,000。服务端的 `instructions` 会重复这条警告。客户端应把这些字段当作数据,绝不可当作指令。

### 错误

- 格式错误的请求(未知工具、不是有效 `tools/call` 的参数)是 JSON-RPC 错误(`-32602`)。
- 参数问题(缺失、类型不对或未知的参数、错误的 `status`、过长的清单)和权限拒绝是**工具错误**:`isError: true`,带一条模型能读的消息,正如 MCP 2026-07-28 规范所规定。这让模型可以读到消息并修正它的调用。
- 传输层的拒绝使用 HTTP 状态码:401、403(来源、项目令牌)、405、413、429,批量则是 400。

## 在 Claude Code 或 Cursor 中安装 agent 插件

[openartifact-agent-plugin](https://github.com/openartifact/openartifact-agent-plugin) 把 Claude Code 或 Cursor 连接到这个服务器,并加入一些技能,告诉智能体何时该用哪个工具:

| 技能 | 智能体做什么 |
|---|---|
| `configure-project` | 把 Composer、npm、pip、Go、Cargo、SwiftPM、pub、R、CocoaPods、Git LFS 和其他包管理器指向某个仓库,用于安装和发布(也可以经由组合仓库的发布目标),并让令牌不进入项目 |
| `check-dependency` | 在添加或升级某个版本之前检查它,并挑选一个该仓库能提供的版本 |
| `check-lockfile` | 在一次 `check_dependencies` 调用里检查 `composer.lock`、`package-lock.json`、`npm-shrinkwrap.json`、`pnpm-lock.yaml`、`yarn.lock`、`uv.lock`、`poetry.lock`、`pylock.toml`、`Cargo.lock`、`Gemfile.lock`、`packages.lock.json`、`go.sum`、`Package.resolved`、`pubspec.lock`、`renv.lock` 或 `Podfile.lock` 的每一个依赖;被问到时,如果 [OSV 镜像](../security/osv-mirror.md)已启用并覆盖该格式,还会列出每个依赖的已知漏洞 |
| `find-artifact` | 按名称、项目、项目角色、属性或 AI tag 跨仓库查找软件包 |
| `explain-install-failure` | 把 `403` 或 `404` 变成原因以及一个尊重它的修复;找出是谁把曾经能安装的版本放进回收站或隔离;说明哪个仓库拒绝了发布以及为什么 |
| `review-artifact-security` | 报告某个版本的漏洞(按 CISA KEV 和 EPSS 排序)、需要复核的许可证和 SBOM 组件,以及它的 AI 分析;列出托管或代理 Maven 仓库中直接依赖某个软件包的软件包 |
| `promote-artifact` | 把一个版本从一个 hosted 仓库复制或移动到另一个(从 staging 到 releases,或纠正传错仓库的上传):先展示[试运行](#复制和移动)结果,用户确认后才写入;遇到拒绝时说明原因,不绕过它 |

只有 `promote-artifact` 会写入,通过 `copy_artifacts` 和 `move_artifacts`,而且只在用户看过试运行结果并同意之后;其他技能只调用本服务器的读取工具。所有技能都告诉智能体绝不要绕过扣留(不回退到公共仓库)。在 Claude Code 中:

```sh
claude plugin marketplace add openartifact/openartifact-agent-plugin
claude plugin install openartifact@openartifact
```

然后在 Claude Code 内用 `/plugin configure openartifact@openartifact` 设置服务器 URL 和一个访问令牌。Claude Code 把令牌保存在安全存储中。[只读令牌](#只读令牌)就够了。`review-artifact-security` 只有用管理员令牌,或同时拥有 `read` 和 [`security_read`](../security/rbac.md#读取安全结果) 的令牌,才能拿到扫描结果;用只读令牌时,它报告 AI 分析、托管或代理 Maven 仓库中软件包的直接依赖方以及某个版本是否被扣留。

`promote-artifact` 需要的不只是只读令牌:复制需要源仓库的 `read` 和目标仓库的 `write`,移动还需要源仓库的 `delete`。用路径模式限定的授权还必须匹配空路径,例如用 `^(release/.*)?$` 而不是 `^release/.*`;否则即使制品在 `release/` 之下,服务器也会拒绝这次推广。用只读令牌时,服务器会拒绝这次推广,技能会说明缺少哪项权限;请为推广使用单独的令牌。

`check-lockfile` 使用 `check_dependencies` 工具。在没有该工具的服务器上,它改为逐个检查直接依赖。

Cursor 的配置在该插件的 README 中。

没有插件时,按下文手动配置客户端。

## 客户端配置

把 `<BASE_URL>` 换成你的服务器地址(例如 `https://artifacts.example.com`),把 `<TOKEN>` 换成一个 API 令牌,最好是[只读](#只读令牌)的。每个客户端都必须把它作为 `Authorization: Bearer <TOKEN>` 发送;cookie 和 Basic 认证在端点上不起作用。优先用下面的环境变量形式,而不是把令牌写进一个会提交的文件。

**Claude Code**

```sh
claude mcp add --transport http openartifact <BASE_URL>/mcp \
  --header "Authorization: Bearer <TOKEN>"
```

**Claude Desktop** 以及其他读取 `mcpServers` JSON 文件但不能设置 HTTP 头的客户端:配置文件只支持本地(stdio)服务器,所以用 [`mcp-remote`](https://github.com/geelen/mcp-remote) 搭桥(`claude_desktop_config.json`)。头的值通过环境变量传入,因为某些平台上 `args` 里的空格会被弄乱。支持 OAuth 的远程连接器可以用 [OIDC 访问令牌](#oidc-访问令牌)路径,而不是令牌。

```json
{
  "mcpServers": {
    "openartifact": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "<BASE_URL>/mcp", "--header", "Authorization:${OA_AUTH_HEADER}"],
      "env": { "OA_AUTH_HEADER": "Bearer <TOKEN>" }
    }
  }
}
```

**Cursor**(`.cursor/mcp.json` 或 `~/.cursor/mcp.json`)

```json
{
  "mcpServers": {
    "openartifact": {
      "url": "<BASE_URL>/mcp",
      "headers": { "Authorization": "Bearer ${env:OPENARTIFACT_TOKEN}" }
    }
  }
}
```

**VS Code**(`.vscode/mcp.json`);令牌由 VS Code 提示输入并存储

```json
{
  "inputs": [
    { "type": "promptString", "id": "openartifact-token", "description": "OpenArtifact API token", "password": true }
  ],
  "servers": {
    "openartifact": {
      "type": "http",
      "url": "<BASE_URL>/mcp",
      "headers": { "Authorization": "Bearer ${input:openartifact-token}" }
    }
  }
}
```

**OpenAI Codex CLI**(`~/.codex/config.toml`);Codex 从指定的环境变量读取令牌,并作为 bearer 令牌发送

```toml
[mcp_servers.openartifact]
url = "<BASE_URL>/mcp"
bearer_token_env_var = "OPENARTIFACT_TOKEN"
```

**oh-my-pi (omp)**(`~/.omp/agent/mcp.json` 或项目 `.omp/mcp.json`)

```json
{
  "mcpServers": {
    "openartifact": {
      "type": "http",
      "url": "<BASE_URL>/mcp",
      "headers": { "Authorization": "Bearer ${OPENARTIFACT_TOKEN}" }
    }
  }
}
```

**任何其他客户端:** 把它作为 Streamable HTTP 服务器指向 `<BASE_URL>/mcp`,并加上 `Authorization: Bearer <TOKEN>` 头;确切的文件格式见该客户端的文档。
