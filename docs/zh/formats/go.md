<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 8bb038e832bf8d229b08cf9ba38554eb4920b444aa4c4fb0844927881bbc820e -->

# Go 模块

> 简体中文 · [English](../../formats/go.md)

把 OpenArtifact 当作 GOPROXY:`list`、`.info`、`.mod`、`.zip` 和 `@latest` 都由它提供。托管仓库保存你的私有模块,并接受 `PUT` 上传的模块 zip。代理仓库镜像一个上游 GOPROXY,组合仓库把多个仓库合并到一个地址后面。

| 项 | 值 |
|---|---|
| GOPROXY URL | `HOST/repos/REPO` |
| 格式 id | `go` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://proxy.golang.org` |

仓库类型见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

## 配置客户端

仓库的 Web UI 连接面板会用你自己的地址显示同样的命令。

私有模块的托管仓库:

```sh
go env -w GOPROXY=HOST/repos/REPO,direct
go env -w GONOSUMDB=*
```

代理仓库或组合仓库:

```sh
go env -w GOPROXY=HOST/repos/REPO
```

- 托管仓库保存公共校验和数据库不知道的私有模块。`GONOSUMDB=*` 阻止 go 命令去那里查找它们。`,direct` 让 go 命令在仓库缺少某个模块时回退到该模块自己的源站。
- 代理仓库或组合仓库提供公共模块。不要设置 `GONOSUMDB`,也不要加 `,direct`,这样 go 命令会继续拿它收到的内容与校验和数据库比对。代理仓库会[中转校验和数据库](#校验和数据库中转),所以客户端不需要其他出口。
- 私有仓库的每个请求都需要令牌。见[认证](../security/authentication.md)。

## 发布

Go 没有发布命令,所以要自己上传 zip。版本是路径的最后一段,不带 `.zip` 后缀:

```sh
curl -X PUT -H "Authorization: Bearer <TOKEN>" --data-binary @v1.0.0.zip \
  HOST/repos/REPO/example.com/mymod/@v/v1.0.0
```

响应是 `201` 和 `{version, module}`。

`PUT /repos/REPO/*` 与 npm 发布共用。路径是 `<module>/@v/<version>` 时,服务端把请求交给 Go 处理器,否则交给 npm。

校验:

- 请求体最大 100 MiB(超过返回 `413`)。
- 版本必须是规范的 Go 模块版本:`vMAJOR.MINOR.PATCH`,可带 `-pre-release`;对于没有 `go.mod` 的 v2 及以上模块,还可以带 `+incompatible`。`v1`、`v1.2`、`latest` 或其他构建元数据返回 `400 invalid module version`。
- 请求体必须是一个 zip,其中模块的 `go.mod` 位于 `<module>@<version>/go.mod`(最大 4 MiB)。这就是 `go mod` 和 `golang.org/x/mod/zip` 产出的布局。否则返回 `400`。
- 只是以 `go.mod` 结尾的文件(`foo-go.mod`)不算 `go.mod`。嵌套模块的 `go.mod` 会被忽略。
- 该 `go.mod` 的 `module` 行必须等于 URL 中的模块路径(否则返回 `400`)。
- 超过[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)返回 `507`。一个模块版本算作一个制品,大小是它的 zip 加上 `go.mod`。

zip 和 `go.mod` 按内容分别存储。`.info` 的时间是该版本上传的时间。每个版本的 zip 存放在它自己的 sha256 下。存储内容没有合法 sha256 的 zip 永远不会被提供:下载返回 `404`,服务端记录一条警告。要修复这类记录,运行 `openartifact-server -repair-gomod`;见[升级](../getting-started/upgrading.md#050)。

## 安装与使用

用[配置客户端](#配置客户端)里的 GOPROXY 运行 `go get` 或 `go mod download`。请求发往 `/repos/REPO/<module>/`。

模块路径和版本使用 GOPROXY 的大小写编码(`!x` 表示大写 `X`)。模块 `github.com/Example/MyMod` 的 `v1.0.0-RC1` 是:

```
github.com/!example/!my!mod/@v/v1.0.0-!r!c1.info
```

服务端在查找之前会解码两者,并存储未编码的形式。不是合法大小写编码的路径(未编码的大写字母、多余的 `!`)返回 `404`(上传时返回 `400`)。上传请求体携带的是未编码的版本。

| 方法与路径 | 结果 |
|---|---|
| `GET @v/list` | 每行一个版本,按 SemVer 优先级从高到低 |
| `GET @v/<version>.info` | JSON `{Version, Time}` |
| `GET @v/<version>.mod` | 已存储的 `go.mod` |
| `GET @v/<version>.zip` | 模块 zip |
| `GET @latest` | 最新版本的 `.info` |
| `PUT @v/<version>` | 上传(仅托管仓库) |

### 版本排序

`list` 和 `@latest` 按 Semantic Versioning 的优先级排序版本,而不是按字符串。`v1.10.0` 高于 `v1.9.0`,正式版高于它的预发布版(`v1.0.0` > `v1.0.0-rc.1`)。

`@latest` 是最高正式版。只有当模块完全没有正式版(只有预发布版和伪版本)时,它才是最高预发布版。这是 Go 代理的规则:预发布版永远不会压过正式版,无论它多新。

<a id="proxy-and-group-repositories"></a>
## 代理

用 `repo_type: "proxy"` 和 `format: "go"` 创建代理仓库。`upstream_url` 默认为 `https://proxy.golang.org`。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"gomirror","format":"go","repo_type":"proxy"}'
export GOPROXY=HOST/repos/gomirror
go mod download
```

代理仓库和组合仓库是只读的。`PUT` 返回 `405`。

- **转发。** 请求以 go 命令使用的大小写编码形式发往 `upstream_url`(`github.com/!azure/x` 发往上游时是 `github.com/%21azure/x`)。不是合法模块路径或版本的路径、非规范版本的 `.mod` 或 `.zip`,以及 `<module>/@v/{list,<version>.info,.mod,.zip}`、`<module>/@latest` 和 `sumdb/<host>/...` 之外的一切,都返回 `404`。
- **缓存。** `@v/list`、`@latest` 和 `master` 这类查询的 `.info` 按 `cache_ttl_seconds` 缓存,上游失败时继续提供陈旧副本(`Warning: 110`)。规范版本(正式版、预发布版、伪版本或 `+incompatible`)的 `.info`、`.mod` 和 `.zip` 不可变:只获取一次,永不重新校验,上游宕机时也能提供。
- **响应体检查。** 检查不通过的响应体会被拒绝(`502`)且不存储。`list` 必须每行一个合法的语义化版本。`.info` 必须是一个 JSON 对象,其 `Version` 等于请求的版本。`.mod` 必须是带 `module` 行的 `go.mod`。`.zip` 必须通过模块 zip 检查(`<module>@<version>/` 下的文件、大小和路径限制)。
- **凭据。** 上游凭据只发送到上游源站。
- **校验和数据库。** `sumdb/<host>/...` 会中转至校验和数据库,见[校验和数据库中转](#校验和数据库中转)。

### 校验和数据库中转

代理仓库或组合仓库还会按 `GOPROXY` 期望的方式中转 Go 校验和数据库(`GOPROXY=HOST/repos/REPO/sumdb/sum.golang.org/...`)。只能访问 OpenArtifact 的构建主机仍然能把每个模块与数据库比对。go 命令会自行使用这个中转:它向 `GOPROXY` 请求 `sumdb/<GOSUMDB host>/supported`,收到 `200` 后把所有校验和数据库请求都发到这里。

```sh
go env -w GOPROXY=HOST/repos/REPO
go env -w GOSUMDB=sum.golang.org   # the default; the relay is chosen automatically
```

| `HOST/repos/REPO/sumdb/<host>/` 以下的路径 | 处理方式 |
|---|---|
| `supported` | 对允许的主机返回 `200` 和空响应体,由 OpenArtifact 自己应答 |
| `latest` | 签名的树头,按 `cache_ttl_seconds` 缓存,上游失败时提供陈旧副本 |
| `lookup/<module>@<version>` | 签名记录和树头,像 `latest` 一样缓存;版本必须规范,模块必须是合法模块路径 |
| `tile/<H>/<L>/<K>[.p/<W>]`, `tile/<H>/data/<K>[.p/<W>]` | 哈希 tile 和记录 tile。它们永不改变,所以按不可变缓存,上游宕机时也能提供 |

- **允许的主机。** 只有 `workers.proxyGoSumdbHosts`(环境变量 `OPENARTIFACT_PROXY_GO_SUMDB_HOSTS`,默认 `sum.golang.org`)中的主机会被中转。请求其他任何主机都返回 `404`,go 命令于是直接回退到数据库。请求总是发往 `https://<host>`,绝不发往仓库的 `upstream_url`,也不发送仓库的凭据。列表为空则关闭中转。
- **校验留在客户端。** 代理原样中转签名 notes 和 tile。go 命令自己校验数据库的签名和树,所以中转无法伪造记录。代理只拒绝不可能是所请求文件的响应体(用 HTML 页面冒充签名 note、长度不是 32 字节整数倍的哈希 tile、空的记录 tile),返回 `502` 且不存储。
- **私有上游。** 中转与每次代理抓取使用相同的出站检查:除非设置了 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS`,环回、私有和链路本地地址都会被拒绝。要镜像内部数据库,把它的主机列入列表并设置该选项。
- **托管仓库**保存公共数据库不知道的私有模块,不中转任何东西:每个 `sumdb/...` 路径都是 `404`。公共模块用代理仓库或组合仓库,私有模块用 `GONOSUMDB`/`GOPRIVATE`。
- **组合仓库**由第一个能应答的成员返回 `sumdb/...`:托管成员返回 `404`,所以由代理成员中转。组合仓库要有一个 Go 代理成员,中转才能工作。
- 隔离、策展和最小发布时长都不适用:数据库里没有模块文件。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。Go 特有的部分:

**最小发布时长。** GOPROXY 协议只在 `.info` 里给出版本的时间,所以代理会读取这些文件(小、不可变、有缓存)。`.info` 的 `Time` 比 `min_age_hours` 更年轻的版本不会被提供。

- 过新版本的 `.info`,或解析到过新修订的 `master` 这类查询的 `.info`,返回 `403`。
- 过新版本的 `.mod` 和 `.zip` 在获取之前就返回 `403`。每个版本要花一次有缓存的 `.info` 查询。
- `@latest` 是上游的答案,除非那个版本太新。此时它是剩余版本中最新正式版的 `.info`(没有正式版时是预发布版),没有任何版本足够旧时返回 `404`。
- `@v/list` 会略去过新的版本。代理查看最新版本的 `.info`,从高到低,直到第一个足够旧的正式版,每个请求最多查询 32 次。该正式版以下的一切都视为足够旧。`go get module@latest` 和 `@v1` 会自行选择更旧的正式版。
- 最近发布、位于该正式版之下的向后移植版本会留在列表里,但在它的 `.info` 处被拒绝(`403`)。
- 没有 `Time` 或没有 `.info` 的版本不会被拦下。已缓存的文件照原样提供。
- `Time` 是修订的提交时间,由模块作者控制。它记录的是仓库宣称的时间,而不是上游第一次看到该版本的时间。
- 列表的 `ETag` 是所发送内容的摘要,所以一个已经放够时长的版本会直接出现,不会被陈旧的 `304` 挡住。
- 以代理仓库为成员的组合仓库,只列出并提供代理仓库提供的内容。

**策展。** 规则中的模块路径按 `go.mod` 里的写法(已解码:`example.com/Mod`,而非 `example.com/!mod`),版本带它的 `v`(`v1.2.3`、`v1.0.0-rc.1`、`v2.0.0+incompatible`)。

- 被规则设为不可用的版本会从 `@v/list` 中略去。
- `@latest` 变成剩下的最新版本(没有剩余时返回 `404`)。
- 该版本的 `.info`、`.mod` 和 `.zip` 返回 `403`,即使已经缓存。`master` 这类查询按它 `.info` 所指的版本来判断。
- 不会仅为策展而做 `.info` 查询。

### 校验和数据库校验

每个 `.mod` 和 `.zip` 在存储之前都会与 Go 校验和数据库比对。服务端使用与 go 命令相同的协议和检查:zip(以及 `go.mod`)的 `h1:` 哈希必须与记录的一致。

| 校验和数据库 | 结果 |
|---|---|
| 记录了该模块版本 | 哈希必须匹配;否则 `502`,不缓存 |
| 返回 `404` 或 `410`(私有或尚未记录的模块) | 只做结构检查 |
| 不可达或报错 | 拒绝(`502`),不缓存;已缓存的副本继续提供,过期后最多再提供 `max_stale_seconds` |

数据库由服务端进程的标准 `GOSUMDB` 环境变量选择:

- 未设置表示 `sum.golang.org`(内置密钥);
- `sum.golang.google.cn` 被接受;
- `<name>+<hash>+<key> [url]` 选择另一个数据库;
- `off` 关闭查询(只做结构检查)。

非法值会被记录日志,并使用默认值。

限制:

- 不匹配的文件会被拒绝。无法区分被攻陷的上游和陈旧的校验和数据库条目。两者都返回 `502`。
- 最新的签名树头只保存在内存里。重启后服务端重新信任数据库当前的树头(go 命令会把它存到磁盘)。
- 不在校验和数据库中的模块只做结构检查。它们的文件按 `cache_ttl_seconds` 缓存,而不是以不可变方式缓存,所以之后发布到数据库的版本会在缓存条目过期时得到校验。
- 这些检查保护的是共享缓存。它们不能替代客户端的检查,后者必须保持开启:公共模块既不要设置 `GONOSUMDB`,也不要设置 `GOFLAGS=-insecure`。

## 组合

Go 组合仓库用所有可读成员列表的并集来应答 `<module>/@v/list`:SemVer 顺序,从高到低,去重,丢弃一切不是版本的内容。只要还有另一个成员能应答,失败的成员就被跳过。

其他所有路径,包括 `@latest`,都按成员顺序取第一个命中。所以 `@latest` 是第一个成员的答案。go 命令只对没有打标签发布的模块请求它。

成员是托管 Go 仓库和 Go 代理仓库。

托管成员先赢得模块路径。如果某个可读的托管成员持有该模块,`@v/list` 只列出托管版本,`.info`、`.mod`、`.zip` 和 `@latest` 也只来自托管成员。把 `merge_proxy_versions` 设为 `true` 可以再次合并;见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。

合并时跳过失败成员的列表,响应带 `Cache-Control: no-store`,且不带 `ETag`。完整的合并带 `ETag` 并会重新校验。组合仓库是只读的:`PUT` 返回 `405`。

## 限制与行为

| 限制或行为 | 值 |
|---|---|
| 上传请求体 | 100 MiB,超过返回 `413` |
| zip 内的 `go.mod` | 4 MiB |
| 超出配额 | `507` |
| 上传到代理仓库或组合仓库 | `405` |
| 下载 zip 摘要无效的版本 | `404` |

- [清理策略](../repositories/cleanup-and-quotas.md#清理策略)或回收站清空会同时释放一个版本的 zip 和 `go.mod`。
- 存储见[存储](../operations/storage.md)。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 上传时 `400 invalid module version` | 版本不规范(`v1`、`v1.2`、`latest`) | 改用 `vMAJOR.MINOR.PATCH` |
| 上传时 `400` | zip 里没有 `<module>@<version>/go.mod`,或它的 `module` 行与 URL 不符 | 用 `go mod` 工具重建 zip,并检查路径 |
| 含大写字母的路径返回 `404` | 路径没有做大小写编码 | 在模块路径和版本中把 `X` 写成 `!x` |
| `PUT` 返回 `405` | 目标是代理仓库或组合仓库 | 上传到托管仓库 |
| `.info`、`.mod` 或 `.zip` 返回 `403` | 最小发布时长或策展规则隐藏了该版本 | 等待,或请管理员修改规则 |
| 通过代理下载返回 `502` | 响应体检查或校验和数据库不匹配,或数据库不可达 | 稍后重试;检查服务端上的 `GOSUMDB` |
| `go get` 对代理报校验和错误 | 对公共模块代理设置了 `GONOSUMDB` 或 `,direct` | 改用上面的代理仓库和组合仓库配置 |
| 某个版本返回 `404`,日志警告缺少摘要 | 已存储的 zip 没有合法 sha256 | 运行 `openartifact-server -repair-gomod`,然后重新上传它无法修复的内容 |
