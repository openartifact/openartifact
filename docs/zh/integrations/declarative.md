<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: d23b22a88745c4ad0cb3584a76ed3d4d8b1d971de985068a845cc31fe4ca8d45 -->

# 声明式配置(`oa apply`)

> 简体中文 · [English](../../integrations/declarative.md)

`oa apply` 读取 YAML 清单,让 OpenArtifact 服务端与之一致:用户、服务账号、用户组、项目、仓库、权限目标、CI 信任策略、SSO 提供方、Webhook、存储层级和分层策略。它是幂等的,所以你可以从笔记本、从 CI,或在每次部署时从 Kubernetes Job 运行它。`oa diff` 显示将会发生哪些变更,`oa export` 把服务端当前状态写回清单。

三个命令都调用管理 API,所以它们需要一个管理员令牌(`OA_TOKEN`,或 `oa auth login`)。服务端和令牌的设置见 [CLI](cli.md)。

```sh
oa diff   -f examples/declarative            # what would change? exit 2 when something would
oa apply  -f examples/declarative            # create and update
oa apply  -f examples/declarative --prune    # also delete what apply created and you removed
oa export -o exported/                       # server state to manifests
```

每一种对象的现成清单在 [`examples/declarative/`](../../../examples/declarative)。

## 清单格式

一个清单文件包含一个或多个 YAML 文档,以 `---` 分隔。每个文档都有相同的四个字段:

```yaml
apiVersion: openartifact.io/v1     # the only version
kind: Repository
metadata:
  name: npm-hosted
spec:
  format: npm
  description: Internal npm packages
```

- 未知字段是错误,不是被忽略。问题以 `file:line` 一次性全部报告:`repos.yaml:6: Repository/x: format: invalid value "nope" (one of "cargo", ...)`。
- `spec` 是你列出的字段的目标状态。没有写出的字段在服务端不会被改动,所以清单可以是部分的。要重置某个字段,就写出它的值。
- `-f` 接受一个文件、一个目录(只认 `*.yaml` 和 `*.yml`;加 `-R` 会进入子目录)或 `-`(表示标准输入),并且可以重复。对象按依赖顺序应用,与文件顺序无关。
- 同一个 kind 和 name 出现两个文档是错误。

`oa apply -f DIR --validate-only` 离线检查清单,不需要服务端或令牌。

### 类型

| Kind | `metadata` | 身份 | Spec 字段 |
|---|---|---|---|
| `User` | `name` | 用户名 | `email`、`full_name`、`disabled`、`must_change_password` |
| `ServiceAccount` | `name` | 账号名(用户名和服务账号名共用一个命名空间) | `description`、`disabled` |
| `Group` | `name` | 用户组名 | `description`、`members`(用户名或服务账号名) |
| `Project` | `name` | 项目名 | `display_name`、`description`、`allowed_formats`、`allowed_repo_types`、`repo_name_prefix`、`allow_public_repos`、`max_repositories`、`token_max_ttl_days`、`members`(`username` 或服务账号名、`role`)、`groups`(`group`、`role`) |
| `Repository` | `name`、`project`(可选) | 仓库名 | `format` 和 `repo_type`(不可变)、`description`、`public`、`presign_downloads`、`trash_retention_days`、`immutable_releases`、`allow_full_unpublish`(托管 npm)、`quota`、`cleanup_policies`;代理:`upstream_url`、`upstream_username`、`upstream_password`、`upstream_proxy_mode`、`upstream_proxy_url`、`upstream_proxy_username`、`upstream_proxy_password`、`cache_ttl_seconds`、`negative_cache_ttl_seconds`、`max_stale_seconds`、`min_age_hours`、`cache_max_age_days`、`cache_max_idle_days`、`curation_mode`、`npm_audit_upstream`(npm proxy)、`curation_rules`(`action`、`package_pattern`、`version_pattern`、`reason`);Raw 代理:`upstream_urls`(代替 `upstream_url`;[多个上游](../repositories/hosted-proxy-group.md#一个-raw-代理中的多个上游))、`retain_cached_files`([保留文件](../repositories/hosted-proxy-group.md#保留文件));代理:`skip_metadata_only_findings`([仅元数据的版本](../security/findings.md#仅元数据的版本与缓存来源));组合:`member_repos`、`merge_proxy_versions`、`login_challenge`;托管 rpm:`sign_packages`;托管 docker:`honour_quay_expiry`(不能与 `immutable_releases` 同时使用;见 [Quay 镜像过期](../formats/docker.md#quay-镜像过期)) |
| `PermissionTarget` | `name` | 目标名(全局唯一) | `repository_filter`、`path_pattern`(两者都是正则表达式)、`actions`、`assignments`(`users` 和 `groups` 里的用户名或服务账号名) |
| `OIDCTrustPolicy` | `name` | 策略名(全局唯一) | `issuer`、`audience`、`service_account`(名称)、`conditions`(`claim`、`patterns`)、`token_ttl_seconds`、`enabled`、`discovery`(`mode`、`jwks`)、`allow_private_issuer`、`token_kind` |
| `SSOProvider` | `name`(即 slug) | slug | `kind`(不可变)、`display_name`、`icon`、`enabled`、`auto_provision_users`、`link_by_email`、`claim_mapping`、`group_mapping`、`permission_mapping`、`oidc_config`、`saml_config` |
| `Webhook` | `name`、`repository`(全局 Webhook 留空) | `name`,或 `repository/name` | `url`、`events`、`secret`、`content_type`、`payload_format`、`ssl_verify`、`max_retries`、`timeout_seconds`、`enabled` |
| `StorageTier` | `name` | 层级名 | `backend`(不可变,必须是已有的[存储后端](../operations/storage-tiering.md))、`rank`、`promote_on_read` |
| `TierPolicy` | `name` | 策略名 | `target_tier`、`from_tier`、`enabled`、`position`、`min_age_seconds`、`min_idle_seconds`、`min_size_bytes`、`max_size_bytes`、`repo_glob`、`exclude_repo_glob`、`repo_types`、`path_glob`、`formats` |

字段名和取值与 REST API 相同(见 [REST API](api.md) 和 `internal/api/openapi.json`)。各类型的说明:

- **Repository**: `metadata.project` 把仓库放进一个[项目](../security/projects.md);项目的策略(名称前缀、格式)随之生效。仅限代理、仅限组合和仅限 rpm 的字段用在其他仓库类型上会被拒绝。`cleanup_policies` 按每条策略的 `name` 比较。`curation_rules`(见[软件包策展](../repositories/hosted-proxy-group.md#软件包策展))按 `action`、`package_pattern` 和 `version_pattern` 比较:清单里没有的规则会被删除,`reason` 变了会被更新,列表顺序无关紧要。组合仓库在其成员之后应用。
- **Project**: `members` 和 `groups` 按用户名和用户组比较,所以增加或删除一条只影响那一条。`allowed_formats` 不能是空列表;不写它表示允许每一种格式。项目最初的所有者不能通过 `members` 移除。
- **Group**: `members` 按用户名和服务账号名组成的集合比较。除非你传 `--with-members`,`oa export` 不会导出它,因为成员关系常由 SSO 用户组映射管理。
- **User**: 清单不能设置密码。新建的用户没有密码,直到管理员设置一个,或他们通过 SSO 登录;用 `must_change_password` 在首次登录后强制修改。用 `--prune` 删除一个 `User` 清单只会停用该账号(服务端从不硬删除用户),并且 `oa` 不会再次清理已停用的用户。
- **ServiceAccount**: 用于自动化的非人类账号。它不能登录,没有密码和邮箱;清单只创建账号,它的令牌通过 API 或 [CI 信任策略](ci.md)签发。名称由 3 到 64 个字母、数字、`-` 或 `_` 组成,且不能修改;没有用户能与之共用。凡是接受用户名的地方都可以写服务账号名:`Group` 的 `members`、`Project` 的 `members` 和 `PermissionTarget` 的 `assignments.users`。与用户不同,服务账号会被彻底删除:`--prune` 连同它的令牌、用户组成员关系、项目角色、权限分配和信任策略一起移除,而且即使它已停用,`oa` 也会清理它。
- **PermissionTarget**: `assignments.users` 和 `assignments.groups` 是集合;目标会被调和为恰好列出这些主体。
- **OIDCTrustPolicy**: 让一条流水线的 CI 作业用它自己的 OIDC ID 令牌换取 `service_account` 的短期令牌,该账号必须是清单中或服务端已有的 `ServiceAccount`。`conditions` 按 `claim` 比较(一个 claim 只出现一次):所有条件都必须通过,而一个条件只要它的任一 `patterns` 匹配就算通过;两个列表的顺序都无关紧要。`token_ttl_seconds` 为 60 到 3600,默认 900,`enabled` 默认为 true。`oa` 离线检查字段的限值;对于每个客户共用的 CI 签发方(GitHub Actions、gitlab.com),除非某个条件用一条以字面字符开头的模式锁定诸如 `repository` 这样的身份 claim,否则服务端会拒绝该策略,`oa` 原样打印那个错误。`claim` 可以是指向嵌套 claim 的点分路径,例如 `kubernetes.io.namespace`。`discovery.mode` 取 `anonymous`(默认)、`serviceaccount`(Kubernetes API 服务器,用服务端自己的服务账号令牌读取)或 `static`(内联公钥 `jwks`,从不获取);`allow_private_issuer` 为该策略放行私有签发方地址,与 `static` 一起使用时会被拒绝。`token_kind` 为 `deploy`(默认)或 `access`;`access` 策略在服务账号拥有 `manage` 时签发可使用管理 API 的令牌([能管理的令牌](ci.md#能管理的令牌))。更新时 `discovery` 对象整体替换。策略的 `issuer`、`audience`、条件和 discovery 见 [CI 信任策略](ci.md#kubernetes-与-tekton-服务账号)。
- **SSOProvider**: OIDC 的 `client_secret` 在 `oidc_config` 中是必填的(写作 `secretRef`),除非 `client_auth` 是 `private_key_jwt` 或 `federated`(见[客户端身份验证](../security/sso.md#客户端身份验证))。`client_key` 也写作 `secretRef`。
- **Webhook**: Webhook 名在每个仓库内唯一;`oa` 把仓库 Webhook 报告为 `repository/name`。
- **StorageTier** 和 **TierPolicy**:见[存储分层](../operations/storage-tiering.md)。层级的 `backend` 必须在 `oa apply` 运行之前已存在;用 `oa storage create` 创建它。主层级由服务端创建,`--prune` 永远不会改动它。

### 示例:供 CI 使用的服务账号

一个服务账号、它需要的权限,以及让某个仓库的 GitHub Actions 作业用其 ID 令牌换取该账号短期令牌的信任策略([`ci-oidc.yaml`](../../../examples/declarative/ci-oidc.yaml)):

```yaml
apiVersion: openartifact.io/v1
kind: ServiceAccount
metadata:
  name: ci-publisher
spec:
  description: Publishes release builds from GitHub Actions
---
apiVersion: openartifact.io/v1
kind: PermissionTarget
metadata:
  name: ci-publisher-npm
spec:
  repository_filter: "npm-hosted"
  path_pattern: ".*"
  actions: [read, write]
  assignments:
    users: [ci-publisher]
---
apiVersion: openartifact.io/v1
kind: OIDCTrustPolicy
metadata:
  name: github-release
spec:
  issuer: https://token.actions.githubusercontent.com
  audience: https://oa.example.com
  service_account: ci-publisher
  conditions:
    - claim: repository
      patterns: [acme/shop]
    - claim: ref
      patterns: ["refs/tags/v*"]
  token_ttl_seconds: 900
  enabled: true
```

## 密钥

清单从不包含密钥。改为写一个 `secretRef`;`oa` 在运行它的机器上解析它:

```yaml
spec:
  upstream_url: https://registry.npmjs.org
  upstream_username: ci-reader
  upstream_password:
    secretRef: {env: NPM_UPSTREAM_PASSWORD}     # or: {file: /run/secrets/npm-upstream}
```

- `env` 读取环境变量,`file` 读取文件(末尾换行会被去掉)。未设置或空值是错误。
- 所有将要发送的密钥都会在做出第一处变更之前解析,所以缺少变量会中止整次运行,不改变任何内容。
- 服务端从不返回密钥。服务端报告为已设置的密钥不会被比较,也不会再次发送,除非你传 `--force-secrets`。要轮换一个,就改它的值并运行 `oa apply --force-secrets`。
- 计划、表格和 `-o json` 输出把密钥显示为 `(secret, will be sent)`,绝不显示其值。
- 服务端不说明密钥是否已设置的地方(代理仓库的 `upstream_password` 和 `upstream_proxy_password`),`oa` 在创建该对象时发送它,或配合 `--force-secrets` 发送。改动 `upstream_url`(它的源)或 `upstream_username` 会让服务端丢弃已存的密码,所以 `oa apply` 在没有 `--force-secrets` 时拒绝该更新,并告诉你传上它。

## 读懂计划

```text
$ oa diff -f examples/declarative
+ Repository/npm-hosted (create)
+   format: "npm"
+   quota.max_size_bytes: 10737418240
~ Repository/npm-proxy (update)
-   description: "Cache of the public npm registry"
- Webhook/old-sink (delete, managed by oa apply)

Plan: 1 to create, 1 to update, 1 to delete, 12 unchanged.
```

`oa diff` 和 `oa apply` 打印同一个计划;`apply` 随后运行它并打印结果表(`ok`、`FAILED: ...`、`skipped`)。

| 退出状态 | `oa diff` | `oa apply` |
|---|---|---|
| 0 | 服务端与清单一致 | 全部已应用 |
| 1 | 错误(清单无效、服务端不可达、计划有问题、某处变更失败) | 同上 |
| 2 | 有变更 | 不使用 |

`-o json`(或全局的 `--format json`)把计划打印成 JSON,含 `summary` 和 `items`(`action`、`kind`、`name`、`changes`),供脚本使用。

### `apply` 拒绝做的事

下面这些会在任何变更之前中止,所以计划绝不会因为它们只应用一半:

- 某个**不可变**字段不同(`Repository` 的 `format` 和 `repo_type`、`SSOProvider` 的 `kind`、`StorageTier` 的 `backend`)。错误会指出是哪个字段。把清单改回去,或删除该对象后重新 apply 来重建它。
- 某个引用指向的对象既不在清单里,也不在服务端上(项目成员既不是用户也不是服务账号、信任策略的服务账号不存在、分层策略的层级不存在)。
- 两个现存对象共用了你清单里用的名字。
- 某个密钥无法解析。

应用过程中的失败会中止整次运行,后续对象被报告为 `skipped`。用 `--continue-on-error`,其余每处变更仍会尝试(依赖失败对象的对象会自行失败);退出状态仍然是 1。

顺序:用户、服务账号、用户组、项目、仓库、权限目标、信任策略、SSO 提供方、Webhook、存储层级、分层策略。删除按相反顺序执行。

`--kind K`(可重复)把运行限制在一种或多种类型,例如 `oa apply -f . --kind Repository --kind Webhook`。

## 归属、接管与清理

`oa apply` 把它创建或更新的每个对象记入服务端表 `declarative_objects`(kind、name、对象 id,以及所应用 spec 的哈希)。该记录就是归属标记。

- **接管。** 为一个已存在的对象应用清单——它由 UI 或 API 创建——会让 `oa` 接管它:写入标记,清单里的字段被调和。如果没有任何不同,`oa diff` 仍然报告无变更。
- **`--prune`** 删除有标记、但已不在你传入的清单里的对象。没人用 `oa` 应用过的对象绝不会被它删除。
- **`--prune-all`** 删除(限定类型内)不在清单里的每个对象,无论有无标记。它会跳过 `User` 和 `ServiceAccount` 类型,除非你用 `--kind User` 或 `--kind ServiceAccount` 指名它们。
- 清理相对于你传入的清单。`oa apply -f team-a/ --prune` 会删除不在 `team-a/` 里、但受管理的对象,包括那些从 `team-b/` 应用的。每个服务端用一个清单目录树,或用 `--kind` 限定运行范围。
- **绝不清理**,两个旗标都一样:预置权限目标 `admin-all` 和 `anonymous-read`、系统项目、引导 `admin` 用户和主存储层级。名字匹配到多个现存对象的对象也不会被清理。
- 标记不属于[备份](../operations/backup.md)。恢复之后,在有一次 `oa apply` 重新记录归属之前,`--prune` 什么也不删;`--prune-all` 不受影响。
- 清理一个 `Repository` 会像 `oa repo delete` 那样连同其制品删除仓库。运行 `oa apply --prune` 之前先审阅 `oa diff --prune`。

## 导出

```sh
oa export                              # YAML stream on stdout
oa export -o exported/                 # one file per object: exported/repository/npm-hosted.yaml
oa export --kind Repository --kind Webhook
oa export --with-members               # include Group members
```

导出写出的清单格式与 `apply` 读取的相同,所以 `oa export -o exported/ && oa diff -f exported/ -R` 退出码为 0(文件按类型写入各自的子目录,所以需要 `-R`)。密钥会被占位符替换,占位符指明一个环境变量,例如 `secretRef: {env: OA_WEBHOOK_AUDIT_SINK_SECRET}`。把导出应用到另一个服务端之前先设置该变量。服务端不说明代理仓库是否设了 `upstream_password` 或 `upstream_proxy_password`,所以导出会省略它们;你自己为每个加上 `secretRef`。仓库导出时 `metadata.project` 设为其所在项目(默认仓库为 `system`)。把导出应用到一个其中部分对象已存在的服务端,会接管它们。`User` 对象只在你指名 `--kind User` 时才导出;服务账号和信任策略默认导出,所以一次导出只要在某个用户组、项目或权限目标里写到了服务账号,也会包含该账号。令牌不导出。

## Web UI

管理员可以在 Web UI 的**设置 > 系统 > 声明式配置**下做同样的事:粘贴 YAML 或加载文件,审阅变更列表(逐字段列出将创建、更新或删除什么),确认后应用,并把当前配置下载为清单。该页面在服务端内运行与 `oa` 相同的引擎,用你自己的凭据发送每处变更,所以它需要和 CLI 相同的权限,应用相同的授权,并记入你名下的审计。

该页面使用三个端点,都仅限管理员:

| 端点 | 用途 |
|---|---|
| `POST /api/v1/admin/declarative/diff` | 某份清单的计划。不做任何变更。 |
| `POST /api/v1/admin/declarative/apply` | 应用一份清单,并随计划返回每一项的结果。同一时间只运行一次 apply(否则 `409 apply_in_progress`)。 |
| `GET /api/v1/admin/declarative/export` | 当前状态,以 YAML 附件返回(`kind` 可重复,`with_members=true`)。 |

`diff` 和 `apply` 的请求体是 `{"manifest": "<YAML stream>", "kinds": [], "prune": false, "prune_all": false, "force_secrets": false, "continue_on_error": false, "secrets": {"NAME": "value"}}`。有问题的清单会以 `422 manifest_invalid` 应答,并附上每个问题及其行号;无法应用的计划以 `422 plan_invalid` 应答。

密钥的处理与 CLI 不同:服务端从不为一份清单读取自己的环境或文件。`env` 的 secretRef 从请求的 `secrets` 映射填充(页面会索要每个值,只发送一次,不保存它),缺少值会以 `422 secrets_missing` 应答,`file` 的 secretRef 会被拒绝。

## 已知限制

- `User` 清单没有密码字段,用户也不能被硬删除:`--prune` 只会停用该账号。
- `ServiceAccount` 清单没有令牌:用 API 创建它们,或让信任策略签发。一个尚不存在的项目的 `members` 中第一个 `owner` 会成为其所有者,该所有者必须是人类用户,不能是服务账号。
- Webhook 投递 URL 在 Webhook 创建或变更时由服务端解析。无法解析、或指向私有地址的主机会被服务端拒绝,`oa` 原样打印该错误。
- 制品、令牌、扫描和审计数据不是配置,不在这里管理。
- 目录只扫描 `*.yaml` 和 `*.yml`。JSON 清单可以通过 `-f -` 使用(JSON 是合法的 YAML)。

## 嵌入引擎

这些命令背后的引擎是公开的 Go 包 `github.com/openartifact/openartifact/pkg/declarative`,因此其他控制器能以与 `oa apply` 和 `oa diff` 完全相同的语义进行调和:

- `Load`、`Prepare`、`Execute` 和 `Export` 处理整套清单(也就是这些命令所做的事)。
- `Reconciler` 一次观察、创建、更新和删除一个对象(`ParseObject` 把一个清单文档转换成 `Object`)。它不写归属标记,也从不清理:这部分记录由调用方负责。
- 通过小巧的 `API` 接口(`Do`)访问服务端;`NewClient` 是其 HTTP 实现,任何其他实现(内存中的假实现、带额外中间件的客户端)都以同样方式接入。

## GitOps

容器镜像把 `oa` 放在 `/usr/local/bin/oa`,所以清单可以从运行服务端的同一个镜像应用。把清单放在 ConfigMap 或 Git 仓库里,管理员令牌和密钥值放在 Secret 里,每次安装或升级后运行 `oa apply`。该命令是幂等的,所以每次同步时运行它都安全。

### Kubernetes Job(Helm hook)

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: openartifact-apply
  annotations:
    helm.sh/hook: post-install,post-upgrade
    helm.sh/hook-delete-policy: before-hook-creation
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: OnFailure
      containers:
        - name: apply
          image: ghcr.io/openartifact/openartifact:<version>
          command: ["oa", "apply", "-f", "/manifests", "-R"]
          env:
            - {name: OA_SERVER, value: "http://openartifact:8080"}
            - name: OA_TOKEN
              valueFrom: {secretKeyRef: {name: openartifact-admin-token, key: token}}
            - name: NPM_UPSTREAM_PASSWORD
              valueFrom: {secretKeyRef: {name: openartifact-upstreams, key: npm}}
          volumeMounts:
            - {name: manifests, mountPath: /manifests, readOnly: true}
      volumes:
        - name: manifests
          configMap: {name: openartifact-manifests}
```

运行失败会以非零码退出,所以该 hook 失败,Helm 会报告它。把 `image` 设为你部署的版本。

### Argo CD

把同一个 Job 作为 `PostSync` hook 运行,让它在服务端健康之后应用:

```yaml
metadata:
  annotations:
    argocd.argoproj.io/hook: PostSync
    argocd.argoproj.io/hook-delete-policy: BeforeHookCreation
```

在流水线中做试运行,用 `oa diff -f ...`,并在退出状态为 2 时让构建失败,以检测漂移。

### 获取第一个令牌

在新服务端上,引导 `admin` 的密码只在服务端日志里打印一次。用 `oa auth login` 登录,或在 UI 里创建令牌(**设置 > 访问令牌**),并把它存进上面的 Secret。会[过期](../security/authentication.md)的令牌需要在该 Secret 里轮换。
