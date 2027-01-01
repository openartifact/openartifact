<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 2e2b8d88ae06ee1bf99823df2205d828cf0635c9b674bd06bc4206ebe6630432 -->

# 认证

> 简体中文 · [English](../../security/authentication.md)

用这一页登录、为脚本和包客户端创建 API 令牌,并设置服务端前面的网络控制。身份能做什么见 [rbac.md](rbac.md);OIDC 和 SAML 见 [sso.md](sso.md)。

## 凭据

| 凭据 | 发送方式 | 用途 | CSRF 头 |
|---|---|---|---|
| 会话 cookie `oa_session` | cookie,由登录设置 | Web UI、交互式 API 使用、签发令牌 | POST/PUT/PATCH/DELETE 上必需 |
| API 令牌 `oa_pat_…` / `oa_dep_…` | `Authorization: Bearer <TOKEN>`,或用令牌作为**密码**的 Basic(Basic 在 [MCP](#mcp-端点) 上不被接受) | 包客户端、CI、CLI、MCP | 不需要 |
| 旧版 API 密钥 | `X-Api-Key`、Bearer,或 Basic 密码 | 已弃用,见[下文](#旧版-api-密钥) | 不需要 |
| 无 | | 匿名读取,见[下文](#匿名访问) | |

同时存在多个凭据时的优先级:会话 cookie,然后是令牌,然后是旧版密钥,最后是匿名。账号密码只有 UI 登录接受;包客户端必须使用令牌。

## 首次启动与管理员密码

用户表为空时,服务端会创建用户 `admin` 并给它一个随机密码,在 stderr 的 `OPENARTIFACT BOOTSTRAP` 块里**打印一次**。该账号必须在首次登录时修改密码:在此之前,除 `POST /api/v1/auth/change-password` 和 `POST /api/v1/auth/logout` 之外的所有请求都返回 403 `password_change_required`。多个副本一起启动时引导也是安全的。如果 `admin-all` 权限目标缺失,它还会重新授予该目标。

以后重置密码(读取 `DB_*` 环境变量;至少 12 个字符;会吊销该用户的会话;密码绝不从 argv 读取):

```sh
OPENARTIFACT_RESET_PASSWORD='<new-password>' go run ./cmd/resetpw
# or: printf '%s\n' '<new-password>' | go run ./cmd/resetpw -username admin
```

## 密码

以 argon2id 存储(m=65536 KiB,t=1,p=4)。12 到 1024 个字符(上限按字节计)。登录失败仍要付出一次密码校验的代价,所以无法通过计时区分未知用户名。由 SSO 自动预置的用户没有密码。

## 登录与会话

```sh
curl -sS -c jar -X POST HOST/api/v1/auth/login \
  -H 'Content-Type: application/json' -d '{"username":"admin","password":"<PASSWORD>"}'
```

| 端点 | 说明 |
|---|---|
| `POST /api/v1/auth/login` | JSON 请求体 `username`、`password`(必须 `Content-Type: application/json`;表单请求体得到 415)。来自另一个来源的浏览器请求(`Origin` / `Sec-Fetch-Site: cross-site`)得到 403,这堵住了登录 CSRF |
| `POST /api/v1/auth/logout` | 结束会话;跨来源的浏览器请求得到 403 |
| `GET /api/v1/auth/me` | 当前用户、`is_admin`、`groups`;任何凭据都能用 |
| `POST /api/v1/auth/change-password` | `{current_password,new_password}`,强制修改密码时两者必须不同(否则 `400`);仅会话(令牌得到 403);吊销该用户的其他会话;猜错会计入登录失败预算 |

- 登录会设置两个 cookie:`oa_session`(HttpOnly,SameSite=Lax)和 `oa_csrf`(JS 可读)。
- 在 TLS 上,或从可信代理收到 `X-Forwarded-Proto: https` 时,或 `BASE_URL` 为 `https://` 时,两者都带 `Secure`。只有设置了 `server.tlsEnabled` 或 `BASE_URL` 为 `https://` 时才发送 HSTS;`X-Forwarded-Proto` 头不会启用它。
- 服务端只存储 32 字节随机会话 id 的 SHA-256。
- 到期是滑动的:`auth.sessionDurationHours` / `SESSION_DURATION_HOURS`(默认 24),每分钟最多延长一次。无论活动与否,会话在登录 30 天后也会结束。该上限是固定的。
- 无法读取数据库时,服务端无法判断会话或令牌是否有效。它返回带 `Retry-After` 的 `503`,绝不返回 `401`,会话仍然有效。
- 停用用户(带 `disabled: true` 的 `PATCH /api/v1/users/{id}`)会保留账号、吊销该用户的会话,并在每种凭据类型上拒绝该用户。
- `DELETE /api/v1/users/{id}` 会永久删除该账号及其令牌、会话、成员关系和 SSO 关联。要保留账号就改用停用。

#### 登录速率限制

登录有四重限制。除最后一种只拖慢未知地址外,每种限制都以 `429` 加 `Retry-After` 应答。

- **按 IP:** 每分钟 10 次登录请求。
- **按用户名和 IP:** 15 分钟内失败 10 次后,该组合被拒绝,直到最早的失败过期。其他地址不受影响。
- **分布式猜测:** 所有地址合计在 15 分钟内对某用户名的 100 次失败会被视为正在受到攻击。过去 30 天内以该用户登录过的地址照常。其他每个地址对该用户名共享每分钟 3 次尝试。
- **IPv6:** 客户端按 /64 网络计数。

没人能靠猜测把账号对其真实用户锁死。

#### 不打印密码的首个管理员

在空实例上,你可以自己选定首个管理员的密码和一个管理员 API 令牌,这样不会打印任何机密。一旦存在任何用户,这两项设置都会被忽略。

- `bootstrap.adminPasswordFile`:保存管理员密码的文件。
- `bootstrap.adminTokenFile`:管理员 API 令牌的文件。
- 生成并打印的密码在 `bootstrap.generatedPasswordTtl`(默认 24 h)后过期。修改密码或 `cmd/resetpw` 会清除过期时间。用过期密码登录会以通用的 `invalid_credentials` 失败。

见[首次登录](../getting-started/installation.md#首次登录)。

会话 cookie(`oa_session`、`oa_csrf`)带的 `Max-Age` 等于会话的绝对生命周期;滑动的空闲到期在服务端强制执行,所以活跃的用户不会再在空闲窗口之后被浏览器登出。

### CSRF

改变状态的会话 cookie 请求需要 CSRF 令牌。令牌、Basic 令牌和旧版密钥请求不需要。

**规则。** 除 GET、HEAD 和 OPTIONS 之外,每个由会话 cookie 认证的请求都必须在所有路径(`/api/v1/*`、`/repos/**`、`/v2/**`)上发送 `X-CSRF-Token`。否则会得到 `403 csrf_protection`。

- 令牌是 `oa_session` 值的 HMAC。另一个会话的 `oa_csrf` cookie,或从同级子域种下的那个,永远不会通过校验。
- 登录和 SSO 登录会签发匹配的 `oa_csrf` cookie。Web UI 会替你回显它。

**豁免。** Bearer、Basic 令牌和旧版密钥请求,以及 SAML `/acs` POST,都豁免。包客户端(`curl`、`mvn`、`npm`、`docker`、`pip`)用令牌认证,不受影响。

**例外。** 仅在 `/api/v1/*` 上,看起来跨站的 Basic 令牌请求不豁免,需要 CSRF 令牌。当它带有 `Sec-Fetch-Site: cross-site` 或 `same-site`,或一个既不是客户端所到达的来源、也不是 `BASE_URL` 来源的 `Origin` 时,就属于这种情况。浏览器会缓存 Basic 凭据并把它们附加到跨站请求上。客户端到达的来源遵循[可信代理规则](../getting-started/installation.md#公共-url-与-base_url):只有来自 `OPENARTIFACT_TRUSTED_PROXIES` 中对等端的 `X-Forwarded-Host` 和 `X-Forwarded-Proto` 才作数。

## API 令牌

| 前缀 | `kind` | 权限 |
|---|---|---|
| `oa_pat_` | `access` | 持有者能做的一切,包括管理 API |
| `oa_dep_` | `deploy` | 仅限持有者的仓库数据动作:`manage` 动作被拒绝,所以 `/api/v1/*` 管理路由不可达(可以读/写/删除软件包数据)。两组 `/api/v1` 路由按仓库而不是按 `manage` 决定,因此部署令牌可用:制品[属性](../repositories/properties.md)和[发布捆绑包](../repositories/release-bundles.md#权限),这正是 `oa` 的 [CI 命令](../integrations/ci.md)所用的 |

令牌是前缀之后的 32 个随机字节的十六进制;只存储它的 SHA-256,明文值在创建响应里显示一次。已吊销、已过期和持有者被停用的令牌都会被拒绝;`last_used` 每分钟最多更新一次。

`POST /api/v1/auth/tokens` 的创建请求体(HTTP 201,响应包含 `token`):

| 字段 | 规则 |
|---|---|
| `name` | 必填,最多 100 个字符 |
| `kind` | `access` 或 `deploy` |
| `scopes` | 可选,权限目标 ID 的列表(最多 64 个);只有当其中一个目标覆盖该请求**并且**持有者自己的权限目标也允许它时(交集),请求才被允许。作用域目标不必分配给持有者,它本身不授予任何权限,已删除的目标不覆盖任何东西。管理员可以指定任何目标,其他人只能指定自己持有的目标 |
| `expires_at` | 可选的 RFC 3339 时间,必须在未来且最多提前 2 年;省略表示永不过期 |

| 端点 | 谁 |
|---|---|
| `POST/GET /api/v1/auth/tokens`, `DELETE /api/v1/auth/tokens/{id}` | 调用者自己的令牌 |
| `DELETE /api/v1/auth/tokens/self` | 发起请求的那个 API 令牌:它会吊销自己(`204`)且不涉及其他任何东西,并记为 `auth.token_revoked`。会话得到 `400`:它没有令牌 |
| `POST/GET /api/v1/users/{id}/tokens`, `DELETE /api/v1/users/{id}/tokens/{tokenId}` | 持有者,或管理员。`GET` 支持分页(`page`、`per_page`)。它不返回已撤销的令牌,也不返回通过 OIDC 交换(`oidc:<policy>`)获得且已过期的令牌。用户手动创建的令牌过期后仍保留在列表中 |
| `GET /api/v1/admin/tokens?page=&per_page=`, `DELETE /api/v1/admin/tokens/{tokenId}` | 管理员,所有令牌 |

**签发和吊销需要交互式会话**(cookie 加 `X-CSRF-Token`)。令牌(包括管理员的令牌)得到 403(`API tokens cannot create tokens`),所以泄露的令牌无法生成替代品。令牌唯一能做的事是用 `DELETE /api/v1/auth/tokens/self` 吊销自己;它无法指名、因而也无法吊销任何其他令牌。需要令牌的脚本必须先登录:

```sh
curl -sS -c jar -X POST HOST/api/v1/auth/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<PASSWORD>"}' -o /dev/null
CSRF=$(awk '$6=="oa_csrf"{print $7}' jar)
curl -sS -b jar -X POST HOST/api/v1/auth/tokens -H "X-CSRF-Token: $CSRF" \
  -H 'Content-Type: application/json' -d '{"name":"ci","kind":"deploy"}'
```

`oa auth login` 做同样的交换,并保存一个 `access` 令牌([CLI](../integrations/cli.md))。Web UI 在**设置 > 访问令牌**(`/settings/tokens`)里创建和吊销令牌:个人令牌、[项目令牌](projects.md#项目令牌)和联邦令牌在同一个列表里,可按类型筛选。

使用令牌:

```sh
curl -H 'Authorization: Bearer <TOKEN>' HOST/api/v1/auth/me
curl -u any-user:<TOKEN> HOST/repos/REPO/path/to/file     # Basic: token as password
```

各格式的客户端配置见[格式](../formats/README.md)。

### 仓库令牌服务

仓库客户端用 Docker 令牌流认证到 `/v2/`([Docker 认证](../formats/docker.md#认证))。`GET /v2/token` 接受 Basic 凭据(任意用户名,密码为访问令牌或部署令牌)或不接受凭据,返回一个有效期 10 分钟的签名令牌。

- 该令牌指名一个身份(匿名、某个 API 令牌的持有者,或旧版密钥),不带权限。每个 `/v2/` 请求都会把它重新解析成主体,所以已吊销的令牌、已过期的令牌或已停用的用户会立即失效,而带作用域的令牌保留其作用域。
- 它用由 `AUTH_HMAC_KEY` 派生的密钥签名(未设置时会生成并存储),所以所有副本都接受彼此的令牌。更改 `AUTH_HMAC_KEY` 会使在途令牌失效;客户端会获取新的。
- 它只在 `/v2/` 下作为 `Authorization: Bearer` 被接受。在其他任何地方(包括 `/v2/token` 本身)都被视为无凭据。
- 未能通过认证的凭据会从令牌服务得到 `401`。会话 cookie 在那里不是凭据。

### MCP 端点

[MCP 服务器](../integrations/mcp.md)只接受 `Authorization: Bearer`:API 令牌、OIDC 访问令牌(来自已启用 OIDC 提供商的 JWT,其 `aud` 是 MCP 资源 URI,并映射到现有的本地用户),或已弃用的旧版密钥。会话 cookie 和 Basic 凭据在该路径上被忽略,所以没有 CSRF 面,也不需要 CSRF 令牌。缺少或无效的凭据得到 401,并带 `WWW-Authenticate: Bearer realm="openartifact", resource_metadata="…"`,而项目令牌得到 403。权限按工具用与 REST API 相同的求值器检查,所以只读令牌可以使用读取类工具。

## 旧版 API 密钥

`API_KEY` / `server.apiKey` 设置一个共享密钥;`LEGACY_API_KEY_ENABLED` / `auth.legacyApiKeyEnabled`(默认 `false`;设为 `true` 才能继续使用 `API_KEY`)切换该机制。只有密钥非空且已启用时它才生效,读取顺序是 `X-Api-Key`,否则 Bearer 值,否则 Basic 密码(常量时间比较)。

它映射到主体 `system/legacy-api-key`,该主体对**每个动作都是完全管理员**,而不只是写入,并且绕过 CSRF。每次使用都会记录一条 `legacy_api_key_used` 弃用警告。请保持 `API_KEY` 未设置,改用 API 令牌。空密钥不会停用认证:RBAC 始终强制执行。

## 匿名访问

匿名主体只能 `read`。

- 带 `public: true` 的仓库无论全局设置如何都可匿名读取。
- 设置 `ALLOW_ANONYMOUS_READ=true`(`auth.allowAnonymousRead`)时,匿名读取会与预置的权限目标 `anonymous-read`(仓库 `.*`、路径 `.*`、`read`)匹配。编辑该目标即可收窄匿名访问。
- `GET /api/v1/repositories` 和 `/api/v1/search` 始终需要已认证的主体;已认证用户只看到自己能读取的仓库。
- 写入始终需要凭据。

被拒绝的匿名请求得到带 `WWW-Authenticate` 的 401;被拒绝的已认证请求得到 403 `{"error":"forbidden","action","path"}`。质询在 `/v2/` 之外是 `Bearer realm="openartifact"`,在 `/api/` 之外是 `Basic realm="openartifact"`。在 `/v2/` 上,它是一个指名[仓库令牌服务](#仓库令牌服务)的 Bearer 质询,所以 Docker 和 Podman 无需登录即可拉取公开仓库。

## 网络控制

| 设置 | 环境变量 | 行为 |
|---|---|---|
| `server.ipAllowlist` | `OPENARTIFACT_IP_ALLOWLIST` | 其他客户端 IP 得到 403 `IP not allowed`;为空则允许全部 |
| `server.rateLimitRps` | `OPENARTIFACT_RATE_LIMIT_RPS` | 每个客户端 IP 每秒的请求数;0 表示关闭 |
| `server.trustedProxies` | `OPENARTIFACT_TRUSTED_PROXIES` | 其转发头被信任的代理 |

**IP 允许列表。** `OPENARTIFACT_IP_ALLOWLIST` 是以逗号分隔的 CIDR 或裸 IP 列表。裸 IP 按 /32 计。两者都解析不了的条目会导致启动失败,所以拼写错误绝不会悄悄停用允许列表。为空表示不限制。

**速率限制。** 超过限制时,客户端得到 `429 rate limit exceeded` 和 `Retry-After: 1`。每个副本单独计数。

**可信代理。** `OPENARTIFACT_TRUSTED_PROXIES` 是仅含 CIDR 的逗号分隔列表。像 `10.0.0.1` 这样的裸 IP 不被接受;请写 `10.0.0.1/32`。无效条目会被静默跳过,所以要检查实际生效的列表。

- 只有这些 CIDR 内的对等端才能设置 `X-Forwarded-For` 或 `X-Real-IP`。
- 客户端 IP 是最右侧那个本身不是可信代理的 `X-Forwarded-For` 条目,从最后一行到第一行读取每个头行。无法解析的条目回退到对等端。

解析出的客户端 IP 会供允许列表、速率限制、登录节流、审计日志和会话使用。在反向代理后面要设置 `trustedProxies`;否则每个客户端都会显示为代理。当转发头来自不受信任的对等端时,会记录一次警告。

其他相关设置:`BASE_URL`(用于 SSO 回调)、`AUTH_HMAC_KEY`、`OPENARTIFACT_SECRET_KEY`(加密存储的机密)、`METRICS_AUTH_TOKEN`。见 [../../.env.example](../../../.env.example)、[../../openartifact.example.yaml](../../../openartifact.example.yaml) 和[配置](../getting-started/configuration.md)。
