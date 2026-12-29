<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ab8363629aa8d11fc36fad11b8e834acc11a4541d608ada7c35714f45fb5897d -->

# 配置

> 简体中文 · [English](../../getting-started/configuration.md)

本页说明 OpenArtifact 如何读取设置,并介绍你最常修改的那些设置。配置或调优安装时用得上。

以哪一页为准:[配置参考](../../reference/config.md)由代码生成,列出每一个键、类型、默认值和环境变量。本页补充解释。带注释的 [`openartifact.example.yaml`](../../../openartifact.example.yaml) 和 [`.env.example`](../../../.env.example) 展示这些键的上下文。Compose 的凭据在 [`docker/.env.example`](../../../docker/.env.example);见[安装](installation.md#docker-compose)。

## 用配置文件校验并启动

设置来自三个来源,后一个覆盖前一个:

1. 内置默认值。
2. 一个 YAML 文件,通过 `-config path` 或 `OPENARTIFACT_CONFIG` 指定(旗标优先)。
3. 环境变量。每个设置都有对应的环境变量。

```sh
openartifact verify openartifact.yaml    # validate a config file
openartifact -config openartifact.yaml   # start with a config file
openartifact -migrate                    # apply database migrations and exit
```

当设置了 `-config` 或 `OPENARTIFACT_CONFIG` 时,`verify` 后面的路径可省略。把旗标放在 `verify` 之前:

```sh
OPENARTIFACT_CONFIG=openartifact.yaml openartifact verify
openartifact -config openartifact.yaml verify
```

`verify` 会在应用当前环境变量的前提下加载该文件,并检查:

- 端口为 1-65535;
- 数据库驱动、存储类型和日志级别都不为空;
- 启用 TLS 时证书和私钥存在;
- `mcp.transport` 为 `http`。

`verify` 抓不住拼写错误:YAML 采用非严格解析,未知或拼错的键会被忽略。

`-repair-gomod` 会重新链接在 0.4.1 或更早版本中损坏的 Go module 压缩包,然后退出;见[升级](upgrading.md)。

## 值如何解析

- 布尔值使用 Go 的 `strconv.ParseBool`:`1`、`t`、`T`、`TRUE`、`true`、`True`、`0`、`f`、`F`、`FALSE`、`false`、`False`。`yes`、`no`、`on` 和 `off` 无效。
- 整数为普通十进制。时长使用 Go 语法(`5m`、`90s`)。
- 列表类变量用逗号分隔并去除首尾空白。空的列表值不会清除文件中已设置的列表。
- 无效的整数、布尔值或时长会被忽略。服务端向 stderr 打印 `WARN: ignoring invalid value for <KEY>`,不带具体值,并保留原有设置。
- 未设置 `AUTH_HMAC_KEY` 时,服务端会生成一次随机密钥并存入数据库,因此重启后仍然有效,且各副本共享。

## 启动行为

- 读写超时默认为 `0`(不限制),因此大文件上传和下载不会被中断。只有 `readHeaderTimeout`(默认 20 s)会限制缓慢的请求头读取。
- 除非 `MIGRATE_ON_START=false`,否则启动时执行迁移;见[升级](upgrading.md#数据库迁移)。
- 进程在正常关闭后退出码为 `0`(`SIGINT`、`SIGTERM`,或 `-migrate` 与 `verify` 成功)。无法启动或停止服务时退出码为 `1`。
- 失败原因包括配置或 `OPENARTIFACT_SECRET_KEY` 无效、无法连接数据库、迁移或引导失败、blob 存储不可用、监听地址被占用,以及 TLS 证书不可读。
- 退出前会以 `error` 级别日志记录原因,便于容器运行时或 systemd 重启或报告该故障。

## 仅环境变量

这些变量直接从环境读取,没有对应的 YAML 键:

| 变量 | 含义 |
|---|---|
| `OPENARTIFACT_SECRET_KEY` | 密钥加密密钥,至少 16 字节 |
| `METRICS_AUTH_TOKEN` | `GET /metrics` 所需的 Bearer 令牌 |
| `METRICS_ALLOW_ANONYMOUS` | 恰好为 `true` 时无需令牌即可提供 `/metrics` |
| `MIGRATE_ON_START` | 恰好为 `false`(小写)时跳过自动迁移 |
| `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS` | 为 `true` 时允许 Webhook 和代理上游指向私有地址和环回地址 |
| `OPENARTIFACT_CONFIG` | `-config` 旗标的默认值 |

细节:

- **`OPENARTIFACT_SECRET_KEY`** 会通过 HKDF-SHA256 转换为 AES-256-GCM 密钥(新值写成 `enc:v2:`;旧的 `enc:v1:` 值仍可读;旧版本无法读取 `enc:v2:`,见[存储的密钥](../operations/storage.md#存储的密钥))。它保护 Webhook 密钥、上游密码、SSO 客户端密钥、AI 密钥、存储凭据以及生成的 SAML 密钥。不设置时,它们以明文存储并记录一条警告。密钥短于 16 字节会中止启动。更改或丢失该密钥会使已有的加密值(`enc:v1:` 和 `enc:v2:`)无法读取。
- **`METRICS_AUTH_TOKEN` 与 `METRICS_ALLOW_ANONYMOUS`。** 两者都未设置时,`/metrics` 返回 `401` 并记录一条警告。见[监控](../operations/monitoring.md)。
- **`MIGRATE_ON_START`。** 任何其他值(包括 `0` 或 `FALSE`)都会保持迁移开启。
- **`OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS`** 不区分大小写。云元数据地址(`169.254.0.0/16`、`fd00:ec2::/16`)始终被阻止。见 [Webhook](../operations/webhooks.md) 和[代理仓库](../repositories/hosted-proxy-group.md)。

密码重置工具另有自己的变量(`OPENARTIFACT_RESET_PASSWORD`、`OPENARTIFACT_RESET_USERNAME`);见[安装](installation.md#重置管理员密码)。未设置 `STORAGE_ACCESS_KEY` 和 `STORAGE_SECRET_KEY` 的 S3 后端会使用标准 AWS SDK 凭据链(`AWS_*` 变量、共享配置、实例角色)。

## 设置

YAML 键嵌套在每个标题所指的节下。密钥类值(标为 **secret**)应放在环境变量或受保护的文件中。

Docker Compose 文件只把其中一部分变量传给容器;哪些传了、如何添加其他变量,见 [Compose 设置参考](installation.md#compose-设置参考)。

### 顶层

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `BASE_URL` | `baseUrl` | 空(此时 SSO 和 Webhook 使用 `http://localhost:8080`)| 服务端的公开 URL;见下方说明 |

`baseUrl` 始终用于 SSO 和 SAML 回调,以及 Webhook 和事件链接。它还会覆盖软件包元数据中的 URL;未设置时,这些 URL 跟随请求主机。见[公开 URL](installation.md#公共-url-与-base_url)。

### 服务端(`server`)

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `SERVER_HOST` | `host` | `0.0.0.0` | 监听地址 |
| `SERVER_PORT` | `port` | `8080` | 监听端口 |
| `SERVER_READ_TIMEOUT` | `readTimeout` | `0` | 整个请求的秒数;`0` = 不限制 |
| `SERVER_WRITE_TIMEOUT` | `writeTimeout` | `0` | 写响应的秒数;`0` = 不限制 |
| `SERVER_READ_HEADER_TIMEOUT` | `readHeaderTimeout` | `20` | 读取请求头的秒数 |
| `SERVER_IDLE_TIMEOUT` | `idleTimeout` | `120` | 空闲的 keep-alive 连接保持打开的秒数;`0` = 不限制 |
| `SERVER_MAX_HEADER_BYTES` | `maxHeaderBytes` | `1048576` | 请求头大小上限(字节,1024 到 16 MiB);`0` = Go 默认值 |
| `SERVER_MAX_BODY_BYTES` | `maxBodyBytes` | `17179869184` | 任何端点接受的请求体最大值(字节);`0` = 不限制。各格式处理器会施加各自更低的上限 |
| `SERVER_SHUTDOWN_TIMEOUT` | `shutdownTimeout` | `30` | 优雅关闭允许的秒数 |
| `SERVER_SHUTDOWN_DELAY` | `shutdownDelay` | `0` | 收到关闭信号后、监听器关闭前,继续保持服务的秒数,此时 `/ready` 返回 503;再次收到信号会跳过该等待。见[滚动更新](../operations/monitoring.md#优雅关闭与滚动更新) |
| `OPENARTIFACT_ROLE` | `role` | `all` | 进程角色:`all`、`web` 或 `worker`;见下方列表 |
| `SERVER_TLS_ENABLED` | `tlsEnabled` | `false` | 提供 HTTPS;需要证书和私钥;发送 HSTS |
| `SERVER_TLS_CERT` | `tlsCert` | 空 | TLS 证书文件(PEM) |
| `SERVER_TLS_KEY` | `tlsKey` | 空 | TLS 私钥文件(PEM) |
| `CORS_ORIGINS` | `corsOrigins` | 无 | 允许的浏览器来源 |
| `OPENARTIFACT_INSTANCE_ID` | `instanceId` | 空 | `/health` 报告的实例名称(为空时省略;永不披露主机名) |
| `OPENARTIFACT_IP_ALLOWLIST` | `ipAllowlist` | 空(全部允许)| 允许连接的 CIDR |
| `OPENARTIFACT_RATE_LIMIT_RPS` | `rateLimitRps` | `0`(关闭)| 每个客户端 IP 每秒的请求数 |
| `OPENARTIFACT_TRUSTED_PROXIES` | `trustedProxies` | 无 | 反向代理的 CIDR,其 `X-Forwarded-For`/`X-Real-IP` 会被信任 |
| `OPENARTIFACT_PPROF_ENABLED` | `pprofEnabled` | `false` | 仅管理员可用的 Go profiler,位于 `/api/v1/admin/pprof/`;见[性能](../operations/performance.md) |

`OPENARTIFACT_ROLE` 的取值;未知值会导致启动失败。见[扩缩容与角色](../operations/scaling.md)。

- `all`:整个服务端在一个进程中。
- `web`:HTTP API、Web UI 和格式处理,不含后台工作进程。任务通过 PostgreSQL 交接。
- `worker`:仅后台工作进程和调度器。它提供 `/health`、`/ready` 和 `/metrics`。

### 数据库(`database`)

PostgreSQL 是唯一支持的数据库。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `DB_DRIVER` | `driver` | `postgres` | 必须非空;服务端始终连接 PostgreSQL |
| `DB_HOST` | `host` | `localhost` | 主机 |
| `DB_PORT` | `port` | `5432` | 端口 |
| `DB_USER` | `user` | `postgres` | 用户 |
| `DB_PASSWORD` | `password` | 空 | 密码(**secret**) |
| `DB_NAME` | `database` | `artifact_repo` | 数据库名 |
| `DB_SSLMODE` | `sslMode` | `require` | PostgreSQL 的 `sslmode`;仅在本地开发时使用 `disable` |
| `DB_MAX_OPEN_CONNS` | `maxOpenConns` | `25` | 两个连接池(pgx 和 `database/sql`)各自的大小上限,因此一个副本最多可持有两倍于此的 PostgreSQL 连接:请按 `replicas x 2 x DB_MAX_OPEN_CONNS` 来设置 `max_connections`。取值为 `0` 或至少 `2`(blob 锁事务会占用一个连接,其回调还需要另一个),并且当 `tiering.enabled` 为 true 时至少为 `4`(搬运器会再占用一个用于其轮次锁) |
| `DB_MAX_IDLE_CONNS` | `maxIdleConns` | `5` | pgx 池保留的预热连接数 |
| `DB_CONN_MAX_LIFETIME_MINUTES` | `connMaxLifetimeMinutes` | `30` | 连接的最大存活时间 |
| `DB_CONNECT_TIMEOUT` | `connectTimeout` | `60s` | 启动时重试初始数据库连接的时长(退避有上限,每次等待以 info 级别记录),超时后退出;`0` 表示首次出错即失败。取代 Helm chart 中等待数据库的 init 容器 |
| `DB_AUTH_CACHE_TTL_MS` | `authCacheTtlMs` | `2000` | 每次请求鉴权查询的内存缓存;在本实例上做的更改立即生效,其他副本在此时间内可见;`0` 表示禁用 |
| `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL` | `downloadCountFlushInterval` | `5s` | 下载计数和下载时间（[涉及的格式](../operations/performance.md#下载计数器)）写入数据库的频率。下载在内存中计数,并以一条批量语句刷写,因此计数最多滞后这么长时间,崩溃进程自上次刷写以来的计数会丢失;正常关闭时会刷写。`0` 表示 `5s` |
| `DB_OPTIONS` | `options` | 无 | 额外的 libpq 连接参数;环境变量形式为逗号分隔的 `key=value` 对(`DB_OPTIONS=connect_timeout=5,application_name=oa`),会合并覆盖 YAML 键 |

### 存储(`storage`)

后端:`filesystem`、`s3`、`gcs`、`azure`、`garage`、`seaweedfs`、`oci`。`garage` 和 `seaweedfs` 复用 S3 客户端并强制开启路径式寻址。细节见[存储](../operations/storage.md)。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `STORAGE_BACKEND`(别名 `STORAGE_TYPE`)| `type` | `filesystem` | 后端;两者都设置时 `STORAGE_BACKEND` 优先 |
| `STORAGE_PATH` | `path` | `/var/lib/artifacts` | 目录(filesystem) |
| `STORAGE_OPTIONS` | `options` | 无 | 自由形式的后端选项,逗号分隔的 `key=value` 对,会合并覆盖 YAML 键;目前所有内置后端都不读取任何键 |
| `STORAGE_ENDPOINT` | `endpoint` | 空 | S3 兼容端点,或 OCI 仓库 URL |
| `STORAGE_BUCKET` | `bucket` | `artifacts` | 存储桶(S3 系)或 OCI 仓库前缀 |
| `STORAGE_REGION` | `region` | `us-east-1` | 区域 |
| `STORAGE_ACCESS_KEY` | `accessKey` | 空 | S3 访问密钥;仅当两个密钥都设置时使用,否则适用 AWS 凭据链 |
| `STORAGE_SECRET_KEY` | `secretKey` | 空 | S3 秘密访问密钥(**secret**) |
| `STORAGE_S3_FORCE_PATH_STYLE` | `forcePathStyle` | `false` | 路径式 S3 寻址 |
| `STORAGE_S3_PRESIGN_TTL` | `presignTtl` | `5m` | 预签名下载 URL 的有效期(s3、gcs),限制在 1 m - 1 h。仅在 `presignDownloads` 开启时使用 |
| `STORAGE_PRESIGN_DOWNLOADS` | `presignDownloads` | `false` | 对 blob 下载返回指向预签名 URL 的 `307` 重定向(仅 s3、gcs);可按仓库覆盖 `presign_downloads`。见[预签名 URL](../operations/storage.md#预签名-url) |
| `STORAGE_PRESIGN_MIN_SIZE` | `presignMinSize` | `1048576` | 小于此字节数的 blob 走流式传输;`0` 表示全部重定向;负数在启动时被拒绝 |
| `STORAGE_PRESIGN_ENDPOINT` | `presignEndpoint` | 空 | 仅用于签名的公开基址(绝对的 `http(s)`,不含查询或片段);当客户端无法访问 `endpoint` 时设置 |
| `STORAGE_PRESIGN_UPLOAD_TTL` | `presignUploadTtl` | `30m` | 预签名 PUT 上传 URL 的有效期,限制在 1 m - 12 h |
| `STORAGE_PRESIGN_MAX_PENDING_UPLOADS` | `presignMaxPendingUploads` | `20` | 每个用户未完成(未完成、未过期)的预签名上传上限;`0` = 不限制;超过该值时创建上传返回 `429` |
| `OPENARTIFACT_GCS_BUCKET` | `gcsBucket` | 空 | GCS 存储桶(通过兼容 S3 的 XML API) |
| `OPENARTIFACT_GCS_HMAC_KEY` | `gcsHmacKey` | 空 | GCS HMAC 访问密钥(`gcs` 必填) |
| `OPENARTIFACT_GCS_HMAC_SECRET` | `gcsHmacSecret` | 空 | GCS HMAC 秘密(**secret**) |
| `OPENARTIFACT_AZURE_ACCOUNT_NAME` | `azureAccountName` | 空 | Azure 存储账户 |
| `OPENARTIFACT_AZURE_ACCOUNT_KEY` | `azureAccountKey` | 空 | Azure 账户密钥(**secret**) |
| `OPENARTIFACT_AZURE_CONTAINER_NAME` | `azureContainerName` | 空 | Azure 容器 |
| `OPENARTIFACT_AZURE_ENDPOINT` | `azureEndpoint` | 空 | Azure blob 服务 URL(Azurite、主权云);为空时使用 `https://<account>.blob.core.windows.net` |
| `STORAGE_STAGING_PATH` | `stagingPath` | 空 | `oci` 存储上由服务端中转的预签名上传的暂存目录;在中转上传期间必需(且需持久化),它还保存中转签名密钥 |
| `STORAGE_SPOOL_PATH` | `spoolPath` | 空 | 在 `s3`、`azure` 和 `oci` 转发之前,上传在接收和计算哈希期间暂存的目录;启动时会清理陈旧的残留(默认:系统临时目录,不清理)。在 `filesystem` 存储上,暂存区始终是 `<path>/spool`,位于 blob 文件系统上,因此已存储的上传只是一个硬链接,不会被写入两次 |
| `STORAGE_OCI_USERNAME` | `ociUsername` | 空 | OCI 仓库用户 |
| `STORAGE_OCI_PASSWORD` | `ociPassword` | 空 | OCI 仓库密码(**secret**) |
| `STORAGE_OCI_INSECURE` | `ociInsecure` | `false` | 允许 `http://` 仓库端点(仅开发/测试);不开启时,此类端点在启动时被拒绝。TLS 校验永不关闭 |
| - | `options` | 无 | 仅 YAML;schema 接受但不被任何后端读取 |

### 身份认证与安全(`auth`)

见[身份认证](../security/authentication.md)和 [RBAC](../security/rbac.md)。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `ALLOW_ANONYMOUS_READ` | `allowAnonymousRead` | `false` | 对私有仓库的匿名读取(标记为公开的仓库始终可被匿名读取,但不可写) |
| `API_KEY` | `server.apiKey` | 空 | 已弃用的静态写密钥;以 `system/legacy-api-key` 身份认证,并在每次使用时记录一条警告 |
| `LEGACY_API_KEY_ENABLED` | `legacyApiKeyEnabled` | `false` | 是否接受 `API_KEY` |
| `SESSION_DURATION_HOURS` | `sessionDurationHours` | `24` | Web 会话有效期 |
| `OPENARTIFACT_ARGON2_MAX_CONCURRENT` | `argon2MaxConcurrent` | `0` | 同时运行的密码哈希与校验数;每个占用 64 MiB,因此登录洪峰只会排队等待,而不会让进程膨胀。`0`:CPU 核数钳制到 2..4(最多 256 MiB) |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE` | `bootstrap.adminPasswordFile` | 空 | 存放初始管理员密码的文件,仅在空实例上使用;不打印任何内容。优先于明文取值(见[首次登录](installation.md#首次登录)) |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD` | `bootstrap.adminPassword` | 空 | 初始管理员密码本身(**secret**;为 Compose 提供便利,优先使用 `_FILE` 形式) |
| `OPENARTIFACT_BOOTSTRAP_FORCE_PASSWORD_CHANGE` | `bootstrap.forcePasswordChange` | `false` | 使用提供的密码首次登录时强制修改密码(生成的密码始终强制修改) |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_FILE` | `bootstrap.adminTokenFile` | 空 | 存放管理员 API 令牌密钥的文件(`oa_pat_` + 32 到 128 个字符),在空实例上创建为名为 `bootstrap` 的令牌 |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_TTL` | `bootstrap.adminTokenTtl` | `0` | 引导令牌的有效期;`0` = 不过期 |
| `OPENARTIFACT_BOOTSTRAP_GENERATED_PASSWORD_TTL` | `bootstrap.generatedPasswordTtl` | `24h` | 生成(打印)的管理员密码在登录时被接受多久;`0` = 永不过期 |
| `AUTH_HMAC_KEY` | `hmacKey` | 生成一次并持久化 | 签名 OIDC/SAML 登录状态和仓库令牌。未设置时:随机生成一次密钥并存入 `system_settings`(各副本共享);配置的值优先(**secret**) |
| `OPENARTIFACT_SAML_SP_CERT` | `samlSpCert` | 空 | SAML 服务提供方的 PEM 证书。未设置时:生成一次自签名证书对,加密后持久化到 `system_settings`(各副本共享);重新生成意味着要在 IdP 重新注册 SP 证书 |
| `OPENARTIFACT_SAML_SP_KEY` | `samlSpKey` | 空 | SAML 服务提供方的 PEM 私钥(**secret**)。与证书一起未设置时:见上文。未设置 `OPENARTIFACT_SECRET_KEY` 时以明文存储 |
| `OPENARTIFACT_OIDC_SERVICEACCOUNT_TOKEN_FILE` | `oidcServiceAccountTokenFile` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | 当 CI 信任策略使用 `serviceaccount` 发现模式(Kubernetes API server 签发者)时作为 Bearer 发送的服务账号令牌;每次请求都会重新读取 |
| `OPENARTIFACT_OIDC_SERVICEACCOUNT_CA_FILE` | `oidcServiceAccountCaFile` | `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt` | 在该发现过程中,除系统根证书外额外信任的 CA 包。见 [Kubernetes 与 Tekton 服务账号](../integrations/ci.md#kubernetes-与-tekton-服务账号) |

在 YAML 中,`API_KEY` 位于 `server` 下,而不是 `auth`。

### 日志(`log`)

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `LOG_LEVEL` | `level` | `info` | `debug`、`info`、`warn`、`error`(未知值回退到 `info`) |
| `LOG_FORMAT` | `format` | `json` | `json`;其他值输出控制台文本 |
| `LOG_OUTPUT` | `output` | `stdout` | `stdout`、`stderr` 或文件路径(追加) |

## 功能设置

针对你开启的功能的各个小节。每节都链到对应的专题页面。

### 品牌定制(`branding`)

白标名称、徽标、颜色和链接;管理员可以在运行时覆盖每个值(**设置 > 品牌定制**),运行时取值优先。细节、图片规则以及无法隐藏的署名见[白标品牌定制](../operations/branding.md)。

| 环境变量 | YAML 键 | 默认值 | 说明 |
|---|---|---|---|
| `OPENARTIFACT_BRANDING_PRODUCT_NAME` | `branding.productName` | 空(`OpenArtifact`)| 显示在标题、侧边栏、登录页和已安装应用名称中的产品名称;1 到 64 个字符 |
| `OPENARTIFACT_BRANDING_LOGO_LIGHT` | `branding.logoLight` | 空 | 浅色界面用的 PNG 或 SVG 徽标路径(最大 512 KiB);未设置 `logoDark` 时两个主题都用它 |
| `OPENARTIFACT_BRANDING_LOGO_DARK` | `branding.logoDark` | 空 | 深色界面用的 PNG 或 SVG 徽标路径 |
| `OPENARTIFACT_BRANDING_FAVICON` | `branding.favicon` | 空 | PNG 或 SVG 网站图标的路径(可安装应用至少为 192x192) |
| `OPENARTIFACT_BRANDING_PRIMARY_COLOR` | `branding.primaryColor` | 空 | 强调色,格式为 `#rrggbb`;每个主题会派生出对比度调整后的变体 |
| `OPENARTIFACT_BRANDING_LOGIN_MESSAGE` | `branding.loginMessage` | 空 | 显示在登录页上的文本(最多 2000 字节;仅支持粗体、斜体、代码和链接) |
| `OPENARTIFACT_BRANDING_SUPPORT_URL` | `branding.supportUrl` | 空 | 显示在"关于"对话框中的 `http(s)` 或 `mailto:` 链接 |
| `OPENARTIFACT_BRANDING_SOURCE_URL` | `branding.sourceUrl` | `https://github.com/openartifact/openartifact` | 始终可见的"源代码"链接的目标(AGPL-3.0 第 13 条):指向你运行的构建所对应的源码 |

### 联邦(`federation`)

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_FEDERATION_ENABLED` | `federation.enabled` | `false` | 拉取工作进程和 `/federation/v1` 对等节点端点的总开关。仓库是逐个进行联邦的。见[联邦](../operations/federation.md) |
| `OPENARTIFACT_FEDERATION_POLL_INTERVAL` | `federation.pollInterval` | `30s` | 对同一个对等节点的两次拉取之间的暂停时长 |
| `OPENARTIFACT_FEDERATION_BATCH_SIZE` | `federation.batchSize` | `200` | 每次 `/log` 调用请求的日志条目数 |
| `OPENARTIFACT_FEDERATION_MAX_BACKOFF` | `federation.maxBackoff` | `15m` | 对失败对等节点重试退避的上限 |
| `OPENARTIFACT_FEDERATION_REQUEST_TIMEOUT` | `federation.requestTimeout` | `30s` | 单个对等节点请求的超时(blob 传输改用空闲超时) |
| `OPENARTIFACT_FEDERATION_SPOOL_DIR` | `federation.spoolDir` | 空 | 从对等节点拉取的 blob 下载到的目录 |
| `OPENARTIFACT_FEDERATION_MAX_PARTIAL_BYTES` | `federation.maxPartialBytes` | `10737418240` | 保留的中断下载总大小上限;最先移除最旧的 |
| `OPENARTIFACT_FEDERATION_MAX_PARTIAL_AGE` | `federation.maxPartialAge` | `24h` | 中断的下载超过这段时间未被写入即被移除 |
| `OPENARTIFACT_FEDERATION_MAX_CLOCK_SKEW` | `federation.maxClockSkew` | `5m` | 对等节点变更的时间戳最多可领先本实例时钟多久;超出的变更会被搁置,待本地时钟追上后再应用 |
| `OPENARTIFACT_FEDERATION_TOMBSTONE_RETENTION` | `federation.tombstoneRetention` | `720h` | 删除墓碑保留多久;把它设为高于成员必须承受的最长网络分区时长 |

中断的联邦下载会留在 `federation.spoolDir` 中,并以 `Range` 请求续传。留空则使用操作系统临时目录下的一个目录。请为每个实例设置一个持久卷,以便在重启后续传。

### 漏洞扫描器(`scanners`)

漏洞扫描的 `trivy` 和 `grype` 后端的设置;`osv` 无需设置。发布镜像中不含这些二进制文件;安装、出口流量、离线模式和镜像源见[扫描器设置](../security/scanner-setup.md)。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_SCANNER_CACHE_DIR` | `scanners.cacheDir` | `<user cache dir>/openartifact/scanners`(镜像设为 `/var/cache/openartifact/scanners`)| 扫描器数据库的绝对目录(其中含 `trivy/` 和 `grype/`);除非离线,否则服务端必须可写 |
| `OPENARTIFACT_SCANNER_UPDATE_INTERVAL` | `scanners.updateInterval` | `6h` | 后台数据库下载的刷新间隔;至少 `1h`,或 `0` 表示只下载一次后停止 |
| `OPENARTIFACT_SCANNER_OFFLINE` | `scanners.offline` | `false` | 从不下载数据库;它们必须已在缓存目录中 |
| `OPENARTIFACT_TRIVY_PATH` | `scanners.trivy.path` | `trivy`(来自 `PATH`)| Trivy 二进制的命令名或绝对路径 |
| `OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL` | `scanners.downloadBaseUrl` | `https://github.com` | `install: auto` 下载固定版本 Trivy/Grype 发布归档所用的 `https` 源;镜像源必须提供 GitHub 的 `/<owner>/<repo>/releases/download/<tag>/<file>` 路径。不含凭据、查询或片段 |
| `OPENARTIFACT_TRIVY_INSTALL` | `scanners.trivy.install` | `none` | `none` 或 `auto`。当未配置路径且 `PATH` 中没有 `trivy` 时,`auto` 会把固定版本、经 sha256 校验的 Trivy 发布下载到 `<cacheDir>/bin` |
| `OPENARTIFACT_GRYPE_INSTALL` | `scanners.grype.install` | `none` | Grype 同理 |
| `OPENARTIFACT_TRIVY_DB_REPOSITORY` | `scanners.trivy.dbRepository` | Trivy 的内置列表(`mirror.gcr.io/aquasec/trivy-db:2`,然后是 `ghcr.io/aquasecurity/trivy-db:2`)| 下载 `trivy-db` 所用的 OCI 仓库(镜像源) |
| `OPENARTIFACT_TRIVY_JAVA_DB_REPOSITORY` | `scanners.trivy.javaDbRepository` | 空 | 设置后,Java 索引数据库也从该仓库下载;为空则跳过 |
| `OPENARTIFACT_GRYPE_PATH` | `scanners.grype.path` | `grype`(来自 `PATH`)| Grype 二进制的命令名或绝对路径 |
| `OPENARTIFACT_GRYPE_DB_URL` | `scanners.grype.dbUrl` | Grype 的内置值 | Grype 数据库 `listing.json`(镜像源)的 `http(s)` URL,URL 中不带凭据 |

路径必须是裸命令名或绝对路径(不能是相对路径),仓库名不能包含空白或以 `-` 开头,取值无效时服务端会拒绝启动。缓存目录在首次下载开始时创建。启动日志会报告每个解析出的二进制文件及其数据库状态。

### GPG 签名(`gpg`)

为 APT 和 RPM 元数据以及发布捆绑包清单签名;见[签名](../security/signing.md)。存储托管的密钥需要 `OPENARTIFACT_SECRET_KEY`。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `GPG_ENABLED` | `enabled` | `false` | 加载 `GPG_KEY_PATH` 处的文件密钥。通过管理 API 托管的密钥无论如何都会用于签名 |
| `GPG_KEY_PATH` | `keyPath` | 空 | 私钥文件(只读回退密钥) |
| `GPG_PASSPHRASE` | `passphrase` | 空 | 密钥口令(**secret**) |
| `GPG_AUTO_GENERATE` | `autoGenerate` | `false` | 尚不存在密钥时,在启动时生成一个 RSA-4096 全局签名密钥(需要 `OPENARTIFACT_SECRET_KEY`;副本安全) |

### 证明签名(`attestation`)

为 SBOM 和 VEX 证明签名(`?attest=true`);见 [SBOM 与 VEX](../security/sbom.md#已签名的-sbom-与-vex-证明)。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `ATTESTATION_KEY_PATH` | `keyPath` | 空 | 未加密的 PKCS#8 或 SEC1 PEM 私钥(ECDSA 或 Ed25519);为空则生成一个 |

Dependency-Track 集成没有文件或环境变量设置:它在**设置 > Dependency-Track** 中或通过 API 配置([Dependency-Track](../security/dependency-track.md))。

当 `ATTESTATION_KEY_PATH` 为空时,服务端在首次使用时生成一个 ECDSA P-256 密钥,加密后存入数据库。这需要 `OPENARTIFACT_SECRET_KEY`;没有它时,证明端点返回 `409 secret_key_required`。

### 备份(`backup`)

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_BACKUP_DIR` | `backupDir` | `/var/lib/openartifact/backups` | 备份文件的目录;见[备份](../operations/backup.md) |
| `OPENARTIFACT_BACKUP_LEASE_TTL` | `leaseTtl` | `5m` | 正在运行的备份的[租约](../operations/backup.md#无锁一致性)在没有心跳的情况下维持多久;超过此时间后,崩溃备份的租约不再阻止 blob 删除。必须为正数 |

### 项目(`projects`)

见[项目](../security/projects.md)。管理员可以在 UI 中(**设置 > 项目创建策略**)或通过 `PUT /api/v1/admin/projects/settings` 修改 `selfCreate`;保存后,存储的值优先于此默认值并立即生效。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_PROJECTS_SELF_CREATE` | `selfCreate` | `false` | 任何已认证用户都可以创建项目并成为其所有者;在全局管理员修改之前,策略字段保持默认值 |

### AI 分析(`ai`)

可选,默认关闭;见 [AI 分析](../integrations/ai-analysis.md)。一旦管理员通过 UI/API 保存了 `ai.enabled` 设置,存储的设置就决定分析是否运行,下面的取值只用于填充其中留空的字段。已保存的更改立即生效,无需重启;修改这些环境变量则需要重启。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `AI_ENABLED` | `enabled` | `false` | 启用分析 |
| `AI_AUTO_ANALYZE` | `autoAnalyze` | `false` | 自动分析每次上传(每次上传的清单都会发送给提供商) |
| `AI_PROVIDER` | `provider` | `openai` | `openai`、`azure`、`ollama` 或 `custom`(兼容 OpenAI 的端点);管理 API 会拒绝其他值 |
| `AI_BASE_URL` | `baseUrl` | 空 | 端点;默认为 `https://api.openai.com/v1`(openai)或 `http://localhost:11434/v1`(ollama);azure 和 custom 必填 |
| `AI_API_KEY` | `apiKey` | 空 | 提供商密钥(**secret**) |
| `AI_MODEL` | `model` | `gpt-6-luna` | 模型名称 |
| `AI_MAX_TOKENS` | `maxTokens` | `4096` | 每次请求的补全 token 数 |
| `AI_TIMEOUT_SECS` | `timeoutSecs` | `30` | HTTP 超时秒数 |
| `AI_SYSTEM_PROMPT` | `systemPrompt` | 空 | 替换内置提示词 |

### MCP(`mcp`)

可选,默认关闭;见 [MCP](../integrations/mcp.md)。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `MCP_ENABLED` | `enabled` | `false` | 挂载 MCP 端点 |
| `MCP_TRANSPORT` | `transport` | `http` | 只有 `http` 有效(`stdio` 会被拒绝) |
| `MCP_HTTP_PATH` | `httpPath` | `/mcp` | 挂载路径;需要 `Authorization: Bearer <TOKEN>` |
| `MCP_ALLOWED_ORIGINS` | `allowedOrigins` | 无 | 除 `BASE_URL` 来源外,`Origin` 中可接受的浏览器来源;其他来源得到 403 |
| `MCP_MAX_BODY_BYTES` | `maxBodyBytes` | `1048576` | 单个 MCP 请求体的最大大小 |
| `MCP_RATE_LIMIT_PER_MINUTE` | `rateLimitPerMinute` | `600` | 每个已认证主体每分钟的 MCP 请求数(`0` = 不限制) |
| `MCP_AI_TRIGGER_PER_MINUTE` | `aiTriggerPerMinute` | `10` | 每个主体每分钟的 `trigger_ai_analysis` 调用数(`0` = 不限制) |

## 调优

运维层面的可调项。默认值适用于大多数安装;当专题页面要求你调整时再改。

### 工作进程(`workers`)

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_METADATA_REGEN_CONCURRENCY` | `workers.metadataRegenConcurrency` | `4` | 并发元数据重新生成的最大数(deb、maven、npm、rpm 共用);每个大约占用两个数据库连接 |
| `OPENARTIFACT_GROUP_METADATA_WAIT_TIMEOUT` | `workers.groupMetadataWaitTimeout` | `2m` | 请求等待尚不存在的 deb、rpm、pacman 或 apk 组合仓库元数据生成的最长时间,超时后返回带 `Retry-After` 的 `503`;生成会在后台继续。必须为正数 |
| `OPENARTIFACT_GROUP_METADATA_GENERATION_TIMEOUT` | `workers.groupMetadataGenerationTimeout` | `15m` | 一次组合仓库元数据生成(无论由请求还是成员变更触发)的最长运行时间;被放弃的运行会在下一次请求或变更时重新开始,并复用代理缓存中已有的内容。必须为正数且不短于等待超时。见[组合仓库的生成元数据](../repositories/hosted-proxy-group.md) |
| `OPENARTIFACT_DOCKER_GC_INTERVAL` | `workers.dockerGcInterval` | `1h` | 对所有 docker 仓库执行 Docker 仓库垃圾回收的两轮之间的暂停时长;`0` 表示关闭该调度(管理员仍可通过 API 运行)。见 [Docker 仓库 GC](../formats/docker.md#垃圾回收) |
| `OPENARTIFACT_DOCKER_GC_GRACE_PERIOD` | `workers.dockerGcGracePeriod` | `24h` | 未打标签的清单或未被引用的 blob 在被 GC 删除前必须空闲多久;把它设得长于你最慢的推送,以及对未打标签镜像的任何按摘要固定引用。不能为负数 |
| `OPENARTIFACT_REPO_STATS_INTERVAL` | `workers.repoStatsInterval` | `15s` | 重算仓库列表的软件包数量、最新发布时间和安全计数(针对发生变化的仓库)的工作进程两轮之间的暂停时长。列表会滞后上传、删除和扫描大约这么长时间(存储的大小和配额始终是最新的)。必须为正数 |
| `OPENARTIFACT_PROXY_DOCKER_DIGEST_TTL` | `workers.proxyDockerDigestTtl` | `720h` | Docker 代理在最后一次拉取后保留按摘要寻址的清单或 blob 多久;见下方说明 |
| `OPENARTIFACT_PROXY_UPSTREAM_STALL_TIMEOUT` | `workers.proxyUpstreamStallTimeout` | `1m` | 代理上游响应在拉取失败前可以多久不传输任何数据;`0` 表示关闭 |
| `OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES` | `workers.proxyMaxConcurrentFetches` | `32` | 代理仓库同时可以从上游下载多少个文件;一个仓库最多使用其中一半,元数据另有同样数量的名额。必须为正数。见[上游故障](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本) |
| `OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY` | `workers.proxyUpstreamEnvProxy` | `false` | `true` 时把代理仓库的上游拉取通过 `HTTP_PROXY`、`HTTPS_PROXY` 和 `NO_PROXY` 指定的正向代理发送。见[正向代理后的上游](../repositories/hosted-proxy-group.md#正向代理后面的上游) |
| `OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS` | `workers.proxyUpstreamProxyHosts` | 空 | 上一项开启时,经正向代理发送的上游主机,逗号分隔(`repo.corp.example`、`*.pkgs.example`、`.cdn.example`);其他上游主机直接连接。为空则所有上游都经代理。上一项为 `false` 时忽略。见[只让部分上游经过代理](../repositories/hosted-proxy-group.md#只让部分上游经过代理) |
| `OPENARTIFACT_PROXY_GO_SUMDB_HOSTS` | `workers.proxyGoSumdbHosts` | `sum.golang.org` | 逗号分隔的校验和数据库主机,Go 代理和组合仓库在 `/sumdb/<host>/` 下中转;其他任何主机都返回 `404`。为空则关闭该中转。见 [Go 模块](../formats/go.md#校验和数据库中转) |
| `OPENARTIFACT_DOCKER_UPLOAD_TTL` | `workers.dockerUploadTtl` | `24h` | 未完成的 Docker blob 上传会话及其数据在被移除前的存续时长;`0` 表示关闭清理。不能为负数 |
| `OPENARTIFACT_DOCKER_UPLOAD_DIR` | `workers.dockerUploadDir` | `/tmp/openartifact/docker-uploads` | blob 存储无法容纳时,进行中的 Docker blob 上传所存放的目录(`oci` 存储后端);其他所有后端都把上传保存在 blob 存储中,并忽略此项。使用 `oci` 且有多个副本时,把它挂载到它们共享的卷上。见 [Docker 上传](../formats/docker.md#推送行为) |
| `OPENARTIFACT_WEBHOOK_DELIVERY_RETENTION_DAYS` | `workers.webhookDeliveryRetentionDays` | `30` | 已结束(成功或失败)的 Webhook 投递记录保留的天数;每小时一次的清理会删除更旧的记录。`0` 表示永久保留。不能为负数 |

- `proxyDockerDigestTtl`:超过此时间后,代理缓存工作进程会驱逐该清单或 blob(blob 在没有任何其他条目引用它之后被驱逐),下一次拉取会再次从上游获取。在周期后半段发生的拉取会续期。`0` 表示保留到管理员清理或仓库被移除。不能为负数。见 [Docker 代理缓存](../formats/docker.md#代理)。
- `proxyUpstreamStallTimeout`:每次读取都会重置计时器,因此缓慢但稳定的下载不受影响。不能为负数。见[上游故障](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本)。

### 文档链接(`docs`)

| 环境变量 | YAML 键 | 默认值 | 说明 |
|---|---|---|---|
| `OPENARTIFACT_DOCS_BASE_URL` | `docs.baseUrl` | `https://openartifact.github.io/` | Web UI 所链接的已发布文档的根地址;为空则隐藏所有链接 |

对于发布版构建,服务端会追加 `vX.Y/`,否则追加 `latest/`,并把结果作为 `docs_url` 报告在 `GET /api/v1/system/info` 中。气隙隔离的安装可把 `docs.baseUrl` 指向一个镜像。

### 回收站(`trash`)

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_TRASH_RETENTION` | `trash.retentionDays` | `7` | 已删除项目可恢复的天数;`0` 表示禁用回收站 |
| `OPENARTIFACT_TRASH_PURGE_INTERVAL` | `trash.purgeInterval` | `15m` | 两轮清理之间的暂停时长;`0` 表示关闭该调度(管理员仍可手动清理) |

`trash.retentionDays` 适用于已删除的制品、版本和仓库。仓库可以覆盖它(`trash_retention_days`)。取值为 `0` 时,删除立即且永久生效。不能为负数。见[回收站](../operations/trash.md)。

### 审计日志(`audit`)

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_AUDIT_RETENTION_DAYS` | `audit.retentionDays` | `0` | 审计条目的保留天数;`0` 表示永久保留 |
| `OPENARTIFACT_AUDIT_PURGE_INTERVAL` | `audit.purgeInterval` | `1h` | 两轮保留期清理之间的暂停时长。必须为正数 |
| `OPENARTIFACT_AUDIT_PURGE_BATCH_SIZE` | `audit.purgeBatchSize` | `5000` | 单条删除语句移除的条目数。必须为正数 |

保留期工作进程会分批删除旧的审计条目,且不会先导出任何内容;请事先运行 `oa audit export`。不能为负数。见[审计日志保留期](../operations/audit-retention.md)。

### 分层存储(`tiering`)

后台搬运器的调优;分层和策略通过管理 API 管理([分层存储](../operations/storage-tiering.md#配置))。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_TIERING_ENABLED` | `tiering.enabled` | `true` | 运行搬运器。关闭时:不搬运任何内容,读取仍可从每个层工作 |
| `OPENARTIFACT_TIERING_INTERVAL` | `tiering.interval` | `5m` | 两轮之间的暂停时长;`0` 表示关闭该调度 |
| `OPENARTIFACT_TIERING_BATCH` | `tiering.batch` | `200` | 每轮最多搬运的 blob 数(至少 1) |
| `OPENARTIFACT_TIERING_CONCURRENCY` | `tiering.concurrency` | `2` | 同时复制的 blob 数(至少 1) |
| `OPENARTIFACT_TIERING_MAX_BYTES_PER_SECOND` | `tiering.maxBytesPerSecond` | `67108864` | 共享的复制带宽上限;`0` 表示不限制 |
| `OPENARTIFACT_TIERING_VERIFY_READBACK` | `tiering.verifyReadback` | `true` | 在放置切换前,对目标层上的每次复制重新计算哈希 |
| `OPENARTIFACT_TIERING_ACCESS_FLUSH_INTERVAL` | `tiering.accessFlushInterval` | `30s` | 已记录的下载写入数据库的频率 |
| `OPENARTIFACT_TIERING_REFRESH_INTERVAL` | `tiering.refreshInterval` | `30s` | 每个副本重新加载层列表的频率 |

### Blob 复制（`storage.replica`）

每个 blob 在另一个后端上可选的第二份副本，带读取回退和校验/修复（[blob 复制](../operations/replication.md)）。设置了 `storage.replica.type` 时复制才生效；该配置块嵌套在 `storage:` 下，接受主后端的键，外加下面的调优键。环境变量使用 `OPENARTIFACT_STORAGE_REPLICA_` 前缀（主后端的 `STORAGE_*` 变量与此无关）。副本位置不能与主后端相同。

| 环境变量 | YAML 键（在 `storage.replica` 下） | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_STORAGE_REPLICA_TYPE` | `type` | 空 | 副本后端（`filesystem`、`s3`、`gcs`、`azure`、`garage`、`seaweedfs`、`oci`）。留空即关闭复制 |
| `OPENARTIFACT_STORAGE_REPLICA_PATH` | `path` | 空 | 目录（filesystem 副本） |
| `OPENARTIFACT_STORAGE_REPLICA_ENDPOINT` | `endpoint` | 空 | S3 兼容端点，或 OCI 仓库 URL |
| `OPENARTIFACT_STORAGE_REPLICA_BUCKET` | `bucket` | 空 | 存储桶（S3 系列）或 OCI 仓库前缀 |
| `OPENARTIFACT_STORAGE_REPLICA_REGION` | `region` | `us-east-1` | 区域 |
| `OPENARTIFACT_STORAGE_REPLICA_ACCESS_KEY` | `accessKey` | 空 | S3 访问密钥；仅当两个密钥都设置时才使用，否则走 AWS 凭据链 |
| `OPENARTIFACT_STORAGE_REPLICA_SECRET_KEY` | `secretKey` | 空 | S3 私钥（**机密**） |
| `OPENARTIFACT_STORAGE_REPLICA_FORCE_PATH_STYLE` | `forcePathStyle` | `false` | S3 路径式寻址 |
| `OPENARTIFACT_STORAGE_REPLICA_OPTIONS` | `options` | 无 | 自由格式的后端选项，逗号分隔的 `key=value` 对 |
| `OPENARTIFACT_STORAGE_REPLICA_GCS_BUCKET` | `gcsBucket` | 空 | GCS 存储桶 |
| `OPENARTIFACT_STORAGE_REPLICA_GCS_HMAC_KEY` | `gcsHmacKey` | 空 | GCS HMAC 访问密钥 |
| `OPENARTIFACT_STORAGE_REPLICA_GCS_HMAC_SECRET` | `gcsHmacSecret` | 空 | GCS HMAC 私钥（**机密**） |
| `OPENARTIFACT_STORAGE_REPLICA_AZURE_ACCOUNT_NAME` | `azureAccountName` | 空 | Azure 存储账号 |
| `OPENARTIFACT_STORAGE_REPLICA_AZURE_ACCOUNT_KEY` | `azureAccountKey` | 空 | Azure 账号密钥（**机密**） |
| `OPENARTIFACT_STORAGE_REPLICA_AZURE_CONTAINER_NAME` | `azureContainerName` | 空 | Azure 容器 |
| `OPENARTIFACT_STORAGE_REPLICA_AZURE_ENDPOINT` | `azureEndpoint` | 空 | Azurite 或主权云的 Blob 服务 URL |
| `OPENARTIFACT_STORAGE_REPLICA_OCI_USERNAME` | `ociUsername` | 空 | OCI 仓库用户 |
| `OPENARTIFACT_STORAGE_REPLICA_OCI_PASSWORD` | `ociPassword` | 空 | OCI 仓库密码（**机密**） |
| `OPENARTIFACT_STORAGE_REPLICA_OCI_INSECURE` | `ociInsecure` | `false` | 允许 `http://` 仓库端点（仅限开发/测试） |
| `OPENARTIFACT_STORAGE_REPLICA_SPOOL_PATH` | `spoolPath` | 空 | 副本后端的暂存目录（`s3`、`azure`、`oci`）；默认为系统临时目录 |
| `OPENARTIFACT_STORAGE_REPLICA_READ_FALLBACK` | `readFallback` | `notfound` | 读取何时回退到副本：`notfound`（主后端称 blob 缺失）、`error`（主后端失败时也回退）、`off` |
| `OPENARTIFACT_STORAGE_REPLICA_INTERVAL` | `interval` | `5s` | 复制队列两趟之间的停顿；必须为正 |
| `OPENARTIFACT_STORAGE_REPLICA_BATCH` | `batch` | `100` | 每趟领取的排队操作数（至少 1） |
| `OPENARTIFACT_STORAGE_REPLICA_CONCURRENCY` | `concurrency` | `4` | 同时复制的 blob 数（至少 1）。显式设置 `database.maxOpenConns` 时，它必须至少为 `2 * concurrency + 2` |
| `OPENARTIFACT_STORAGE_REPLICA_VERIFY_INTERVAL` | `verifyInterval` | `24h` | 完整校验两趟之间的停顿；`0` 表示仅当管理员请求时才运行一次 |
| `OPENARTIFACT_STORAGE_REPLICA_VERIFY_DEEP` | `verifyDeep` | `false` | 校验时对两份副本都做哈希而不是比较大小（会从两个后端读取每个 blob） |
| `OPENARTIFACT_STORAGE_REPLICA_MAX_BACKOFF` | `maxBackoff` | `1h` | 失败的复制操作的最长重试延迟；必须为正 |

### 灾难恢复日志（`recovery.journal`）

行日志，让 `openartifact rebuild` 能从 blob 存储重建空数据库的索引（[从存储重建](../operations/rebuild-from-storage.md)）。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_RECOVERY_JOURNAL_ENABLED` | `recovery.journal.enabled` | `true` | 捕获变更的软件包行并写出其 sidecar blob。关闭时：数据库触发器立即返回，不写入任何内容 |
| `OPENARTIFACT_RECOVERY_JOURNAL_INTERVAL` | `recovery.journal.interval` | `10s` | worker 两趟之间的停顿；决定 sidecar 落后数据库的最大程度 |
| `OPENARTIFACT_RECOVERY_JOURNAL_BATCH` | `recovery.journal.batch` | `400` | 每个排空步骤领取的行数（至少 1） |
| `OPENARTIFACT_RECOVERY_JOURNAL_CONCURRENCY` | `recovery.journal.concurrency` | `32` | 同时写入或删除的 sidecar blob 数（至少 1） |
| `OPENARTIFACT_RECOVERY_JOURNAL_RECONCILE_INTERVAL` | `recovery.journal.reconcileInterval` | `24h` | 多久重新检查每个有日志的表，找出没有 sidecar 的行和没有对应行的 sidecar；`0` 表示只运行第一次完整扫描 |

### 利用信号（`exploit`）

每天导入 CISA KEV 目录和 FIRST EPSS 评分，为漏洞发现标注利用证据并排序。数据是什么、使用条款以及发现如何排优先级，见[利用信号](../security/exploit-signals.md)。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_EXPLOIT_ENABLED` | `exploit.enabled` | `true` | 导入这些数据源。关闭时：发现不带 KEV 或 EPSS 数据，其优先级就是自身的严重级别 |
| `OPENARTIFACT_EXPLOIT_KEV_URL` | `exploit.kevUrl` | CISA 的 `known_exploited_vulnerabilities.json` | KEV 目录的 `https` URL；隔离网络中的镜像提供同样的 JSON |
| `OPENARTIFACT_EXPLOIT_EPSS_URL` | `exploit.epssUrl` | `https://epss.empiricalsecurity.com/epss_scores-current.csv.gz` | gzip EPSS 评分文件的 `https` URL；镜像提供同样的文件 |
| `OPENARTIFACT_EXPLOIT_INTERVAL` | `exploit.interval` | `24h` | 两次导入之间的停顿；至少 `1h` |
| `OPENARTIFACT_EXPLOIT_EPSS_THRESHOLD` | `exploit.epssThreshold` | `0.1` | EPSS 评分，大于 `0` 且至多 `1`，达到该值的 KEV 之外的发现排名高于其严重级别 |

这些 URL 必须是绝对 `https` URL，不带凭据或片段；值无效时服务端拒绝启动。

### Quay 兼容 API（`quayApi`）

一层 Quay API 外观，让 Konflux image-controller 把组件登记进 OpenArtifact。见 [Konflux image-controller](../integrations/konflux-image-controller.md)。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_QUAY_API_ENABLED` | `quayApi.enabled` | `false` | 在 `/quay/api/v1` 挂载该外观。需要 `OPENARTIFACT_SECRET_KEY`：没有它服务端拒绝启动 |
| `OPENARTIFACT_QUAY_API_ORGANIZATIONS` | `quayApi.organizations` | 空 | Quay 客户端可用作其组织的托管 docker 仓库，逗号分隔。留空则允许所有托管 docker 仓库。每一项必须是纯仓库名 |

### Docker 注册表(`docker`)

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_DOCKER_HOSTNAMES` | `docker.hostnames` | 空 | 在自己根路径上提供某个 docker 仓库的主机名,格式为用逗号分隔的 `host=repository` 对(YAML 中为映射);它们与 YAML 映射合并。主机名须为小写,不带协议、端口或路径,每个只能出现一次,且不能是 `BASE_URL` 的主机:否则服务器拒绝启动。参见[独立主机名上的仓库](../formats/docker.md#独立主机名上的仓库) |

### Blob 删除（`blobDeletion`）

已删除 blob 的字节稍后由清理器（sweeper）移除；见[延迟删除 blob](../operations/storage.md#延迟删除-blob)。

| 环境变量 | YAML | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_BLOB_DELETION_GRACE` | `grace` | `24h` | 删除 blob 与移除其字节之间的最短时间。`0` 表示没有正在运行的备份需要它时就立即移除。不得为负 |
| `OPENARTIFACT_BLOB_DELETION_SWEEP_INTERVAL` | `sweepInterval` | `1m` | 清理器两趟之间的停顿；`0` 在本副本上关闭清理器 |
| `OPENARTIFACT_BLOB_DELETION_SWEEP_BATCH` | `sweepBatch` | `200` | 每趟领取的删除数。必须为正 |

## 其他设置

这些设置不在此重复。键的说明查[配置参考](../../reference/config.md)，行为看对应的专题页。

- `telemetry.otlp` 和 `telemetry.frontend`（OpenTelemetry 导出与浏览器遥测）：[监控](../operations/monitoring.md)。
- `osvMirror`（本地 OSV 漏洞镜像）：[扫描](../security/scanning.md)。
- `GRYPE_DB_UPDATE_URL`：OpenArtifact 自身不读取它。设置 `scanners.grype.dbUrl`（`OPENARTIFACT_GRYPE_DB_URL`），它把镜像 URL 传给 Grype；见[漏洞扫描器](#漏洞扫描器scanners)。
- `api.docs`（`/api/reference` 的交互式 API 参考）：[API](../integrations/api.md)。
- `gpg.bundleSigners`（`GPG_BUNDLE_SIGNERS`，可为发布捆绑包签名的用户）：[签名](../security/signing.md#给发布捆绑包签名)。
