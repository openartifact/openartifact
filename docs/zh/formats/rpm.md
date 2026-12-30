<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 4d9957e5cbe77adf2e0d58b3738730d339ab2ac76cf5c6b842acfc50c7797d1d -->

# RPM (YUM/DNF)

> 简体中文 · [English](../../formats/rpm.md)

用 RPM 仓库为 dnf、yum 和 rpm-ostree 发布 `.rpm` 软件包,用代理仓库镜像上游仓库,或用组合仓库合并多个仓库。服务端生成 `repodata/`、可选的 `comps.xml` 组和 GPG 签名的元数据。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO`(元数据在 `repodata/repomd.xml`,软件包在 `Packages/` 下) |
| 格式 id | `rpm` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无;`upstream_url` 必填 |

## 配置客户端

创建 repo 文件。Web UI 的连接面板会用你自己的地址显示同样的片段。

```ini
# /etc/yum.repos.d/REPO.repo
[REPO]
name=REPO
baseurl=HOST/repos/REPO
enabled=1
repo_gpgcheck=1
gpgkey=HOST/repos/REPO/public.key
```

`repomd.xml.asc` 和 `public.key` 仅在有签名密钥适用于该仓库时存在。那是来自管理员 API 或 `oa gpg` 的托管密钥,或 `GPG_ENABLED=true` 加上 `GPG_KEY_PATH`;见[签名](#签名)。如果仓库没有签名密钥,设置 `repo_gpgcheck=0` 并去掉 `gpgkey`。

私有仓库要在 repo 文件里加上令牌。用户名被忽略。

```ini
username=<USERNAME>
password=<TOKEN>
```

## 发布

<a id="upload-api"></a>

用 `POST /api/v1/repositories/REPO/packages` 和 multipart 字段 `file` 上传软件包。你需要对 `REPO` 有写权限([RBAC](../security/rbac.md))。

```sh
curl -u <USERNAME>:<TOKEN> -F file=@my-package-1.0.x86_64.rpm HOST/api/v1/repositories/REPO/packages
```

- 该分片的 Content-Type 必须为空、`application/x-rpm` 或 `application/octet-stream`。
- 软件包不可读返回 `400 invalid rpm package: ...`。非 `rpm` 仓库返回 `400`。代理仓库返回 `405`。
- 上限是 500 MiB。会强制执行[配额](../repositories/cleanup-and-quotas.md)。
- 相同的 NEVRA,或仓库里相同的 SHA-256,返回 `409 CONFLICT`。软件包不可变。存储的名称是 `name-version-release.arch.rpm`。
- 源码包以架构 `src` 存储;如果它缺少部分源文件,则为 `nosrc`。因此它可以和同一次构建的二进制包并存。此版本之前上传的源码包仍保留构建主机的架构:请删除后重新上传。
- `DELETE /api/v1/repositories/REPO/packages/<id>` 按 id 删除一个软件包,仅当它属于 `REPO` 时。
- 没有 `/repos/REPO/upload` 路由。在那里 `POST` 或 `PUT` 返回 `404`,消息会指出正确的端点。

头部限制保护服务端:

- 最多 65535 个头部索引条目,每个数组标签最多 100000 个元素。声明超过的软件包返回 `400 invalid rpm package: ...`。
- 更长的文件列表会被接受,但截断到 100000 个文件和 16 MiB 的路径字符串。`filelists.xml` 于是只列出这些文件的一个前缀。软件包本身完整存储并可正常安装。

要添加软件包组,用 `PUT /api/v1/repositories/REPO/comps` 上传 `comps.xml`(最多 10 MiB,按 comps XML 校验)。它在 `repodata/comps.xml` 提供,并在 `repomd.xml` 里列为 `group` 条目。

## 安装与使用

客户端读取生成的元数据,相对于 `HOST/repos/REPO`:

| 路径 | 说明 |
|---|---|
| `repodata/repomd.xml` | 下列文件的索引 |
| `repodata/<checksum>-primary.xml.gz`、`-filelists`、`-other` | 各一个 gzip 文件,如 `repomd.xml` 中所列 |
| `repodata/comps.xml` | 仅在上传 comps 之后 |
| `repodata/repomd.xml.asc`、`public.key` | 仅在启用签名时 |
| `Packages/<file>.rpm` | 软件包下载(`application/x-rpm`);受隔离约束 |

- 后台工作进程在变更后重新生成元数据。服务端还会在启动时重新生成被标记为陈旧的仓库。
- 被新一次生成替换的、以校验和命名的 repodata 文件至少还会保留 15 分钟,供仍持有旧 `repomd.xml` 的客户端和缓存使用。此后下一次生成元数据时才会删除它们。
- 在首次生成完成之前,`repomd.xml` 返回 `503`,带 `Retry-After: 5` 和 `Cache-Control: no-store`。
- 首次上传会用基准架构 `x86_64` 创建仓库的 RPM 记录。
- `primary.xml` 列出每个软件包的安装大小和归档大小,dnf 用它们做事务大小检查。由旧版本存储的软件包会通过一次元数据重新生成刷新;见[升级](../getting-started/upgrading.md)。

## 签名

设置 `GPG_ENABLED=true`、`GPG_KEY_PATH` 和 `GPG_PASSPHRASE`;见[签名](../security/signing.md)。工作进程随后写入 `repomd.xml.asc` 和 `public.key`,`repo_gpgcheck=1` 和 `gpgkey=` 会用到它们。

`repomd.xml.asc` 是标准的 ASCII 装甲分离签名。用 `public.key` 里的密钥,以下命令会成功:

```sh
gpg --verify repomd.xml.asc repomd.xml
```

### 签名软件包(`sign_packages`)

`repo_gpgcheck=1` 只证明元数据是真的。dnf 和 yum 默认 `gpgcheck=1`,它还要求每个 `.rpm` 内部有签名。

在仓库设置里打开 **Sign uploaded packages**,或使用下列之一。它仅适用于托管的 `rpm` 仓库,默认关闭。

```sh
oa repo update NAME --sign-packages
```

```
PATCH /api/v1/repository/NAME   {"sign_packages": true}
```

此后每次上传都会得到来自签名该仓库元数据的密钥的 OpenPGP 头签名:先是仓库密钥,然后是全局密钥,再然后是配置的密钥文件。客户端这样配置:

```ini
gpgcheck=1
repo_gpgcheck=1
gpgkey=HOST/repos/REPO/public.key
```

它的行为如下:

- **被签名的文件就是存储的文件。** 签名会重写 RPM 签名头,所以结果是带自己 SHA-256 和大小的一份新文件。只保留那份文件。软件包的大小、`primary.xml` 校验和、`repomd.xml` 和 API 描述的都是客户端下载的字节。
- **载荷原封不动。** `rpm -K` 报告各摘要和签名均为 OK。
- **原上传成为重复。** 再次上传未签名的原件返回 `409`(相同 NEVRA)。若在别处需要未签名的文件,请自行保留。
- **没有密钥就不上传。** 如果 `sign_packages` 打开而没有适用的密钥,上传以 `409 SIGNING_KEY_REQUIRED` 失败。不会存储未签名的内容。
- **无法签名的软件包。** 无法签名的软件包返回 `422 SIGNING_FAILED`。签名者需要 rpm 4.14 及以后写入的载荷摘要,以及 rpm 4 软件包格式。用 `_rpmformat 6` 构建的软件包不受支持。
- **已有软件包不会重新签名。** 打开该设置只影响之后的上传。密钥轮换后,把旧公钥保留在客户端的密钥环里(`rpm --import`),或删除并重新上传软件包。

Debian 仓库不需要对应的东西:apt 校验已签名的 `Release`,它通过校验和覆盖每个软件包。

## rpm-ostree 与软件包分层

`rpm-ostree` 读取与 dnf 相同的 `.repo` 文件。已在一个打开 `sign_packages`、`gpgcheck=1` 和 `repo_gpgcheck=1` 的托管仓库上手工验证:dnf 5 和 `rpm-ostree compose install` 能读取元数据、校验签名并安装软件包。

- **私有仓库。** `.repo` 文件需要 `username=` 和 `password=`(一个令牌)来获取元数据和软件包。libdnf 在抓取 `gpgkey=` 时不发送它们,所以该 URL 返回 `401`。下载密钥并指向文件,或把仓库设为公开:

```sh
curl -u <USERNAME>:<TOKEN> -O HOST/repos/REPO/public.key
```

```ini
gpgkey=file:///path/public.key
```

- **依赖。** 依赖解析器只看到已启用的仓库。依赖在另一个仓库里的软件包需要那个仓库也被启用。

## 代理

用 `repo_type: "proxy"` 和 `upstream_url` 创建代理仓库。它从上游镜像 `repodata/` 和 `Packages/`。把代理仓库的 URL 用作 `baseurl`。

- **不可变文件。** `Packages/` 目录下的 `.rpm` 文件按不可变缓存。
- **其他文件。** 其他位置的 `.rpm` 文件(扁平布局)和 `repodata/` 从缓存提供,直到 `cache_ttl_seconds`(默认 1 小时),然后重新校验。
- **签名。** 上游元数据和签名原样透传,所以客户端必须信任上游的密钥。`sign_packages` 对代理仓库被拒绝。
- **失败。** 负缓存和继续提供陈旧副本见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

### 最小发布时长与策展

策展适用于下载。最小发布时长没有效果,因为 RPM 元数据不带发布日期;见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

- **名称。** 规则匹配文件名 `<name>-<version>-<release>.<arch>.rpm` 里的软件包名,以及版本 `<version>-<release>`,不带 epoch。
- **被阻止的下载。** 被阻止的 `.rpm` 返回 `403`,带原因,即使已缓存也一样。
- **不加门禁。** `repodata/` 按上游的样子提供,所以 dnf 仍会列出被阻止的软件包。`.drpm` 增量文件不加门禁。

## 组合

RPM 组合仓库是只读的。它发布合并后的 `repodata/`(`repomd.xml`、`primary`、`filelists`、`other` 和 `modules`),用服务端密钥签名(`repomd.xml.asc`)。它从拥有 `Packages/` 文件的成员提供这些文件。

像托管仓库一样使用 `baseurl=HOST/repos/GROUP` 和 `gpgkey=HOST/repos/GROUP/public.key`。

- 多个成员提供的软件包只列一次,来自最早的成员。
- 由托管成员持有的软件包名不会从代理成员提供,除非组合仓库设了 `merge_proxy_versions`;见[托管成员优先](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- `comps.xml`、`updateinfo` 和 sqlite 数据库不合并。

合并规则、重新生成和访问控制见[deb、RPM 和 pacman 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。

### 在仓库树之上的代理

如果一个代理成员的上游根目录没有 `repodata/`,而是每个子目录一个,例如 `9/BaseOS/x86_64/os/`,它就无法合并进组合仓库的索引。组合仓库对这样的成员按子路径不加合并地提供。每个仓库用一个 `baseurl`:

```ini
baseurl=HOST/repos/GROUP/9/BaseOS/x86_64/os/
```

如果组合仓库没有别的内容可列,`HOST/repos/GROUP/repodata/repomd.xml` 返回 `404`,并带一条说明这一点的消息。

## 限制与行为

- **上传大小。** 每个软件包 500 MiB;`comps.xml` 最多 10 MiB。
- **未就绪。** 在首次元数据生成之前,`repomd.xml` 返回 `503`,带 `Retry-After: 5`。
- **缓存。** 匿名读取公开仓库时 Cache-Control 是 `public, max-age=N`,其他情况为 `private, no-cache`。软件包下载在同一规则下使用 `max-age=3600`。
- **不可变性。** 软件包不能被替换。按 id 删除一个,再上传修正后的构建。

## 排错

| 现象 | 原因与修复 |
|---|---|
| `repomd.xml` 返回 `503` | 首次元数据生成还没完成。几秒后重试。 |
| `repomd.xml.asc` 或 `public.key` 返回 `404` | 没有适用的签名密钥。配置一个,或设置 `repo_gpgcheck=0` 并去掉 `gpgkey`。 |
| dnf:缺少软件包签名 | 仓库不签名软件包。打开 `sign_packages` 或设置 `gpgcheck=0`。 |
| 上传返回 `409 SIGNING_KEY_REQUIRED` | `sign_packages` 已打开但没有适用的密钥。添加一个签名密钥。 |
| 上传返回 `422 SIGNING_FAILED` | 签名者不支持该软件包格式。用 rpm 4.14 或以后、以 rpm 4 格式重建。 |
| 上传返回 `409 CONFLICT` | 该 NEVRA 或 SHA-256 已存在。先删除它,或提升发布号。 |
| `400 invalid rpm package` | 软件包不可读,或头部条目、依赖太多。 |
| 私有仓库上 `gpgkey=` 返回 `401` | libdnf 不为密钥 URL 发送凭据。下载密钥并用 `file://`。 |
| 上传返回 `405` | 仓库是代理仓库或组合仓库。上传到托管仓库。 |
