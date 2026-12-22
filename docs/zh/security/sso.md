<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 4ddf11eb59cf6e5c9b22534beaa115a88eb2a955b9571de878165a2c3cbea879 -->

# 单点登录(OIDC、SAML 与 GitHub OAuth)

> 简体中文 · [English](../../security/sso.md)

通过外部身份提供商登录;预置的用户会拿到普通会话,IdP 用户组可以映射到本地用户组和权限目标。

提供商是数据库行,通过管理 API(仅管理员)管理,不是配置文件条目。会话、CSRF 和令牌的行为与本地登录一致:见 [authentication.md](authentication.md)。

目录:[前提条件](#前提条件) · [提供商 API](#提供商-api) · [`oidc_config`](#oidc_config) · [`saml_config`](#saml_config) · [注销](#注销) · [管理 UI:预设、图标与回调 URL](#管理-ui预设图标与回调-url) · [在 UI 中映射用户组](#在-ui-中映射用户组) · [厂商兼容性](#厂商兼容性) · [厂商配置](#厂商配置) · [Dex](#dex) · [预置规则](#预置规则) · [用户组与权限](#用户组与权限)

## 前提条件

| 设置 | 作用 |
|---|---|
| `BASE_URL` | 构建回调/ACS URL。默认为 `http://localhost:8080` 并输出一条 stderr 警告;在为公开地址之前,代理后面的 SSO 无法工作 |
| `OPENARTIFACT_SECRET_KEY` | 加密存储的 `client_secret` 和生成的 SAML SP 私钥。未设置:它们会**未加密**存入数据库(启动时警告) |
| `AUTH_HMAC_KEY`(`auth.hmacKey`) | 为 SAML RelayState、请求 ID cookie 和 OIDC 登录 state 签名。可选:未设置时会**一次性**生成随机密钥并存入 `system_settings`,因此重启后仍然有效,且所有副本共享。自己管理密钥时设置它(此时它优先于已存储的密钥) |
| `OPENARTIFACT_SAML_SP_CERT`、`OPENARTIFACT_SAML_SP_KEY` | PEM 服务提供商证书和私钥(RSA,PKCS1 或 PKCS8)。可选:未设置时会**一次性**生成自签名 SP 密钥对并加密存入 `system_settings`,所有副本共享。重新生成它(例如清空数据库之后)意味着要在 IdP 重新注册 SP 证书 |

多副本部署不需要任何手工步骤。

## 提供商 API

| 端点 | 用途 |
|---|---|
| `POST/GET /api/v1/admin/sso-providers` | 创建 / 列出 |
| `GET/PATCH/DELETE /api/v1/admin/sso-providers/{slug}` | 读取 / 更新 / 删除 |
| `POST /api/v1/admin/sso-providers/{slug}/test` | OIDC discovery / SAML IdP 元数据检查;返回 `{ok,kind}` 或 `{ok:false,error,…}` |
| `GET /api/v1/auth/sso/providers` | 公开:已启用提供商的 `slug`、`kind`、`display_name` 和 `icon`(供登录页使用) |

创建请求体:

| 字段 | 说明 |
|---|---|
| `slug` | `^[a-z0-9_-]{1,64}$`,用于 URL |
| `kind` | `oidc` 或 `saml`(GitHub 和通用 OAuth2 使用 `kind: oidc` 加 `oidc_config.type`) |
| `display_name` | 登录页上显示的名称 |
| `icon` | 登录按钮的可选图标键;留空(默认)时自动挑选,见[管理 UI](#管理-ui预设图标与回调-url) |
| `enabled` | 可选,默认 `true`;`false` 会创建为禁用状态,登录页因此不会列出它 |
| `oidc_config` / `saml_config` | 见下文;取与 `kind` 匹配的那个 |
| `group_mapping` | IdP 用户组 → 本地用户组名 |
| `permission_mapping` | 本地用户组名 → 权限目标名 |
| `auto_provision_users` | 首次登录时创建未知用户 |
| `link_by_email` | 关联到 IdP 已验证邮箱相同的已有本地用户。本地用户无法修改自己的邮箱(只有管理员可以),所以用户无法抢占他人的地址来让账号关联到自己的 SSO 身份 |

`PATCH` 只修改它指明的字段,例如 `enabled` 或 `icon`(`icon` 为空则恢复自动)。管理员响应还会带上 `resolved_icon`(登录页显示的图标)和 `callback_url`(OIDC 的重定向 URI、SAML 的 ACS URL,由 `BASE_URL` 构建)。映射最多接受 256 个条目,键和值最长 512 个字符。`claim_mapping` 字段会被存储和返回,但登录时不使用。

### `oidc_config`

| 字段 | 默认值 / 含义 |
|---|---|
| `type` | `""`(带 discovery 的标准 OIDC)、`github` 或 `oauth2`(见 [GitHub](#githuboauth2githubcom-与-enterprise-server)) |
| `issuer`(必须是 `https://`;`http://` 仅限回环主机;按 SSRF 规则校验) | 标准 OIDC 必填。ID token 的 `iss` 必须与它完全一致(末尾斜杠有影响) |
| `client_id` | 必填 |
| `client_auth` | 客户端在令牌端点如何证明身份:`client_secret`(默认,此字段出现之前创建的提供商也是它)、`private_key_jwt` 或 `federated`。见[客户端身份验证](#客户端身份验证)。`github` 不可用。更改它会丢弃旧方式的凭据 |
| `client_secret` | `client_secret` 方式必填,其他方式会被拒绝。从不返回(只返回 `has_secret`);`PATCH` 中为空值表示保留原值 |
| `client_key` | 仅 `private_key_jwt`,可选:PEM 格式的 RSA 私钥(PKCS#1 或 PKCS#8),后面可附带其证书。为空则使用 OpenArtifact 为实例生成的密钥。静态加密,从不返回(只返回 `has_client_key`);`PATCH` 中为空值表示保留原值 |
| `federated_source` | 仅 `federated`:`file` 或 `aws_sts`。更改它会丢弃旧来源的设置 |
| `federated_token_file` | `federated_source: file`:令牌文件的绝对路径 |
| `federated_audience` | `federated_source: aws_sts`:AWS 签发令牌的受众,取身份提供商期望的值 |
| `scopes` | `openid email profile`(`openid` 始终会加上)。`groups` 或任何 IdP 专有的 scope 都是**可选**:要显式添加。对 `github` 默认是 `read:user user:email read:org`;带 `dex_connector_id` 时是 `openid email profile groups federated:id` |
| `username_claim` / `email_claim` / `name_claim` / `groups_claim` | `preferred_username` / `email` / `name` / `groups` |
| `allowed_tenants` | 仅 Entra 多租户:允许登录的租户 ID(GUID)列表。issuer 为 `https://login.microsoftonline.com/{common\|organizations\|consumers}/v2.0` 时**必填**。`tid` claim 必须在列表中,且 `iss` 必须等于 `https://login.microsoftonline.com/<tid>/v2.0`。对这些提供商,外部 ID 变成 `<tid>:<sub>`;单租户 issuer 不变 |
| `dex_connector_id` | 仅 Dex(`type` 为空):此提供商通过哪个 Dex connector 登录。见 [Dex](#dex)。显式 `scopes` 此时必须包含 `federated:id` |
| `hosted_domain` | Google Workspace 域(`hd`):作为授权提示发送,**并且**对照 ID token 的 `hd` claim 强制校验 |
| `require_email_verified` | 拒绝 `email_verified` 不为 `true` 的登录。Google 始终强制 |
| `graph_groups`、`graph_endpoint` | Entra 用户组超限:当 token 带的是 `_claim_names`/`_claim_sources` 而不是 `groups` 时,用访问令牌从 Microsoft Graph 拉取用户组。需要在 `scopes` 里有 Graph scope(例如 `GroupMember.Read.All` 或 `User.Read`,见 Entra 一节)并授予管理员同意。失败时用户组按**缺席**处理(保留既有成员关系) |
| `authorization_url`、`token_url`、`userinfo_url` | `github`/`oauth2` 端点(github.com 有默认值;通用 `oauth2` 必填) |
| `auth_base_url`、`api_base_url` | GitHub Enterprise Server 的 Web 和 API 基础地址 |
| `allowed_orgs` | `github` **必填**:用户必须至少属于列表中的一个组织 |

在 IdP 注册重定向 URI `BASE_URL/api/v1/auth/sso/oidc/{slug}/callback`。流程使用带 PKCE(S256)的授权码、state 和 nonce cookie(`oa_oidc_*`),并且只接受同站的相对 `redirect` 目标。

| 路由 | |
|---|---|
| `GET /api/v1/auth/sso/oidc/{slug}/login?redirect=/path` | 开始登录;登录页把用户原本要去的页面(`?next=`)作为 `redirect` 传入,因此深链接能撑过这次往返 |
| `GET /api/v1/auth/sso/oidc/{slug}/callback` | IdP 回跳 |
| `POST /api/v1/auth/sso/oidc/{slug}/logout` | 仅同源;见[注销](#注销) |

### 客户端身份验证

默认情况下,OpenArtifact 在令牌端点用客户端密钥证明身份。如果身份提供商的策略禁止长期密钥,可以把 `client_auth` 设为无密钥方式之一。两者都发送签名的 `client_assertion`(RFC 7523),`client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer`,绝不发送 `client_secret`。授权码流程(包括 PKCE)不变。它们适用于标准 OIDC 提供商,以及令牌端点支持客户端断言的 `oauth2` 提供商;GitHub 不支持。

| `client_auth` | 断言 | 在身份提供商处注册 |
|---|---|---|
| `client_secret` | 无:发送客户端密钥 | 客户端密钥,填入 `client_secret` |
| `private_key_jwt` | 每次令牌请求由 OpenArtifact 签名:`iss` 和 `sub` 是 `client_id`,`aud` 是令牌端点,带唯一的 `jti`,五分钟后过期,RS256 签名 | 公钥证书 |
| `federated` | 颁发给 OpenArtifact 所运行工作负载的令牌,每次令牌请求都读取或申请 | 信任该颁发者和主体的联合凭据 |

**`private_key_jwt`。** 提供商第一次需要时,OpenArtifact 一次性生成密钥对,并加密保存在数据库中(`OPENARTIFACT_SECRET_KEY`),所有副本共用同一个。没有设置 `OPENARTIFACT_SECRET_KEY` 时,服务器拒绝 `private_key_jwt`,因为它从不以未加密的形式保存密钥。所有 `private_key_jwt` 提供商共享它;用 `client_key` 可为某个提供商指定自己的密钥。私钥从不返回,但公开部分会:提供商的管理员响应(以及保存之后的提供商表单)带有 `client_certificate`(PEM)、`client_key_id`、`client_cert_sha1_thumbprint`、`client_cert_sha256_thumbprint` 和 `client_jwks`(含 `x5c`、`x5t`、`x5t#S256` 的 JWKS)。每个断言的头部都有 `kid`(证书的 SHA-256 指纹)、`x5t` 和 `x5t#S256`。Entra 需要指纹头;Keycloak 和 Okta 按 `kid` 匹配。提供 `client_key` 但不带证书时,OpenArtifact 在存储密钥时补上自签名证书,所以指纹保持不变。

```sh
curl -H "Authorization: Bearer $OA_TOKEN" https://oa.example.com/api/v1/admin/sso-providers/entra \
  | jq -r .oidc_config.client_certificate > openartifact-client.pem
```

要在轮换时不出现登录失败,请自己创建密钥和证书,这样可以先注册证书:

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 730 -subj /CN=openartifact \
  -keyout client.key -out client.crt
```

1. 在身份提供商处注册 `client.crt`,与旧证书并存。
2. 把 `client_key` 设为两个文件的内容(`cat client.key client.crt`)。
3. 登录一次,然后在身份提供商处移除旧证书。在第 2 步之前开始的登录仍使用旧密钥,可能失败一次;该用户重新登录即可。

如果 `client_key` 只含私钥,OpenArtifact 会在保存时创建证书,所以在你注册响应中的 `client_certificate` 之前登录会失败。再次发送同一个私钥会保留该证书。

**`federated`。** `federated_source` 指明断言的来源:

- `file`:`federated_token_file` 中的令牌,每次令牌请求都重新读取,所以轮换后的令牌立即生效。用于 Kubernetes 投射的服务账户令牌,或 `AZURE_FEDERATED_TOKEN_FILE` 指向的文件。路径必须是绝对路径,文件内容必须是已签名 JWT 形式的令牌;其他内容(包括 `alg: none` 的 JWT)会被拒绝,绝不会发送。OpenArtifact 只检查形式:签名由身份提供商验证。
- `aws_sts`:来自 AWS IAM 出站身份联合(`sts:GetWebIdentityToken`)、面向 `federated_audience` 的令牌,RS256 签名,使用服务器进程的 AWS 凭据(实例角色、IRSA、环境变量)申请。需要为 AWS 账户启用出站身份联合,允许该角色调用 `sts:GetWebIdentityToken`,并为进程设置 AWS 区域(`AWS_REGION`)。

只有管理员可以设置这些字段。它们决定哪个身份提供商收到令牌,所以管理员可以把服务器进程能读取的任何 JWT 发送到自己选择的端点。只挂载为此用途签发的令牌;OpenArtifact 不需要默认的 Kubernetes 服务账户令牌时,请关闭它(`automountServiceAccountToken: false`)。令牌无法读取或签发时,登录失败。

### `saml_config`

| 字段 | 默认值 / 含义 |
|---|---|
| `idp_metadata_url` 或 `idp_metadata_xml`(二选一必填;URL 必须是 `https://`(`http://` 仅限回环主机)、会做 SSRF 检查、上限 1 MiB,并且在私有或回环网络上需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`;XML 会做校验) | |
| `idp_metadata_refresh_seconds` | `3600`,允许 `60`..`86400`。元数据的 `cacheDuration`/`validUntil` 也会被遵守。URL 不可用时会继续提供陈旧副本,最长 24 小时。静态 `idp_metadata_xml` **从不刷新** |
| `username_attribute` | `uid` |
| `email_attribute` | `mail` |
| `name_attribute` | `displayName` |
| `groups_attribute` | 无:不设置就不读取用户组 |
| `allow_idp_initiated` | `false`。见 [IdP 发起的登录](#idp-发起的-saml-登录) |

SP entity ID / 元数据:`BASE_URL/api/v1/auth/sso/saml/{slug}/metadata`;ACS URL(HTTP-POST 绑定):`BASE_URL/api/v1/auth/sso/saml/{slug}/acs`。

| 路由 | |
|---|---|
| `GET /api/v1/auth/sso/saml/{slug}/login` | 开始登录(SP 发起) |
| `POST /api/v1/auth/sso/saml/{slug}/acs` | 断言消费者(免除 CSRF) |
| `GET /api/v1/auth/sso/saml/{slug}/metadata` | SP 元数据 XML |

失败码:`saml_signature_invalid`、`saml_audience_mismatch`、`saml_assertion_expired`、`saml_invalid`(通用)。它们按[登录失败](#登录失败)中描述的方式送达用户。

**证书轮换。** IdP 元数据里列出的每个签名证书都接受。使用 `idp_metadata_url` 时,新证书会在下次刷新时被读到;使用静态 `idp_metadata_xml` 时,要在 IdP 切换之前把新旧签名证书**都**放进 XML(或者更推荐用 URL)。

#### IdP 发起的 SAML 登录

默认关闭;设置 `allow_idp_initiated: true` 可接受未经请求的断言(没有 `InResponseTo`)。断言 ID 会保存在重放缓存中,`RelayState` 只在作为同源相对路径时才被采纳,否则忽略,用户会落在 `/`。注意:IdP 发起的 SSO 没有请求绑定,因此无法防范登录 CSRF(攻击者可以让受害者的浏览器提交一份为攻击者签发的断言,把受害者登录进攻击者的账号)。只有当用户必须从 IdP 门户开始时才启用。

SAML 通过 fork [openartifact/saml](https://github.com/openartifact/saml) 使用 [crewjam/saml](https://github.com/crewjam/saml) 实现(`go.mod` 中有一条 `replace`)。该 fork 在上游之上加了一个修复:用 goxmldsig 1.6 时,XML 元素超过 1000 个的已签名响应或断言(例如很大的 groups 属性)会被拒绝。IdP 同时支持两者时优先用 OIDC。

### 注销

`POST /api/v1/auth/logout` 和 `POST /api/v1/auth/sso/oidc/{slug}/logout` 要求同源请求。对于 IdP 声明了 `end_session_endpoint` 的 OIDC SSO 会话,响应是 `200 {"end_session_url": "..."}`,Web UI 会导航过去。该 URL 带 `id_token_hint`(为该会话存储的 token)、`client_id` 和 `post_logout_redirect_uri` = `BASE_URL/login`,后者**必须**在 IdP 注册为注销后重定向 URI。否则响应是 `204`,只有本地会话结束。请求体里提供的提示或重定向会被忽略。Google 和 Dex(v2.46.1)没有 `end_session_endpoint`;SAML 注销仅限本地(没有 SLO)。

每次 SSO 登录都会轮换会话:登录前的会话被吊销,并签发新的会话和 CSRF 令牌。

## 管理 UI:预设、图标与回调 URL

提供商表单(设置、SSO)从厂商预设开始。预设会填好类型和 scope,只显示该厂商需要的设置,并把 issuer 格式作为占位符显示出来并附带提示。它从不保存占位符:issuer 和客户端凭据在你输入之前一直为空。预设是表单的便利功能;存储的提供商就是普通的[提供商请求体](#提供商-api),编辑已有提供商会以通用 OIDC 打开(或在有相应设置时以 GitHub、OAuth2 或 Dex 打开)。

| 预设 | 填入 | issuer 显示为 |
|---|---|---|
| Google | 标准 scope;`hosted_domain` 字段 | `https://accounts.google.com`(固定,已预填) |
| Microsoft Entra | `allowed_tenants` 和用户组超限字段 | `https://login.microsoftonline.com/<tenant-id>/v2.0` |
| Okta | `groups` scope | `https://<org>.okta.com` |
| Keycloak | 标准 scope | `https://<host>/realms/<realm>` |
| Auth0 | 标准 scope | `https://<tenant>.auth0.com/` |
| Authentik | `groups` scope | `https://<host>/application/o/<slug>/` |
| GitHub | `type: github`、组织、Enterprise Server URL | 不使用 |
| 通用 OIDC / 通用 OAuth2 | 普通字段 | 你的 issuer / 三个端点 URL |
| Dex | connector id、`federated:id` scope | 你的 Dex issuer |

对 Dex 要选 connector 类型(LDAP、GitHub、GitLab、Google、Microsoft、OpenID Connect、密码数据库或其他)。表单会把 connector 类型作为 connector id 和匹配的图标提出来,并显示一段 Dex 配置片段(见 [Dex](#dex))。

### 图标

登录页会在每个提供商的按钮上显示一个图标。把 `icon` 留空,OpenArtifact 会按以下顺序挑选:

1. GitHub 类型显示 GitHub 图标。
2. Dex connector id 包含 `github`、`gitlab`、`google`、`ldap`、`bitbucket`、`gitea`、`openshift`、`keystone`(OpenStack)、`atlassian` 或 `crowd`(Atlassian)时,显示对应厂商。
3. issuer,或者 SAML 的元数据 URL:`accounts.google.com`(Google)、`okta.com` 和 `oktapreview.com` 主机(Okta)、`auth0.com` 主机(Auth0)、`gitlab.com`、`github.com`、包含 `/realms/` 的路径(Keycloak)或 `/application/o/`(authentik)。
4. 否则 OIDC 用 OpenID 图标,SAML 用 SAML 图标。

设置 `icon` 可覆盖上述结果。可用键是 `google`、`github`、`gitlab`、`okta`、`auth0`、`keycloak`、`authentik`、`gitea`、`bitbucket`、`atlassian`、`openshift`、`openstack`、`openid`、`ldap`、`saml` 和 `key`;其他任何值都会以 `validation_failed` 拒绝。

图标来自开源的 Simple Icons 集合,其中没有 Microsoft Entra ID、Ping、OneLogin、JumpCloud、Duo 或 Dex 的字形。这些提供商显示通用的 OpenID 或 SAML 图标,或者你选择 `key` 图标。OpenArtifact 不自带厂商 logo。自定义域后面的自托管 GitLab、Gitea 或 Keycloak 同理:图标是按主机猜的,识别不出来时请显式设置 `icon`。

### 回调 URL

每个提供商都需要在身份提供商处注册一个 URL:OIDC 的重定向 URI,SAML 的 ACS URL。编辑表单和提供商卡片会显示它并带复制按钮;API 以 `callback_url` 返回它。它由 `BASE_URL` 构建,所以只有在 `BASE_URL` 设为公开地址之后才是对的(见[前提条件](#前提条件))。首次保存之前,表单显示的是你当前浏览用的地址,可能不一致。

### 在 UI 中映射用户组

新的提供商不映射任何内容,所以登录不会授予用户组和权限。没有账号的人只有在开启**自动创建用户**后才能登录。在提供商表单的**用户组与权限**中授予访问权限:

1. 在**用户组映射**中,输入身份提供商的用户组,以及其成员要加入的本地用户组。Entra 需要用户组的对象 ID(GUID),GitHub 需要 `org` 或 `org/team-slug`。对 SAML 还要设置**用户组属性**;没有它就不读取任何用户组。
2. 在**权限映射**中,选择本地用户组获得的权限目标。
3. 保存,然后重新登录:映射在登录时生效。

提供商卡片把每个映射显示为 IdP 用户组 → 本地用户组 → 权限目标,并在自动创建用户却没有用户组映射时发出警告。用户组页面的 **SSO 来源**列显示哪个提供商和哪个 IdP 用户组对应某个本地用户组。

**用户没有得到用户组时,**打开该用户(设置、用户、编辑)。**上次 SSO 登录**列出身份提供商发送的用户组以及各自映射到什么。标为**未映射**的用户组在用户组映射中没有条目,通常是因为提供商发送的是另一种格式,例如 `CORP\devs` 而不是对象 ID。API 在 `GET /api/v1/users/{id}/sso-login` 返回同样的列表(仅管理员,最多 256 个用户组,已映射的在前)。

## 厂商兼容性

状态来自厂商文档;"unverified" 表示未在厂商文档或实测中确认。

| 厂商 | 登录 | 用户组 | 注销(RP 发起) | 证书轮换 | IdP 发起 |
|---|---|---|---|---|---|
| Entra ID OIDC | 是 | GUID;超限用 `graph_groups` | 是(`end_session_endpoint`) | JWKS(自动) | 不适用(OIDC) |
| Entra ID SAML | 是 | GUID;超限(150)无法解析,用户组按缺席处理 | 仅本地 | 元数据 URL | 可选 |
| Okta OIDC / SAML | 是 | 需要 groups claim / 属性语句 | 是(OIDC) | JWKS / 元数据 URL | SAML 可选 |
| Google Workspace OIDC | 是(`hosted_domain`) | 无 | 否(没有 `end_session_endpoint`) | JWKS | 不适用 |
| Keycloak OIDC / SAML | 是 | Group Membership mapper | 是(OIDC) | JWKS / 元数据 URL | SAML 可选 |
| Auth0 OIDC | 是 | 带命名空间的自定义 claim | 是(如果声明了 `end_session_endpoint`;unverified) | JWKS | 不适用 |
| Ping(PingOne / PingFederate) | 是 | claim / 属性契约(细节 unverified) | PingOne 是 | JWKS / 元数据 URL | SAML 可选 |
| AD FS OIDC / SAML | 是 | claim 规则 | unverified | JWKS / 元数据 URL | SAML 可选 |
| JumpCloud OIDC / SAML | 是 | 用户组属性 | unverified | unverified | SAML 可选(门户发起) |
| OneLogin OIDC / SAML | 是 | unverified | unverified | unverified | SAML 可选 |
| Authentik OIDC / SAML | 是 | `groups` claim(需要 `groups` scope) | 是 | JWKS / 元数据 URL | SAML 可选 |
| Zitadel OIDC | 是 | roles claim 是对象而非列表:需要一个 Action(unverified) | 是 | JWKS | 不适用 |
| Dex OIDC(LDAP connector) | 是(实测) | `groups` claim(需要 `groups` scope) | 仅本地(没有 `end_session_endpoint`,实测) | JWKS | 不适用 |
| GitHub(OAuth2) | 是(`allowed_orgs`) | 组织和团队 | 仅本地 | 不适用 | 不适用 |

## 厂商配置

每个 OIDC 提供商都使用重定向 URI `BASE_URL/api/v1/auth/sso/oidc/{slug}/callback`;每个 SAML 提供商都使用 ACS `BASE_URL/api/v1/auth/sso/saml/{slug}/acs` 和 entity ID `BASE_URL/api/v1/auth/sso/saml/{slug}/metadata`。在 IdP 支持时还要注册 `BASE_URL/login` 作为注销后重定向。下面的配置是 `POST /api/v1/admin/sso-providers` 的请求体(密钥和用户组名是占位符)。

### Microsoft Entra ID

来源:[OIDC 协议](https://learn.microsoft.com/en-us/entra/identity-platform/v2-protocols-oidc)、[ID token claim、用户组超限](https://learn.microsoft.com/en-us/entra/identity-platform/id-token-claims-reference)。从这些页面确认了:`common`/`organizations`/`consumers` 颁发机构、150(SAML)/ 200(JWT)的超限上限、`tid` claim、`hasgroups`/`_claim_names` 行为。

单租户 OIDC:

```json
{ "slug": "entra", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/<tenant-id>/v2.0",
    "client_id": "<app-id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] },
  "auto_provision_users": true }
```

- 应用注册、Web 平台、重定向 URI 同上。issuer 是**你的**租户 GUID 的 v2.0 端点。
- 工作账号不一定有 `email`(取决于邮箱);`preferred_username` 是 UPN。可考虑 `"email_claim": "email"` 加上可选 claim `email`。Entra 不发出 `email_verified`;因此邮箱关联不适用,除非你的租户可信且 `require_email_verified` 保持关闭(那样 `link_by_email` 不会关联,见[预置规则](#预置规则))。
- 用户组:Token configuration,Add groups claim(Security groups 或 Groups assigned to the application)。claim 里是用户组的**对象 ID(GUID)**而非名称,所以 `group_mapping` 的键必须是 GUID。仅云用户组名需要在 application-assigned 选项下开启 "Cloud-only group display names"。
- 超限:超过 200 个用户组(JWT)时,token 用 `_claim_names`/`_claim_sources` 代替 `groups`。设置 `"graph_groups": true`,往 `scopes` 加一个 Graph scope(例如 `https://graph.microsoft.com/User.Read` 加一个读用户组的权限)并授予管理员同意;默认 `graph_endpoint` 是 Microsoft Graph。没有它(或调用失败)时用户组缺席,成员关系保留。最简单的办法:把用户组分配到应用,只发出已分配的用户组。
- 注销:声明了 `end_session_endpoint`;注册 `BASE_URL/login` 作为 front-channel/注销后 URL。

不用客户端密钥(租户策略可能禁止应用注册使用密钥)。省略 `client_secret`,使用下面两种凭据之一;来源:[证书凭据](https://learn.microsoft.com/en-us/entra/identity-platform/certificate-credentials)和[工作负载身份联合](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation)(unverified)。

- 证书:设置 `"client_auth": "private_key_jwt"`,保存提供商,下载 `client_certificate`(见[客户端身份验证](#客户端身份验证))。在应用注册中打开 Certificates & secrets、Certificates、Upload certificate,上传该 PEM。Entra 显示的指纹等于 `client_cert_sha1_thumbprint`。
- 联合凭据:在应用注册中打开 Certificates & secrets、Federated credentials、Add credential。对 Kubernetes Pod 选择场景 "Kubernetes accessing Azure resources"(集群 issuer URL、命名空间、服务账户名),并挂载受众为 `api://AzureADTokenExchange` 的投射服务账户令牌(或交给 Azure workload identity webhook)。然后设置 `"client_auth": "federated", "federated_source": "file", "federated_token_file": "/var/run/secrets/azure/tokens/azure-identity-token"`(即 `AZURE_FEDERATED_TOKEN_FILE` 的值)。对运行在 AWS 上的工作负载选择 "Other issuer",填入你的 AWS 账户出站身份联合的 issuer URL 和主体,并设置 `"federated_source": "aws_sts", "federated_audience": "api://AzureADTokenExchange"`。

```json
{ "slug": "entra", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/<tenant-id>/v2.0",
    "client_id": "<app-id>", "client_auth": "federated",
    "federated_source": "file", "federated_token_file": "/var/run/secrets/azure/tokens/azure-identity-token" } }
```

多租户 OIDC(issuer 为 `common`、`organizations` 或 `consumers`):

```json
{ "slug": "entra-mt", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/organizations/v2.0",
    "client_id": "<app-id>", "client_secret": "<secret>",
    "allowed_tenants": ["<tenant-guid-1>", "<tenant-guid-2>"] } }
```

`allowed_tenants` 是必填的;没有它提供商会拒绝。应用注册必须是 "Accounts in any organizational directory"(`common` 颁发机构会加上个人账号)。外部 ID 是 `<tid>:<sub>`,因为 `sub` 只在单个应用内唯一,跨租户不唯一。因此把提供商从单租户改成多租户会创建新的身份。

SAML:

```json
{ "slug": "entra-saml", "kind": "saml", "display_name": "Microsoft",
  "saml_config": { "idp_metadata_url": "https://login.microsoftonline.com/<tenant-id>/federationmetadata/2007-06/federationmetadata.xml?appid=<app-id>",
    "username_attribute": "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name",
    "email_attribute": "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress",
    "name_attribute": "http://schemas.microsoft.com/identity/claims/displayname",
    "groups_attribute": "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups" } }
```

- 企业应用、SAML SSO:Identifier(Entity ID)和 Reply URL 同上。属性 claim URI 是 Entra 的默认值(元数据 URL 模式和 URI 来自对门户默认值的记忆;请在你的租户里核对:unverified)。
- SAML 的用户组里也是 GUID,超限从 150 个用户组开始;SAML 没有 Graph 回退,所以超限的断言没有 groups 属性,成员关系保留。把用户组分配到应用以保持在限制之内。
- Entra 不发送 `email_verified`。除非需要 `link_by_email`,否则保持现状。
- **警告:** 常量 claim `email_verified` = `true` 会让每个邮箱都被视为已验证。开着 `link_by_email` 时,任何能把某个 Entra 账号的 mail 属性设成他人地址的人,随后就能以那个人的本地账号登录。
- 只有当用户无法编辑自己的 mail 属性,且租户是单租户且可信时,才添加这个常量 claim。否则保持 `link_by_email` 关闭。
- 签名证书轮换:用元数据 URL(带 `?appid=` 的应用专用 URL)。

### Okta

来源(本次会话未抓取,来自产品知识:unverified):Okta 开发者文档 "Create an OIDC web app"、"Customize tokens returned from Okta with a Groups claim"。

OIDC:

```json
{ "slug": "okta", "kind": "oidc", "display_name": "Okta",
  "oidc_config": { "issuer": "https://<org>.okta.com/oauth2/default",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "groups"] },
  "group_mapping": { "Engineering": "developers" } }
```

- issuer:**授权服务器** URL(组织服务器是 `https://<org>.okta.com`,自定义的 `default` 服务器是 `.../oauth2/default`);它必须等于 token 中的 `iss`。组织服务器不允许自定义 claim;用自定义服务器来传用户组。
- 用户组:在授权服务器上加一个 `groups` scope,并在 ID token 里加一个 "groups" claim、"Matches regex" 过滤(例如 `.*`),claim 才会出现。没有这个 claim 时 OpenArtifact 看不到任何用户组(成员关系保留)。
- 登录重定向 URI 同上;注销重定向 URI `BASE_URL/login`。声明了 `end_session_endpoint`。
- 不用客户端密钥:在应用的 General 设置中把 Client authentication 设为 "Public key / Private key",添加密钥并粘贴提供商的 JWKS(`client_jwks`,或其中的那把密钥),并使用 `"client_auth": "private_key_jwt"`。Okta 按 `kid` 找到密钥。Okta 对此没有联合凭据:请用 `private_key_jwt`。

SAML:创建 SAML 2.0 应用,Single sign-on URL = ACS,Audience URI = entity ID,Name ID 格式 `EmailAddress`;属性语句 `uid`/`mail`/`displayName`(默认值)和一个用户组属性语句(名称 `groups`,过滤例如 `Matches regex .*`),并设 `"groups_attribute": "groups"`。使用 "Identity Provider metadata" URL。为 `link_by_email` 加上属性 `email_verified` = `"true"`。IdP 发起在 Okta 仪表盘上配合 `allow_idp_initiated: true` 可用。

### Google Workspace

来源:[Google OpenID Connect](https://developers.google.com/identity/openid-connect/openid-connect)(已确认:discovery 文档、`hd` 参数)。

```json
{ "slug": "google", "kind": "oidc", "display_name": "Google",
  "oidc_config": { "issuer": "https://accounts.google.com",
    "client_id": "<id>.apps.googleusercontent.com", "client_secret": "<secret>",
    "hosted_domain": "example.com" },
  "auto_provision_users": true }
```

- Google Cloud 控制台:类型为 Web application 的 OAuth 客户端,重定向 URI 同上。把同意屏幕设为 **Internal** 以限制在你的 Workspace 内。
- `hosted_domain` 作为 `hd` 提示发送,**并在 ID token 中校验**,因为该参数本身只是 UI 提示。`email_verified` 始终强制。
- Google **没有 groups claim**:`group_mapping` 无效,成员关系保持手工设置的状态(claim 缺席,保留)。如果需要用户组,请通过 Dex 或经另一个 IdP 的 Cloud Identity 用户组。
- 没有 `end_session_endpoint`:注销仅限本地。

### Keycloak

来源:Keycloak Server Administration Guide(unverified)。

OIDC(`issuer` 是 realm URL:`https://kc.example.com/realms/<realm>`;较老的、无 Quarkus 的发行版用 `/auth/realms/<realm>`):

```json
{ "slug": "keycloak", "kind": "oidc", "display_name": "Keycloak",
  "oidc_config": { "issuer": "https://kc.example.com/realms/<realm>",
    "client_id": "openartifact", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] },
  "group_mapping": { "developers": "developers" } }
```

- 客户端:打开 Client authentication,Standard flow,有效重定向 URI 同上,有效注销后重定向 URI `BASE_URL/login`。
- 用户组:给客户端的专用 scope 加一个 **Group Membership** mapper(token claim 名 `groups`,加入 ID token),并把 **Full group path 关掉**;开着时值形如 `/parent/child`,`group_mapping` 的键必须与之一致。
- Keycloak 按用户发送 `email_verified`;为 `link_by_email` 把邮箱标为已验证。
- 不用客户端密钥:在客户端的 Credentials 标签中把 Client Authenticator 设为 "Signed Jwt",然后在 Keys 标签中导入提供商的证书(`client_certificate`)或使用 JWKS(`client_jwks`),并使用 `"client_auth": "private_key_jwt"`。Keycloak 接受令牌端点作为受众,并按 `kid` 匹配密钥。较新的 Keycloak 版本还可以信任联合身份提供商作为客户端验证器(部分版本中是预览功能:请核对你的版本);使用它时,`"client_auth": "federated"` 会发送工作负载令牌。
- SAML:类型为 SAML 的客户端,Client ID = entity ID,有效重定向 URI / ACS 同上,打开 "Sign assertions",Name ID 格式 `email` 或 `username`;加 mapper "User Property"(`email`、`username`)和 "Group list"(属性 `groups`,Full group path 关闭)并设 `groups_attribute: "groups"`。元数据:`https://kc.example.com/realms/<realm>/protocol/saml/descriptor`。IdP 发起:在客户端里设 "IDP-Initiated SSO URL name" 并设 `allow_idp_initiated: true`。

### Auth0

来源:Auth0 文档(unverified)。

```json
{ "slug": "auth0", "kind": "oidc", "display_name": "Auth0",
  "oidc_config": { "issuer": "https://<tenant>.<region>.auth0.com/",
    "client_id": "<id>", "client_secret": "<secret>",
    "groups_claim": "https://example.com/groups" },
  "group_mapping": { "admin": "admins" } }
```

- issuer **必须包含末尾斜杠**:Auth0 的 token 里 `iss` = `https://<tenant>.auth0.com/`,而匹配是精确的。
- 应用类型 Regular Web Application;Allowed Callback URLs 同上,Allowed Logout URLs `BASE_URL/login`。
- 用户组:Auth0 没有内置的 groups claim。加一个 Post-Login **Action** 设置 `api.idToken.setCustomClaim("https://example.com/groups", event.authorization.roles)`;自定义 claim 必须用 URL 命名空间,并把 `groups_claim` 设为它。
- Auth0 支持 RP 发起的注销(`/oidc/logout`);它是否在你的租户的 discovery 中声明尚未确认,否则注销仅限本地。

### Ping Identity(PingOne、PingFederate)

来源:[PingOne discovery](https://developer.pingidentity.com/pingone-api/auth/openid-connect-oauth-2/authorization/discovery-openid-configuration.html)(已确认:issuer `https://auth.pingone.com/<environment-id>/as`、`end_session_endpoint` `.../as/signoff`)、[PingOne SAML 属性映射示例](https://workos.com/docs/integrations/pingone-saml)(第三方;已确认 `email`、`firstName`、`lastName`、`id` 映射示例)。PingOne 的 groups claim/属性:见[包含外部用户组](https://docs.pingidentity.com/pingone/applications/p1_include_external_groups_in_applications.html)(未抓取:unverified)。

```json
{ "slug": "ping", "kind": "oidc", "display_name": "PingOne",
  "oidc_config": { "issuer": "https://auth.pingone.com/<environment-id>/as",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] } }
```

- OIDC Web 应用,重定向 URI 同上,注销 URL `BASE_URL/login`。各区域用别的域名(`auth.pingone.eu`、`.asia`、`.ca`;unverified);从应用的 discovery 文档复制 issuer。
- 用户组:把用户组成员关系属性加到应用的属性映射和 `groups` scope(名称还是 id:unverified)。PingFederate:issuer 默认是 `https://<host>:9031`(unverified),claim 来自 OIDC 策略契约。
- SAML:PingOne SAML 应用,ACS 和 entity ID 同上;映射 `email`、`username`/`uid` 和一个用户组属性,然后在 `saml_config` 里设置属性名。使用应用里的 IdP 元数据 URL。

### AD FS

来源:Microsoft AD FS 文档(unverified)。

```json
{ "slug": "adfs", "kind": "oidc", "display_name": "Corporate",
  "oidc_config": { "issuer": "https://adfs.example.com/adfs",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"],
    "username_claim": "upn", "email_claim": "email", "groups_claim": "group" } }
```

- Application Group,"Server application"(机密客户端);重定向 URI 同上。Discovery:`https://adfs.example.com/adfs/.well-known/openid-configuration`。
- 通过应用的转换规则添加 claim:"Send LDAP Attributes as Claims"(E-Mail-Addresses → `email`,User-Principal-Name → `upn`)和 "Send Group Membership as a Claim"(用户组 claim `group`)。默认的 AD FS 用户组 claim 视规则而定,含 sAMAccountName 或用户组 SID。AD FS 不发出 `email_verified`,除非有规则加上它。
- SAML:从 `BASE_URL/api/v1/auth/sso/saml/{slug}/metadata` 建立 Relying Party Trust;claim 规则 "Send LDAP Attributes as Claims" 和给 Name ID 用的 "Transform an Incoming Claim"(E-Mail → Name ID,格式 email)。元数据 URL:`https://adfs.example.com/FederationMetadata/2007-06/FederationMetadata.xml`。claim URI 是那串很长的 `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/...`,除非规则设了别的名称。IdP 发起:`https://adfs.example.com/adfs/ls/idpinitiatedsignon`(unverified)。

### JumpCloud

来源:[JumpCloud OIDC SSO](https://jumpcloud.com/support/sso-with-oidc)、[SAML SSO 概览](https://jumpcloud.com/support/get-started-applications-saml-sso)(已确认:issuer 端点、redirect URI 字段、"include group attribute"、从用户门户发起 IdP、元数据导出/URL)。

```json
{ "slug": "jumpcloud", "kind": "oidc", "display_name": "JumpCloud",
  "oidc_config": { "issuer": "https://oauth.id.jumpcloud.com/",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"],
    "groups_claim": "groups" } }
```

- issuer:美国 `https://oauth.id.jumpcloud.com/`,欧盟 `https://oauth.id.eu.jumpcloud.com/`,印度 `https://oauth.id.in.jumpcloud.com/`(注意公布时有末尾斜杠)。
- SSO 应用,Custom OIDC App,Authorization Code grant,重定向 URI 同上,客户端认证类型 Client Secret POST 或 Basic。在属性映射下选择 Email 和 Profile scope,勾选 **include group attribute** 并填 claim 名(用 `groups` 或设 `groups_claim`)。只发送绑定到该应用的用户组。
- SAML:Custom SAML App;IdP URL / SP entity ID 和 ACS 同上;导出元数据或复制元数据 URL;映射 `email`、`username` 和用户组属性(JumpCloud 要求添加带名称的 "include group attribute")。除此之外的属性细节 unverified。
- 注销与证书轮换:unverified。

### OneLogin

来源:[OneLogin OIDC 授权码流程](https://developers.onelogin.com/openid-connect/api/authorization-code)(已确认:`https://<subdomain>.onelogin.com/oidc/2/auth`)。其余全部 unverified。

```json
{ "slug": "onelogin", "kind": "oidc", "display_name": "OneLogin",
  "oidc_config": { "issuer": "https://<subdomain>.onelogin.com/oidc/2",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] } }
```

- OpenId Connect (OIDC) 应用连接器,重定向 URI 同上,token 端点认证方式 "POST" 或 "Basic",与应用匹配。用户组:`groups` scope 返回用户组名(unverified;查看应用的 Parameters 标签页)。
- SAML:"SAML Custom Connector (Advanced)",Audience (EntityID) 和 ACS 同上,SAML nameID 格式 email,参数 `email`、`name` 和 `groups`(值 "User Roles"/"MemberOf",unverified)。

### Authentik

来源:[authentik OAuth2/OIDC 提供商](https://goauthentik.io/docs/providers/oauth2/)(已确认:按应用划分的 issuer 和端点路径 `/application/o/<slug>/`、`end-session`、提到 GitHub 的 `read:org`、2025.10 的 `email_verified` 变更)。

```json
{ "slug": "authentik", "kind": "oidc", "display_name": "authentik",
  "oidc_config": { "issuer": "https://auth.example.com/application/o/<app-slug>/",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "groups"] } }
```

- issuer 取决于提供商的 "Issuer mode"(默认按提供商 URL;含末尾斜杠)。从 discovery 文档 `.../application/o/<app-slug>/.well-known/openid-configuration` 复制它。
- 重定向 URI 同上(严格)。Authentik 有 `groups` scope 映射;确认它挂在该提供商上。
- authentik 2025.10 之前,`email` scope 总是返回 `email_verified: true`;之后它会反映用户。
- SAML:SAML 提供商,ACS URL 和 Audience = entity ID、Issuer、Service Provider Binding Post、设置签名证书、NameID 属性映射 Email。元数据可从提供商下载(路径 unverified)。用户组属性:加一个属性映射(unverified)。

### Zitadel

来源:[Zitadel claims](https://zitadel.com/docs/apis/openidoauth/claims)(已确认:`urn:zitadel:iam:org:project:roles` 是一个**对象**,以角色名为键,`{"role": {"orgId": "domain"}}`)。

```json
{ "slug": "zitadel", "kind": "oidc", "display_name": "Zitadel",
  "oidc_config": { "issuer": "https://<instance>.zitadel.cloud",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "urn:zitadel:iam:org:project:roles"],
    "groups_claim": "urn:zitadel:iam:org:project:roles" } }
```

- 应用类型 Web,Code flow 配支持 PKCE 的客户端(Basic 或 Post 认证),重定向 URI 同上,注销后 URI `BASE_URL/login`。issuer 是实例域(无路径)。
- **注意:** roles claim 是 JSON 对象(以角色名为键),不是字符串数组。OpenArtifact 是否会把对象值的 groups claim 展平不属于文档化的约定:unverified。如果不展平,加一个 Zitadel Action 发出普通的 `groups` 字符串数组。
- Zitadel 发出 `email_verified`。

### GitHub(OAuth2、github.com 与 Enterprise Server)

来源:[GitHub OAuth scope](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/scopes-for-oauth-apps)(已确认:`read:org`)。

```json
{ "slug": "github", "kind": "oidc", "display_name": "GitHub",
  "oidc_config": { "type": "github", "client_id": "<id>", "client_secret": "<secret>",
    "allowed_orgs": ["my-org"] },
  "group_mapping": { "my-org/platform": "platform", "my-org": "developers" },
  "auto_provision_users": true }
```

- GitHub 不是 OIDC。注册一个 OAuth App(回调 URL 同上)。默认 scope `read:user user:email read:org`。用户必须属于 `allowed_orgs` 之一(必填)。用户组变成 `org` 和 `org/team-slug`。只使用**主邮箱且已验证**的邮箱。外部 ID 是 GitHub 的数字用户 id。有 OAuth 应用访问限制的组织必须批准该应用,否则看不到成员关系。
- GitHub Enterprise Server:设置 `auth_base_url`(例如 `https://ghe.example.com`)和 `api_base_url`(`https://ghe.example.com/api/v3`)。
- 通用 OAuth2(`type: "oauth2"`):设置 `authorization_url`、`token_url`、`userinfo_url`;subject 是 userinfo 响应里的 `sub`,没有则用 `id`。没有 ID token,因此没有 RP 发起的注销。
- 注销:仅本地。

## Dex

[Dex](https://dexidp.io) 是一个 OpenID Connect 服务器,让用户通过其他系统(connector)登录并给他们签发一个 ID token。把它作为 OIDC 提供商加到 OpenArtifact,并设置 `dex_connector_id` 把该提供商绑定到某个 connector。

### 什么时候用 Dex

- **用 Dex**:当用户位于 LDAP 或 Active Directory 中(OpenArtifact 没有内置 LDAP),或者要用一个 OIDC 前端覆盖多个来源时。
- **用原生提供商**:当来源本身已经会说 OIDC 或 SAML 时,见[厂商配置](#厂商配置)。要运行的组件少一个,而且注销和用户组处理直接来自厂商自己的端点。
- **不要用 Dex 的 SAML connector。** Dex 把它记为[不再维护且很可能存在认证绕过漏洞](https://dexidp.io/docs/connectors/saml/)。把 SAML IdP 直接加到 OpenArtifact。

### 一个客户端,每个 connector 一个提供商

为 OpenArtifact 注册一个 Dex 客户端。每个 connector 创建一个 OpenArtifact 提供商,各自有自己的 slug,并把各自 connector 的 `dex_connector_id`(Dex 配置里的 `id`)给它:

```json
{
  "slug": "dex-ldap",
  "kind": "oidc",
  "display_name": "Corporate directory",
  "oidc_config": {
    "issuer": "https://dex.example.com",
    "client_id": "openartifact",
    "client_secret": "<same as OPENARTIFACT_DEX_CLIENT_SECRET>",
    "dex_connector_id": "ldap"
  },
  "group_mapping": { "artifact-admins": "admins", "developers": "developers" },
  "auto_provision_users": true
}
```

在 Dex 客户端里列出每个提供商的重定向,每个 slug 一条 `redirectURIs`(`BASE_URL/api/v1/auth/sso/oidc/dex-ldap/callback`,依此类推)。

设置了 `dex_connector_id` 之后:

- **没有选择器。** OpenArtifact 在授权请求上发送 `connector_id`,Dex 因此直接进入该 connector 的登录。没有它,Dex 会显示自己的 connector 列表,一个提供商就服务它们全部。
- **scope。** 如果 `scopes` 为空,默认是 `openid email profile groups federated:id`。显式 `scopes` 必须包含 `federated:id`,否则服务端会拒绝该提供商。
- **connector 会被校验。** ID token 的 `federated_claims.connector_id`(由 `federated:id` scope 释放)必须等于 `dex_connector_id`。否则登录失败并返回 `sso_login_denied`。
- **为什么要校验。** `connector_id` 只是浏览器地址栏里的提示。用户可以删掉它,通过同一个 Dex 的另一个 connector 登录。没有这项校验,那次登录就会落到这个提供商及其 `group_mapping` 上。
- **字段的适用范围。** 它只对标准 OIDC 提供商有效(`type` 为空),id 是 1 到 64 个字母、数字、`_` 或 `-`。

按 connector 划分的提供商还让你按来源设置 `group_mapping`、`auto_provision_users` 和 `link_by_email`。

Dex 提供商表单会为你生成 Dex 那一侧:一条 `staticClients` 条目(客户端 id、名称、该提供商回调 URL 作为 `redirectURIs`,以及 `secretEnv` 指向某个环境变量名,绝不写密钥本身)和一个所选 connector 的骨架,用 `$ENV_VAR` 占位符。把它复制进 Dex 的配置并填好占位符。骨架遵循 [Dex connector 文档](https://dexidp.io/docs/connectors/);请对照你运行的 Dex 版本核对。

### Dex 发送什么

在一次针对 Dex v2.46.1 配以下三个 connector 的实测中观察到的:

| Claim | `ldap` | `local`(密码数据库) | `oidc` 指向第二个 Dex |
|---|---|---|---|
| `sub` | 不透明,来自 `idAttr` 和 connector `id` | 不透明,来自用户 ID 和 `local` | 不透明,来自上游 `sub` 和 connector `id` |
| `preferred_username` | `preferredUsernameAttr` | 缺席 | 缺席 |
| `email` | `emailAttr` | 静态用户的邮箱 | 上游邮箱 |
| `email_verified` | `true` | `true` | `true`(上游如此) |
| `name` | `nameAttr` | 用户名 | 上游名称 |
| `groups` | 用户组搜索,配合 `groups` scope | 无 | 无 |
| `federated_claims.connector_id` | `ldap` | `local` | `upstream` |

- **用户名。** 没有 `preferred_username` 时,OpenArtifact 用邮箱的本地部分。
- **稳定身份。** OpenArtifact 把账号绑定到 `sub`。绝不要重命名 connector 的 `id`,并挑一个永不变化的 `idAttr`:两者之一都会让每个用户得到新的 `sub`,于是他们以新账号登录。
- **用户组。** 只有请求了 scope 时 Dex 才发送 `groups`。未绑定 connector 的提供商的默认 scope 不含它,所以不会发生用户组同步,已有成员关系保持不变。
- **密码错误。** Dex 会再次显示它的表单。OpenArtifact 根本不会被回调,因此不会创建用户或会话。

### 邮箱验证与关联

`link_by_email` 会把首次登录绑定到邮箱相同的本地账号,但仅当 ID token 声明 `email_verified` 为 `true` 时(见[预置规则](#预置规则))。先确认每个 connector 断言了什么:

- **`ldap`、`local` 和 `oidc` connector(实测)。** Dex 对每个用户都设为 `true`。对 LDAP 它不校验地址:目录的 `mail` 属性决定用户接管哪个本地账号。只有当用户无法编辑自己的 `mail` 时,才打开 `link_by_email`。
- **其他 connector(测试未覆盖)。** 启用 `link_by_email` 之前,先读 Dex 文档里该 connector 的页面。`authproxy` connector 信任一个请求头,所以任何能绕过代理直接访问 Dex 的人都能冒领任意地址。
- **关闭(默认)。** 邮箱已属于某个本地账号的登录会被拒绝并返回 `sso_login_denied`,不会创建第二个账号。

### Connector 示例

下面这些 Dex 片段是 Dex 配置里的 connector 部分。集成测试只覆盖 `ldap`、密码数据库和 `oidc`;其余按每行链接的 Dex 文档。每个 connector 的 `id` 会成为其 OpenArtifact 提供商的 `dex_connector_id`。

**LDAP 与 Active Directory**([Dex LDAP connector](https://dexidp.io/docs/connectors/ldap/),已实测):

```yaml
connectors:
  - type: ldap
    id: ldap
    name: Corporate directory
    config:
      host: ldap.example.com:636
      bindDN: cn=dex,ou=services,dc=example,dc=com
      bindPW: $LDAP_BIND_PASSWORD
      userSearch:
        baseDN: ou=people,dc=example,dc=com
        filter: "(objectClass=person)"
        username: uid            # sAMAccountName for Active Directory
        idAttr: uid
        emailAttr: mail
        nameAttr: cn
        preferredUsernameAttr: uid
      groupSearch:
        baseDN: ou=groups,dc=example,dc=com
        filter: "(objectClass=groupOfNames)"
        userMatchers:
          - userAttr: DN
            groupAttr: member
        nameAttr: cn
```

**通用上游 OIDC**([Dex OIDC connector](https://dexidp.io/docs/connectors/oidc/),针对第二个 Dex 实测)。设置 `insecureEnableGroups: true` 以透传上游的用户组:

```yaml
  - type: oidc
    id: upstream
    name: Upstream IdP
    config:
      issuer: https://idp.example.com
      clientID: dex
      clientSecret: $UPSTREAM_CLIENT_SECRET
      redirectURI: https://dex.example.com/callback
```

**密码数据库**([Dex 静态密码](https://dexidp.io/docs/connectors/local/),已实测):设置 `enablePasswordDB: true` 并列出 `staticPasswords`。connector 的 `id` 是 `local`,用户用邮箱登录,Dex 不发送用户组。

**GitHub**([Dex GitHub connector](https://dexidp.io/docs/connectors/github/),未实测):`type: github` 加 `clientID`、`clientSecret`、`redirectURI` 和 `orgs`。Dex 把用户所在的组织和团队放进 `groups`。OpenArtifact 也有原生的 [GitHub 提供商](#githuboauth2githubcom-与-enterprise-server)。

**GitLab**([Dex GitLab connector](https://dexidp.io/docs/connectors/gitlab/),未实测):`type: gitlab` 加 `baseURL`、`clientID`、`clientSecret`、`redirectURI`,以及可选的 `groups` 来限制谁能登录。Dex 把用户的 GitLab 用户组放进 `groups`。

**Google**([Dex Google connector](https://dexidp.io/docs/connectors/google/),未实测):`type: google` 加 `clientID`、`clientSecret`、`redirectURI` 和 `hostedDomains`。用户组需要一个带全域委派的 Google Workspace 服务账号(`serviceAccountFilePath` 和 `adminEmail`)。没有它们就没有用户组。原生 [Google 提供商](#google-workspace)会自行强制 `hosted_domain`。

**Microsoft**([Dex Microsoft connector](https://dexidp.io/docs/connectors/microsoft/),未实测):`type: microsoft` 加 `clientID`、`clientSecret`、`redirectURI` 和 `tenant`。用户组处理(`groups`、`groupNameFormat`)在该页有说明。原生 [Entra ID 提供商](#microsoft-entra-id)还能解析用户组超限。

**认证代理**([Dex authproxy connector](https://dexidp.io/docs/connectors/authproxy/),未实测):`type: authproxy` 从 `X-Remote-User` 请求头取邮箱,从 `X-Remote-Group` 取用户组,两者都由对用户做认证的反向代理设置。Dex 把该 connector 记为实验性。Dex 必须只能通过那个代理访问。

### 注销

Dex v2.46.1 不发布 `end_session_endpoint`,所以 `POST /api/v1/auth/sso/oidc/{slug}/logout` 返回 `204`,只结束 OpenArtifact 会话;实测会检查该会话已消失。见[注销](#注销)。

### 在本地试一试

`docker/docker-compose.yml` 的 `dex` profile 会启动 Dex 并带上两个 connector:一个有两名演示用户的 OpenLDAP(`ldap`),以及一个含单个用户的 Dex 密码数据库(`local`)。它不影响普通的 `docker compose up`。

```sh
docker compose -f docker/docker-compose.yml --env-file docker/.env --profile dex up -d dex openldap
curl -s http://127.0.0.1:5556/dex/.well-known/openid-configuration
```

Dex 监听 `127.0.0.1:5556`,issuer 为 `http://127.0.0.1:5556/dex`。客户端密钥是 `dex-dev-secret`,或 `docker/.env` 里 `OPENARTIFACT_DEX_CLIENT_SECRET` 的值。只要 OpenArtifact 在 8080 端口,主机名为 `127.0.0.1` 或 `localhost`,Dex 客户端就接受 slug `dex-ldap` 和 `dex-local` 的回调。创建这两个提供商:

```json
{
  "slug": "dex-ldap",
  "kind": "oidc",
  "display_name": "Dex (demo LDAP)",
  "oidc_config": {
    "issuer": "http://127.0.0.1:5556/dex",
    "client_id": "openartifact",
    "client_secret": "dex-dev-secret",
    "dex_connector_id": "ldap"
  },
  "group_mapping": { "artifact-admins": "admins", "developers": "developers" },
  "auto_provision_users": true
}
```

用 slug `dex-local`、`"dex_connector_id": "local"` 并且不带 `group_mapping` 再重复一次。

| Connector | 登录身份 | 密码 | 用户组 |
|---|---|---|---|
| `ldap` | `alice` | `alice-pass` | `artifact-admins`、`developers` |
| `ldap` | `bob` | `bob-pass` | `developers` |
| `local` | `carol@example.org` | `carol-pass` | 无 |

在同一台主机上运行服务端(`make build`),设置 `BASE_URL=http://127.0.0.1:8080` 和 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`(issuer 是回环地址,SSRF 检查默认会拒绝)。`openartifact` compose 服务无法使用这个 Dex:在它的容器里 `127.0.0.1` 就是容器自身,而 OpenArtifact 只对回环 issuer 接受明文 `http`。

这些凭据仅供演示,配置位于 `docker/dex/`。用 `docker compose -f docker/docker-compose.yml --env-file docker/.env --profile dex rm -sfv dex openldap` 停止并删除这两个容器。

## 预置规则

1. 按(外部 ID、提供商 slug)查找用户。
2. 用户未知、`link_by_email` 打开且邮箱经 IdP 验证:与该邮箱匹配的、尚未关联的已有本地用户会被关联。
3. 冲突会以通用的 `sso_login_denied` 失败告终(“无法完成 SSO 登录,请联系管理员”):邮箱已被另一个账号使用(邮箱未验证,或 `link_by_email` 关闭),匹配到的账号已绑定到另一个身份,或者该邮箱匹配多个账号。原因只写在服务端日志里。
4. 用户未知且 `auto_provision_users` 关闭:`user_not_provisioned`。账号已禁用:`account_disabled`。
5. 否则会创建用户(用户名取 username claim,否则取邮箱本地部分,再否则取 subject;会归约为 `[a-zA-Z0-9_-]`,3 到 64 个字符,因此不能包含 `/` 或控制字符;没有可用内容时使用 subject 的哈希。不含 `@`、带空白或超过 254 个字符的邮箱会被忽略),没有密码,用户组由 SSO 管理。

邮箱验证决定一个邮箱能否关联或覆盖账号:

- **OIDC:** `email_verified` 必须为 `true`。自定义的 `email_claim` 一律视为从未验证。
- **SAML:** 只有当断言携带等于 `true` 的 `email_verified` 属性时,邮箱才算已验证。没有它,该邮箱绝不会用于关联或覆盖账号。
- 对应当使用 `link_by_email` 的 SAML 提供商,配置 IdP 释放 `email_verified=true`,并且仅当 IdP 掌控 mail 属性时才这样做。

### 登录失败

浏览器是通过导航到达 `/login`、`/callback` 和 `/acs` 的,所以失败是 `303` 重定向到 `/login?sso_error=<code>`,而不是 JSON 响应体。登录页会用用户的语言显示该代码对应的消息,并把参数从地址里去掉。这些代码是封闭集合:`sso_login_denied`、`user_not_provisioned`、`account_disabled`、`provider_not_found`、`oidc_discovery_failed`、`idp_metadata_unavailable`、`id_token_missing`、`id_token_expired`、`exchange_failed`、`missing_session_cookies`、`state_mismatch`、`nonce_mismatch`、`saml_signature_invalid`、`saml_audience_mismatch`、`saml_assertion_expired`、`saml_invalid`、`missing_subject`、`invalid_relay_state`、`access_denied`、`oidc_error` 和 `internal_error`。未知值会显示一条通用消息。

当 IdP 自己用错误回答授权请求时(回调上的 `?error=`),只有 `access_denied` 会被透传;其他任何值(RFC 6749 第 4.1.2.1 节定义了好几个,而且该参数可被攻击者控制)都会变成 `oidc_error`,原值只写在服务端日志里。SAML 元数据端点和 OIDC 注销端点不是导航,仍然返回 JSON 错误。

### 用户组与权限

- `group_mapping` 会创建缺失的本地用户组,并在登录时**替换**用户由 SSO 管理的成员关系,但**仅当 IdP 真的发送了 groups claim/属性**。claim 缺席(或 Entra 超限未解析)时保留既有成员关系并记录一条警告。claim 列出了用户组但没有一个被映射时也会记录日志,只写用户组的数量,不写名称。claim 存在但为空时会清空它们。对 SAML,这仅当配置了 `groups_attribute` 且断言中存在它时才适用。手工添加的成员关系始终保留。
- `permission_mapping` 把指定的权限目标赋给本地用户组。它是**只增**的:删除映射绝不会移除已有的赋值。未知的目标名会被记录并跳过。
- 同步失败不会阻断登录。

权限目标的求值方式见 [rbac.md](rbac.md)。
