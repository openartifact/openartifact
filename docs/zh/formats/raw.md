<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 778d404c331fde77b269c570ab531bbe0abe2b876bde3360483b104af8e5cc39 -->

# Raw 文件

> 简体中文 · [English](../../formats/raw.md)

把 Raw 仓库当作按路径寻址的通用文件存储,任何文件类型都行。托管仓库存储你上传的内容,代理仓库按键路径从上游镜像文件,组合仓库提供第一个拥有该路径的成员。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/raw/REPO/<path>` |
| 格式 id | `raw` |
| 仓库类型 | 托管、代理、组合;见[托管、代理、组合](../repositories/hosted-proxy-group.md) |
| 默认上游(代理) | 无;必须提供 `upstream_url` 或 `upstream_urls` |

## 配置客户端

Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
curl -fO HOST/repos/raw/REPO/path/to/file.bin
curl -u <USERNAME>:<TOKEN> -T file.bin HOST/repos/raw/REPO/path/to/file.bin
```

使用 Basic 认证、把令牌作为密码,或者使用 `Authorization: Bearer <TOKEN>`。见[认证](../security/authentication.md)。

## 发布

把文件 `PUT` 到它的路径。响应是 `201` 和 JSON。

```sh
curl -fsS -u <USERNAME>:<TOKEN> -T file.bin HOST/repos/raw/REPO/path/to/file.bin
```

- 上限是 5 GiB;更大的请求体返回 `413`。服务端在接收时把请求体边算哈希边写入临时文件。
- 空路径返回 `400`。包含空段、`.` 或 `..` 段的路径(`a//b`、`a/./b`)、以斜杠结尾的路径(`dir/`)或包含反斜杠的路径也返回 `400`,因为这样的文件无法再次获取。
- [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)会被强制执行;超出配额返回 `507`。替换路径会释放旧内容。
- 内容类型取自请求的 `Content-Type`,否则从前 512 字节检测。
- `PUT` 到已存在的路径会替换它:同一条记录,新内容。替换掉的 blob 在不再被引用后删除。Raw 文件默认可变。
- 在带有 `immutable_releases` 的仓库中,每个 Raw 文件都是一个发布。替换或删除它会返回 `409`,除非管理员传入 `?force=true`。见[不可变发布](../operations/trash.md#不可变发布)。

### 预签名上传

托管 Raw 仓库可以接收大文件,而不必让字节流经服务端 API。调用 `POST /api/v1/repositories/{repo}/uploads` 获取预签名的 `PUT` URL,上传到该 URL,然后调用 `POST .../uploads/{id}/complete`。只有创建者或管理员可以完成,且完成是幂等的。服务端会把对象读回来,校验大小和 SHA-256,并像普通 `PUT` 一样记录该文件。

CLI 对此做了封装:

```sh
oa artifact upload --presigned REPO file.bin
```

最大 5 GiB 的文件在单个请求中上传。更大的文件(最大 5 TiB)使用分片上传,超过 5 GiB 时 CLI 会自动切换。

这需要能够暂存上传的存储后端。在其他任何后端上,服务端返回 `501` 和代码 `presign_unsupported`。后端、流程、错误、清理和配额例外见[预签名上传](../operations/storage.md#预签名上传)。Raw 下载也可以重定向;见[预签名 URL](../operations/storage.md#预签名-url)。

## 安装与使用

路径相对于 `HOST/repos/raw/REPO`。

| 方法与路径 | 结果 |
|---|---|
| `PUT /<path>` | 上传,返回 `201` 和 JSON |
| `GET /<path>` | 文件,带 `Content-Type`、`Content-Length`、`ETag`、`Last-Modified` 和 `X-Checksum-Sha256`;`Range` 和条件请求会被处理 |
| `HEAD /<path>` | 仅同样的响应头 |
| `GET /` 或 `GET /<prefix>/` | 该前缀下文件的 JSON 列表:`path`、`size`、`content_type`、`sha256`、`created_at`、`updated_at` |
| `DELETE /<path>` | 删除;文件进入[回收站](../operations/trash.md),之后 `GET` 返回 `404` |

保留期为 0 的仓库在删除时跳过回收站。

托管 Raw 的 `GET` 和 `HEAD` 发送强 `ETag`(文件 sha256 加引号)、`Last-Modified` 和 `Accept-Ranges: bytes`。`If-None-Match` 和 `If-Modified-Since` 返回 `304`,不带响应体。`Range`(一个或多个字节区间,也支持 `bytes=-N`)返回 `206` 和 `Content-Range`;区间落在文件之外返回 `416`;校验值不再匹配时,`If-Range` 回退到整个文件。因此 `curl -C -` 断点续传会继续,而不是重新开始。

## 代理

Raw 代理按键路径从 `upstream_url` 镜像文件。用 `"format":"raw","repo_type":"proxy"` 和 `upstream_url` 创建;有多个上游时用 `upstream_urls`。

- Raw 文件可变,所以不把任何内容当作不可变。每个文件按 `cache_ttl_seconds`(默认 1 小时)缓存,之后重新获取。
- 把 `retain_cached_files` 设为 `true` 则改为永久保留每个已缓存的文件。此后不再询问上游,上游删除它时也继续保留,并且永不淘汰。未声明长度的响应会被拒绝。见[保留文件](../repositories/hosted-proxy-group.md#保留文件)。
- Raw 代理对 `If-None-Match` 返回 `304`。
- 一个 raw 代理可以服务多个上游:用 `upstream_urls` 代替 `upstream_url`,并让每个路径以主机名开头。见[多个上游](../repositories/hosted-proxy-group.md#一个-raw-代理中的多个上游)。
- 继续提供陈旧副本、负缓存和上游地址的规则见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

### 最小发布时长与策展

两者都不适用于 Raw 代理。API 接受 `curation_mode` 和 `min_age_hours`,但它们不起作用,因为 Raw 上游不给版本标注日期,也没有可匹配的软件包名。支持这两项功能的格式见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

## 组合

Raw 组合仓库按成员顺序返回第一个拥有该路径的成员,托管或代理皆可。版本不合并,`merge_proxy_versions` 对 Raw 不起作用。其他格式上的该设置见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。

组合仓库的 URL 与托管仓库相同:`HOST/repos/raw/GROUP/<path>`。

## 限制与行为

- **上传大小。** 每次 `PUT` 最大 5 GiB;见[发布](#发布)。
- **配额。** 超出配额返回 `507`。删除会释放文件。
- **隔离。** 被[隔离](../security/scanning.md#上传后隔离)的文件在 `GET` 和 `HEAD` 时被拒绝。
- **回收站。** 删除会把文件移入[回收站](../operations/trash.md)。恢复之前一直返回 `404`。
- **浏览器安全。** 文件从应用源提供。每个 `/repos/...` 响应和每个 `/v2/...` 仓库响应都带 `Content-Security-Policy: sandbox; default-src 'none'; frame-ancestors 'none'`。对于仓库响应,清单和列表类型进一步限制为仓库 JSON 类型;见 [Docker](docker.md)。
- **内联显示。** 只有图片(png、jpeg、gif、webp、avif、bmp)、PDF、`text/plain` 和 `application/octet-stream` 内联显示。浏览器会主动渲染的任何类型(`text/html`、SVG、XML、XHTML、JavaScript、JSON,或无类型)都以 `Content-Disposition: attachment` 发送。

## 把 Raw 用作 OSTree 远程仓库

Raw 仓库可以以 `archive` 模式托管一个经典(非容器)[OSTree](https://ostreedev.github.io/ostree/) 仓库。它就是一棵通过 HTTP 提供的普通文件树。这一点已用 libostree 手工针对托管、代理和组合 Raw 仓库测试过。

```sh
ostree init --repo=repo --mode=archive
ostree commit --repo=repo -b os/x86_64/tiny --tree=dir=rootfs --gpg-sign=KEYID
ostree summary -u --repo=repo --gpg-sign=KEYID

# upload every file of the repository (not .lock) under one prefix
cd repo
for f in $(find . -type f ! -name .lock | sed 's#^\./##'); do
  curl -sS -u <USERNAME>:<TOKEN> -T "$f" HOST/repos/raw/REPO/ostree/"$f"
done

# on the client
ostree remote add --gpg-import=key.gpg oa HOST/repos/raw/REPO/ostree
ostree pull oa os/x86_64/tiny
```

每次提交后,上传 `summary`、`summary.sig`、`refs/heads/...` 和新的对象。

- 嵌套路径和 `HEAD` 可用,内容类型是 `application/octet-stream`。
- 会校验提交签名(`gpg-verify=true`,配合 `--gpg-import` 时的默认值)和 summary 签名(`gpg-verify-summary=true`,或使用 ed25519 密钥时的 `sign-verify-summary=true`)。用其他密钥拉取会失败。
- 私有仓库需要在远程 URL 中带凭据:`http://<USERNAME>:<TOKEN>@HOST/repos/raw/REPO/ostree`。没有凭据时,拉取会在 `summary.sig` 上以 `HTTP 401` 结束。
- `ostree pull` 不需要 `Range` 或条件请求。
- 对公开 OSTree 仓库做代理可用:`ostree remote refs`、`ostree pull --commit-metadata-only` 和 `--subpath` 都已针对 `https://dl.flathub.org/repo` 试过。
- 组合仓库提供第一个拥有该路径的成员,所以每个组合仓库只保留一个 OSTree 仓库。

代理会把每个文件(包括对象)按 `cache_ttl_seconds` 缓存。上游的新提交要在已缓存的 `summary` 和 `refs/heads/...` 过期后才可见。对于更新频繁的仓库,请用较短的 TTL,例如 60。

每个路径按各自的时钟过期。使用 `gpg-verify-summary=true` 时,如果拉取发生在 `summary` 已过期而 `summary.sig` 尚未过期之间,会以 `BAD signature` 失败,直到两者都刷新为止,最多一个 TTL。提交签名不受影响。

## 排错

| 现象 | 原因与修复 |
|---|---|
| 上传返回 `413` | 文件超过 5 GiB。改用[预签名分片上传](#预签名上传)。 |
| 上传返回 `507` | 仓库超出配额。释放空间或提高配额。 |
| `PUT` 或 `DELETE` 返回 `409` | 仓库有 `immutable_releases`。管理员可以传入 `?force=true`。 |
| 返回 `501` 和 `presign_unsupported` | 存储后端无法暂存预签名上传。改用普通 `PUT`,或见[预签名上传](../operations/storage.md#预签名上传)。 |
| 上传返回 `400` | 路径为空。 |
| 删除后返回 `404` | 文件在回收站中。请从[回收站](../operations/trash.md)恢复。 |
| `ostree pull` 中 `summary.sig` 返回 `HTTP 401` | 仓库是私有的。请在远程 URL 中带上凭据。 |
| 代理的 OSTree 拉取返回 `BAD signature` | `summary` 和 `summary.sig` 的过期时间不同。在一个 TTL 内重试,或调低 `cache_ttl_seconds`。 |
| `libostree` 在容器中等待数十秒 | 没有会话总线。设置 `DBUS_SESSION_BUS_ADDRESS=disabled:` 和 `GIO_USE_PROXY_RESOLVER=dummy`。与服务端无关。 |
