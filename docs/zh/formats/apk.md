<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: b1206d4c0bd406ffdc06a9d22087656eefd1259eec6e84de4a1301a762ebe055 -->

# Alpine(apk)

> 简体中文 · [English](../../formats/apk.md)

用 apk 仓库托管 Alpine Linux 软件包,也可以缓存或合并 Alpine 镜像站,再用 `apk` 安装。仓库的布局与 Alpine 镜像站相同,每个目录都有一个生成并签名的 `APKINDEX.tar.gz`。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO/<branch>/<repo>` |
| 索引 | `<arch>/APKINDEX.tar.gz` |
| 软件包 | `<arch>/<name>-<version>.apk` |
| 格式 id | `apk` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无;例如 `https://dl-cdn.alpinelinux.org/alpine` |

`<branch>` 例如 `v3.20` 或 `edge`,`<repo>` 例如 `main` 或 `community`,`<arch>` 例如 `x86_64` 或 `aarch64`。

## 配置客户端

`apk` 会把 `/<arch>/APKINDEX.tar.gz` 追加到 `/etc/apk/repositories` 的每一行。因此这一行就是到 `<repo>` 目录为止的仓库 URL。索引是签名的,所以先安装仓库的公钥:

```sh
curl -fsSL -o /etc/apk/keys/openartifact-REPO.rsa.pub HOST/repos/REPO/public.key
echo "HOST/repos/REPO/v3.20/main" >> /etc/apk/repositories
apk update
apk add PACKAGE
```

在 Dockerfile 中:

```dockerfile
FROM alpine:3.20
RUN wget -O /etc/apk/keys/openartifact-REPO.rsa.pub HOST/repos/REPO/public.key \
 && echo "HOST/repos/REPO/v3.20/main" >> /etc/apk/repositories \
 && apk add --no-cache PACKAGE
```

- 密钥文件名必须等于索引签名里的密钥名。默认是 `openartifact-REPO.rsa.pub`。服务端也以 `HOST/repos/REPO/<keyname>` 提供该密钥。[签名密钥与轮换](#签名密钥与轮换)说明了如何读取该名称。
- 私有仓库的密钥和仓库本身都需要凭据。把它们放进仓库 URL:`https://<USERNAME>:<TOKEN>@HOST/repos/REPO/v3.20/main`。用 `wget --header "Authorization: Bearer <TOKEN>"` 下载密钥,因为 Alpine 里的 BusyBox `wget` 没有 `--user` 或 `--password`。
- 软件包不是逐个签名的,签名的是仓库索引。SHA-256 索引签名需要支持它的 apk-tools 版本。这里不针对具体的 Alpine 版本做验证。

Web UI 的连接面板会用你自己的地址显示同样的命令。

<a id="upload"></a>

## 发布

你需要对 `REPO` 有写权限([RBAC](../security/rbac.md))。软件包不需要签名,签名的是索引。

```sh
# curl: the path decides branch, repository and architecture
curl -T my-pkg-1.0-r0.apk -H "Authorization: Bearer <TOKEN>" \
  HOST/repos/REPO/v3.20/main/x86_64/my-pkg-1.0-r0.apk

# REST API (multipart)
curl -H "Authorization: Bearer <TOKEN>" -F file=@my-pkg-1.0-r0.apk -F branch=v3.20 -F repo=main \
  HOST/api/v1/repositories/REPO/apks

# oa CLI
oa artifact upload --branch v3.20 --apk-repo main --arch x86_64 REPO my-pkg-1.0-r0.apk
```

Web UI 的上传表单会询问分支、仓库名和架构。

| 表单字段(`POST /api/v1/repositories/REPO/apks`) | 默认值 | 说明 |
|---|---|---|
| `file` | 必填 | `.apk` 文件 |
| `branch` | `edge` | 第一级目录 |
| `repo` | `main` | 第二级目录 |
| `arch` | 软件包架构 | 仅 `noarch` 软件包必填 |

一次上传的规则:

- 文件名是规范的 `<name>-<version>.apk`。
- 架构目录与 `.PKGINFO` 中的架构一致。
- `noarch` 软件包存放到你指定的架构目录:`PUT` 的路径,或 REST 上传的 `arch` 字段、`--arch`。要让它出现在哪些架构目录,就上传到哪些目录。
- 目录的索引以该目录的架构列出 `noarch` 软件包,与 Alpine 自己的镜像站一样。`apk` 从 `<arch>/` 下载它。`.apk` 文件本身仍是 `noarch`。
- 服务端会校验软件包:gzip 分段、`.PKGINFO`、数据段的 `datahash` 以及 tar 布局。格式错误的软件包返回 `400`。
- 同一目录下的同名同版本返回 `409 CONFLICT`。软件包不可变。
- 只接受 Alpine v2 包格式(gzip 分段的拼接)。apk v3(ADB)的 `.apk` 文件无法上传。

用 `curl -X DELETE HOST/repos/REPO/<branch>/<repo>/<arch>/<name>-<version>.apk` 删除单个软件包。它会进入[回收站](../operations/trash.md)。

配额、许可证策略(`.PKGINFO` 的 `license`)、隔离、扫描、Webhook 以及[不可变发布](../operations/trash.md#不可变发布)保护都与其他托管格式一样。下载会被统计。每个版本都算一个发布。

## 安装与使用

路径相对于 `HOST/repos/REPO`。目录就是你上传时用到的那些。

| 路径 | 说明 |
|---|---|
| `<branch>/<repo>/<arch>/APKINDEX.tar.gz` | 该目录生成并签名的索引 |
| `<branch>/<repo>/<arch>/<name>-<version>.apk` | 软件包下载 |
| `public.key`, `<keyname>` | 仓库的公钥 |

索引的工作方式:

- 上传、删除或恢复之后不久,后台任务会为每个 `<branch>/<repo>/<arch>` 目录生成 `APKINDEX.tar.gz`。任务运行之前该目录没有索引,所以首次上传后的一小段时间内索引可能返回 `404`。
- 条目的 `C:` 校验和是 `Q1` 加上软件包控制段的 base64 SHA-1。上传时服务端会用数据段的 SHA-256 与 `datahash` 比对。
- 索引以仓库的 RSA 密钥签名,形式为 `.SIGN.RSA256.<keyname>`(SHA-256)。

<a id="signing-key"></a>

## 签名密钥与轮换

本节面向管理员。

| 项 | 值 |
|---|---|
| 生成时机 | 首次使用时:RSA-4096,默认名称 `openartifact-REPO.rsa.pub`(若名称超过 87 字节,会加上摘要后缀缩短) |
| 存储 | 私钥用 `OPENARTIFACT_SECRET_KEY`(AES-GCM)封存在数据库中,永不返回 |
| 公钥 | `GET HOST/repos/REPO/public.key` 或 `HOST/repos/REPO/<keyname>` |

读取公钥需要认证,除非仓库是公开的或开启了匿名访问。

管理 API 需要全局 manage 权限([REST 参考](../../reference/api/repositories.md)):

```sh
# key name, fingerprint, public key
curl -H "Authorization: Bearer <TOKEN>" HOST/api/v1/repositories/REPO/apk-key

# rotate: generate a new key
curl -X POST -H "Authorization: Bearer <TOKEN>" HOST/api/v1/repositories/REPO/apk-key

# import an RSA key written by abuild-keygen
curl -X POST -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
  -d "{\"private_key\": $(jq -Rs . < mykey.rsa), \"key_name\": \"mykey.rsa.pub\"}" \
  HOST/api/v1/repositories/REPO/apk-key
```

- 响应是 `{key_name, fingerprint, public_key, created_at, updated_at}`。
- 导入接受 2048 到 16384 位的 PKCS#8 或 PKCS#1 RSA 私钥。`key_name` 可选,最多 87 字节,且匹配 `^[A-Za-z0-9._@+-]+\.rsa\.pub$`。
- 轮换或导入会重新签名仓库的每个索引。客户端必须安装新的公钥。在它们安装之前,`apk update` 会以 `UNTRUSTED signature` 失败。
- 轮换会记为 `repository.updated` 审计事件。
- 仓库的**设置**页面有一个 apk 密钥面板,可以完成同样的操作。

### 没有 OPENARTIFACT_SECRET_KEY 时

服务端无法封存私钥,因此不会创建密钥。索引以未签名的方式提供,`public.key` 返回 `404`,管理 API 返回 `409 secret_key_required`。此时客户端需要 `apk --allow-untrusted`,不推荐这样做。设置该密钥后,下一次生成索引时就会签名。

<a id="backup-and-rebuild"></a>

### 备份与重建

签名密钥不属于[备份](../operations/backup.md)或声明式导出的一部分,也无法从已存储的软件包推导出来。恢复或[从存储重建](../operations/rebuild-from-storage.md)之后,服务端会在首次使用时生成新密钥,每个客户端都必须安装它。若要保留同一个密钥,之后用管理 API 再次导入。

<a id="proxy-repositories"></a>

## 代理

apk 代理是 Alpine 镜像站的拉取式缓存。没有默认上游。把 `upstream_url` 设为镜像站根地址;Web 表单建议 `https://dl-cdn.alpinelinux.org/alpine`。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"alpine-mirror","format":"apk","repo_type":"proxy","upstream_url":"https://dl-cdn.alpinelinux.org/alpine"}'
```

代理按键路径镜像整棵树。你的仓库行就是镜像站的那些行,只是把镜像站根地址换成 `HOST/repos/REPO`:

```sh
echo "HOST/repos/alpine-mirror/v3.20/main" >> /etc/apk/repositories
echo "HOST/repos/alpine-mirror/v3.20/community" >> /etc/apk/repositories
apk update
apk add PACKAGE
```

- **无需安装密钥。** `public.key` 返回 `404`,因为代理没有自己的密钥。官方 Alpine 镜像已经信任 `/etc/apk/keys` 中 `alpine-keys` 软件包的密钥。上游索引正是由这些密钥签名的。
- **索引。** `<branch>/<repo>/<arch>/APKINDEX.tar.gz` 逐字节透传,包括签名。它按 `cache_ttl_seconds` 缓存(默认 1 小时)。上游的变化在 TTL 之后才会体现。
- **软件包。** `.apk` 在首次请求时下载、校验,然后永久缓存,因为 Alpine 镜像站不会重用文件名。
- **软件包校验。** 服务端解析软件包,并用控制段校验它的数据哈希。它的校验和必须等于缓存的上游索引中该文件名对应的 `C:` 条目。
- **软件包响应。** 索引未列出的软件包返回 `404`,包括上游刚构建、而索引还没重新获取的情况。校验失败或不是合法 `.apk` 的软件包返回 `502`,且不会被缓存。
- **其他路径。** `<branch>/<repo>/<arch>/` 目录中除索引和软件包之外的任何内容都返回 `404`,且不会访问上游。
- **信任。** 代理不验证上游索引的签名,因为它没有 Alpine 的信任密钥。由客户端用自己持有的密钥验证。没有这些密钥的客户端会得到 `UNTRUSTED signature`,与它从镜像站得到的一样。被篡改的软件包会在代理处失败;被篡改的索引只能由客户端发现。
- **离线、否定缓存、大小限制、`max_stale_seconds` 以及私有镜像的凭据**与其他每个代理一样;见[托管、代理、组合](../repositories/hosted-proxy-group.md)。上游不可用时,已过期的索引或软件包会在 `max_stale_seconds` 内继续提供陈旧副本。从未获取过的软件包无法提供。
- 隔离适用于已缓存的软件包。代理是只读的:上传返回 `405`。

### 最小发布时长与策展

规则遵循[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **最小发布时长。** `min_age_hours` 对 apk 代理没有效果:它的上游元数据没有为每个版本标注时间。见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)。
- **名称。** 规则中的软件包名和版本写作 `<version>-r<N>`,取自文件名 `<name>-<version>-r<N>.apk`。
- **被阻止的软件包。** 下载返回 `403` 并附带原因,即使文件已缓存也一样。
- **不受管控。** `APKINDEX.tar.gz` 按上游的样子提供,所以 `apk` 仍会列出被阻止的软件包。

<a id="group-repositories"></a>

## 组合

apk 组合仓库把多个托管和代理 apk 仓库合为一个,位于 `HOST/repos/GROUP/<branch>/<repo>`。客户端按目录读取索引,所以组合仓库无法把请求转发给某个成员。它为每个 `<branch>/<repo>/<arch>` 目录发布自己的 `APKINDEX.tar.gz`,由成员合并而来,并用组合仓库自己的密钥签名。用 `repo_type: group` 和按优先级排列的 `members` 创建组合仓库,见[托管、代理、组合](../repositories/hosted-proxy-group.md#创建仓库)。

```sh
wget -O /etc/apk/keys/openartifact-GROUP.rsa.pub HOST/repos/GROUP/public.key
echo "HOST/repos/GROUP/v3.20/main" >> /etc/apk/repositories
apk update
apk add PACKAGE
```

安装组合仓库的密钥,而不是成员的密钥:`HOST/repos/GROUP/public.key`(也支持 `/<keyname>.rsa.pub`)。组合仓库用与托管仓库相同的管理 API 和 Web 面板生成、展示、轮换和导入密钥([签名密钥](#签名密钥与轮换))。它也需要 `OPENARTIFACT_SECRET_KEY`:没有它,组合仓库的索引未签名,`public.key` 返回 `404`。轮换或导入之后,服务端会在后台重新签名组合仓库的索引,客户端必须安装新密钥。密钥不属于备份。

按目录的合并规则,成员按顺序参与:

1. 除非 `merge_proxy_versions` 为 `true`,否则当任一可读的托管成员在任意目录中持有同名的软件包时,代理成员的条目被丢弃。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
2. 文件名相同的条目中,保留最早成员的。索引中的校验和是胜出者的。
3. 其他内容全部保留。其他成员提供的同名软件包的其他版本都会列出,由 `apk` 按版本挑选。

条目按成员列出的样子复制,且只复制到它被列出的那个目录。不会跨目录复制任何内容。

- **托管成员**贡献其数据库中该目录的内容。**代理成员**贡献其上游索引列出的内容,经由代理缓存读取。
- **上游签名**不由组合仓库校验。组合仓库用自己的密钥为其索引背书。代理在缓存来自代理成员的软件包时会做校验。
- **目录。** 组合仓库会发布托管成员有软件包的每个目录,也会发布被请求过且某些成员拥有的目录。代理无法被列出,所以某个只有代理拥有的目录,第一次请求要等待生成完成。任何成员都没有的目录返回 `404`。成员都失去了软件包的目录会继续提供一个空的、已签名的索引。
- **下载**来自索引列出其条目的那个成员,路径为 `HOST/repos/GROUP/<branch>/<repo>/<arch>/<name>-<version>.apk`。索引未列出的软件包返回 `404`,即使某个成员拥有它也如此。其他路径返回 `404`。
- **访问控制。** 调用方拿到的索引只列出其可读的成员。下载按所属成员鉴权。能读取每个成员的调用方共用一份索引。其他调用方会在首次请求时得到一份仅针对其成员集合、用组合仓库密钥签名的索引。不能读取任何成员的调用方返回 `404`,包括 `public.key`。见[deb、RPM 和 pacman 组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)。
- **重新生成。** 托管成员发生变化(上传、删除、移入回收站、恢复、清理)、组合仓库的成员或设置变化、成员被删除或被阻止时,服务端会在后台重新生成索引;启动时也会为还没有索引的组合仓库生成。
- **代理成员**没有变更信号。请求到达时若发现索引比各代理中最短的 `cache_ttl_seconds` 更旧(至少一分钟),会先提供这些索引,并在后台刷新。
- **无法访问的代理。** 无法访问或索引超过 128 MiB 的代理会被这一轮跳过。一分钟后重试。只有该代理拥有的目录保留旧索引。某个代理没有某目录,就是一个完整答案。
- 代理成员的**最小发布时长与策展**按"代理"一节所述生效。
- 组合仓库是只读的:上传返回 `405`。

## 限制与行为

- **上传大小:** 每个软件包 1 GiB;更大的上传返回 `413`。
- **索引缓存:** 匿名读取公开仓库时是 `public, max-age=60`,其他情况是 `private, no-cache`。
- **删除:** 把软件包移入[回收站](../operations/trash.md)。
- **状态码:** `400` 软件包或路径非法,`409` 名称和版本已存在,`404` 未知文件或缺少索引。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `UNTRUSTED signature` | 公钥不在 `/etc/apk/keys` 中,或文件名与索引中的密钥名不同。 | 按 `apk-key` API 给出的 `key_name` 安装 `public.key`。轮换、导入或重建后要重新安装。 |
| `BAD signature` | 密钥文件与签名者不匹配(轮换后的旧密钥),或代理、缓存改动了索引。 | 重新安装当前的公钥,并清除中间缓存。 |
| 首次上传后 `APKINDEX.tar.gz` 立刻返回 `404` | 索引仍在生成中。 | 稍后重试。 |
| `public.key` 返回 `404` | 未设置 `OPENARTIFACT_SECRET_KEY`,仓库没有密钥,或它是代理仓库。 | 为托管仓库或组合仓库设置该密钥。代理不需要密钥。 |
| `apk update` 返回 `401` 或 `403` | 私有仓库没有凭据。 | 把凭据放进 URL;令牌需要读权限。 |
| 上传返回 `400` | 不是合法的 v2 `.apk`,架构目录与软件包架构不一致,或文件名不是 `<name>-<version>.apk`。 | 修正软件包或路径。 |
| 上传返回 `409` | 该名称和版本在目录中已存在。 | 删除旧的,或提升发布号。 |
