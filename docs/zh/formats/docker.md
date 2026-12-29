<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 45bf8c80e8387bf8c05151d435fe1a834fbad6925e249438b745e3d23b8f25af -->

# Docker / OCI

> 简体中文 · [English](../../formats/docker.md)

用 `docker`、`podman` 和其他 OCI 客户端推送和拉取容器镜像与 OCI 制品。OpenArtifact 在主机根路径（`/v2/`）提供 OCI Distribution API。用托管仓库存放你自己的镜像，用代理仓库缓存一个上游仓库，用组合仓库把多个仓库放到一个名字后面。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/v2/` |
| 镜像引用 | `HOSTPORT/REPO[/image]:tag` |
| 格式 id | `docker` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游（代理） | `https://registry-1.docker.io`（Docker Hub） |

`HOSTPORT` 是不带协议的主机与端口，例如 `localhost:8080`。仓库类型见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

当服务端发布在路径前缀下(`BASE_URL=https://example.com/artifacts`)时,仓库 API 仍在 `https://example.com/v2/`,镜像名以前缀开头:`example.com/artifacts/REPO[/image]:tag`。见[发布在路径前缀下](../getting-started/installation.md#发布在路径前缀下)。

## 配置客户端

仓库的 Web UI 连接面板会用你自己的地址显示同样的命令。

```sh
echo "<TOKEN>" | docker login HOSTPORT -u <USERNAME> --password-stdin
docker tag my-image:latest HOSTPORT/REPO:latest
docker push HOSTPORT/REPO:latest
docker pull HOSTPORT/REPO:latest
```

- 用户名被忽略。密码就是令牌。账号密码不起作用：令牌错误时 `docker login` 会失败。
- 公开仓库无需登录：`docker pull HOSTPORT/REPO:latest` 匿名即可工作。
- Docker 把 `localhost` 之外的纯 HTTP 仓库视为不安全。请通过 TLS 提供 OpenArtifact，或把它列入守护进程配置的 `insecure-registries`。
- 镜像名必须小写，所以 Docker 仓库请用小写的名字。

## 认证

仓库采用 Docker 令牌认证流程，和 Docker Hub、Harbor 一样。docker、podman、containerd、skopeo、crane 和 `helm registry` 无需任何配置即可遵循它：

1. 客户端请求 `GET /v2/`。没有有效凭据时，应答是 `401`，并带 `WWW-Authenticate: Bearer realm="https://HOSTPORT/v2/token",service="openartifact"`。对私有仓库的请求会加上 `scope="repository:NAME:pull"`（写入时是 `pull,push`）。
2. 客户端向该 realm 请求令牌。它以 Basic 形式发送你的凭据（任意用户名，密码为[访问令牌或部署令牌](../security/authentication.md#api-令牌)），未登录时不发送。`GET /v2/token` 应答 `{"token", "access_token", "expires_in", "issued_at"}`。无法通过认证的凭据得到 `401`，所以令牌错误时 `docker login` 会失败。
3. 客户端改用 `Authorization: Bearer <token>` 重试。

令牌里不存它能做什么。它只记录你的身份是匿名客户端还是某个访问令牌的持有者，而每个请求都会重新按你的[权限](../security/rbac.md)做授权。吊销访问令牌或停用其用户会立即终止访问，而不是等到仓库令牌过期。

- 不带凭据时令牌是匿名的：它只能读取公开仓库（`public: true`，或 `ALLOW_ANONYMOUS_READ` 开放的任何仓库），别的都不行。私有仓库用 Bearer 质询应答 `401`，这正是促使客户端登录的原因。
- 仓库令牌有效期 10 分钟，用服务端的 HMAC 密钥签名（`AUTH_HMAC_KEY`，未设置时会生成并在各副本间共享）。客户端会自行获取新令牌。
- 仓库令牌只在 `/v2/` 下有效。它不是 `/api/` 或 `/repos/` 的凭据，也不能换来一个新令牌。
- 未经质询主动发送的凭据，无论是以 Basic 还是以访问令牌的 Bearer 形式，在 `/v2/` 上仍然可用：`curl -u user:TOKEN`，以及不遵循质询的 kaniko 和 CI 工具。
- 令牌服务只接受 `GET`。containerd 和 BuildKit 会先尝试 OAuth2 的 `POST`，它返回 `404`，然后它们改用 `GET`。`scope` 被接受但忽略。`service` 不是 `openartifact` 时返回 `400`。
- `GET /v2/_catalog` 需要已认证的客户端。匿名客户端得到 `401`，并带 `scope="registry:catalog:*"`。

realm 是客户端所用来源上的绝对 URL，设置了 [`BASE_URL`](../getting-started/installation.md#公共-url-与-base_url) 时则是它上面的绝对 URL。反向代理必须连同 `Host` 头把 `/v2/token` 转发过去，或转发来自受信任代理的 `X-Forwarded-Host` 与 `X-Forwarded-Proto`，并且不得对它要求自己的登录。

## 发布

按上面的例子用 `docker push` 推送。推送到代理仓库或组合仓库返回 `405 UNSUPPORTED`（`Allow: GET, HEAD`）。

`/v2/` 之后的第一个路径段是 OpenArtifact 仓库。其余部分是其中的镜像。

| 引用 | 仓库 | 镜像 |
|---|---|---|
| `HOSTPORT/REPO:latest` | `REPO` | 默认（空）镜像 |
| `HOSTPORT/REPO/app:1` | `REPO` | `app` |
| `HOSTPORT/REPO/org/team/app:1` | `REPO` | `org/team/app` |

- 镜像名遵循 distribution-spec 语法：小写字母数字，用 `.`、`_`、`__` 或 `-` 分隔，各组件之间用 `/`。否则应答 `400 NAME_INVALID`。未知仓库是 `404 NAME_UNKNOWN`。
- 名字里可以有一个叫 `manifests`、`blobs` 或 `tags` 的段。路径从右往左解析。

### 镜像作用域与权限

- 标签和 manifest 属于一个镜像。
- blob 每个仓库只存一份，但一个镜像只能看到被推送、挂载，或由它的某个 manifest 引用的 blob。
- 对另一个镜像摘要的 `GET`、`HEAD` 或 `DELETE` 返回 `404 BLOB_UNKNOWN`。引用了这种 blob 的 manifest 返回 `400 MANIFEST_BLOB_UNKNOWN`。
- 要复用另一个镜像的层，请再次推送相同的字节（服务端只存一份），或用 `from=<repo>/<other image>` 挂载它。挂载需要对源镜像有读取权限。
- 还没有任何 manifest 引用的 blob 对它所在仓库的每个镜像都可见，直到某个镜像认领它。
- 权限按仓库检查。资源路径以镜像开头（`org/team/app/manifests/1`），所以 [RBAC](../security/rbac.md) 的 `path_pattern` 可以把某项权限限制到一个镜像，包括其中的 blob。

### 推送行为

- **blob 上传。** 一次上传会话是 blob 存储里的一个不断增长的对象（位于 `uploads/` 下，永远不作为 blob 列出）。每次 `PATCH` 把它的字节追加进去，并在一步里记录新偏移、累积的 SHA-256 状态和数据库中的存储位置。任何副本都能接过会话的下一个请求，所以推送在轮询负载均衡后面也能工作，不需要共享卷。`PUT` 追加自己的请求体，然后用记录的状态校验摘要（不再重新读取已存储的数据），并让该对象成为 blob：S3 兼容存储上是一次服务端复制，Azure 上是一次块提交，文件系统上是一个硬链接。空闲超过 `workers.dockerUploadTtl`（默认 `24h`）的会话连同其数据一起被删除，包括 S3 上未完成的分片上传。为仓库已有的 blob 完成上传会以 `201` 成功。存储的对象始终是摘要被校验过的那一个。多个副本的情况见下一项。
- **会话属于一个镜像。** 上传会话绑定到启动它的仓库和镜像（`POST /v2/<repo>/<image>/blobs/uploads/`）。之后对它的每个请求（`GET`、`PATCH`、`PUT`、`DELETE`）都必须在其 URL 里使用同一个镜像；经由该仓库的另一个镜像，或另一个仓库，该会话就不存在：`404 BLOB_UPLOAD_UNKNOWN`，并且不会读取、延长、完成或取消它的任何内容。因此，知道一个会话 UUID 并不足以在另一个镜像下完成上传。在此绑定存在之前（迁移 017）由某个版本开启的会话没有记录镜像，也不会被重新绑定：对它的任何请求都答 `404 BLOB_UPLOAD_UNKNOWN`，客户端重新推送该层，空闲会话清扫会删掉它的行和数据。
- **多个副本。** 上传对象存放在每个副本共享的 blob 存储里，`oci` 存储后端除外，它无法存放。用 `oci` 时，上传保存在接走 `PATCH` 的那个副本上的 `workers.dockerUploadDir`（默认 `/tmp/openartifact/docker-uploads`）里：要么只跑一个副本，要么把该目录挂载到所有副本共享的卷上；此后 `PUT` 会把校验过的上传流式写入后端。一个请求会持有会话行上的短暂租约（运行期间续租），所以同一会话的请求绝不重叠：在另一个请求运行时到达的请求得到 `409 BLOB_UPLOAD_INVALID`，在同一副本上则等待它。偏移已不再是会话当前偏移的 `PATCH`（因为另一个请求先移动了它）也得到 `409`。
- **成本。** 分块推送让每一层只经网络传输一次：客户端的 `PATCH` 请求把它送到 blob 存储，完成 blob 是一次服务端复制或重命名。服务端在内存里只持有少量分块缓冲（最大 64 MiB），不是一整层，也不占本地磁盘，`oci` 除外。
- **manifest 推送。** manifest 按内容存储。应答是 `201`，带 `Location` 和 `Docker-Content-Digest`。按标签推送会在标签存在时移动它。默认媒体类型是 `application/vnd.docker.distribution.manifest.v2+json`。OCI 的 `subject` 会被记录并在 `Oci-Subject` 中回显。
- **挂载。** 当 blob 对目标镜像已经可用，或调用者可以读取源仓库且该 blob 未被隔离时，挂载成功。否则仓库会开启一次普通的上传会话。
- **限制。** manifest 请求体限制为 4 MiB（`413 SIZE_INVALID`）。每个被引用的配置和层 blob 都必须对该镜像可用。

| 上传或推送时的情况 | 应答 |
|---|---|
| `Content-Range` 未从当前偏移开始 | `416 RANGE_INVALID` |
| 同一会话的另一个 `PATCH` 先被接受（两个客户端，或一次重试与原请求竞争） | `409 BLOB_UPLOAD_INVALID`；失败的那个分块被丢弃 |
| 会话的数据已从 blob 存储中消失，或该会话由某个把分块存为独立对象的版本开启 | `404 BLOB_UPLOAD_UNKNOWN`；请重新开始推送 |
| 请求指名的镜像（或仓库）不是会话启动时的那个，或该会话早于镜像绑定 | `404 BLOB_UPLOAD_UNKNOWN`；会话不受影响 |
| 上传的摘要不匹配 | `400 DIGEST_INVALID`；该上传被丢弃 |
| `PUT` 在同一副本上完成同一会话时又来一个 `PATCH` | 等待，然后 `404 BLOB_UPLOAD_UNKNOWN` |
| `PUT` 在另一个副本上完成同一会话时又来一个 `PATCH` | `PUT` 持有会话期间 `PATCH` 得到 `409 BLOB_UPLOAD_INVALID`，之后得到 `404 BLOB_UPLOAD_UNKNOWN`；它的字节永远不会进入 `PUT` 校验过的那个 blob |
| 按摘要推送的 manifest 与其请求体的 SHA-256 不匹配 | `400 MANIFEST_INVALID` |
| 推送超出仓库配额 | `507`，带 OCI 的 `DENIED` 错误 |

推送会按仓库的[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)检查：blob 字节（层和配置，每个仓库各算一次）加上每个 manifest 一个制品。删除 manifest、删除 blob 和垃圾回收会把用量还回去。

<a id="endpoints"></a>
## 安装与使用

用 `docker pull HOSTPORT/REPO/image:tag` 拉取。端点有：

| 请求 | 行为 |
|---|---|
| `GET /v2/` | `200`，带 `Docker-Distribution-Api-Version: registry/2.0` |
| `GET /v2/_catalog` | 调用者可读取的镜像，用 `n` 和 `last` 分页 |
| `GET`， `HEAD`， `PUT`， `DELETE /v2/<name>/manifests/<ref>` | 按标签或摘要获取 manifest |
| `GET`， `HEAD`， `DELETE /v2/<name>/blobs/<digest>` | blob；带 `Range: bytes=<from>-<to>` 的 `GET` 应答 `206` 和 `Content-Range`（越过末尾返回 `416`），所以中断的拉取可以续传 |
| `POST /v2/<name>/blobs/uploads/` | 开始一次上传；`?mount=<digest>&from=<name>` 尝试跨仓库挂载 |
| `GET`， `PATCH`， `PUT`， `DELETE /v2/<name>/blobs/uploads/<uuid>` | 状态、分块、完成（`?digest=`）、取消 |
| `GET /v2/<name>/tags/list` | 该镜像的标签 |
| `GET /v2/<name>/referrers/<digest>` | `subject` 为该摘要的 manifest 的 OCI 索引，带 `artifactType` 和 `annotations` |

错误使用仓库的 JSON 形状 `{"errors":[{"code","message","detail"}]}`。不支持的方法返回 `405 UNSUPPORTED`，带 `Allow`。

### 标签列表

- `n` 是页大小（默认 100，最多 1000）。`last` 是上一页的最后一个标签。
- 还有更多标签时，会发送 `Link: <...>; rel="next"` 头。
- `n=0` 返回空列表。`n` 无效返回 `400 PAGINATION_NUMBER_INVALID`。
- 没有任何 manifest 的镜像返回 `404 NAME_UNKNOWN`。

### 目录

`GET /v2/_catalog` 返回 `{"repositories":["<repository>/<image>", ...]}`，按字节序排列。仓库的默认镜像只写作 `<repository>`。

- 分页与标签列表相同：`n`、`last`，以及还有更多名字时的 `Link: </v2/_catalog?last=...&n=...>; rel="next"` 头。
- 任何已认证的调用者都可以请求。列表只包含调用者可读取的镜像（对 `<image>/tags/list` 有读取权限），调用者一个都读不到时为空。目录永远不会泄露调用者拉取不到的名字。
- 匿名调用者的应答与 `GET /v2/` 相同：除非启用了匿名读取，否则返回 `401`。
- 托管仓库列出有存活 manifest 的镜像。manifest 全在回收站里的镜像会消失。
- 代理仓库列出它缓存过 manifest 的镜像。
- 组合仓库在调用者可以读取该组合仓库和持有该镜像的成员时，以组合仓库的名字列出其成员的镜像。仓库的默认镜像不会通过组合仓库列出。
- 被阻止和已删除的仓库不会列出。
- 服务端缺少目录接口时，应答 `501 UNSUPPORTED`。

### 引用者

带 `subject` 的签名、SBOM 和证明 manifest 通过 `referrers` 列出。代理会实时转发 `referrers`。

`GET /v2/<name>/referrers/<digest>?artifactType=<type>` 只保留该制品类型的引用者（manifest 的 `artifactType`，或它未声明时其配置的媒体类型）。经过过滤的响应带 `OCI-Filters-Applied: artifactType`；空列表是合法应答。

<a id="proxy-and-group-repositories"></a>
## 代理

Docker 代理从上游仓库拉取内容。它只在 `/v2/` 下提供，不在 `/repos/...` 下。代理是只读的。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"dockerhub","format":"docker","repo_type":"proxy"}'
docker pull HOSTPORT/dockerhub/library/alpine:3.20
docker pull HOSTPORT/dockerhub/alpine:3.20            # same image on Docker Hub
```

`upstream_url` 默认为 Docker Hub（`https://registry-1.docker.io`）。只用它的协议和主机。在 Docker Hub 上，像 `alpine` 这样单段的镜像会映射到 `library/alpine`。

### 上游认证

- 代理自己应答上游的 `WWW-Authenticate` 质询，支持 Bearer 和 Basic。
- 对 Bearer 质询，代理用被质询的 `scope` 向令牌服务请求令牌。它把 `upstream_username` 和 `upstream_password` 作为 Basic 凭据发送，或发送空以获得匿名令牌。
- 存储的凭据只会发往上游自身来源上的令牌 realm，或同一可注册域上的 `https` realm（Docker Hub 的 `auth.docker.io` 对应 `registry-1.docker.io`）。任何其他 realm 都会匿名请求，并记录一条警告。
- 令牌 realm 通过和 `upstream_url` 相同的上游地址检查。
- 令牌按镜像缓存在内存中，直到过期前不久。修改密码绝不会复用用旧密码签发的令牌。
- 要求令牌的非回环 registry 需要 `https` 的 `upstream_url`，即使代理没有凭据也是如此。代理绝不会通过明文 `http` 把令牌发往非回环地址，因为路径上的任何人都可以重放它。
- 对于以 Bearer 质询应答的非回环 `http://` registry，拉取任何未缓存的内容都返回 `502`，标签和 referrer 列表也会失败。
- 删除代理的凭据也无济于事，因为匿名令牌同样会被拒绝。不要求登录的明文 `http` registry 照常工作。见[上游地址与凭据](../repositories/hosted-proxy-group.md#上游地址与凭据)。

### 校验与缓存

- **校验。** 每个 manifest 和 blob 都会被下载，其 sha256 或 sha512 会在缓存或提供之前，对照请求的摘要和上游的 `Docker-Content-Digest` 检查。不匹配返回 `502 UNAVAILABLE`，且不缓存任何内容。blob 在发出第一个字节之前会完整下载并校验，所以首次拉取大型内容会延后开始。
- **按摘要寻址的内容。** 按摘要寻址的 manifest 和 blob 永不改变，所以永不重新校验。超过 `workers.proxyDockerDigestTtl`（默认 `720h`，环境变量 `OPENARTIFACT_PROXY_DOCKER_DIGEST_TTL`）未被拉取的条目会被代理缓存 worker 连同其 blob 一起淘汰。仍被某个标签条目或其他条目引用的 blob 会保留。下一次拉取会再次从上游获取被淘汰的内容。时间段后半段的拉取会续期该条目。`0` 关闭淘汰：此后条目一直保留，直到管理员清除或仓库被移除。
- **标签。** 标签在 `cache_ttl_seconds` 内从缓存提供。之后用 `HEAD` 重新校验，只在摘要变化时重新获取。标签可能比它指向的摘要条目活得更久。该摘要的下一次拉取会重新获取它。
- **上游故障。** 上游不可达、被限流（429）或返回 5xx 时，已过期的标签会在最长 `max_stale_seconds` 内继续提供陈旧副本（`Warning: 110`），之后返回 `502`。上游的 404 会按 `negative_cache_ttl_seconds` 缓存。认证之后上游返回的 401 或 403 会作为 `404` 报告且不缓存，因为 Docker Hub 对缺失的仓库返回 401。
- **Accept 头。** 客户端的 `Accept` 头被忽略。代理请求 OCI 和 Docker v2 的 manifest 与列表类型，并提供上游返回的内容。
- **存储。** 缓存内容是普通的代理缓存（见[代理仓库](../repositories/hosted-proxy-group.md#代理仓库)）。它会出现在软件包列表中，在 blob 存储里按 sha256 去重，并随仓库一起移除。
- **标签与引用者。** `tags/list` 和 `referrers` 实时转发，不缓存。

### 最小发布时长与策展

- **最小发布时长。** `min_age_hours` 对 Docker 代理没有作用：上游仓库不给任何标签标注日期。
- **策展。** 规则只对 manifest 生效。通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。
- 规则里的镜像名按仓库下方所写的形式（`library/alpine`），版本按客户端请求的标签或摘要（`3.20`、`sha256:...`）。请分别阻止标签和它的摘要。
- 被阻止的 manifest `GET` 或 `HEAD` 应答 `403 DENIED` 并带原因，即使它已缓存。
- 按摘要寻址的 blob 不设门禁，但客户端没有 manifest 就找不到它们。标签列表会被转发。

## 组合

Docker 组合仓库从第一个持有内容且可读取的成员提供 manifest 和 blob。它是只读的。

- `tags/list` 在可读取的成员之间合并：排序、去重，并用 `n` 和 `last` 分页。组合仓库会跟随成员的 `Link: rel="next"` 页面，直到列表完整。无法读到结尾的成员会让应答带上 `Cache-Control: no-store`。
- `HEAD` 的应答与 `GET` 相同，只是没有请求体。
- 托管成员优先赢得软件包名：当某个可读取的托管成员持有一个仓库路径时，该路径的 `tags/list`、manifest 和 blob 只来自托管成员。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。

## 独立主机名上的仓库

仓库也可以在它自己的主机名根路径上提供服务,这样 `team.example.com/app:1.0` 就表示某个仓库中的镜像 `app:1.0`。要让 Docker 守护进程把代理仓库用作镜像加速(registry mirror),就需要这样做,因为它只能指定主机。

在[配置](../getting-started/configuration.md#docker-注册表docker)中把主机名映射到仓库,然后重启服务器:

```yaml
docker:
  hostnames:
    dockerhub.artifacts.example.com: dockerhub   # a proxy of Docker Hub
    team.artifacts.example.com: team-images      # a hosted repository
```

或者 `OPENARTIFACT_DOCKER_HOSTNAMES=dockerhub.artifacts.example.com=dockerhub,team.artifacts.example.com=team-images`。

### 镜像加速(registry mirror)

```json
{
  "registry-mirrors": ["https://dockerhub.artifacts.example.com"]
}
```

把它写入 `/etc/docker/daemon.json`(并重启守护进程)后,`docker pull alpine` 由代理仓库提供。对于 podman 和 Buildah,写在 `/etc/containers/registries.conf` 中:

```toml
[[registry]]
location = "docker.io"

[[registry.mirror]]
location = "dockerhub.artifacts.example.com"
```

- Docker 只对 Docker Hub 镜像使用 `registry-mirrors`,并且不会把你的 `docker login` 凭据发给镜像加速端。代理仓库必须允许匿名读取。
- 无法使用镜像加速端的客户端会回退到 Docker Hub,并且不报错。请查看服务器日志,确认拉取请求确实到达了。

### 登录与推送

```sh
echo "<TOKEN>" | docker login team.artifacts.example.com -u <USERNAME> --password-stdin
docker push team.artifacts.example.com/app:1.0
docker pull team.artifacts.example.com/app:1.0
```

### DNS、TLS 与反向代理

- 每个主机名的 DNS 记录和覆盖它的 TLS 证书(每个名称一张,或使用通配符证书)由你提供。OpenArtifact 不负责签发。
- 反向代理必须转发客户端发送的 `Host` 头,或者用 `X-Forwarded-Host` 传递它,并且该代理要列在 `server.trustedProxies`(`OPENARTIFACT_TRUSTED_PROXIES`)中。来自其他来源的 `X-Forwarded-Host` 会被忽略。
- 令牌 realm 使用客户端访问的主机,而不是 `BASE_URL`。当 `BASE_URL` 是 `https`,或请求经由 TLS 到达,或受信任的代理如此声明时,它是 `https`。

### 这类主机上有何不同

- 每个镜像名都位于映射的仓库之内,即使它以另一个仓库的名称开头,跨仓库挂载的 `from=` 也一样。在这里无法通过 `/v2/` 访问任何其他仓库。
- [权限](../security/rbac.md)、令牌 scope、速率限制和审计与按路径发出的同一请求相同。
- 响应中的名称不带仓库名:Bearer 质询的 `scope`、`Location` 和 `Link` 头、标签列表的 `name`,以及只列出该仓库镜像的 catalog。
- 按路径以 `HOSTPORT/REPO:tag` 推送、仓库名之后没有其他名称的镜像,在映射主机上没有对应的名称。
- 只有 `/v2/` 有变化。Web UI、`/api/` 和 `/repos/` 在映射主机上与其他地方一样响应,路径形式 `HOSTPORT/REPO/image` 继续可用。
- 映射到不存在的仓库或非 docker 仓库的主机不提供任何镜像:请求的响应与按路径访问时相同(`401`、`403` 或 `404`)。服务器启动时会对此记录一条警告。

## 限制与行为

- **删除。** 删除一个标签只移除该标签。manifest 及其 blob 会保留，直到[垃圾回收](#垃圾回收)移除它们。按摘要删除一个 manifest 会删除该 manifest 和该镜像中指向它的每个标签，并在没有其他引用时释放 blob。删除一个 blob（`DELETE /v2/<name>/blobs/<digest>`）只把它从 URL 中的镜像移除：仓库的 blob 记录、配额和存储只有在仓库中没有其他镜像链接该 blob、且没有任何 manifest 引用它时才释放，所以与另一个镜像共享的层在那里仍能使用。被同一镜像的存活 manifest 引用的 blob 返回 `409 DENIED`：请先删除该 manifest。删除成功返回 `202`，删除标签和 manifest 也是如此。
- **回收站。** 用默认的[回收站](../operations/trash.md)保留期时，删除标签或 manifest 会改为把条目移入回收站。manifest 会带走它的标签，其 blob 在清除之前仍被视为被引用。客户端看到同样的 `202`，随后的拉取返回 `404`。恢复一个 manifest 已在回收站中的标签返回 `409 manifest_in_trash`：请改为恢复该 manifest。
- **不可变发布。** 在带 `immutable_releases` 的仓库中，每个标签都是一个发布。把标签移动到不同摘要、删除标签和删除 manifest 都返回 `409`，除非管理员传入 `?force=true`。重新推送相同的摘要不算变更。见[不可变发布](../operations/trash.md#不可变发布)。
- **隔离。** 对被隔离内容的 manifest 和 blob 读取会被拒绝。
- **内容类型。** `/v2/...` 响应带的 `sandbox` Content-Security-Policy 和 `Content-Disposition: attachment` 与 `/repos/...` 相同。manifest 或列表只在仓库 JSON 类型下发送（`application/vnd.*+json`、`+prettyjws`、`application/json`）。类型是其他值的 manifest（例如 `text/html`）由托管仓库以 `application/octet-stream` 发送。代理以它自己的 `mediaType` 里指明的类型发送，或按 Docker v2 的 manifest 类型。上游以其他类型应答的引用者，会以 `application/vnd.oci.image.index.v1+json` 发送。
- **回收站中镜像的 blob。** 只被仓库中已入回收站的 manifest 引用的层或配置 blob，在它留在回收站期间，对 `GET` 和 `HEAD /v2/<name>/blobs/<digest>` 返回 `404 BLOB_UNKNOWN`。它不作为挂载源提供。恢复引用它的 manifest 会让它再次可取。同时被存活 manifest 引用的 blob 会继续提供，还没有 manifest 引用的 blob（等待 manifest 的上传）也是如此。推送复用已入回收站的层的镜像可以正常工作：客户端重新上传该层，新 manifest 存在后它就能被提供。

## 垃圾回收

删除一个标签，或把新镜像推送到已有标签，会让旧的 manifest 变成无标签留在后面，只有它用到的层也留在存储中。仓库垃圾回收会回收它们：它删除超过宽限期的无标签 manifest，然后删除不再被任何内容引用的 blob。[清理策略](../repositories/cleanup-and-quotas.md)会移除旧标签，并在永久移除标签之后运行这次回收。下面的管理员 API 可以按需运行它。

**回收站。** [回收站](../operations/trash.md)中的 manifest 不会被回收，它们引用的层也不会。它们会留在存储中，直到 manifest 被清除或恢复。一旦清除 worker 移除了某个 manifest，它的层就可按常规规则回收。

**保留什么。** 只有在 manifest 超过宽限期（按最后推送或重新推送算）且以下条件都不成立时，它才会被删除：

- 同一镜像的某个标签指向它；
- 它是被保留的 index 或 manifest 列表的子项（多架构镜像会保留它的各平台 manifest）；
- 它是被保留 manifest 的 `subject`，或是被保留 subject 的引用者（签名、SBOM、证明）：这一对同生共死；
- 它只被某个[依赖标签](#签名证明与清理策略)（cosign 签名、证明或 SBOM）持有，且它的 subject 被保留；
- 它以之前某种方式直接或经多步间接关联到一个 manifest。

manifest 处理完之后，仓库的某个 blob 记录在没有任何剩余 manifest 引用它 **并且** 宽限期内没有客户端使用它时被删除。上传、重新推送、挂载或被 `HEAD` 探测都算使用过该 blob。只有当没有其他仓库或格式仍引用同一内容时，存储对象才会被移除。已上传但从未被 manifest 引用的层，例如某次中断的推送留下的，也会在超过宽限期后按同样方式回收。

**调度。** 后台 worker 每隔 `OPENARTIFACT_DOCKER_GC_INTERVAL`（默认 `1h`；`0` 禁用该调度）用 `OPENARTIFACT_DOCKER_GC_GRACE_PERIOD`（默认 `24h`）回收每个 Docker 仓库。见[配置](../getting-started/configuration.md#工作进程workers)。

**按需运行。** 全局管理员可以针对一个托管仓库运行它，并先预览：在 Web UI、CLI 或 API 中进行。

在 Web UI 中，打开仓库的**设置**标签页，找到**垃圾回收**。**预览**列出一次运行将删除的内容。预览之后出现**运行垃圾回收**，并要求确认。它使用配置的宽限期。如果仓库遵循 `quay.expires-after`，运行还会删除[已过期的镜像](#quay-镜像过期)，无论有无标签。

使用 [`oa` CLI](../integrations/cli.md#docker-垃圾回收)：

```sh
oa repo gc REPO --dry-run        # 将删除哪些内容
oa repo gc REPO                  # 删除前询问
oa repo gc REPO --grace 72h --yes
```

运行是同步的；即使客户端或代理放弃等待，它也会在服务器上继续。blob 数据要在 [`blobDeletion.grace`](../getting-started/configuration.md)（默认 24 小时）之后才从存储后端删除。

通过 API：

```sh
# what would be deleted, using the configured grace period
curl -X POST HOST/api/v1/repositories/REPO/registry-gc \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"dry_run":true}'

# delete now, ignoring the grace period
curl -X POST HOST/api/v1/repositories/REPO/registry-gc \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"grace_period_seconds":0}'
```

两个请求体字段都是可选的。空请求体是用配置的宽限期做一次真实运行。

| 请求字段 | 含义 |
|---|---|
| `dry_run` | 只报告会删除什么，不删除任何东西 |
| `grace_period_seconds` | `0` 表示没有宽限；负值和大于 `3153600000` 的值返回 `400` |

响应报告：

| 响应字段 | 含义 |
|---|---|
| `repository` | 仓库名 |
| `dry_run` | 这是否是一次预览 |
| `grace_period_seconds` | 使用的宽限期 |
| `manifests_deleted` | 移除的 manifest，包含已过期的那些 |
| `manifests_expired` | 因 [`quay.expires-after`](#quay-镜像过期)截止时间已过而移除的 manifest（仅限选择启用的仓库） |
| `blob_refs_deleted` | 此仓库被移除的 blob 记录 |
| `blobs_freed`， `bytes_freed` | 实际移除的存储对象；试运行时是忽略与其他仓库共享的上界 |
| `failures` | 失败并已记录的存储删除；后续的清理会重试它们 |
| `manifests_missing_body` | 请求体在存储中缺失的 manifest。它们的层未知，所以只要还有一个存在，就不会移除该仓库的任何 blob；服务端会用摘要逐条记录。删除这些 manifest 才能让垃圾回收再次释放 blob |
| `manifests_skipped` | 实际运行中已选中但没有删除的 manifest（预览不做此项检查，始终报告 0），因为它们在运行期间被再次推送或打上标签，或者与某个保留下来的 manifest（例如回收站中的）相关联。服务端会记录一条警告，下次运行会再次检查它们 |
| `manifests`， `blobs` | 涉及的条目，各最多 1000 条，达到上限时设置 `truncated` |

`409` 表示该仓库已有一个运行在进行中。`400` 表示该仓库不是 Docker 仓库。

**安全。**

- 同一仓库上的运行绝不重叠，跨副本也是如此。
- 每次删除在执行的瞬间都会重新检查条件（仍然足够旧、仍然无标签、仍然没有关联到被保留的 manifest）。一次推送要么对回收器完全可见，要么发生在它之后。
- 宽限期保护进行中的推送：层在引用它们的 manifest 之前上传，标签在 manifest 存储之后才设置。请把它设得比最慢的推送更长。
- 用 `grace_period_seconds: 0` 时，此刻正在进行的推送可能丢失层或它的 manifest。请在安静的仓库上使用它。

**后果。** 按摘要对无标签 manifest 的引用（`image@sha256:...`）在宽限期过后就不再解析。请按标签固定，或给任何必须保持可拉取的内容保留一个标签。

### 签名、证明与清理策略

Cosign 把签名、证明和 SBOM 存成以 subject 摘要命名的标签：`sha256-<hex>.sig`、`.att`、`.sbom`、`.src`，以及 referrers 标签方案的 `sha256-<hex>`。这些 **依赖标签** 本身不是镜像：

- [清理策略](../repositories/cleanup-and-quotas.md)从不给它们排名：它们不计入 `keep_last_n`，不被 `keep_since_days` 计龄，也不被 `name_pattern` 匹配。
- 只要它们的 subject 还在，它们就保留。当一次运行移除持有某个镜像的标签时，它的依赖标签随之移除（试运行会列出它们）；subject manifest 已不存在的依赖标签也一样。被另一个存活标签仍持有的镜像（直接持有，或经由列出它的 index 持有）会保留其签名。只被摘要引用过的镜像会保留其签名，直到仓库垃圾回收移除它。
- 仓库垃圾回收把只被依赖标签持有的 manifest 视为只在 subject 存在期间被持有：被回收的 subject 会带走它的签名 manifest 和标签，而 subject 已不存在的签名会被回收。依赖标签绝不会让它的 subject 存活。被发布捆绑包固定的 subject 会保留其签名。

<a id="quay-image-expiry"></a>
### Quay 镜像过期

Konflux 构建会推送一次性镜像，并把 `quay.expires-after` 设为 `90m`、`2d` 或 `1w` 这样的时长。启用了 `honour_quay_expiry` 的托管 Docker 仓库会在时间过后删除它们。该设置默认关闭，像其他任何[仓库设置](../integrations/api.md)一样设置（API、声明式配置、`oa repo update --honour-quay-expiry`，或 Web UI 里的仓库设置）。它只对托管 Docker 仓库被接受，不能与不可变发布一起使用。

- **在哪里读取。** 每次推送 manifest 时，仓库读取该 manifest 的 `quay.expires-after` 注解，对镜像 manifest 还读取它配置中同名的标签；更早的截止时间生效。截止时间是推送时间加时长（`\d+` 后跟 `s`、`m`、`h`、`d` 或 `w`）。无法解析或为零的值不会让任何内容过期。再次推送同一个 manifest 会重新开始倒计时。启用该设置不会回填此前推送的镜像。
- **删除什么。** 仓库垃圾回收 worker 在对该仓库的下一轮中，删除过期 manifest、指向它的每个标签（包括已入回收站的）、它的引用者、只被其依赖标签持有的 manifest，以及无人列出的过期 index 的子项。这忽略垃圾回收的宽限期。它留下的层要先等过通常的 blob 宽限期才会被移除。
- **保留什么。** 被[发布捆绑包](../repositories/release-bundles.md)固定的 manifest 永不删除，没有截止时间或截止时间更晚的 index 的子项，以及自身被固定的，也都不删除。
- **报告。** `registry-gc` 响应把它们计入 `manifests_expired`（它们也包含在 `manifests_deleted` 中），试运行会列出它们。
- **晋级。** 被晋级的镜像保留它的 `quay.expires-after` 标签和注解。目标仓库只在也启用了 `honour_quay_expiry` 时应用截止时间；否则副本永不过期。

## 晋级

[晋级一个发布捆绑包](../repositories/release-bundles.md#晋升捆绑包)会把一个 Docker 镜像以元数据行的形式复制到目标仓库，底层共用同一批 blob。

### 签名、证明与引用者

被晋级的镜像携带能验证它的内容，所以 `cosign verify` 和 `oras discover` 在目标仓库上也能工作：

- **引用者。** 该镜像中每个 `subject` 为被晋级 manifest 的存活 manifest。对镜像 index，还包括每个子 manifest 的引用者。
- **Cosign 标签。** 被晋级 manifest（以及 index 的每个子项）的 `sha256-<hex>.sig`、`.att`、`.sbom` 和 `.src` 标签、referrers 标签方案的标签 `sha256-<hex>`，连同它们指向的 manifest。
- **一层。** 不跟随依赖的依赖（签名的引用者）。
- **同样的规则。** 它们的 blob 经过与镜像本身相同的隔离、许可证、不可变性和配额检查，并计入晋级结果。目标仓库中已在另一个摘要上的 cosign 标签是冲突，和其他任何标签一样。
- **幂等。** 再次晋级，或晋级到一个已持有其中部分内容的目标，只复制缺失的部分。
- **过期。** manifest 字节和 `quay.expires-after` 标签永远不会被重写。为 manifest 记录的过期时间只在目标仓库启用了 `honour_quay_expiry` 时才复制；否则副本永不过期。

## 从镜像启动

为 bootc 或 `rpm-ostree` 构建的镜像是带 `ostree.*` 注解的普通 OCI 镜像。仓库不需要为它们做任何特别设置：把它们存进托管仓库，或代理一个持有它们的仓库。对私有仓库，给客户端与 `docker login` 相同的令牌（令牌作为密码）。生产环境请使用 HTTPS。

## 签名

仓库绝不因为签名而拒绝推送。签名制品（例如存为标签的 cosign 签名）像其他任何 manifest 一样存储，并在带 `subject` 时通过 `referrers` 列出。

托管仓库还可以对照你配置的密钥或 Fulcio 身份，索引并校验其镜像的 cosign 和 Tekton Chains 签名、SLSA 来源证明和 SBOM，并可以拒绝晋级没有已验证来源证明的镜像：见[镜像证明](../security/attestations.md)。

OpenArtifact 还可以自己把镜像的已签名 SBOM 和 VEX 作为引用者附加到它上面：见[附加到 OCI 镜像](../security/sbom.md#附加到镜像托管-docker-仓库)。GPG 签名只覆盖 Debian 和 RPM（[签名](../security/signing.md)）。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 拉取私有仓库时 `docker pull` 返回 `unauthorized: authentication required` | 未登录 | 用访问令牌 `docker login` |
| `docker login` 失败并报 `incorrect username or password` | 密码不是有效的访问令牌或部署令牌，或其所有者已停用 | 创建一个令牌；账号密码不起作用 |
| `docker login` 失败，在 `/v2/token` 处报连接错误或 `401` | 反向代理没有转发 `/v2/token`，或改写了主机 | 完整转发 `/v2/`，并带上公共 `Host` 或受信任的 `X-Forwarded-*`；设置 `BASE_URL` |
| `docker login` 或推送失败，报 HTTP/TLS 错误 | 纯 HTTP 仓库但不是 `localhost` | 通过 TLS 提供，或把它加入 `insecure-registries` |
| `400 NAME_INVALID` | 名字里有大写或非法字符 | 使用遵循上述语法的小写名字 |
| `404 NAME_UNKNOWN` | 第一个路径段不是 Docker 仓库 | 创建该仓库或修正名字 |
| 推送时 `400 MANIFEST_BLOB_UNKNOWN` | 被引用的层对此镜像不可见 | 重新推送该层，或从你有权读取的镜像挂载它 |
| 对另一个镜像也有的层返回 `404 BLOB_UNKNOWN` | blob 按镜像限定作用域 | 把该 blob 推送或挂载进此镜像 |
| 推送时 `405 UNSUPPORTED` | 目标是代理仓库或组合仓库 | 推送到托管仓库 |
| 通过代理拉取时 `403 DENIED` | 某条策展规则阻止了该标签或摘要 | 检查规则；请分别阻止和允许标签与摘要 |
| 通过代理拉取时 `502 UNAVAILABLE` | 摘要不匹配，或上游失败 | 重试；检查上游和 `upstream_url` |
| 代理非回环 `http://` registry 时，每次拉取未缓存的内容都是 `502 UNAVAILABLE` | registry 要求令牌，而代理不会通过明文 `http` 发送令牌 | 使用 `https` 的 `upstream_url` |
| 推送时 `507` | 仓库配额超出 | 释放空间或提高配额 |
| 移动或删除标签时 `409` | `immutable_releases` 已开启 | 使用新标签，或由管理员传入 `?force=true` |
| 旧的、无标签的 `image@sha256:...` 不再拉取 | 垃圾回收在宽限期之后移除了它 | 给必须保持可拉取的镜像保留一个标签 |
