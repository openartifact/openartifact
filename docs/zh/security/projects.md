<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: dad5285941d210c0d3e8f37bddc40af8698c9872732debce95bc9e7df7dd977d -->

# 项目

> 简体中文 · [English](../../security/projects.md)

项目是仓库的所有权单位。每个仓库都恰好属于一个项目(未指定时属于内置的 `system` 项目),在项目中拥有角色的人员和用户组可以访问它的全部仓库。项目所有者和维护者自行管理成员,无需成为全局管理员。

项目访问被追加到[权限目标](rbac.md)之上(取并集,没有拒绝规则);它从不取代权限目标。数据平面访问如何由角色推导出来的说明见 [RBAC](rbac.md#项目)。

## 角色

角色排序为 `viewer` < `developer` < `maintainer` < `owner`。用户的有效角色取个人成员身份(或记录的所有者身份)与任何用户组授权中的最高者。全局管理员是每个项目的隐式 `owner`:对没有任何角色的管理员,`my_role` 报告 `owner`。

| 能力 | viewer | developer | maintainer | owner | 仅全局管理员 |
|---|:-:|:-:|:-:|:-:|:-:|
| 查看项目、它的仓库、成员和用户组 | x | x | x | x | |
| 读取项目仓库中的制品 | x | x | x | x | |
| 写入制品 | | x | x | x | |
| 删除制品,列出并恢复仓库回收站 | | | x | x | |
| 在项目中创建仓库(受策略约束) | | | x | x | |
| 更新、删除和配置项目的仓库(清理策略、配额、清空回收站) | | | x | x | |
| 查看项目的存储用量、配额和默认清理策略 | x | x | x | x | |
| 查看项目的活动(项目及其仓库的审计事件) | x | x | x | x | |
| 把仓库移动到另一个项目(同时是两个项目的所有者) | | | | x | |
| 创建、更改和删除项目的默认清理策略 | | | | x | |
| 添加、更改和移除 `maintainer` 以下的成员和用户组 | | | x | x | |
| 授予、更改或移除 `maintainer` 和 `owner` | | | | x | |
| 编辑 `display_name` 和 `description` | | | | x | |
| 删除项目(当它不拥有任何仓库时) | | | | x | |
| 在创建项目时指定 `owner` 或策略字段 | | | | | x |
| 设置项目的存储配额(其所有仓库的上限) | | | | | x |
| 更改策略字段(`allowed_formats`、`allowed_repo_types`、`repo_name_prefix`、`allow_public_repos`、`max_repositories`、`token_max_ttl_days`) | | | | | x |

项目角色从不授予全局 `manage` 权限:用户、用户组、权限目标、设置以及 `/api/v1/projects/**` 之外的所有其他 `/api/v1/*` 路由仍然只限管理员。唯一的例外是上表中的**委托仓库管理**:对于由(非 system)项目拥有的仓库,该项目的维护者或所有者可以通过 `PATCH` 和 `DELETE /repository/{name}`、`/repositories/{name}/cleanup-policies[...]`、`GET`、`PUT`、`DELETE /repositories/{name}/quota`、`GET /repositories/{name}/members` 和 `DELETE /repositories/{name}/trash` 的检查。这是一个单独的检查(`repo.admin`):它绝不会被仓库范围的 `manage` 权限目标满足,也绝不会由带作用域的、deploy 或匿名凭据获得。连仓库都无法读取的调用者会得到 `404`。Webhook、配额对账、用户组成员管理以及所有其他仓库子路由仍然只限管理员。仓库响应报告调用者的 `permissions.admin`。

### 仓库自助服务

`POST /projects/{project}/repositories` 接受 `POST /repositories` 的请求体(`project` 被忽略,由路径决定)并在项目中创建仓库,创建者不需要权限目标:项目角色已经授予了访问。对非管理员会强制执行项目策略:

| 策略字段 | 违反结果 |
|---|---|
| `repo_name_prefix` | 名称必须以它开头:400 |
| `allowed_formats`、`allowed_repo_types` | 400 |
| `allow_public_repos` 为 false | `public: true` 是 403 |
| `max_repositories` | 409 `project_repository_limit`(在项目行的锁下检查,所以并发创建不会超出) |
| 用户组 `member_repos` | 每个成员都必须能被调用者读取:403 |

全局管理员在两个路由上都绕过策略。非管理员的 `PATCH /repository/{name}` 可以更改 `description`、保留期、不可变性和上游设置,但不能更改 `project`、`blocked`、`presign_downloads` 或用户组的 `merge_proxy_versions`(依赖混淆防护,仅全局管理员)。更改代理的 `upstream_url` 来源或 `upstream_username` 会清除已存储的上游密码,除非在同一个请求中发送新的 `upstream_password`。除非项目允许,非管理员不能把仓库设为公开(403)。

`POST /projects/{project}/repositories/{name}/transfer` 携带 `{"to_project": "<name>"}` 在项目之间移动仓库。调用者必须是两个项目的所有者(管理员始终满足);在目标项目中没有角色的调用者得到 404,角色较低得到 403。非管理员转移还必须满足目标的策略(前缀、格式、类型、可见性、`max_repositories`)。仓库的存储用量随之转移:从源项目的计数器扣除、加到目标的计数器,当目标的[项目配额](#存储配额和清理默认值)无法容纳时,转移以 `409 project_quota_exceeded` 失败。

用户组授权可以取 `viewer`、`developer` 或 `maintainer`;`owner` 属于个人,不能授予用户组。内置的 `system` 项目不授予任何权限,而且无法删除(409)。

### 提权规则

对每一次成员和用户组变更强制执行,在项目行的锁下进行,所以并发请求无法破坏它们:

- **maintainer** 只能添加、更改或移除 `maintainer` **以下**的角色,对成员和用户组都是如此。授予 `maintainer` 或 `owner`,或者改动已经持有其中之一的人员或用户组,需要 **owner**。
- 没有人能授予高于自己角色的角色。
- 项目的**记录所有者**和**最后一个所有者**不能被降级或移除(409)。
- 用户组永远不会获得 `owner`。

### 404 与 403

在 `/api/v1/projects/{project}/**` 上:

| 调用者 | 结果 |
|---|---|
| 未认证 | 401 |
| 不是成员(或项目不存在) | **404**,两种情况相同,所以项目名称不会泄漏 |
| 角色低于该操作要求的成员 | **403** |
| 匿名调用者、`deploy` 令牌 | 被拒绝,永远不会获得项目角色 |

`scopes` 非空的令牌不会获得项目角色(scopes 是权限目标 ID;它们只能收窄)。没有 scopes 的令牌以其所有者身份的角色行动。

下表中未列出的子路径和方法回退到全局 `manage` 权限(默认拒绝),所以项目所有者无法到达未记录的路径。

## 创建项目

默认情况下只有全局管理员可以创建项目(`POST /api/v1/projects`、`oa project create`,或 Projects 页面上的 **New project**)。管理员可以在同一个请求中指定 `owner`(用户名,默认是调用者)并设置策略字段。

设置 **`projects.self_create`** 后,每个已认证的真人用户都可以创建项目并成为其所有者。会话和没有 scopes 的 `access` 令牌符合条件;`deploy` 令牌、旧式密钥和带 scopes 的令牌不符合。

| 位置 | 方式 |
|---|---|
| 配置文件 | `projects.selfCreate: true`([`openartifact.example.yaml`](../../../openartifact.example.yaml)) |
| 环境变量 | `OPENARTIFACT_PROJECTS_SELF_CREATE=true` |
| 管理界面 | **Settings > Project creation policy**(`/settings/project-policy`)里的自助开关 |
| API | `GET` / `PUT /api/v1/admin/projects/settings`,携带 `{"self_create": true}`(全局管理员) |

在管理员通过界面或 API 保存该设置之前,配置值或环境变量是默认值;保存过的值优先。如果已存储的值无法读取,自助创建处于关闭状态。

自助创建的项目:

- 归创建者所有,创建者被添加为 `owner`;
- 只接受 `name`、`display_name` 和 `description`;带 `owner` 或任何策略字段的请求会得到 403;
- 以默认策略开始:仅托管仓库、所有格式、仓库名称前缀 `<slug>-`、不允许公开仓库、最多 50 个仓库、令牌 TTL 上限 365 天。所有者不能更改这些;全局管理员可以。当非管理员[创建或转移仓库](#仓库自助服务)时会强制执行该策略。

`GET /api/v1/projects` 返回 `can_create`(管理员,或自助创建已开启),以便客户端显示或隐藏创建操作。列表中的每个项目还带有 `member_count`(直接成员)、`usage.size_bytes`(其仓库计数器的总和)、`usage.cache_size_bytes`(其代理缓存的大小,不计入配额),以及在设置了大小上限时的 `quota.limit_bytes`;这些会针对整个列表用分组查询计算;`q` 保留名称、slug 或显示名称包含它的项目。

## 项目令牌

项目令牌是属于某一个项目的 CI 凭据。每个令牌是它自己**服务账号**(一个隐藏用户,无法登录,从不出现在用户或成员列表中,并且在项目中正好持有该令牌的角色)的 deploy 令牌:

- `viewer` 令牌读取项目的仓库,`developer` 令牌还可以写入。其他项目、权限目标和整个管理 API(`/api/v1/**`,包括 `/auth/me`)用它们无法访问:同一个令牌访问另一个项目的仓库会得到 `403`。
- 签发需要**会话**(API 令牌不能签发令牌)。角色不能超过创建者自己的角色,并且上限为 `developer`;全局管理员算作所有者。
- 当项目限制令牌有效期(`token_max_ttl_days`)时必须提供过期时间,并且不能超过它。超出上限不超过五分钟的过期时间(客户端时钟偏快时会出现)会被设为上限。
- 一个项目最多有 100 个有效令牌,有效名称在每个项目中唯一(否则 `409`)。已撤销令牌的名称可以复用。
- 维护者、所有者和管理员可以列出并撤销项目的每个令牌;其他成员只能列出并撤销自己的。撤销在共享数据库的每个副本上立即生效(认证缓存随写入一并失效)。
- 当令牌的创建者被移出项目、禁用或删除时,他们在该项目中的所有令牌在同一个事务中被撤销。创建者通过用户组持有的访问仍然是一种成员身份,所以还要移除该用户组授权。
- 如果令牌的角色高于其创建者仍然拥有的角色,该令牌同样会被撤销,无论角色因何失去:角色变更、用户组成员关系(包括 SSO 登录带来的变化)、用户组被删除,或全局管理员授权被修改或移除。
- 过期的和已撤销的令牌及其服务账号由认证清理工作进程清除。
- 项目令牌**不包含在备份中**:恢复之后需要重新签发。

`project.token_created` 和 `project.token_revoked` 会以该令牌作为资源被审计。管理员的令牌列表(`GET /api/v1/admin/tokens`)对项目令牌显示 `project`、`project_role` 和 `created_by`。

## 存储配额和清理默认值

项目可以带有**存储配额**:它拥有的所有仓库的总大小和制品数量的上限,由全局管理员设置(`PUT /projects/{project}/quota`;所有者和维护者可以读取,不能更改)。它叠加在每个仓库的配额之上:上传必须同时满足仓库自己的限制**和**项目的限制,并且仓库限制不能超过项目限制(设置成高于它会得到 `400 validation_failed`;`0` 表示无限制,总是被接受,此时项目上限约束该仓库)。超过任何一个都会得到 `507 Insufficient Storage`,代码为 `quota_exceeded`。规则、计数器和重建对账的说明见[清理策略和存储配额](../repositories/cleanup-and-quotas.md#项目配额)。

成员可以用 `GET /projects/{project}/usage` 查看这些数字,或在项目页面的 **Usage** 分区查看:总计、项目配额及其警告阈值,以及每个仓库一行。代理仓库和组合仓库不保存上传的软件包,显示为不计量;代理仓库显示其缓存的大小。在 API 中,`size_bytes` 是配额所针对的计量大小,`cache_size_bytes` 是所有代理缓存的总和;两者相加即为 Web 界面显示的总大小。配额进度条不包含这些缓存。

项目还可以定义**默认清理策略**(`/projects/{project}/cleanup-policies`;成员读取,所有者和管理员写入)。默认策略适用于项目中每个没有启用自有清理策略的托管仓库;仓库自己启用的策略覆盖默认值。详情见[项目默认清理策略](../repositories/cleanup-and-quotas.md#项目默认清理策略)。

在 Web UI 中,项目配额(全局管理员可编辑,其他人只读)在 **Usage** 标签页,清理默认值(所有成员可见,所有者和管理员可编辑)在项目的 **Settings** 标签页。

## 审计事件

每次项目变更都会写入一条审计记录,项目位于 `project_id` 中:

| 操作 | 时机 |
|---|---|
| `project.created`、`project.updated`、`project.deleted` | 项目生命周期以及 `display_name` / `description` 的变动 |
| `project.policy_changed` | 某个策略字段发生变化(管理员) |
| `project.member_added`、`project.member_removed`、`project.member_role_changed` | 成员变动 |
| `project.group_added`、`project.group_removed`、`project.group_role_changed` | 用户组授权 |
| `project.token_created`、`project.token_revoked` | 项目令牌 |

`project.deleted` 以项目 ID 作为资源 ID,而不是 `project_id`:项目消失后,审计行的项目引用会被清除。更改自助创建设置记录为 `system.setting_changed`。用 [`GET /api/v1/admin/audit`](../integrations/api.md) 或 `oa audit list` 读取整个日志(全局管理员)。

### 项目活动

每个成员都可以读取自己项目的事件,无需成为全局管理员,用 `GET /projects/{project}/activity` 或项目页面的 **Activity** 标签页。该信息流包含 `project_id` 是该项目的条目(上表)+ 记录在项目今天所拥有的仓库上的条目(`repository_id`):`project.repository_created`、`project.repository_deleted`、`project.repository_transferred`,以及记录在该仓库上的事件。移动到另一个项目的仓库会把它的条目一并带走。记录在项目某个仓库上的条目也会出现:成功的发布(`artifact.uploaded`)、删除、晋级、隔离、设置更改和清理运行。下载不是审计事件(见[监控](../operations/monitoring.md#审计日志))。`project.token_created` 和 `project.token_revoked` 对查看者和开发者不显示在信息流中(令牌名称和角色是维护者级别的信息);维护者、所有者和全局管理员可以看到它们。

- 最新在前,键集分页,和管理员日志一样:`per_page`(默认 25,最多 100)、`cursor`(上一个 `next_cursor`)、`has_more`。没有总计,也从不对行计数。`actor` 和 `action` 是大小写不敏感的子串过滤器。
- 条目带有 `id`、`timestamp`、`action`、`actor`(用户或令牌名称)、`actor_type`、`message`、`resource_type`、`resource_id` 和 `repository_id`。它们绝不带有客户端 IP 地址:那留在管理员日志中。
- 条目还带有 `actor_name` 和 `subject`(与[管理员审计日志](../operations/monitoring.md#审计日志)相同的已解析名称)。`GET /repositories/{name}/activity?category=&package_name=&version=&cursor=&limit=` 返回单个仓库的时间线,最新在前,仅键集分页(`{data, per_page, has_more, next_cursor}`,没有计数),仓库页面的 **Activity** 标签页按天分组显示它,并按事件类型提供过滤器。任何能读取该仓库的人都可以调用它;看到什么取决于他们在该仓库上的角色:
  - 读者(任何能读取该仓库的人,包括公开仓库的匿名调用者)看到制品事件:`uploads`、`deletions`、`trash`、`promotions`(进入或离开某个晋级阶段)、`quarantine` 和 `scans`(检测到和已解决的漏洞发现,最多只含各严重级别的数量:点名具体公告的消息,例如 [OSV 镜像](osv-mirror.md)写入的消息,会留空)。不带 `category` 时他们正好得到这些;请求管理员类别会得到 `403`。
  - 仓库管理员(全局管理员、项目维护者或所有者、委托仓库管理员)还能看到 `settings`(`repository.created`、`repository.updated`,后者列出被更改字段的名称,绝不列出它们的值)、`cleanup`(策略更改、已启动的运行,以及每次删除内容的运行结果及计数)、`curation`(`curation.rule_created`、`curation.rule_updated`、`curation.rule_deleted`;管控模式的更改是 `settings` 事件)和 `federation`,并且可以按 `actor` 过滤。
  - 匿名调用者得到的条目不带 `actor` 和 `actor_name`,并且不能按 `actor` 过滤(`403`)。客户端地址永不返回。
  - `package_name` 和 `version` 只匹配记录了软件包版本的事件。
  - 上传在发布成功时记录(`artifact.uploaded`,带软件包和版本,raw 则带文件路径),所有格式都是如此;读取和下载不是事件。
- `GET /projects/{project}/activity/export?format=jsonl|csv` 下载同一个信息流(全部,可选地按 `since`、`until`、`actor`、`action` 收窄),可见性规则相同;字段和格式见[审计导出](../operations/monitoring.md#导出)。**Activity** 标签页有对应的按钮。
- 访问需要查看者角色:非成员得到 `404`,与不存在的项目相同,所以一个项目的活动绝不会泄漏到另一个项目。匿名、deploy 和带 scopes 的凭据不会获得项目角色,与所有其他项目路由一样。

## API

所有路径都在 `/api/v1` 下,JSON 是 snake_case,错误为 `{"error": message, "code": code}`。`{project}` 是项目名称。第二列是最低角色;"admin" 表示全局管理员。

| 路由 | 谁 | 说明 |
|---|---|---|
| `GET /projects` | 任何已认证用户 | `{projects, can_create}`:调用者的项目及 `my_role`;`?all=true` 仅限管理员 |
| `POST /projects` | 管理员,或任何拥有 `projects.self_create` 的真人用户 | 请求体 `name`、`display_name`、`description`;管理员可以加上 `owner` 和策略字段 |
| `GET /projects/{project}` | viewer | 包含 `my_role`、`repository_count`、`is_system` 和策略字段 |
| `PATCH /projects/{project}` | owner | `display_name`、`description`;策略字段需要管理员(owner 会得到 403) |
| `DELETE /projects/{project}` | owner | 204;当它拥有仓库时以及对于 `system` 项目返回 409 |
| `GET /projects/{project}/repositories?page=&limit=` | viewer | `{repositories, total, page, limit}`,活跃仓库,最新在前 |
| `POST /projects/{project}/repositories` | maintainer | `POST /repositories` 的请求体;201;策略错误 400/403,409 `project_repository_limit` |
| `POST /projects/{project}/repositories/{name}/transfer` | owner(并且是目标项目的 owner) | 请求体 `{to_project}`;另一个项目的仓库返回 404 |
| `GET /projects/{project}/members` | viewer | 每个成员有 `user_id`、`username`、`role` |
| `POST /projects/{project}/members` | maintainer | 请求体 `user_id` 或 `username`(精确),加上 `role`(默认 `viewer`);201 |
| `PATCH /projects/{project}/members/{user_id}` | maintainer | 请求体 `{role}` |
| `DELETE /projects/{project}/members/{user_id}` | maintainer | 204 |
| `GET /projects/{project}/groups` | viewer | |
| `PUT /projects/{project}/groups/{group}` | maintainer | `{group}` 是用户组 ID 或它的精确名称;请求体 `{role}`(`viewer`、`developer`、`maintainer`) |
| `DELETE /projects/{project}/groups/{group}` | maintainer | ID 或名称 |
| `GET /projects/{project}/tokens` | viewer | 维护者看到所有令牌,其他人只看到自己的;`{tokens}`,不含密钥 |
| `POST /projects/{project}/tokens` | viewer | 仅限会话;请求体 `name`、`role`(`viewer`、`developer`,最多是你自己的角色)、`expires_at`;201,密钥在 `token` 中,只显示一次;重名或已有 100 个有效令牌时 409 |
| `DELETE /projects/{project}/tokens/{token_id}` | viewer | 对他人的令牌需要 maintainer;204 |
| `GET /projects/{project}/usage` | viewer | `{project, size_bytes, cache_size_bytes, artifact_count, quota, repositories}`:总计(`size_bytes` 不含代理缓存,`cache_size_bytes` 为代理缓存)、项目配额,以及每个活跃仓库一行(`name`、`format`、`repo_type`、`size_bytes`、`artifact_count`、仓库限制、`quota_enforced`) |
| `GET /projects/{project}/activity?per_page=&cursor=&actor=&action=` | viewer | `{data, per_page, has_more, next_cursor}`:项目及其仓库的审计事件,最新在前,仅键集分页(见[项目活动](#项目活动)) |
| `GET /projects/{project}/quota` | viewer | 项目配额:`max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`、`current_size_bytes`、`current_artifact_count`、`usage_percent`、`enforced`、`updated_at` |
| `PUT /projects/{project}/quota` | admin | 请求体 `max_size_bytes`、`max_artifact_count`、`warn_threshold_percent`(省略的字段保持原值,`0` = 无限制);owner 得到 403,负数上限或超出 0-100 的阈值是 400 `validation_failed` |
| `GET /projects/{project}/cleanup-policies` | viewer | `{policies}`,项目的默认策略 |
| `POST /projects/{project}/cleanup-policies` | owner | 请求体和校验与仓库清理策略相同;201 |
| `PUT`, `DELETE /projects/{project}/cleanup-policies/{id}` | owner | 部分更新;删除返回 204 |
| `GET`, `PUT /admin/projects/settings` | admin | `{self_create: bool}` |

`GET /api/v1/auth/me` 在 `projects: [{name, role}]` 中列出调用者自己的角色(管理员在那里不会得到隐式条目)。

### 从 CLI 操作

```sh
oa project create platform --display-name "Platform team"
oa project show platform                      # includes my_role
oa project update platform --description "Build and release tooling"
oa project add-member platform --username alice --role developer
oa project set-role platform <user-id> maintainer
oa project add-group platform "ci users" --role developer   # group name or id
```

完整的命令列表见 [CLI 参考](../integrations/cli.md)。
