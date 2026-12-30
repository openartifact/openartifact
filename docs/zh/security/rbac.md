<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 4fb4a152eae4a97ae6e5eeead5270785e9813eb199c1fac4a8482dc402a0a885 -->

# RBAC：用户、用户组与权限目标

> 简体中文 · [English](../../security/rbac.md)

用这一页判定谁能读取、写入、删除或管理什么。每次请求的访问都由调用方的权限目标决定：针对仓库和路径的正则过滤，再加上一组动作。调用方如何登录见[认证](authentication.md)。

## 模型

一个**权限目标**包含：

| 字段 | 规则 |
|---|---|
| `name` | 最多 128 个字符 |
| `repository_filter` | 对仓库名匹配的正则 |
| `path_pattern` | 对制品路径匹配的正则 |
| `actions` | `read`、`write`、`delete`、`manage`、`annotate`、`security_read` 中的任意组合（`annotate` 只允许编辑[制品属性](../repositories/properties.md)，`security_read` 只允许读取[安全结果](#读取安全结果)，见下文） |

模式会被锚定（`^(?:pattern)$`），单独的 `*` 是 `.*` 的简写，空模式会被拒绝。已存储的无效模式不授予任何权限（会记录一条警告）。

一个目标会被**指派**给某个用户或某个用户组（`{"principal_type":"user"|"group","principal_id":"…"}`）。调用方持有指派给该用户的目标，加上指派给该用户所属用户组的目标。第一个匹配且包含所请求动作的目标授予访问；没有拒绝规则，所以访问是指派给它的全部目标的并集。

第一个迁移会预置两个目标：

| 目标 | 过滤 | 动作 | 指派给 |
|---|---|---|---|
| `admin-all` | `.*`, `.*` | read、write、delete、manage、annotate | `admin` 用户 |
| `anonymous-read` | `.*`, `.*` | read | 当 `ALLOW_ANONYMOUS_READ` 打开时，供匿名调用方查询 |

**“Admin” 不是一个标志位**：只要主体在仓库 `""` 和路径 `""` 上持有 `manage`，它就是管理员，也就是通过一个仓库过滤匹配一切、动作包含 `manage` 的目标获得的。`GET /api/v1/auth/me` 以 `is_admin` 报告这一点。

### 在 Web UI 中管理目标

**设置 > 权限** 列出每个目标以及它所指派给的用户和用户组。每一行有三个操作：

- **编辑**更改目标的名称、过滤和动作（`PATCH /api/v1/permission-targets/{id}`）。`admin-all` 和 `anonymous-read` 没有编辑操作，服务器也会拒绝更改它们。
- **管理指派**显示持有该目标的用户和用户组，并可以把它指派给另一个用户或用户组，或从某一个上收回（`/api/v1/permission-targets/{id}/assignments`）。移除使最后一个已启用的管理员成为管理员的那条指派会被拒绝。如果删除用户组或移除其成员后不再有已启用的管理员，同样会被拒绝（`409 conflict`）。由身份提供方管理的用户组以提供方为准：服务端只记录一条警告。
- **撤销**删除该目标。

**设置 > 用户组** 的**权限目标**列显示指派给每个用户组的目标，**设置 > 用户** 的**直接权限**列显示直接指派给该用户本人的目标。用户列表不解析用户组授予的权限：用户还同时持有其所属用户组持有的一切。

## 读取安全结果

`security_read` 适用于只需要扫描结果、不需要其他任何权限的工具和人员，例如仪表板或 SIEM 导出。可以把它指派给用户、用户组或服务账号，也可以在令牌的 `scopes` 中指定带有它的目标。在目标匹配的仓库上，它允许对以下内容发起 `GET`：

- [发现项列表、汇总和导出](findings.md)（`/api/v1/security/findings…`），且只显示这些仓库；
- 漏洞、许可证和机密扫描结果及其导出（`/api/v1/repositories/{name}/vuln/scans…`、`…/license/scans…`、`…/secrets/scans…`）；
- SBOM 以及 VEX 文档和决策（`…/sbom…`、`…/vex`、`…/vex/statements`），包括它们的签名形式（`?attest=`）；
- [MCP](../integrations/mcp.md) 工具 `get_vulnerabilities`、`get_licenses` 和 `get_sbom`。

它不授予任何其他权限：不能下载制品或列出软件包（`read`），不能启动扫描、隔离或做 VEX 决策，不能推送到问题跟踪系统或 Dependency-Track，也不能更改设置。没有任何其他操作隐含它，因此不属于全局管理员的 `read`、`write` 或 `manage` 目标打不开这些路由。全局管理员和项目维护者保留原有访问权限，读者通过 `read` 已经能看到的内容也不变。

扫描结果无法按制品路径精确过滤，因此目标的 `path_pattern` 必须是 `*` 或 `.*`；API 会拒绝其他值。部署令牌、项目令牌服务账号和匿名调用者永远得不到它。范围受限的令牌要求某个范围目标和令牌所有者的权限中都有 `security_read`（全局管理员的权限包含它）。

## 一个请求需要哪个动作

| 请求 | 动作 | 仓库 / 路径 |
|---|---|---|
| `/api/v1/*`（管理、扫描、用户、设置……） | `manage` | 全局 |
| `GET/HEAD /api/v1/repositories`、`/api/v1/search` | 任何已认证主体 | 结果按仓库用 `read` 过滤 |
| `GET/HEAD /api/v1/repository/{name}` | `read` | `{name}` |
| 安全结果的 `GET`：`/api/v1/security/findings…`，以及某仓库的 `…/vuln/scans…`、`…/license/scans…`、`…/secrets/scans…`、`…/sbom…`、`…/vex…`（不含 `…/gate`、`…/vex/suggestions`、`…/license/policies`） | `security_read` 或全局 `manage`；发现项路由还包括项目维护者（[安全结果](#读取安全结果)） | 匹配的仓库 |
| `/api/v1/repositories/{name}/debs…`、`…/packages…`、`…/comps…`（Debian/RPM 上传）、`…/uploads…`（预签名的 Raw 上传：创建并完成） | GET/HEAD `read`，POST/PUT `write`，DELETE `delete` | `{name}`，空路径 |
| `GET/PUT/PATCH /api/v1/repositories/{name}/artifacts/{id}/properties`、`DELETE …/properties/{key}`、`GET …/artifacts/search`（制品属性） | GET `read`；PUT、PATCH 和 DELETE `annotate` 或 `write`（二者之一） | `{name}`，空路径 |
| `POST /api/v1/bundles`、`/api/v1/bundles/{name}/{version}…`（发布捆绑包） | 任何已认证主体，之后由处理程序按捆绑包判定，见[捆绑包权限](../repositories/release-bundles.md#权限) | 捆绑包的源仓库和目标仓库 |
| `GET /api/v1/bundles`（列表）、`/api/v1/pipelines…` | `manage` | 全局 |
| `GET /api/v1/repositories/{name}/trash`、`POST /api/v1/repositories/{name}/trash/{kind}/{id}/restore` | `delete` | `{name}`，空路径 |
| `DELETE /api/v1/repositories/{name}/trash`（清空仓库回收站） | `manage`，或者是该仓库所属项目的项目维护者或所有者（[项目](projects.md)） | `{name}`，空路径 |
| `GET /api/v1/trash`、`POST /api/v1/trash/{kind}/{id}/restore`、`DELETE /api/v1/trash/{kind}/{id}` | `manage` | 全局 |
| 其他一切（软件包数据） | GET/HEAD/OPTIONS `read`，DELETE `delete`，其他方法 `write` | 见下文 |

`annotate` 比 `write` 窄：它只授权更改匹配仓库中制品的属性（不包含读取它们，所以要和 `read` 搭配）。它从不允许上传、更改或删除软件包数据，项目角色和匿名访问也都不授予它。读取属性和按属性搜索需要 `read`。

除 `write` 之外，完成一次预签名上传还要求你是创建它的那个用户，或者是管理员（否则返回 `403`）；见[预签名上传](../operations/storage.md#预签名上传)。

数据请求中仓库和路径的提取方式：

- `/repos/{name}/<path>`：仓库是 `name`，路径是它后面的部分。对于 `ivy`、`maven`、`raw` 和 `sbt`，也接受带标记的形式 `/repos/{ivy|maven|raw|sbt}/{name}/<path>`。
- `/v2/<name>/…`（Docker/OCI）：`<name>` 的第一段是仓库，其余部分是镜像；RBAC 路径是 `image/<kind>/<ref>`（例如 `org/team/app/manifests/1`）。单段的名称指向该仓库的默认镜像。

回收站权限（[回收站](../operations/trash.md)）取决于操作：

| 操作 | 需要 |
|---|---|
| 列出某个仓库的回收站、从它恢复一个条目 | 对仓库的 `delete` |
| 清空某个仓库的回收站 | 对仓库的 `manage`，或者是项目维护者或所有者 |
| 永久清除一个条目、列出全局回收站、恢复或永久清除整个仓库 | 管理员（`manage`） |

因此，能删除制品的人也能撤销这次删除。

- 删除一个仓库（`DELETE /api/v1/repository/{name}`）需要 `manage`，或者其项目的项目维护者或所有者。请求必须携带仓库名作为确认。
- [不可变发布](../operations/trash.md#不可变发布)的 `?force=true` 覆盖只对管理员生效。对其他人会被忽略，`409` 仍然成立。
- 在原生协议上和列表里，进入回收站的条目和仓库对任何主体都不可见。只有回收站端点能看到它们。

在此之上还适用的规则：

- 包含 `..` 段的路径，或者在用于命名仓库的段里含编码的 `/` 或 `\`，都会以 400 `invalid_path` 被拒绝。
- 用户设置了 `must_change_password` 时，除改密码和注销之外的一切都返回 403 `password_change_required`。
- 通过代理仓库和组合仓库的读取，会针对每个成员仓库按直接请求重新授权，所以公开的组合仓库绝不会暴露私有成员。见[托管、代理与组合仓库](../repositories/hosted-proxy-group.md)。
- [MCP 服务器](../integrations/mcp.md)使用同一个求值器，按工具而不是按 HTTP 方法：HTTP 层只要求一个已认证主体，各工具需要对仓库的 `read`，`trigger_ai_analysis` 需要 `write`，而 `get_vulnerabilities`、`get_licenses` 和 `get_sbom` 需要全局 `manage`，或对该仓库的 `security_read`（[安全结果](#读取安全结果)）。`get_repository_activity` 把管理员类别留给仓库管理员。仓库被拒绝或不存在时返回 `not found or access denied`。
- 静态 Web UI 资源不经 RBAC 直接提供。自助端点（修改自己的密码、自己的令牌、编辑自己的资料）跳过权限目标，但需要会话。
- 令牌的 `scopes` 只能收窄其所有者的权限：一个请求需要一个覆盖它的 scope 目标和一个允许它的所有者目标，无论该 scope 目标是否指派给所有者。`deploy` 令牌永远不会获得 `manage`（[令牌](authentication.md#api-令牌)）。

示例：CI 可以发布到 `releases-*` 仓库，但在其他地方只能读取：

```sh
# as an admin, via the API (session or access token with manage)
curl -sS -X POST HOST/api/v1/permission-targets -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"name":"ci-publish","repository_filter":"releases-.*","path_pattern":".*","actions":["read","write"]}'
curl -sS -X POST HOST/api/v1/permission-targets/<TARGET_ID>/assignments -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{"principal_type":"group","principal_id":"<GROUP_ID>"}'
```

## 服务账号

**服务账号**是用于自动化的非人类主体。

- 它有名称和描述，但没有密码，也没有邮箱。它无法登录 Web UI，也不会出现在用户列表里。
- 除此之外它表现得像用户：你可以把权限目标指派给它（`principal_type: "user"` 加上它的 id），它可以是用用户组的成员并持有[项目角色](projects.md)，它还拥有 API 令牌（`/api/v1/users/{id}/tokens`；deploy 令牌是有用的那种）。
- 管理员在 `/api/v1/service-accounts` 或 **设置 > 服务账号** 下管理服务账号。创建、更改和删除分别审计为 `service_account.created`、`service_account.updated` 和 `service_account.deleted`。
- 禁用它会让它的令牌立刻失效。删除它会移除它的令牌、指派、成员身份和[信任策略](../integrations/ci.md#免令牌-cioidc-令牌交换)。

服务账号通常的用途是 [CI OIDC 信任策略](../integrations/ci.md#免令牌-cioidc-令牌交换)，它让 CI 作业无需存储的密钥就能获得一个短期令牌。

## 管理 API

除自助那几行外，这些都需要管理员。

| 端点 | 说明 |
|---|---|
| `POST/GET /api/v1/permission-targets` | 创建 / 列出 |
| `GET/PATCH/DELETE /api/v1/permission-targets/{id}` | |
| `POST /api/v1/permission-targets/{id}/assignments` | 请求体 `principal_type`、`principal_id` |
| `DELETE /api/v1/permission-targets/{id}/assignments?principal_type=&principal_id=` | |
| `POST/GET /api/v1/users` | 创建请求体：`username`（3–64 个字符）、`email`、`full_name`、`password`（可选）、`disabled`、`must_change_password` |
| `GET/PATCH/DELETE /api/v1/users/{id}` | 管理员的 PATCH 可以设置 `disabled`、`must_change_password`、`password`；禁用会保留账号，阻止登录并撤销会话，管理员不能禁用自己。`DELETE` 会连同令牌、会话、成员身份和 SSO 绑定一起永久移除账号（想保留就用 `disabled`）；对自己的账号和对最后一个已启用的管理员会被拒绝（`409`）。自助编辑（仅会话）只限于 `email` 和 `full_name` |
| `POST/GET /api/v1/groups`、`GET/PATCH/DELETE /api/v1/groups/{id}` | 请求体 `name`、`description` |
| `GET/PUT /api/v1/groups/{id}/members` | `PUT` 请求体 `{"members":["<USER_ID>",…]}` 替换整个列表 |
| `POST/DELETE /api/v1/groups/{id}/members/{userId}` | 添加 / 移除一个成员 |
| `GET /api/v1/users/{id}/groups` | |

由 SSO 映射管理的用户组见 [sso.md](sso.md)。

## 项目

项目拥有仓库，它的成员可以访问项目下全部仓库。这是叠加在权限目标之上的（取并集，没有拒绝规则）；它从不取代权限目标。

### 成员身份授予什么

用户通过 `project_members` 行成为项目 P 的成员，或作为 P 的记录所有者（`owner_id`）而成为成员。用户还可以通过在项目上授权的用户组（`project_groups`）获得访问。在项目为 P 的每个仓库上，不论仓库名称或制品路径如何：

| P 中的角色 | 动作 |
|---|---|
| `viewer` | read |
| `developer` | read、write |
| `maintainer`、`owner` | read、write、delete |

用户组授权（`viewer`、`developer` 或 `maintainer`；`owner` 属于个人，不能授予用户组）适用于该用户组的每个成员。当用户持有多个授权（个人成员身份和任意数量的用户组）时，最高的角色胜出。

限制：

- 项目角色**从不授予 `manage`**。管理（`/api/v1/*`、用户、设置）仍然由权限目标决定，所以项目角色绝不会让任何人成为全局管理员。
- **内置的 `system` 项目**（id `00000000-0000-0000-0000-000000000001`）是默认项目，不授予任何权限：它的成员身份、角色和用户组授权都会被忽略。未指定 `project` 创建的仓库位于其中，并且只受权限目标管辖。
- 适用于会话和没有 scopes 的 API 令牌（令牌会继承其所有者的访问，与权限目标一样）。`scopes` 非空的令牌**没有**项目访问权：scopes 是权限目标 ID，只会收窄所有者的目标。匿名调用方永远没有项目访问权。`deploy` 令牌仍然永远不会获得 `manage`。
- 仓库列表（`GET /api/v1/repositories`）和搜索使用同一规则，所以成员能看到项目的仓库。
- 组合仓库只由它自己的项目授权；它的成员仍然被逐个重新授权（见上文），所以还需要对另一个项目里的成员仓库有访问权。

### 仓库如何获得项目

`POST /api/v1/repositories` 接受一个可选的 `project`（项目名）；不带它时，仓库创建在 `system` 项目中。未知的名称返回 404。全局管理员可以用 `PATCH /api/v1/repository/{name}` 和 `{"project":"<name>"}` 移动仓库（用 `"system"` 移回去）；访问立即改变。仓库响应在 `project` 里带上项目名。仓库名称在各项目间唯一。项目的维护者和所有者用 `POST /api/v1/projects/{project}/repositories` 在项目中创建仓库（受项目策略约束），并通过委托的仓库管理来管理它们（更新、删除、清理策略、配额、成员列表和清空回收站）；两个项目的所有者可以在它们之间转移仓库。见[项目](projects.md#仓库自助服务)。`POST /api/v1/repositories` 以及通过 `PATCH` 更改仓库的 `project` 仍然仅限管理员。仍拥有仓库的项目不能被删除（409）。

### 管理项目

`/api/v1/projects/**` 下的项目路由是项目作用域的：RBAC 中间件从调用方在 `{project}` 中的角色（`routeScope.project`，由 `EvaluateProject` 求值）来判定，而不是从全局 `manage` 权限。全局管理员是每个项目的隐式所有者。对于任何其他路由，项目角色仍然从不授予 `manage`。

门禁规则：

- `GET /api/v1/projects` 对每个已认证用户开放（列表是调用方的项目；`?all=true` 仅限管理员）。`POST /api/v1/projects` 需要管理员，或者在 `projects.self_create` 设置打开时任何真人用户都可以。
- `/api/v1/projects/{project}` 及其已记录的子路由需要下面列出的最低角色。在项目中没有角色的调用方得到 `404`，与未知项目相同；角色过低的成员得到 `403`。匿名调用方和 `deploy` 令牌被拒绝；带 scopes 的令牌没有项目角色。
- `/api/v1/projects/**` 下的任何其他子路径或方法都不是项目作用域的，会回退到全局 `manage`（默认拒绝）。
- 维护者只能添加、更改或移除 `maintainer` **以下**的成员和用户组；涉及 `maintainer` 或 `owner` 的更改需要所有者。记录所有者和最后一个所有者不能被降级或移除（`409`）。成员和用户组的更改在项目锁下串行执行。
- 策略字段（`allowed_formats`、`allowed_repo_types`、`repo_name_prefix`、`allow_public_repos`、`max_repositories`、`token_max_ttl_days`）只能由全局管理员设置；所有者发送其中之一会得到 `403`。

角色、创建规则、审计事件和完整路由列表：[项目](projects.md)。

| 端点 | 说明 |
|---|---|
| `POST/GET /api/v1/projects` | 创建（管理员，或任何开启了自助创建的用户，后者成为所有者，只能发送 `name`、`display_name` 和 `description`；名称 `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,99}$`；管理员还可以发送 `owner`（用户名）和策略字段；响应带一个由名称派生的 `slug`：转小写，把不是字母和数字的每一段字符变成一个连字符，所以 `Acme_Team` 是 `acme-team`；名称或 slug 冲突，例如 `acme-corp` 之后的 `Acme-Corp`，返回 409，而名称里没有字母或数字、或 slug 超过 64 个字符，返回 400）/ 用 `my_role` 列出调用方的项目（`{"projects":[…],"can_create":bool}`；管理员用 `?all=true`） |
| `GET/PATCH/DELETE /api/v1/projects/{project}` | `GET` viewer+；`PATCH`（owner）是对 `display_name` 和 `description` 的部分更新，管理员还可带策略字段；`DELETE`（owner）返回 204，在仍拥有仓库时以及对于 `system` 项目返回 409 |
| `GET /api/v1/projects/{project}/repositories` | viewer+；分页（`page`、`limit`） |
| `GET/POST /api/v1/projects/{project}/members`、`PATCH/DELETE /api/v1/projects/{project}/members/{user_id}` | 列出 viewer+，更改 maintainer+（见提权规则）；`POST` 接受 `user_id` 或精确的 `username`；`PATCH` 请求体 `{"role"}`；角色 `viewer`（默认）、`developer`、`maintainer`、`owner` |
| `GET /api/v1/projects/{project}/groups`、`PUT/DELETE /api/v1/projects/{project}/groups/{group}` | 用户组授权；`{group}` 是用户组 id 或它的精确名称；`PUT` 请求体 `{"role":"viewer\|developer\|maintainer"}`；更改需要 maintainer+ |
| `GET /api/v1/repositories/{name}/activity` | 对仓库的 read；读者看到制品事件（上传、删除、回收站、晋级、隔离），仓库管理员还能看到设置、清理和联邦事件以及按 actor 过滤；匿名调用方拿不到 actor 名称（[项目](projects.md#项目活动)） |
| `GET /api/v1/projects/{project}/activity` | viewer+；项目及其仓库的审计事件，keyset 分页，不含客户端地址（[项目](projects.md#项目活动)） |
| `GET/PUT /api/v1/admin/projects/settings` | 管理员；`{"self_create": bool}` |

### 缓存

项目成员身份、用户组授权和仓库所属的项目，与其他认证查询一样按请求路径缓存（`DB_AUTH_CACHE_TTL_MS`，默认 2000 ms）。通过本服务端做的每次成员、项目或仓库更改都会立刻使缓存失效。另一个副本，或者直接在数据库里做的更改，最迟在 TTL 之后可见，所以被移除的成员在那里还能保留访问权那么久。
