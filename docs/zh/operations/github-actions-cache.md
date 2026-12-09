<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 137ba34c315e0678dcf00134693bab4b3d89a85ad0b8fba37ec97667824b6b2a -->

# 用 GitHub Actions 缓存存放 CI blob

> 简体中文 · [English](../../operations/github-actions-cache.md)

把 `github-actions` 用于短生命周期的 OpenArtifact 服务端:它保留可写的作业本地存储,并通过
Actions Cache v2 共享公共依赖 blob。服务端直接说缓存协议,不需要 Node 缓存读取器,也不需要
兼容 S3 的存储适配器。

PostgreSQL 仍然存放仓库、软件包路径、标签和其他元数据。请分别准备仓库并单独恢复它们的元数据。
这个后端不发布也不恢复数据库,而且仅凭内容摘要无法发现软件包名。

## 配置读取作业

```yaml
storage:
  type: github-actions
  path: /tmp/openartifact-local
  options:
    publish: "false"
    prefix: openartifact-blob-v1
    maxBlobBytes: "1073741824"
    maxLocalBytes: "4294967296"
    concurrentJobs: "30"
    concurrentPublishers: "1"
```

同样的设置也可以用 `STORAGE_BACKEND`、`STORAGE_PATH` 和以逗号分隔的 `STORAGE_OPTIONS` 提供。
该目录必须只属于这个作业。上传和下载的暂存区共用它的文件系统,这样安装时才能把校验过的文件
链接到位。作业结束后删除该目录。

读取先尝试本地存储。远程命中会先校验再保存到本地;对同一摘要的并发请求共用这次填充。之后的
读取和区间读取使用本地副本。远程未命中、对象损坏、授权过期或服务不可用都算作本地未命中,由
常规的仓库代理重新抓取该软件包。新下载和元数据 worker 的产出即使 `publish` 为 false 也可以
写入本地。缓存中断期间本地健康状态保持健康。远程授权失败由单独的启动诊断报告。

每次远程读取都先向缓存服务发一次查找请求,再做一次签名下载。该服务没有可以一次查找多个键、
按前缀列出键,或一次请求返回多个条目的调用,而一个签名下载地址只覆盖一个条目,所以读取无法
批量进行。限流(HTTP 429)、服务端错误(5xx)、连接中断和超时最多重试两次,等待时间递增(会
遵循 `Retry-After`),之后这次读取才算失败,中途被切断的下载会重启一次。只有到那时,代理才
回退到上游仓库。

以这种方式失败的读取与未命中并不相同,服务端会区分二者:未命中就是普通的 "not found",只做
计数;缓存不可用会记录一条说明原因的警告(最多每 30 秒一条,并附上被压下的警告数量),并计入
`unavailable`,若本进程已用完查找预算则计入 `throttled`。见[监控缓存](#监控缓存)。回退行为
不变:两者仍然都会去上游仓库。若要让缓存不可用直接导致作业失败,请按下面所述禁止上游出流量。

`publish: "false"` 控制的是远程写入,**不是上游网络访问**。要严格离线 CI,请另外禁止上游
出流量。原本经 S3 适配器访问 GitHub 的内部 Docker 网络,必须改为有一条加入允许列表的路由通向
Actions 结果主机及其签名 blob 存储主机。例如,由主机管理的 CONNECT 代理可以放行这些目标而
拒绝软件包仓库;只在受信任的服务端设置 `HTTPS_PROXY`。不要放开无限制的出流量,并假定该存储
设置会强制离线模式。容器客户端也仍然需要它们常规的仓库端点配置。

## 提供作业凭据

把作业的 `ACTIONS_RESULTS_URL` 和运行时令牌传给受信任的服务端。这些是 runner 提供的凭据,
不是 `GITHUB_TOKEN`、PAT 或 OIDC 令牌。JavaScript action 会收到它们,普通 shell 步骤可能
收不到。

优先使用以仅属主可读方式挂载到服务端的文件,并把 `ACTIONS_RUNTIME_TOKEN_FILE` 设为它的路径。
它优先于 `ACTIONS_RUNTIME_TOKEN`;文件必须是普通文件,且用户组和其他人无访问权限。这样可以
避免通过容器的环境配置暴露令牌。能控制 Docker 守护进程的人仍然可以查看容器文件,所以绝不要
把这种控制权交给不受信任的软件包构建进程。不要记录令牌,不要把它们嵌入镜像,也不要作为制品
上传。
`publish: "false"` 是客户端策略,并不削减令牌的权限;作业与容器的边界必须保护这个运行时授权。

只有运维配置才能启用这个后端。数据库和管理 API 的存储后端无法使用服务端的运行时授权;显式的
`storage.endpoint` 覆盖会被拒绝。结果服务和签名对象传输要求 HTTPS。重定向会被拒绝,运行时
bearer 永远不会发往对象存储地址。令牌随作业过期。不支持 GitHub Enterprise Server 的旧版
缓存协议。

## 从受信任的作业发布

只在专门的发布者中设置 `publish: "true"`。每次 `Put` 都在本地落盘并排队等待发布,既不等待
GitHub,也不使用该请求的取消上下文。排队中的 blob 何时上传由你选择:

- `publishMode: "on-close"`(默认):作业期间写入只留在本地,服务端优雅关闭时再上传待发布的
  blob。嵌入方可以在工作结束时显式调用 `Flush(ctx)`。
- `publishMode: "immediate"`:每个校验过的 blob 一旦保存到本地,就在后台开始上传,使它在本次
  作业完成前就能被其他作业使用。每个 blob 无需额外的 GitHub Actions 步骤。

两种模式都要求 `publish: "true"`。只设置发布模式并不会启用远程写入。例如,受信任的作业可以
这样配置:

```yaml
storage:
  type: github-actions
  path: /tmp/openartifact-job-blobs
  options:
    publish: "true"
    publishMode: "immediate"
    flushTimeout: "5m"
```

在立即模式下,一个后台 worker 会在每个新 blob 保存到本地后立即上传,并每 30 秒重试一次失败的
blob。某个 blob 正等待重试期间到来的写入,不会触发更早的一次重试。一个 blob 每个作业最多失败
三次(首次上传加两次重试,约一分钟的中断);之后不再重试,关闭时也不重试,并被报告为未发布。
因关闭或被取消的 `Flush` 上下文而中断的尝试不计入。摘要不匹配和超大的对象立即停止重试,并
继续报告为失败。缓存失败、预留冲突或客户端断开后,本地字节仍然可用。

条目已被另一次上传预留的 blob(HTTP 409,或预留被拒)会被推迟而非判定失败:它保留自己的尝试
次数,并在下一个重试时点再次尝试,最多 20 次(约十分钟)。关闭时的 flush 也这样做,每轮之间
暂停 30 秒,直到窗口结束。这覆盖了 GitHub 尚未释放预留的、更早某次作业被中断的上传,以及并发
发布相同 blob 的作业。

服务端会自动启动和停止这个立即模式 worker。已有的本地 blob 在启动时排队,新的本地写入加入
同一个发布状态。关闭时会在 flush 窗口内尝试剩余符合条件的条目,若有仍未发布的会记录一条明确
的警告。已有的远程条目会先按摘要校验,之后才把发布报告为成功。当后续离线作业依赖这次预热时,
把不完整发布的警告当作预热失败。给发布者作业的目录里只应存放可以通过该仓库缓存共享的数据。

flush 窗口就是 `flushTimeout` 选项(形如 `10m` 的时长,取值 `1s` 到 `1h`,默认 `2m`)。
写入的节奏是每分钟 150 个请求,而一个 blob 要占两个(预留和终结),所以在
`concurrentPublishers` 为 1 时服务端每分钟最多上传约 75 个 blob(该值越大越少)。为达到这个
速率会同时跑四个上传;实测中一次只跑一个时约为每分钟 55 个。窗口大小要按一个作业可能留下的
blob 数来定,并给容器或 runner 至少同样长的停止超时(对 Docker 是 `stop_grace_period`)。
窗口决定哪些上传会开始。窗口结束时已经开始的上传最多可再跑 30 秒,这样缓存条目是完成状态而
不是停在已预留状态——否则下一个作业发布同一个键会被拒绝,直到 GitHub 放弃该预留。若仍有 blob
剩余,警告和 `ClosePublisher` 返回的错误会说明有多少未尝试、多少失败、多少在等待另一个上传的
预留,日志还会列出前面几个摘要。

嵌入该存储的 Go 调用方必须调用 `StartPublisher` 启用所选模式,并在作业结束时调用
`ClosePublisher(ctx)`。在 on-close 模式下启动调用是空操作;关闭时仍会 flush 它的队列。
`Publish(ctx, digest)` 确认单个条目;`Flush(ctx)` 尝试待处理的符合条件 blob,并在发布不完整
时返回错误。专门的发布者可以让该错误导致自己的作业失败。这些操作与软件包客户端的请求相互独立。

发布过程预留一个不可变条目,上传受大小限制的 Azure 块,然后终结该条目。临时的服务限流和服务端
错误会以有界等待重试。本运行时协议无法中止预留;若另一次上传尚未完成,请保留本地数据,稍后
重试发布。这个后端不提供围绕上游下载的分布式锁。

`concurrentJobs` 默认为 1。把它设为共享该仓库缓存的并发作业最大数,并在这些作业中保持一致。
每个进程可以按自己想要的快慢发出属于它那一份的每分钟 1,200 次查找请求(1,200 除以
`concurrentJobs`):一次同时索要几百个软件包的预热安装会以满并发进行,而任意 60 秒内发出的
请求不会超过自己那一份。份额用完后,若一次查找需要等待超过 5 秒就不发出,这次读取计入
`throttled`(一次回退到上游的未命中),所以预算耗尽永远不会拖住安装。
`concurrentPublishers` 单独划分每分钟 150 次写入请求,默认等于 `concurrentJobs`;当一个发布者
服务许多读取者时设为 1,当主作业各自独立发布时设为并发写入者的最大数。写入的间隔保持均匀;
创建和终结各占一个写入配额。被取消的等待会释放它们的速率预留。其他缓存使用者也会消耗仓库
限额。在大规模矩阵之前预热常用对象,可以避免重复的上游下载和发布争用。

读取作业通常应关闭发布:按 PR 划分的条目使用同一个仓库存储配额,可能挤掉共享的主分支条目。
GitHub 强制引用可见性;知道某个 PR 的键并不能让 main 恢复或晋级它。只发布适合所有符合条件的
缓存读取者的数据。

## 监控缓存

服务端导出以下指标(列在[指标参考](../../reference/metrics.md)中):

| 指标 | 含义 |
|---|---|
| `openartifact_github_cache_lookups_total{result}` | 本地存储无法回答的读取:`hit`、`miss`(无此条目)、`unavailable`(服务在重试后仍失败或拒绝)或 `throttled`(查找预算已用完) |
| `openartifact_github_cache_publications_total{result}` | 发布尝试:`success`、`failure` 或 `deferred`(条目已被另一次上传预留;不消耗尝试次数)。因关闭而中断的尝试不计入 |
| `openartifact_github_cache_request_retries_total` | 因限流(429)、服务端错误或连接丢失而重试的对缓存服务的请求;数值上升说明预算与其他作业共享 |
| `openartifact_github_cache_publications_pending` | 已排队等待缓存、尚未发布的本地 blob,包含失败的 |

一次预热安装如果出现大量 `unavailable` 或 `throttled` 读取,说明它在为缓存本应提供的上游
下载付出代价。关闭后待发布数不为零,说明 flush 窗口太短,或缓存拒绝了上传。

## 布局、限制与删除

每个远程键是 `<prefix>-<sha256>`。一个固定的、与后端相关的版本标识原始字节,与操作系统、
工作区路径和压缩工具无关。这些不是 `actions/cache` 的 tar 归档。既有适配器产生的归档必须重新
发布;这个后端不读取旧的归档格式。

单对象的远程上限默认 1 GiB(`maxBlobBytes`,最大 5 GiB)。`maxLocalBytes` 默认 4 GiB,计入
本地 blob 有效载荷加上正在进行的本地写入;元数据和可续传上传的临时文件是额外的开销。一次填充
占用一个有效载荷预留,发布时读取已有的本地文件,不再分配另一份副本。若预算耗尽,操作会显式
失败,未完成的暂存文件被删除。在 PostgreSQL 仍可能引用它们时,本地文件不会被静默淘汰。

删除会移除本地 blob,并在本次作业余下的时间里遮蔽它的远程条目。之后的一次本地 `Put` 可以
恢复它。删除不会抹掉 GitHub 的缓存条目。GitHub 的保留策略和缓存管理工具负责远程清理;若隔离
或下架要求抹掉已发布的字节,也需要那些工具。`List` 返回 `ErrListNotSupported`,因为运行时 API
无法枚举完整的远程存储。预签名下载被禁用,读取始终走校验路径。托管的软件包、备份或强制物理
删除请使用持久化的后端。

## 验证真实服务

native-cache 工作流先在一个作业中发布,再在第二个作业中用新令牌和空的本地存储恢复。它使用
一个大于单个上传块的固定夹具,所以重复运行不会累积随机的缓存条目。这个需显式启用的 Go 集成
测试也可以在 JavaScript action 的环境中运行:

```sh
OPENARTIFACT_TEST_GITHUB_CACHE=1 \
  go test -tags=integration ./internal/storage -run '^TestGitHubActionsLive$' -v
```

为分处两个作业的两种情况设置 `OPENARTIFACT_TEST_GITHUB_CACHE_MODE=publish` 或 `read`;两个
阶段在同一个作业时则不设置。没有任何运行时 API 调用会删除这个夹具。
