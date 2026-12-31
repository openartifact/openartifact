<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 7494e4c93a6068e4a0f0d1bbb67fc0a05d1f9bbde613887904f9d199af469a42 -->

# Arch Linux(pacman)

> 简体中文 · [English](../../formats/pacman.md)

用 pacman 仓库为 Arch Linux 发布 `.pkg.tar.zst` 软件包,用代理仓库镜像 Arch 镜像站,或用组合仓库把多个仓库合并起来。服务端生成 `.db` 和 `.files` 数据库并用仓库的 GPG 密钥签名。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO/os/<arch>`(数据库和软件包共用该目录) |
| 格式 id | `pacman` |
| 仓库类型 | 托管、代理([代理](#代理))、组合([组合](#组合)) |
| 默认上游(代理) | `https://geo.mirror.pkgbuild.com` |

## 创建仓库

创建一个格式为 `pacman` 的仓库。在 Web UI 里选 **Arch Linux(pacman)**。在 API 或 CLI 里用 `format: pacman`;见[仓库](../repositories/hosted-proxy-group.md)。要让数据库和软件包被签名,先给仓库一个 GPG 密钥;见[签名](#签名)。

## 配置客户端

往 `/etc/pacman.conf` 加一个段。Web UI 的连接面板会用你自己的地址显示同样的片段。

```ini
[REPO]
SigLevel = Required
Server = HOST/repos/REPO/os/$arch
```

私有仓库要把 API 令牌放进 URL。用户名被忽略;令牌就是密码。

```ini
[REPO]
SigLevel = Required
Server = https://<USERNAME>:<TOKEN>@HOST/repos/REPO/os/$arch
```

在客户端信任一次仓库密钥,然后刷新数据库:

```sh
curl -fsSL HOST/repos/REPO/public.key -o public.key
sudo pacman-key --add public.key
sudo pacman-key --lsign-key FINGERPRINT   # fingerprint of the key in public.key
sudo pacman -Sy
```

没有签名密钥时,`public.key` 和 `.sig` 文件返回 `404`。然后在仓库段里设 `SigLevel = Optional`(或 `Never`),仅限你自己控制的网络。

## 发布

用 `PUT /repos/REPO/os/ARCH/FILE` 上传,请求体是原始软件包。你需要 `REPO` 的写权限([RBAC](../security/rbac.md))。

```sh
curl -fsS -H "Authorization: Bearer <TOKEN>" \
  -T my-package-1.0-1-x86_64.pkg.tar.zst \
  HOST/repos/REPO/os/x86_64/my-package-1.0-1-x86_64.pkg.tar.zst

# optional detached signature, after the package
curl -fsS -H "Authorization: Bearer <TOKEN>" \
  -T my-package-1.0-1-x86_64.pkg.tar.zst.sig \
  HOST/repos/REPO/os/x86_64/my-package-1.0-1-x86_64.pkg.tar.zst.sig
```

CLI 从文件名推导地址:

```sh
oa upload REPO my-package-1.0-1-x86_64.pkg.tar.zst [my-package-1.0-1-x86_64.pkg.tar.zst.sig]
```

见 [CLI](../integrations/cli.md)。Web UI 的上传区接受软件包和 `.sig` 文件。架构字段决定 `any` 软件包的目录;其他软件包使用文件名中的架构。更改该字段只影响下一次选择,不影响仍在排队的文件。

规则:

- **文件名。** 软件包是 `.pkg.tar.zst`、`.pkg.tar.xz` 或 `.pkg.tar.gz`,名称按 makepkg 写出的样子:`name-[epoch:]version-pkgrel-arch.pkg.tar.EXT`。用连字符代替 epoch 冒号(`name-1-2.0-1-x86_64...`)也被接受。
- **`.PKGINFO` 会被检查。** 软件包里的名称、版本和架构必须与文件名和 `ARCH` 目录一致。无法读取的软件包会被拒绝。
- **架构目录。** `ARCH` 必须等于软件包的 `arch`。`any` 软件包上传到仓库提供的任一架构的目录,例如 `x86_64`。`os/any/` 本身会被拒绝。
- **大小。** 一个软件包最大 8 GiB。更大的上传返回 `413 upload too large`。
- **不可变。** 上传一个已存在的文件返回 `409`。要替换它,先删除。
- **签名。** 在软件包之后 `PUT .../PACKAGE.sig` 会存下一个分离签名,ASCII 装甲或二进制皆可。它按二进制存储并提供。
- **删除。** 对软件包 `DELETE` 会删掉它和它的签名。对已上传的 `.sig` `DELETE` 只删掉那个签名。删除是软删除:软件包进入[回收站](../operations/trash.md)(kind `pacman`),可以恢复。
- **其他检查。** 配额、[许可证策略](../security/scanning.md#阻止许可证)和 [Webhook](../operations/webhooks.md) 与其他格式一样适用。
- **数据库。** 它们不能上传。不支持对服务端跑 `repo-add`;请改为上传软件包。

## 安装与使用

相对于 `HOST/repos/REPO/os/ARCH/` 提供文件:

| 路径 | 说明 |
|---|---|
| `<name>.db`、`<name>.db.tar.gz` | 软件包数据库 |
| `<name>.files`、`<name>.files.tar.gz` | 还列出每个软件包所含文件的数据库 |
| 上述每个文件的 `.sig` | 分离签名,仅当有签名密钥生效时 |
| `<package file>` | 软件包下载;支持 `Range` 请求,所以 pacman 可以断点续传 |

- 扩展名之前的文件名随意:`REPO.db` 和 `core.db` 都能解析到 `REPO` 的数据库。
- **最终一致。** 每次上传和删除之后,数据库在后台重新生成。首次上传几秒之后 `pacman -Sy` 就能用。首次生成之前,数据库返回 `404`。
- 对数据库的 `If-Modified-Since` 在它没变时返回 `304`。
- 条目带 MD5 和 SHA-256 校验和以及该软件包的 PGP 签名。
- 不支持:`.db.tar.zst` 或 `.xz` 数据库,以及增量包。

### 列出哪些版本

- 每个软件包名只列出最新版本,按 pacman 的方式比较(先 epoch,再版本,再 pkgrel)。
- 旧文件仍可按文件名下载,所以 `pacman -U URL` 和按 URL 降级仍然可用。`pacman -S` 安装最新版。
- 架构为 `any` 的软件包列在仓库每个架构目录的数据库里。
- 回收站里的软件包不会被列出,并返回 `404`。

## 签名

数据库用仓库的 GPG 密钥签名。密钥按这个顺序解析:为仓库激活的密钥、全局活动密钥、配置的密钥文件。在 **Settings > GPG keys** 下、用 `oa gpg`,或用[管理员 API](../../reference/api/gpg.md)管理密钥。格式为 `pacman` 的仓库出现在密钥分配里。见[签名](../security/signing.md)。

- **有密钥。** `.db.sig`、`.files.sig` 和软件包签名都会被提供。`HOST/repos/REPO/public.key` 返回公钥。
- **服务端签名软件包。** 没带 `.sig` 上传的软件包由服务端用同一个密钥签名。这些签名在密钥轮换时重新创建,在密钥被删除时移除。你上传的签名会保留,永不替换。
- **没有密钥。** 数据库不签名。客户端需要 `SigLevel = Optional` 或 `Never`。

按[配置客户端](#配置客户端)所示在每个客户端导入公钥。

## 代理

用 `repo_type: "proxy"` 创建代理仓库。它按路径镜像 Arch 镜像站的根。`upstream_url` 默认是 `https://geo.mirror.pkgbuild.com`。任何镜像站根都可用,包括带路径前缀的;见[创建仓库](../repositories/hosted-proxy-group.md#创建仓库)。一个代理覆盖所有仓库(`core`、`extra`……)和架构,因为路径原样透传。

把代理放在 `/etc/pacman.d/mirrorlist` 的最前面:

```
Server = HOST/repos/NAME/$repo/os/$arch
```

私有代理把令牌放进 URL:

```
Server = https://<USERNAME>:<TOKEN>@HOST/repos/NAME/$repo/os/$arch
```

- **签名是上游的。** 数据库和软件包用 `archlinux-keyring` 的密钥验证。从 OpenArtifact 这边没有东西要导入,`public.key` 也不使用。
- **数据库。** `.db`、`.files` 及其 `.sig` 最多缓存 5 分钟,然后重新校验。更低的 `cache_ttl_seconds` 会被采纳。有上限是因为镜像站会删掉旧软件包版本,而存活更久的数据库会列出上游已不再拥有的文件。
- **`If-Modified-Since`。** 用代理上次刷新该文件的时间作为基准返回 `304`。
- **软件包。** 首次请求时缓存,并遵循仓库的 `cache_ttl_seconds`(默认 3600),不钉为不可变,因为第三方镜像站可能重新发布同一个文件名。上游的 `.sig` 文件透传。
- **不支持断点续传。** 代理不支持 `Range`。续传的请求会收到完整文件。
- **只读。** `PUT` 和 `DELETE` 返回 `405`。否定缓存和继续提供陈旧副本的行为与其他代理相同;见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

### 最小发布时长与策展

策展作用于软件包下载。最小发布时长没有效果,因为镜像站不提供每个版本的发布日期;见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

- **名称。** 规则从文件名 `<name>-<version>-<pkgrel>-<arch>.pkg.tar.<ext>` 取名称,版本写作 `<version>-<pkgrel>`。epoch 按镜像站显示的样子写,例如 `1:2.0-1`。
- **被阻止的下载。** 被阻止的软件包文件返回 `403` 并附带原因,即使已缓存也一样。
- **不受管控。** 同步数据库和 `.sig` 文件按上游的样子提供,所以 pacman 仍会列出被阻止的软件包。

## 组合

pacman 组合仓库把多个仓库合为一个:你自己的托管仓库,以及 Arch 镜像站各 section 的代理仓库。它是只读的,布局与托管仓库相同。

```ini
[GROUP]
SigLevel = Required
Server = https://HOST/repos/GROUP/os/$arch
```

组合仓库的名称就是数据库名(`GROUP.db`)。按[配置客户端](#配置客户端)所述从 `HOST/repos/GROUP/public.key` 导入组合仓库的密钥。

- **成员。** 托管 pacman 仓库,以及 `upstream_url` 指向镜像站某个 section 的 pacman 代理仓库,例如 `https://geo.mirror.pkgbuild.com/extra`。组合仓库读取它下面的 `os/<arch>/<section>.db`。
- **整站代理。** 指向镜像站根的代理没有 section。它作为独立代理可用,但对组合仓库没有任何贡献;日志里会有一行说明。要混合多个 Arch section,就每个 section 加一个代理。
- **数据库。** 对每种架构,组合仓库发布 `os/<arch>/GROUP.db` 和 `GROUP.files` 及其 `.sig`。它们由成员的数据库合并而来,并用服务端全局密钥签名,没有密钥则不签名。
- **生成时机。** 某种架构首次被请求时生成,前提是有成员为它有软件包(否则 `404`)。托管成员或成员集合变化、或代理成员的缓存过期时,会在后台重新生成。
- **`any` 软件包。** 托管成员的那些会列在组合仓库服务的每种架构里。
- **每个名称一个版本。** 一个数据库只列一个名称的一个版本。托管成员持有的名称永不取自代理成员,无论成员顺序如何;见[托管成员优先](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。其余之中,顺序最前的成员胜出。
- **`merge_proxy_versions`。** 设置它之后,改为最新版本胜出。版本相同时归顺序更早的成员。
- **下载。** 软件包和 `.sig` 文件来自拥有合并数据库中该条目的那个成员。数据库未列出的文件返回 `404`。
- **文件数据库。** 对托管成员,它列出成员的文件。对代理成员,它尽力从上游的 `<section>.files` 读取。组合仓库每次请求最多保留 256 MiB 这样的数据,由所有成员共享;没有文件列表的软件包就只列出软件包、不带文件。
- **信任。** 组合仓库不重新签名软件包。每个条目带它自己软件包的签名,所以用 `SigLevel = Required` 时,客户端必须信任它从中取用软件包的每个成员的密钥。
- **密钥。** 托管仓库除非有自己的密钥,否则用服务端全局密钥签名,而该密钥也就是组合仓库的密钥,所以一次 `pacman-key --add` 就能覆盖它们。有自己密钥的托管成员还需要导入 `HOST/repos/MEMBER/public.key`。Arch 软件包需要 `archlinux-keyring`。

访问控制、重新生成和部分运行与 [Deb、RPM 和 pacman 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)相同。

## 限制与行为

- **上传大小。** 每个软件包 8 GiB(`413 upload too large`)。
- **数据库。** 托管数据库每次变更后重新生成;代理数据库最多缓存 5 分钟。
- **删除。** 删除会把软件包移入回收站,它从下一个数据库中消失。
- **不支持。** 构建软件包、AUR、对服务端跑 `repo-add`、`any` 架构目录、增量包,以及 `.db.tar.zst` 数据库。

## 排错

| 现象 | 原因与修复 |
|---|---|
| `pacman -Sy` 在 `REPO.db` 上以 `404` 失败 | 还没上传任何内容,或首次数据库生成尚未完成。上传一个软件包,等几秒,重试。 |
| `failed retrieving file 'REPO.db.sig'` 或 `invalid or corrupted database (PGP signature)` | 客户端不信任该密钥,仓库没有签名密钥(不存在 `.sig`),或密钥被轮换过。运行 `pacman-key --add` 和 `--lsign-key`,添加密钥,或降低 `SigLevel`。 |
| `signature from "..." is unknown trust` | 密钥已导入但未在本地签名。运行 `pacman-key --lsign-key FINGERPRINT`。 |
| `PUT` 返回关于架构的 `400` | `ARCH` 目录与软件包的 `arch` 不同,或你用了 `os/any/`。上传到真实架构目录;`any` 软件包用任一真实架构,例如 `x86_64`。 |
| `PUT` 返回关于文件名的 `400` | 名称必须是 `name-[epoch:]version-pkgrel-arch.pkg.tar.EXT`,并与 `.PKGINFO` 一致。 |
| `PUT` 返回 `409` | 文件已存在。先 `DELETE` 它,或提高 `pkgrel`。 |
| `PUT` 返回 `413` | 软件包超过 8 GiB。 |
| 下载返回 `401` 或 `403` | 私有仓库。用 `Server = https://<USERNAME>:<TOKEN>@HOST/repos/REPO/os/$arch` 并带上 API 令牌。 |
| 新版本没有被 `pacman -S` 安装 | 数据库在后台重新生成。等几秒再运行一次 `pacman -Sy`。 |
| 组合仓库缺少某个代理的软件包 | 该代理指向镜像站根,而不是某个 section。每个 section URL 用一个代理。 |
