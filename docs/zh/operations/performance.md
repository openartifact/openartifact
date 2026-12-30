<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 651dcaae82e6c33bdc730dd3f7a520f86bd773d34c0656f7bd69eac8eac380c4 -->

# 性能

> 简体中文 · [English](../../operations/performance.md)

基准测试、负载测试与性能剖析工具,以及影响吞吐量的设置。

## 基准测试

分两层,都在仓库根目录下运行。

### Go 微基准测试

```sh
make bench    # go test -bench=. -benchmem -run=^$ ./...
```

运行每个 `Benchmark*` 函数并报告内存分配:包解析器(`pkg/maven`、`pkg/npm`)、元数据构建器(`internal/format/{deb,helm,maven,npm,pypi,rpm}`)、认证、RBAC 中间件、JSON 编码、搜索和 worker。可以用包路径缩小范围,例如 `go test -bench=. -benchmem -run='^$' ./internal/auth/`。

基准测试的二进制链接在 `GOTMPDIR` 下(Go 的默认值是 `/tmp`)。除非你已经导出过它,`make bench` 会把它设为 `$XDG_CACHE_HOME/openartifact-bench`(否则为 `~/.cache/openartifact-bench`);在一台 `/tmp` 较小或受限的机器上自己运行 `go test -bench` 时,先导出 `GOTMPDIR`,否则链接会失败并报 `link: cannot write /tmp/go-link-...: disk quota exceeded`。

### HTTP 负载场景

```sh
OA_URL=http://127.0.0.1:8080 OA_USER=admin OA_PASS=... OA_PID=<server pid> make bench-load
```

`make bench-load` 运行 [`bench/run.sh`](../../../bench/run.sh),它会:

1. 把 `bench/oabench` 构建到 `$OA_OUT`(默认 `bench-out/`);
2. 向实例灌一次种子数据(当 `$OA_OUT/state.json` 存在时跳过;删掉它可以重新灌)。灌种子是幂等的:它接受已存在的仓库和软件包;
3. 设置了 `PSQL` 时重置 `pg_stat_statements`;
4. 对所有场景运行 `oabench load`,每个场景打印一行,同时保存到 `$OA_OUT/result.txt` 和 `$OA_OUT/result.json`;
5. 设置了 `PSQL` 时,把 `pg_stat_statements` 里最耗时的 15 条语句打印到 `$OA_OUT/pg_stat_statements.txt`。

对着一个用完即弃的实例运行它。灌种子会写入上千个制品,并且总会尝试把 `OA_USER` 的密码从 `OA_PASS` 改成 `-new-pass` 的值,这正是首次登录强制改密所要求的。种子程序对 `-new-pass` 有一个固定默认值;想用自己的值就给 `oabench seed` 传 `-new-pass`。如果某次运行时 `OA_PASS` 被拒绝,种子程序会用那个密码重试。若不想动密码,直接用 `-token <TOKEN>` 运行 `oabench seed`。种子程序会创建一个名为 `bench-<unix time>` 的访问令牌并存到 `state.json`,所以不要把 `bench-out/` 纳入版本控制。

| 变量 | 默认值 | 含义 |
|---|---|---|
| `OA_URL` | 必填 | 服务端基础 URL |
| `OA_USER`, `OA_PASS` | 必填 | 用来登录并创建令牌的管理员账号 |
| `OA_PID` | 未设置 | 服务端 PID,用于采样 RSS 和 CPU(从 `/proc` 读取,因此仅限 Linux 且与服务端同主机) |
| `OA_DURATION` | `8s` | 每个场景的测量时长 |
| `OA_CONCURRENCY` | `32` | 每个场景的并发客户端数 |
| `OA_OUT` | `bench-out` | 输出目录 |
| `OA_ONLY` | 未设置 | 逗号分隔、不区分大小写的子串;只运行匹配的场景(例如 `OA_ONLY=npm,search`) |
| `PSQL` | 未设置 | 一条能连到服务端数据库的 `psql` 命令行,例如 `PSQL="psql -h ... -U ... db"`;用于启用 `pg_stat_statements` 抓取 |

#### 种子数据

`oabench seed` 创建仓库 `bench-deb`、`bench-docker`、`bench-maven`、`bench-npm` 和 `bench-rpm`,并填入 400 个 deb 包、3000 个 Maven 制品(jar 与 pom)和 1500 个 npm 包。它还会为元数据场景加入"热门"条目(一个有 200 个版本的 Maven 制品、一个有 100 个版本的 npm 包)、一个带单个 8 MB 层的 Docker 镜像和一个 10 MB 的 Maven jar。旗标:`-url`、`-user`、`-pass`、`-new-pass`、`-token`(复用令牌而不登录)、`-state`、`-deb`、`-maven`、`-npm`、`-rpm FILE`、`-workers`(默认 16)。

`run.sh` 不传 `-rpm`,所以 `bench-rpm` 保持为空,rpm 场景测量的是一个空仓库。要灌入 RPM,先自己运行 `oabench seed ... -rpm testdata/rpm/weakdeps.rpm`。

#### 场景

每个场景都以 1 秒不计入测量的预热开始:

| 分组 | 场景 |
|---|---|
| 下载 | Docker blob(8 MB)、Docker manifest、Maven jar(8 KB)、Maven jar(10 MB)、npm tarball |
| 元数据 | deb `Packages.gz`、deb `Release`、`maven-metadata.xml`(200 个版本)、npm packument(100 个版本)、精简版 npm packument、rpm `repomd.xml` |
| 条件元数据 | deb `Release`、`maven-metadata.xml`、npm packument、rpm `repomd.xml` 带 `If-None-Match` 发送(304 路径;没有 ETag 的服务端走普通 GET) |
| API | `GET /auth/me`、`GET /repositories`、Maven 和 npm 的软件包列表(`limit=100`) |
| 搜索 | `q=bench`、`q=art1` |
| 仪表盘 | 审计日志、系统信息、SPA `index.html` |
| 上传 | deb 上传、Maven `PUT`(10 MB)、npm 发布 |

繁重的场景会限制在 `OA_CONCURRENCY` 以下:8 MB Docker blob 和 10 MB jar 下载用 8 个客户端,10 MB 上传用 4 个。

#### 输出列

每个场景包括:并发数(`c`)、请求数(`n`)、错误率(HTTP 400 及以上或传输错误)、每秒请求数、p50、p95 和 p99 延迟(毫秒)、接收速率 MB/s、服务端 CPU 百分比、服务端 RSS 峰值(MB),以及每次请求的分配次数与字节数。JSON 文件另有最大延迟和 RSS 高水位。

- RSS 和 CPU 需要 `OA_PID`,并从 `/proc/<pid>` 采样;不设置它时显示为 0。
- 每次请求的分配次数是服务端 `/metrics` 里 `go_memstats_mallocs_total` 和 `go_memstats_alloc_bytes_total` 的变化量除以请求数。这两个指标是进程级的,所以不要对服务端做别的事。`run.sh` 不带令牌抓取 `/metrics`,因此启动服务端时要带 `METRICS_ALLOW_ANONYMOUS=true`;直接运行 `oabench load` 时,改用 `-metrics URL -metrics-token <METRICS_AUTH_TOKEN>`。见[监控](monitoring.md#指标)。指标不可达时显示 0 分配。
- 设置了 `PSQL` 时,必须加载 `pg_stat_statements`(`shared_preload_libraries = 'pg_stat_statements'`,然后在数据库中执行 `CREATE EXTENSION pg_stat_statements`)。
- 把 `OPENARTIFACT_RATE_LIMIT_RPS` 留在 `0`:负载生成器来自同一个客户端 IP,被限流的请求会被算作错误。

#### 环境陷阱

不要对着位于 rootless 容器端口转发之后的 Postgres 做基准测试:它会把大响应放大好几个数量级。请使用主机网络或原生安装。

### 直接运行 `oabench`

```sh
go build -o bench-out/oabench ./bench/oabench
bench-out/oabench seed -url HOST -user admin -pass '...' -state bench-out/state.json
bench-out/oabench load -state bench-out/state.json -duration 15s -concurrency 32 -pid <server pid> -only npm
```

`load` 的旗标:`-state`、`-duration`(10s)、`-concurrency`(32)、`-warmup`(1s)、`-only`、`-pid`、`-metrics`、`-metrics-token`、`-pprof`、`-pprof-token`、`-profile-dir`、`-json FILE`、`-label`(保存在 JSON 里)。

## 性能剖析

打开剖析器启动服务端(默认关闭;它会消耗 CPU 并暴露内部信息):

```sh
OPENARTIFACT_PPROF_ENABLED=true     # or server.pprofEnabled: true
```

剖析数据在 `/api/v1/admin/pprof/` 下提供(`profile`、`heap`、`allocs`、`mutex`、`block`、`goroutine`、`trace`、`cmdline`、`symbol`)。该路由需要管理员令牌:部署令牌和匿名调用者会被拒绝。`worker` 进程没有带认证的 API,因此它在 `/debug/pprof/` 下提供同样的剖析数据。该路由需要 `/metrics` 的 bearer 令牌,在设置 `METRICS_AUTH_TOKEN` 之前一律返回 `401`。

启用期间,mutex 剖析每 100 次争用事件采样 1 次,block 剖析采样 100 µs 及以上的阻塞事件;服务端启动时会记录一条警告。诊断完就把它关掉。

```sh
curl -H "Authorization: Bearer <TOKEN>" -o cpu.pb.gz "HOST/api/v1/admin/pprof/profile?seconds=30"
go tool pprof -http=: cpu.pb.gz
```

要为每个负载场景抓取剖析数据:

```sh
bench-out/oabench load -state bench-out/state.json \
  -pprof HOST/api/v1/admin/pprof -pprof-token <TOKEN> -profile-dir profiles
```

对每个场景,它会把 `<scenario>.{cpu,heap,allocs,mutex,block,goroutine}.pb.gz` 写入 `profiles/`。CPU 剖析覆盖测量窗口减去一秒;其余的是紧接其后抓取。`-pprof` 和 `-profile-dir` 都是必填的。用 `go tool pprof -http=: profiles/<file>.pb.gz` 打开某个文件。

## 调优

| 设置 | 环境变量 | YAML 键 | 默认值 |
|---|---|---|---|
| 最大打开的数据库连接数 | `DB_MAX_OPEN_CONNS` | `database.maxOpenConns` | 25 |
| 保热的数据库连接数 | `DB_MAX_IDLE_CONNS` | `database.maxIdleConns` | 5 |
| 数据库连接寿命 | `DB_CONN_MAX_LIFETIME_MINUTES` | `database.connMaxLifetimeMinutes` | 30 |
| 认证查询缓存 | `DB_AUTH_CACHE_TTL_MS` | `database.authCacheTtlMs` | 2000 |
| 下载计数器冲刷间隔 | `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL` | `database.downloadCountFlushInterval` | 5s |
| 元数据再生 worker 数 | `OPENARTIFACT_METADATA_REGEN_CONCURRENCY` | `workers.metadataRegenConcurrency` | 4 |
| 每 IP 速率限制 | `OPENARTIFACT_RATE_LIMIT_RPS` | `server.rateLimitRps` | 0(关闭) |
| 请求读取超时(秒) | `SERVER_READ_TIMEOUT` | `server.readTimeout` | 0(不限) |
| 响应写入超时(秒) | `SERVER_WRITE_TIMEOUT` | `server.writeTimeout` | 0(不限) |
| 性能剖析器 | `OPENARTIFACT_PPROF_ENABLED` | `server.pprofEnabled` | 关闭 |

读取和写入超时默认是 0,这样大文件上传下载永远不会被切断;慢 header 防护由 `SERVER_READ_HEADER_TIMEOUT` 提供(默认 20 s)。完整列表在 [`.env.example`](../../../.env.example) 和 [`openartifact.example.yaml`](../../../openartifact.example.yaml)。

### 数据库索引与查询

- 软件包搜索(`/api/v1/search`,`name`/`version`/`description` 过滤器)以 `ILIKE '%term%'` 匹配,由 GIN trigram 索引(`idx_*_trgm`,例如 `idx_packages_name_trgm`;扩展 `pg_trgm`,由 schema 基线创建)支撑。如果你把 dump 恢复到没有该扩展的数据库,搜索会退化为顺序扫描(结果正确,但在 30 万个 blob 和 25 万条软件包记录上慢 16-35 倍)。
- 搜索中关于仓库的那一半也用 `ILIKE '%term%'` 匹配 `repositories.name`,由 `idx_repositories_name_trgm` 支撑。数据库在查询本身里对结果排序:名称精确匹配、前缀、其他子串,然后按最新,再按 id。只有当匹配数在 10000 行上限之内时才计算排序,所以被判为过宽的查询不会有额外开销。软件包名只在每行匹配时转一次小写,并用 `=` 和 `starts_with` 比较,这让宽泛的查询(匹配到大多数行的词)比反复做 `ILIKE` 检查少花约五分之一的数据库 CPU。
- 搜索限定在调用者有权读取的仓库范围内。最多 1000 个时是 `= ANY($n::uuid[])` 谓词;集合更大时查询改为连接 `unnest($n::uuid[])`,因为规划器会把常量列表一个个元素去和搜索视图的每张表比对定价(每个仓库约 5 µs:2000 个约 11 ms,10000 个约 50 ms),而把连接当作一次函数扫描来定价。两种形式选出同样的行、同样的顺序、同样的总数。
- `group=package`(命令面板)让每个软件包只返回一次,带其最新版本,并统计软件包数。
- deb、rpm 和 PyPI 下载的文件名查找使用 `(repository_id, filename)` 索引。
- 代理缓存淘汰按每批 2000 条删除过期条目,并且当一小时前之后没有任何条目过期时会完全跳过表扫描。
- 仓库的软件包列表(`GET /api/v1/repositories/{name}/packages`)只在整页满(或翻过末尾)时才统计匹配行数;不满一页(小型仓库的常见情况)就从页本身推导 `total`。整页最多统计 10000 个匹配文件:超过之后 `total` 是下界,`total_exact` 为 `false`(显示成 "10000+";`has_more` 仍然说明列表是否还有后续),所以在一个巨大仓库上做宽泛的 `q` 查询只读取 10000 行而不是全部匹配。
- 软件包详情按 `version_id` 读取某版本的文件(`idx_package_files_version`);按名称排序的列表遍历 `packages (repository_id, name)` 并在页上限处停止。
- `package_files` 为路径保留一个唯一索引,`uq_package_files_path (repository_id, path text_pattern_ops)`:它支撑等值查询、`ON CONFLICT (repository_id, path)` 和 `LIKE 'dir/%'` 前缀列表。`idx_package_files_repository` 还带有 `id`、`deleted_at`、`arch` 和 `listed`,所以 helm、conda 和 cargo 的 ETag 戳记查询是仅索引扫描。
- 孤儿 blob 收集器在一个事务内按每块 100 个删除无引用的 blob,每块一次反连接,但每个 blob 仍在复查前取其咨询锁。
- Go 的 `@v/list` 用一条查询检查所有版本的隔离状态。
- PostgreSQL 的 JIT 编译器(`jit`,默认开启)只在长时间分析型查询上划算;目录汇总和安全汇总属于 100-300 ms 的查询,而每次编译要花 15-20 ms。对拥有大仓库的部署,建议 `jit = off`(`ALTER DATABASE openartifact SET jit = off`)。
- npm worker 从版本号和一条在 SQL 里读取的弃用标志算出 `latest` dist-tag,所以一次发布不会加载该软件包的每个清单。
- 组合仓库的请求用一条查询解析其成员,而不是每个成员一条。

### 下载计数器

APK、Cargo、Conda、Git LFS、Maven、npm、Nix、NuGet、PyPI 和 Terraform 托管仓库会在 `package_files.download_count` 里统计每次下载，并在 `package_files.last_downloaded_at` 里记录最近一次下载的时间。Docker 托管仓库按标签或摘要记录最近一次清单 `GET` 的时间。代理仓库、组仓库和其他格式不统计；经组仓库的下载记在提供文件的托管成员上。[清理策略](../repositories/cleanup-and-quotas.md#保留有下载的版本)可以保留近期被下载过的内容。

在制品页面上，侧栏显示该版本的下载次数（其所有文件之和）和最近一次下载时间，「文件」显示每个文件的下载次数。API 在软件包详情中以 `download_count` 和 `last_downloaded_at` 返回同样的内容（每个文件为 `files[].download_count`）。GET 请求在打开 blob 或发出预签名重定向时计一次，即使之后传输失败也计入；网页界面的文件名查询（`?preflight=true`）不计数。重定向无法确认客户端下载完成。启用统计前的下载不会补计；在 `last_downloaded_at` 出现之前已计数的文件，要到下一次下载才会显示最近下载时间。

一次下载只递增内存中的计数器并记下时间;每个 `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL`(默认 5 秒,或有 10,000 个不同文件在等待时更早)做一次批量 `UPDATE`,把增量加到行上并把 `last_downloaded_at` 向前推进。因此一个热门文件每个间隔只花一次行更新,而不是每次下载一次。

- 下次成功写入数据库后，API 就会返回更新后的计数。已打开的制品页面需要在写入后刷新才能看到新数据。
- 升级后，请先刷新已打开的标签页再下载。旧版网页可能为一次点击发送两次未标记的 GET 请求，两次都会计数。
- 正常关闭会冲刷待处理的计数。崩溃或 `kill -9` 会丢失自上次冲刷以来的计数,最多一个间隔。
- 副本各自独立冲刷并累加自己的增量,所以总数在副本之间会累加起来。
- 内存有界:最多 100,000 个不同文件等待冲刷。数据库不可达时计数会被保留并重试;超过上限的更多文件的计数会被丢弃。
- 统计下载不会改变文件的 `updated_at`，也不会产生恢复日志 sidecar 或联邦事件。
- `last_downloaded_at` 是服务端记录的最近一次下载时间，只会向前推进，因此有多个副本时取其中最晚的一个。

### 认证查询缓存

每个带认证的请求都会查询其令牌、用户、用户组、权限目标和按名称的仓库。`DB_AUTH_CACHE_TTL_MS` 把这些结果在内存中保留指定毫秒数(默认 2000),每个请求省掉多次数据库往返。`0` 关闭缓存。

- 通过本实例所做的改动立即生效:与认证相关的写入(令牌、用户、用户组、权限、仓库、SSO)会清空缓存。
- 其他副本最多在 TTL 之后看到改动。因此被吊销的令牌、被禁用的用户或已删除的权限可能在其他副本上继续有效最多一个 TTL。服务端进程之外的改动也是如此,例如 `resetpw` 命令。
- 搜索对用户可读的仓库集合沿用同一个缓存,否则每次搜索都要用每个仓库一次权限检查来重建它。该集合按主体(用户、令牌类型与范围、用户组;绝不在主体之间共享)保留,持续一个 TTL,并被同样的写入丢弃。在这样的写入发生期间计算出的集合不会被保留。
- 令牌、用户和仓库只缓存肯定结果,所以创建出来的会立刻可见。每个缓存上限为 4096 条,达到上限时清空。

单实例下默认值是安全的。多副本部署需要吊销在所有地方立即生效时,调低 TTL 或设为 `0`。

### 数据库连接

有两个池与 PostgreSQL 通信:一个 pgx 池用于生成的查询,一个 `database/sql` 句柄用于其余部分。每个都上限为 `DB_MAX_OPEN_CONNS`,所以一个实例最多能打开两倍的连接数。为 PostgreSQL 的 `max_connections` 按 `2 x DB_MAX_OPEN_CONNS x replicas` 再加余量来规划。`DB_MAX_IDLE_CONNS` 是 pgx 池的保热下限;`database/sql` 句柄把空闲连接保留到打开上限,空闲 5 分钟后关闭多余连接,所以突发流量不会重连。blob 锁事务最多同时使用 `DB_MAX_OPEN_CONNS` 的一半,好给它们的回调留下连接。

### 元数据再生

上传会把元数据标记为陈旧;deb 索引、Maven `maven-metadata.xml`、npm packument 反规范化和 rpm 索引由一个有界队列重建。

- 每个键(deb/rpm 仓库、Maven 制品、npm 包)最多一个正在运行、一个待处理的再生。
- 突发会在 500 ms 防抖之后合并,距离第一次上传最多 5 s。
- `OPENARTIFACT_METADATA_REGEN_CONCURRENCY` 限制跨所有格式的并发运行数。
- 同一时间只有一个服务端副本再生某个键。发现另一个副本在做同样工作的副本会带退避重试。
- 关闭时服务端最多用 10 s 排空待处理的再生。
- 被中断或失败的再生会重做:其请求保存在 PostgreSQL 中,直到成功为止。进程每次以 30 s 为期认领自己处理的请求。失败或崩溃之后,下一次尝试要等认领过期;正常关闭后认领会被释放,下一个进程在下一次轮询时接手。如果一直失败,间隔会增长到 1 h。发到运行 worker 的进程的新上传会立即触发再生;经由 `web` 进程到达的上传可能要等认领过期。
- 一个进程最多持有 5,000 个这样的认领。批量操作(例如恢复)超出的部分以未认领状态保存,由之后的轮询取走再生。

### 存储配额

配额预留是对仓库配额计数器的一次条件更新,以 `synchronous_commit=off` 提交,所以上传不会排在彼此的 WAL 冲刷之后。PostgreSQL 崩溃后,计数器可能落后真实用量最后几百毫秒的改动。清理 worker 会在启动时从各仓库的软件包行重新计数,之后每 6 小时一次,以此修复这种漂移;见[保持计数器正确](../repositories/cleanup-and-quotas.md#保持计数器正确)。

### HTTP 缓存

内嵌的 SPA 在构建时做了 gzip 预压缩(若构建时没有 `scripts/precompress.js`,则在每个资产的首次请求时压缩),从不在启动时压缩,并且从二进制流式发出而不是常驻内存;带哈希的 `assets/*` 得到 `Cache-Control: public, max-age=31536000, immutable`,`index.html` 得到带 ETag 的 `no-cache`。软件包元数据端点(maven-metadata.xml 与校验和、deb Release/Packages、rpm repodata、helm `index.yaml`、PyPI simple、npm packument)在授权之后发送 ETag 并对 `If-None-Match` 回 304。只有对公开仓库的匿名读取才是 `public`;带认证的响应是 `private, no-cache` 加 `Vary: Authorization`。

### 渲染元数据缓存与压缩

大型生成文档不会按请求重建。某个 crate 的 Cargo 稀疏索引条目、conda `repodata.json`、Helm `index.yaml` 和 RubyGems specs 索引(`specs.4.8.gz`、`latest_specs.4.8.gz`、`prerelease_specs.4.8.gz`)的校验值(ETag)来自对现有行的一个廉价指纹(行数加上其 ID 的与顺序无关的哈希,一个窄索引范围,不做 blob 连接)。匹配的 `If-None-Match` 在加载任何行之前就回 304。未命中时渲染一次,文档保存在进程级缓存里,最多 64 MiB(按最近最少使用淘汰,每个文档同一时刻只渲染一次);同一个缓存也存放 `maven-metadata.xml` 和 npm packument,前者的校验和被缓存,且只按请求的算法计算;组合仓库合并后的 npm packument 以其成员文档的摘要为键缓存。超过预算四分之一的文档按请求渲染而不缓存。缓存键嵌入指纹,所以发布、删除、移入回收站或撤回都会产生新键(隔离只拦截下载,下载每次请求都检查且从不缓存),旧的渲染绝不会被送出;副本各有独立缓存,无需协调。

文本元数据(上述文档、Cargo 搜索、npm 版本清单、NuGet 服务索引、搜索与注册页、PyPI simple 页与 JSON)和控制面 API 的 JSON(`/api/v1/**`,小 84-90%)会做 zstd 或 gzip 编码(当客户端的 `Accept-Encoding` 把 zstd 排得至少和 gzip 一样高时用 zstd;q 值会被尊重),带 `Vary: Accept-Encoding` 和压缩形式上的弱 ETag。小于 1 KiB 的响应体、HEAD、Range、Content-Disposition 下载、`Cache-Control: no-transform` 以及已编码的响应按原样通过。缓存文档只压缩一次。blob、制品和 Range 请求从不压缩。RubyGems specs 文件本身已是 gzip 文件,按原样发送。

从文件系统存储下载制品时,到达连接的正是文件本身(每个响应写入器包装和指标 blob 读取器都转发 `ReadFrom`/`WriteTo`),因此内核用 `sendfile(2)` 提供它们。

NuGet 注册索引的 ETag 取自该软件包各行的 ID 和版本,这些它本来就要列出。每个版本的依赖组在推送时存储,所以注册请求不读取 `.nupkg` 文件。没有存储值的版本(推送时处理器读不到)在首次使用时从其软件包推导并记录,因此这类版本的首次注册请求只读一次它的 `.nupkg`。

#### 什么会让缓存文档失效

缓存文档只在其校验值不变时才被送出,所以每次改动文档的变化都必须移动它的校验值:

| 文档 | 校验值 | 何时移动 |
|---|---|---|
| Helm `index.yaml`、conda `repodata.json`(按平台) | 现有行的行数与 ID 哈希 | 发布、删除、移入回收站、恢复(chart 和软件包行不可变) |
| RubyGems specs 索引 | 已列出(未被 yank)的 gem 的行数与 ID 哈希 | 发布、yank、取消 yank、删除、移入回收站、恢复 |
| Cargo 稀疏索引条目 | 该 crate 现有版本的行数、ID 哈希以及 `yanked` | 发布、yank、取消 yank、删除、移入回收站、恢复(下载不会) |
| NuGet 注册索引 | 仓库、来源(请求来源,或设置时的 `BASE_URL`),以及每个现有行的 ID 与版本 | 发布、删除、移入回收站、恢复 |
| Terraform `versions` 文档(模块与 provider) | 该模块或 provider 的现有行 | 发布、删除、移入回收站、恢复 |
| npm packument(完整与精简) | 该软件包的 `packages.updated_at` | 发布、撤回发布、dist-tag 变更、弃用、清单编辑、移入回收站、恢复 |
| `maven-metadata.xml` 与校验和 | 元数据 blob 的 SHA-256 | 产生不同字节的再生 |
| npm 组合合并 | 它所合并的成员文档的 SHA-256 | 任一成员文档发生变化 |

npm packument 的校验值由写入数据的语句递增,而不是由它们的调用者:创建、编辑或删除版本,设置或删除 dist-tag,以及把版本移入回收站、恢复或清除,无论走哪条代码路径(上传处理器、回收站、备份恢复),都在同一语句或事务里更新 `packages.updated_at`。

隔离和仓库封禁从不改变列表。它们在一次制品被下载时(403)生效,对于被封禁的代理仓库或组合仓库成员,则在请求被服务时生效,所以无需失效。渲染结果若因其来源的某部分读不到而缺少数据(一个 nuspec 不可读的 NuGet 包、一个失败的组合仓库成员),会带 `Cache-Control: no-store` 且无校验值发送一次,且不留在缓存里,所以它不会在故障结束后继续存在。

### 审计日志分页

`GET /api/v1/admin/audit` 避免 `COUNT(*)`:传 `cursor`(最新一页传空)做键集分页,配合 `has_more` 和 `next_cursor`。偏移模式下,`total` 在小表上和最后一页精确,在大而未过滤的表上是规划器估算,在大而过滤过的表上是下界;`total_exact` 说明是哪一种。

### 速率限制

当 `OPENARTIFACT_RATE_LIMIT_RPS` 大于 0,每个客户端 IP 得到一个每秒该请求数的令牌桶(突发等于该速率)。超出的请求得到 `429` 和 `Retry-After: 1`。它适用于每条路由,包括下载、`/health` 和 `/metrics`。位于反向代理之后时要设置 `OPENARTIFACT_TRUSTED_PROXIES`,否则所有客户端共用代理的 IP。

### 存储

默认情况下 blob 通过服务端流式传输。在 S3 和 GCS 后端上你可以选择启用[预签名 URL](storage.md#预签名-url)(`storage.presignDownloads`),它把不小于 `presignMinSize` 的 blob 下载直接重定向到对象存储,让大流量传输离开服务端。S3 上传使用 16 MiB 分片、4 个并行。大于 5 GiB 的文件走[分片预签名上传](storage.md#分片上传)。见[存储](storage.md)。
