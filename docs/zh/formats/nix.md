<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 4ba4312ae819408483d580851c363663ed0f435ddfa8a59045c0a3c0be50e3fc -->

# Nix

> 简体中文 · [English](../../formats/nix.md)

用 Nix 仓库作二进制缓存。托管仓库接受 `nix copy --to` 上传,Nix 从中替代安装,每个 `.narinfo` 都由仓库自己的 ed25519 密钥签名。代理仓库镜像上游缓存,组合仓库把两者结合起来。

| 项 | 值 |
|---|---|
| 仓库 URL(替代器) | `HOST/repos/REPO`(`/nix-cache-info`、`/<hash>.narinfo`、`/nar/<file>`) |
| 格式 id | `nix` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://cache.nixos.org` |
| 公钥 | `HOST/repos/REPO/public.key`(纯文本,`name:base64`;托管和组合仓库) |

一个组件就是一个 store 路径。它的名称是去掉哈希的 store 路径名(`hello-2.12`),它的版本是 32 个字符的 store 哈希。

## 创建仓库

创建格式为 `nix` 的仓库。在 Web UI 里选择 **Nix**。在 API 或 CLI 里使用 `format: nix`;见[仓库](../repositories/hosted-proxy-group.md)。签名密钥在首次使用时生成。先设置 `OPENARTIFACT_SECRET_KEY`;见[签名](#签名)。

## 配置客户端

把替代器和仓库的公钥加入 `/etc/nix/nix.conf`。Web UI 会在仓库页面上显示同样的片段。

```ini
# /etc/nix/nix.conf
extra-substituters = HOST/repos/REPO
extra-trusted-public-keys = openartifact-REPO-1:AbCd...=   # output of: curl -fsS HOST/repos/REPO/public.key
```

使用不带末尾斜杠的仓库 URL。

对私有仓库,Nix 从 netrc 文件读取令牌,用于下载和上传。用户名被忽略,令牌是密码。`machine` 是不带端口的主机名。

```sh
# /etc/nix/netrc
machine HOST login <USERNAME> password <TOKEN>
```

```ini
# /etc/nix/nix.conf
netrc-file = /etc/nix/netrc
```

对单条命令,无需编辑 `nix.conf`:

```sh
nix build --substituters HOST/repos/REPO --option require-sigs true \
  --option extra-trusted-public-keys "$(curl -fsS HOST/repos/REPO/public.key)" /nix/store/HASH-NAME
```

`require-sigs true` 让 Nix 拒绝任何 `.narinfo` 未被受信任密钥签名的路径。

## 发布

把 store 路径上传到托管仓库:

```sh
nix copy --to 'https://HOST/repos/REPO' /nix/store/HASH-NAME
```

你需要对 `REPO` 有写权限([RBAC](../security/rbac.md))。令牌来自上面的 netrc 文件。

Nix 读取 `/nix-cache-info`,请求 `/<hash>.narinfo`(`404` 表示缺失),用 `PUT /nar/<hash>.nar.xz` 上传 NAR,最后上传 `PUT /<hash>.narinfo`。

- **顺序要紧。** NAR 必须先于它的 narinfo 上传。先发的 narinfo 返回 `409`。
- **暂存。** NAR 在暂存区等待它的 narinfo 到达。清理工作进程移除始终没有等到 narinfo 的暂存 NAR。
- **不可变。** store 路径由它的 store 哈希标识。上传一个已存在且 `NarHash` 相同的路径会成功且不改动任何东西,所以反复运行 `nix copy` 是安全的。
- **冲突。** 相同 store 哈希但 `NarHash` 不同返回 `409 Conflict`。如果必须替换,先删除该路径,它会被移入[回收站](../operations/trash.md)(类型 `nix_path`)。

接受的 `nix copy` 选项:

| 选项 | 接受的值 |
|---|---|
| `compression` | `none`、`xz`(默认)、`zstd`、`bzip2`、`gzip`、`br` |
| `write-nar-listing` | 接受;`.ls` 清单被丢弃 |
| `index-debug-info` | 接受;调试文件被丢弃 |

NAR 按上传的样子存储和提供,`.narinfo` 指明扩展名。

## 安装与使用

替代只需要上面的客户端配置。Nix 读取 `/nix-cache-info`、某个 store 路径的 `.narinfo`,然后是它的 NAR。

- **检查路径。** `curl -I HOST/repos/REPO/HASH.narinfo` 在路径存在时返回 `200`。
- **下载按 store 路径计数。**
- **不支持范围。** 不支持 Range 请求。
- **共享 NAR。** 一个 NAR 在每个仓库只托管一次,无论多少路径共享它。

## 签名

<a id="key-management"></a>

每个仓库有自己的 ed25519 密钥(默认名 `openartifact-REPO-1`)。客户端放进 `trusted-public-keys` 的就是它的公钥部分:

```sh
curl -fsS HOST/repos/REPO/public.key
# openartifact-REPO-1:AbCd...=
```

私钥用 `OPENARTIFACT_SECRET_KEY` 加密,永不离开数据库。没有 `OPENARTIFACT_SECRET_KEY` 就没有仓库密钥:`public.key` 返回 `404`,密钥 API 返回 `409 secret_key_required`,`.narinfo` 文件只带上传者提供的 `Sig:` 行。

`.narinfo` 文件在提供时用当下当前的密钥签名。因此轮换或导入会一次性重新签名每个路径,每个客户端都必须把新公钥加入 `trusted-public-keys`。上传者提供的 `Sig:` 行,例如来自构建主机密钥的,会保留在仓库签名旁边。见[签名](../security/signing.md#nixnarinfo签名密钥)。

管理员在仓库的**设置**页面或通过 API 管理密钥。它需要全局 manage 权限,对托管和组合 nix 仓库都有效。代理仓库没有密钥。

| 调用 | 效果 |
|---|---|
| `GET /api/v1/repositories/REPO/nix-key` | 返回 `{key_name, public_key, created_at, updated_at}`,并在首次使用时生成密钥。私钥部分永不返回。 |
| 空请求体的 `POST /api/v1/repositories/REPO/nix-key` | 生成一把新密钥(轮换)。 |
| `{"private_key": "<name>:<base64>", "key_name": "..."}` 的 `POST /api/v1/repositories/REPO/nix-key` | 导入一把密钥。`key_name` 可选,用来重命名密钥。 |

要导入,用 `nix-store --generate-binary-cache-key NAME secret.key public.key` 生成密钥对,并把 `secret.key` 的内容作为 `private_key` 发送。它的形式是 `<name>:<base64>`。

## 代理

用 `repo_type: "proxy"` 创建代理仓库。默认 `upstream_url` 是 `https://cache.nixos.org`。它是上游二进制缓存的只读镜像。把 `extra-substituters` 指向 `HOST/repos/REPO`。

- **narinfo。** `/<hash>.narinfo` 按仓库 TTL 缓存并逐字节提供。上游的 `Sig:` 行透传,所以客户端信任的是上游的密钥,不是本服务端的密钥。对默认上游,那是 `cache.nixos.org-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY=`。
- **缓存什么。** 仅当 narinfo 能解析、它的 `StorePath` 哈希等于请求的哈希,且它的 `URL` 是干净的相对路径时才缓存。缺失的路径(`404`)会短暂缓存。上游错误不缓存。
- **`/nix-cache-info`。** 与其他元数据一样经过缓存。
- **NAR。** `/nar/...` 文件按不可变缓存。代理记录 narinfo 里的 `FileHash` 和 `FileSize`,仅在 NAR 的正文同时匹配两者时才存储它。不匹配会被拒绝且不缓存。
- **没有 narinfo 的 NAR。** 若一个 NAR 的 narinfo 从未通过代理抓取过,它会被拒绝,除非它的文件名是其自身内容的 nix32 SHA-256。
- **NAR 文件名。** 名字不必是文件哈希。`cache.nixos.org` 用 `NarHash` 命名 zstd NAR,以 narinfo 为准。
- **大小上限。** 元数据(narinfo、`nix-cache-info`、`.ls`)受代理元数据大小上限限制。大于代理请求体上限的 NAR 会被拒绝,所以非常大的 store 路径无法通过代理替代。请直接从上游抓取。
- **只读。** 上传返回 `405`。

### 最小发布时长与策展

两者都不适用于 Nix。API 接受 nix 代理仓库上的 `curation_mode` 和 `min_age_hours`,但它们没有效果:代理提供上游有的一切。它们能起作用的格式见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

## 组合

组合仓库(`repo_type: group`)在有序成员上提供只读二进制缓存,成员是托管和代理 nix 仓库。写入返回 `405`。

- **成员顺序。** 先问托管成员,每一类内部按稳定顺序。第一个拥有该文件的成员作答。成员的 `404` 被跳过。
- **成员失败。** 若某个成员失败且没有其他成员拥有该文件,组合仓库返回 `502 member repository error`。若没有成员失败且都没有该文件,它返回 `404`。
- **组合端点。** `/nix-cache-info` 和 `/public.key` 由组合仓库自己作答(`Priority: 30`,与托管仓库一样)。`/public.key` 是组合仓库自己的密钥,用 `GET` 和 `POST /api/v1/repositories/GROUP/nix-key` 管理,与托管仓库的调用相同。没有密钥时它返回 `404`。
- **签名托管路径。** 来自托管成员的 narinfo 会加上组合仓库自己的签名,放在成员的签名旁边。没有 `OPENARTIFACT_SECRET_KEY` 时按原样提供。
- **代理路径。** 来自代理成员的 narinfo 原样透传。组合仓库不为自己没有背书的内容签名,所以客户端必须为这些路径信任上游的密钥。
- **其他路径。** NAR 和其他路径来自第一个拥有它们的成员。对 narinfo 的 `HEAD` 可用。

客户端信任组合仓库的公钥,当组合仓库有代理成员时也信任上游的密钥:

```ini
extra-substituters = HOST/repos/GROUP
extra-trusted-public-keys = openartifact-GROUP-1:AbCd...= cache.nixos.org-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY=
```

## 限制与行为

- **NAR 大小。** 一个 NAR 最大 16 GiB。它被流式写入临时文件,同时校验哈希,并计入仓库[配额](../repositories/cleanup-and-quotas.md)。
- **校验。** NAR 按文件名里的 SHA-256 校验。narinfo 按它指名的 NAR 校验(`FileHash`、`FileSize`、`URL`)。
- **压缩的 narinfo。** narinfo 可用 `Content-Encoding` gzip、xz、zstd 或 bzip2 发送。
- **状态码。** 先于 NAR 的 narinfo 或不同的 `NarHash` 返回 `409`,密钥 API 返回 `409 secret_key_required`,没有签名密钥时 `public.key` 返回 `404`,对代理仓库或组合仓库写入返回 `405`,组合仓库有失败成员时返回 `502`。
- **删除。** 被删除的路径进入[回收站](../operations/trash.md)。

## 排错

| 现象 | 原因与修复 |
|---|---|
| `error: ... is not signed by any of the keys in trusted-public-keys` | 客户端缺少仓库密钥,或密钥已被轮换。重新运行 `curl -fsS HOST/repos/REPO/public.key` 并添加它。 |
| `nix copy --to` 或私有替代器上 `HTTP error 401` | netrc 不对。`machine` 必须是不带端口的主机名,密码是 API 令牌,且在 `nix.conf` 里设置了 `netrc-file`。 |
| 上传时 `HTTP error 403` | 令牌对 `REPO` 没有写权限。 |
| 上传时 `409 Conflict` | store 哈希已存在且 `NarHash` 不同,或 narinfo 先于它的 NAR 到达。删除该路径,或先上传 NAR。 |
| `nix-key` 返回 `409 secret_key_required` | 在服务端设置 `OPENARTIFACT_SECRET_KEY`。 |
| `public.key` 返回 `404` | 仓库没有签名密钥。设置 `OPENARTIFACT_SECRET_KEY` 并调用 `GET .../nix-key`。 |
| 组合仓库返回 `502 member repository error` | 某个成员失败且没有其他成员拥有该文件。检查失败成员的上游。 |
| 替代静默回退到构建 | 仓库不在 `substituters` 中,或路径不存在。检查 `curl -I HOST/repos/REPO/HASH.narinfo`。 |
