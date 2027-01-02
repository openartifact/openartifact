<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: e991fa044cf5dedfff1188ee707b908e922555f48cbcf72f3625f04cf5ded97f -->

# Debian (APT)

> 简体中文 · [English](../../formats/debian.md)

用 Debian 仓库为 apt 发布 `.deb` 软件包,用代理镜像上游归档,或用组合仓库把多个仓库合并起来。服务端生成 `dists/` 索引和 `Release` 文件,并可以用 GPG 签署它们。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO`(套件在 `dists/<distribution>/` 下,软件包在 `pool/` 下) |
| 格式 id | `deb` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无;`upstream_url` 必填 |

## 配置客户端

先获取仓库密钥,然后添加源并更新。Web UI 的连接面板会用你自己的 URL 显示同样的命令。

```sh
curl -fsSL HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
echo "deb [signed-by=/etc/apt/keyrings/REPO.gpg] HOST/repos/REPO stable main" | sudo tee /etc/apt/sources.list.d/REPO.list
sudo apt update
```

### 私有仓库

私有仓库对每个未登录的请求都返回 `401`,下载密钥也不例外。apt 从 `/etc/apt/auth.conf.d/` 读取登录信息;`curl` 也需要提供:

```sh
echo "machine HOST/repos/REPO/ login <USERNAME> password <TOKEN>" | sudo tee /etc/apt/auth.conf.d/REPO.conf >/dev/null
sudo chmod 600 /etc/apt/auth.conf.d/REPO.conf
curl -fsSL -u <USERNAME>:<TOKEN> HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
sudo apt update
```

- 在 `machine` 行中保留 `https://`(或 `http://`)和以 `/` 结尾的路径:这样 apt 只把登录信息发送给该仓库,并且对使用明文 `http` 的服务端同样有效。
- 使用 API 令牌。账户密码只能用于 Web 登录。
- 在容器构建中,请以构建密钥(build secret)的形式传入登录信息,以免令牌留在镜像里。
- 如果不想登录,可以把仓库设为公开。这样任何能访问服务端的人都可以读取它,代理仓库还会为他们从上游获取文件。

### 没有密钥时

`public.key`、`InRelease` 和 `Release.gpg` 仅在有签名密钥适用于该仓库时存在。没有时它们返回 `404`。只在你控制的网络上才把源标记为 `[trusted=yes]`。见[签名](#签名)。

## 发布

<a id="upload-api"></a>

用 `POST /api/v1/repositories/REPO/debs` 上传 `.deb`。你需要对 `REPO` 有写权限([RBAC](../security/rbac.md))。

```sh
curl -u <USERNAME>:<TOKEN> -F file=@my-package_1.0_amd64.deb -F distribution=stable -F component=main \
  HOST/api/v1/repositories/REPO/debs
```

也接受 `/packages`,它会为 `deb` 仓库分发到 Debian 处理器。

| 表单字段 | 默认值 | 说明 |
|---|---|---|
| `file` | 必填 | 那个 `.deb` |
| `distribution` | `stable` | `^[A-Za-z0-9][A-Za-z0-9._\-]*$` |
| `component` | `main` | 同一个模式 |

- 成功返回 `{"success": true, "data": {id, name, version, architecture, sha256, blob_id, size, distribution, component}}`。
- 名称、版本和架构取自 `.deb` 的控制文件。它们必须匹配 `^[a-z0-9][a-z0-9+.\-]+$`、`^[A-Za-z0-9][A-Za-z0-9.+~:\-]*$` 和 `^[a-z0-9][a-z0-9\-]*$`。
- 无法读取的 `.deb` 返回 `400 invalid deb package`。
- 上限是 500 MiB(`413 file exceeds maximum size limit`)。[配额](../repositories/cleanup-and-quotas.md)会强制执行。
- 仓库中已有的相同 SHA-256,或已存在的 `name_version_arch.deb`(忽略 epoch),返回 `409 CONFLICT`,带 `data.duplicate: true`。软件包不可变。
- 非 `deb` 仓库返回 `400`。代理仓库返回 `405`。
- `DELETE /api/v1/repositories/REPO/debs/<id>` 按 id 删除一个软件包,仅当它属于 `REPO`。
- 没有 `/repos/REPO/upload` 路由。对那里 `POST` 或 `PUT` 返回 `404`,并给出指明正确端点的消息。

## 安装与使用

客户端读取生成的布局,路径相对于 `HOST/repos/REPO`:

| 路径 | 说明 |
|---|---|
| `dists/<dist>/Release` | `Origin` 和 `Label` 是 `openartifact`;`Suite` 和 `Codename` 是发行版;含 MD5Sum、SHA1、SHA256 |
| `dists/<dist>/InRelease`、`Release.gpg` | 仅在配置了签名时存在,否则返回 `404` |
| `dists/<dist>/<comp>/binary-<arch>/Packages`、`.gz` | 每个组件和架构各一份;不构建 `.xz`,apt 使用 gzip 索引 |
| `pool/<comp>/<prefix>/<package>/<file>.deb` | 软件包下载 |

- 后台 worker 在上传或删除后 500 ms 重新生成索引。在它运行之前,`Release` 和 `Packages*` 直接从数据库提供。仓库没有的发行版,其 `Release` 返回 `404`。
- 架构为 `all` 的软件包会列在每个真实架构的索引中,也会列在 `binary-all` 中,`Release` 把后者列为架构 `all`。所用架构没有自己软件包的主机从那里读取它们。
- 软件包文件按文件名查找,遵守隔离规则,并带 `Content-Disposition` 提供。

## 签名

设置 `GPG_ENABLED=true`、`GPG_KEY_PATH` 和 `GPG_PASSPHRASE` 来签署 `InRelease` 和 `Release.gpg`;见[签名](../security/signing.md)。按仓库管理或全局管理的密钥也行,只要密钥适用,服务端就会写入 `public.key`。在上传之后激活或移除密钥会立即重新签署该仓库。

- 没有密钥时 apt 会拒绝该仓库,除非源行标记了 `[trusted=yes]`。
- `Release.gpg` 是标准的 ASCII armor 分离签名。用 `gpgv --keyring KEYRING Release.gpg Release` 检查它。
- 单个 `.deb` 文件不签名。apt 通过已签名 `Release` 中的校验和来验证它们。

如果旧的 `Release.gpg` 验证失败,见[升级](../getting-started/upgrading.md)。

## 代理

用 `repo_type: "proxy"` 和一个 `upstream_url` 创建代理。它镜像上游的 `dists/` 和 `pool/`。把源行指向 `HOST/repos/REPO`。

- **不可变文件。** `pool/` 目录下的 `.deb` 和 `.udeb` 文件作为不可变缓存。扁平布局中它们按索引处理。
- **其他文件。** 索引和 `Release` 从缓存提供,直到 `cache_ttl_seconds`(默认 1 小时),然后重新验证。
- **签名。** 上游已签名的 `InRelease` 和 `Release.gpg` 原样透传,所以 apt 用上游的密钥验证它们。见[上游的签名密钥](#上游的签名密钥)。
- **故障。** 负缓存和继续提供陈旧副本见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

### 上游的签名密钥

客户端需要的是上游的公钥,而不是本服务端的密钥。在 `upstream_key_urls` 中列出上游发布公钥的地址,代理就会把它们合并为 `public.key` 提供。这样客户端既不需要访问上游,也不需要 `[trusted=yes]`。

许多供应商只用一个密钥:

```sh
curl -u <USERNAME>:<TOKEN> -X PATCH -H 'Content-Type: application/json' \
  -d '{"upstream_key_urls": ["https://download.docker.com/linux/debian/gpg"]}' \
  HOST/api/v1/repository/REPO
```

然后设置客户端,使用上游的套件和组件:

```sh
curl -fsSL HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
echo "deb [signed-by=/etc/apt/keyrings/REPO.gpg] HOST/repos/REPO bookworm stable" | sudo tee /etc/apt/sources.list.d/REPO.list
sudo apt update
```

#### Debian:每个发行版的密钥

Debian 的每个发行版都用各自的密钥签名,安全归档又使用另外的密钥。请列出客户端使用的每个发行版的密钥。它们在 [Debian 归档签名密钥](https://ftp-master.debian.org/keys.html)页面上:

| 发行版 | 归档(`deb.debian.org/debian`) | 安全(`deb.debian.org/debian-security`) |
|---|---|---|
| 11 bullseye | [`archive-key-11.asc`](https://ftp-master.debian.org/keys/archive-key-11.asc)、[`release-11.asc`](https://ftp-master.debian.org/keys/release-11.asc) | [`archive-key-11-security.asc`](https://ftp-master.debian.org/keys/archive-key-11-security.asc) |
| 12 bookworm | [`archive-key-12.asc`](https://ftp-master.debian.org/keys/archive-key-12.asc)、[`release-12.asc`](https://ftp-master.debian.org/keys/release-12.asc) | [`archive-key-12-security.asc`](https://ftp-master.debian.org/keys/archive-key-12-security.asc) |
| 13 trixie | [`archive-key-13.asc`](https://ftp-master.debian.org/keys/archive-key-13.asc)、[`release-13.asc`](https://ftp-master.debian.org/keys/release-13.asc) | [`archive-key-13-security.asc`](https://ftp-master.debian.org/keys/archive-key-13-security.asc) |

代理 `https://deb.debian.org/debian`,客户端为 Debian 12 和 13:

```sh
curl -u <USERNAME>:<TOKEN> -X PATCH -H 'Content-Type: application/json' \
  -d '{"upstream_key_urls": ["https://ftp-master.debian.org/keys/archive-key-12.asc",
        "https://ftp-master.debian.org/keys/archive-key-13.asc",
        "https://ftp-master.debian.org/keys/release-12.asc",
        "https://ftp-master.debian.org/keys/release-13.asc"]}' \
  HOST/api/v1/repository/REPO
```

- 一个发行版通常带有多个签名,apt 只需要其中一个能够验证。testing 和 unstable 只用归档密钥签名。
- 安全归档是另一个上游,所以它需要单独的代理仓库,并使用安全密钥。
- Debian 和 Ubuntu 系统已自带本发行版的密钥。在这些系统上可以把该设置留空,使用 `signed-by=/usr/share/keyrings/debian-archive-keyring.gpg` 或 `ubuntu-archive-keyring.gpg`。

#### 检查密钥

仓库的上游面板显示指纹,以及每个已缓存的发行版由哪些密钥签署。`GET /api/v1/repositories/REPO/upstream-key` 返回同样的内容。

| `status` | 显示为 | 含义 |
|---|---|---|
| `valid` | 正常 | 每个已缓存的发行版都由列出的密钥签署。 |
| `unchecked` | 正常 | 还没有缓存任何发行版。先在客户端运行 `apt update`。 |
| `incomplete` | 正常 | 已检查的发行版都由列出的密钥签署,但还缓存了更多发行版。 |
| `revoked` | 错误 | 所有者吊销了某个列出的密钥。请移除它。 |
| `mismatch` | 警告 | 某个已缓存的发行版不是由列出的密钥签署的。`missing_keys` 给出它需要的密钥。 |
| `expired` | 警告 | 列出的密钥已过期。 |
| `unsupported`、`not_a_key`、`not_found`、`unreachable` | 警告 | 某个地址没有提供可用的公钥。 |

`missing_keys` 中的条目可能是签名子密钥的指纹。`gpg --show-keys --with-subkey-fingerprint FILE` 会列出密钥文件中的子密钥。

检查按名称覆盖前 10 个已缓存的发行版;`bookworm` 和 `bookworm-updates` 算两个。如果还有更多,`incomplete` 为 `true`,与其他 `status` 同时出现时也一样。

检查不会停止代理。没有有效签名的发行版由 apt 自己拒绝。

#### 细节

- **使用 `https` 地址。** 谁能在密钥传到服务端的途中更改它,谁就能签署客户端会接受的软件包。请将指纹与上游文档中的指纹进行比对;Debian 的指纹在 [Debian 归档签名密钥](https://ftp-master.debian.org/keys.html)页面上。
- **其他主机。** 密钥可以位于与 `upstream_url` 不同的主机上。上游凭据只发送给上游自己的主机。允许带查询参数,例如密钥服务器地址。
- **格式。** ASCII 封装和二进制密钥文件都可以;代理始终提供一个 ASCII 封装的文件。不是公钥的文件,或包含私钥的文件,会以 `502` 拒绝。
- **全有或全无。** 只要有一个地址失败,`public.key` 就会失败,以免客户端安装不完整的密钥环。请移除上游已停用的地址。
- **密钥轮换。** 密钥在 `cache_ttl_seconds` 之后重新获取。客户端保留已下载的文件,所以当上游更换密钥或你添加发行版时,请重新下载。
- **没有该设置时**,`public.key` 是上游自己的同名文件,而大多数上游没有该文件(`404`)。

如果想让客户端只信任本服务端的密钥,把代理放进一个[组合仓库](#组合):组合仓库用服务端密钥签署合并后的索引。组合仓库不会先检查上游的签名,所以客户端此时依赖本服务端及其到上游的连接。

### 最小发布时长与策展

策展作用于下载。最小发布时长没有效果,因为 Debian 索引不带发布日期;见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

- **名称。** 规则按文件名 `<name>_<version>_<arch>.deb` 所显示的软件包名和版本匹配,不带 epoch。
- **被阻止的下载。** 被阻止的 `.deb` 或 `.udeb` 返回 `403` 并附带原因,即使已被缓存也一样。
- **不受管控。** `dists/` 索引按上游提供的样子提供,所以 apt 仍会列出被阻止的软件包。源码文件也不受管控。

## 组合

Debian 组合仓库是只读的。它为每个至少有一个成员拥有的发行版发布合并后的 `Release`、`InRelease`、`Release.gpg` 和 `Packages.gz`,用服务端密钥签名。它从拥有文件的成员处提供 `pool/` 文件。

像托管仓库一样使用它,密钥取自组合仓库的 `public.key`:

```sh
curl -fsSL HOST/repos/GROUP/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/GROUP.gpg
echo "deb [signed-by=/etc/apt/keyrings/GROUP.gpg] HOST/repos/GROUP bookworm main" | sudo tee /etc/apt/sources.list.d/GROUP.list
```

- 多个成员提供的同一软件包版本只列出一次,取自最早的成员。
- 托管成员持有的软件包名不会由代理成员提供,除非组合仓库启用 `merge_proxy_versions`;见[托管成员优先](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 请求没有任何成员拥有的发行版返回 `404`。
- Debian 的 `by-hash`、`Contents`、`Sources` 和翻译文件不合并也不提供。

合并规则、重新生成和访问控制见 [Deb、RPM 和 pacman 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。

## 限制与行为

- **上传大小。** 每个 `.deb` 500 MiB。
- **索引文件。** 内容相同的生成文件共用一个已存储的 blob。被替换的 blob 只有在没有任何仓库或软件包引用它时才被删除。
- **缓存。** 公开仓库的匿名读取,Cache-Control 是 `public, max-age=N`;其他情况是 `private, no-cache`。

## 排错

| 现象 | 原因和修复 |
|---|---|
| `apt update` 报 `NO_PUBKEY` 或 “not signed” | 密钥文件缺失,或仓库没有签名密钥。把 `public.key` 取到 `signed-by` 路径,或配置签名。对 Debian 代理,[`upstream_key_urls`](#debian每个发行版的密钥) 中可能缺少该发行版的密钥:见 [Debian 归档签名密钥](https://ftp-master.debian.org/keys.html)。 |
| `public.key`、`InRelease` 或 `Release.gpg` 返回 `404` | 没有签名密钥适用。添加一个,或在可信网络上使用 `[trusted=yes]`。对代理请设置 [`upstream_key_urls`](#上游的签名密钥)。 |
| 代理的 `public.key` 返回 `502` | `upstream_key_urls` 中的某个地址无法访问,或不是 OpenPGP 公钥。原因见服务端日志。 |
| `public.key` 或 `apt update` 返回 `401` | 仓库是私有的。使用令牌登录,见[私有仓库](#私有仓库)。 |
| `gpg: no valid OpenPGP data found` | 前面的下载失败了,`gpg` 没有读到任何内容。请看 `curl` 的错误:`401` 表示缺少登录,`404` 表示缺少密钥。 |
| `400 invalid deb package` | `.deb` 控制文件无法读取,或名称、版本、架构无效。 |
| 上传返回 `409 CONFLICT` | 相同 SHA-256 或 `name_version_arch` 已存在。先删除它,或提升版本。 |
| 上传返回 `405` | 仓库是代理仓库或组合仓库。上传到托管仓库。 |
| 新上传的还没有列出 | 索引在改动后约 500 ms 重新生成。再次运行 `apt update`。 |
| 组合仓库不提供某个公共软件包 | 某个托管成员持有该名称。把 `merge_proxy_versions` 设为 `true` 来合并。 |
